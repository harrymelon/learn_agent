package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const maxEventPreviewLength = 20000
const logLLMRequestMessages = false
const logLLMRequestMessageSummary = true
const logLLMReasoningContent = true

type ConsoleTracer struct{}

func (t ConsoleTracer) SessionStart(session *Session, tools map[string]Tool) {
	t.record(session, "session_start", "Session 开始", map[string]any{
		"session_id":    session.ID,
		"started_at":    session.StartedAt.Format("2006-01-02 15:04:05"),
		"message_count": len(session.Messages),
		"tools":         toolNames(tools),
	})
}

func (t ConsoleTracer) LLMRequest(session *Session, step int, llm LLMClient, tools map[string]Tool) {
	data := map[string]any{
		"step":          step,
		"method":        "POST",
		"url":           llm.Endpoint(),
		"model":         llm.ModelName(),
		"message_count": len(session.Messages),
		"tools":         toolNames(tools),
	}

	if logLLMRequestMessages {
		data["messages"] = session.Messages
	}

	if logLLMRequestMessageSummary {
		data["message_summary"] = summarizeMessages(session.Messages)
	}

	t.record(session, "llm_request", "请求 LLM", data)
}

func (t ConsoleTracer) LLMResponse(session *Session, step int, message Message) {
	data := map[string]any{
		"step":            step,
		"role":            message.Role,
		"content":         message.Content,
		"tool_call_count": len(message.ToolCalls),
		"tool_calls":      summarizeToolCalls(message.ToolCalls),
	}

	if logLLMReasoningContent {
		data["reasoning_content"] = message.ReasoningContent
	}

	t.record(session, "llm_response", "LLM 返回", data)
}

func (t ConsoleTracer) ToolCall(session *Session, step int, call ToolCall) {
	t.record(session, "tool_call", "开始执行工具", map[string]any{
		"step":         step,
		"tool_call_id": call.ID,
		"tool_type":    call.Type,
		"tool_name":    call.Function.Name,
		"arguments":    call.Function.Arguments,
	})
}

func (t ConsoleTracer) ToolResult(session *Session, step int, call ToolCall, result string) {
	t.record(session, "tool_result", "工具执行完成", map[string]any{
		"step":         step,
		"tool_call_id": call.ID,
		"tool_name":    call.Function.Name,
		"result":       result,
	})
}

func (t ConsoleTracer) FinalAnswer(session *Session, content string) {
	t.record(session, "final_answer", "生成最终回答", map[string]any{
		"content": content,
	})
}

func (t ConsoleTracer) Error(session *Session, step int, err error) {
	t.record(session, "error", "LLM 调用失败", map[string]any{
		"step":  step,
		"error": err.Error(),
	})
}

func (t ConsoleTracer) MaxSteps(session *Session, maxSteps int) {
	t.record(session, "max_steps", "达到最大循环次数，Agent 没有生成最终回答", map[string]any{
		"max_steps": maxSteps,
	})
}

func (t ConsoleTracer) record(session *Session, eventType string, message string, data any) {
	event := TraceEvent{
		Time:    time.Now(),
		Type:    eventType,
		Message: message,
		Data:    data,
	}

	session.Events = append(session.Events, event)
	printEvent(event)
}

type NoopTracer struct{}

func (NoopTracer) SessionStart(session *Session, tools map[string]Tool)                        {}
func (NoopTracer) LLMRequest(session *Session, step int, llm LLMClient, tools map[string]Tool) {}
func (NoopTracer) LLMResponse(session *Session, step int, message Message)                     {}
func (NoopTracer) ToolCall(session *Session, step int, call ToolCall)                          {}
func (NoopTracer) ToolResult(session *Session, step int, call ToolCall, result string)         {}
func (NoopTracer) FinalAnswer(session *Session, content string)                                {}
func (NoopTracer) Error(session *Session, step int, err error)                                 {}
func (NoopTracer) MaxSteps(session *Session, maxSteps int)                                     {}

func printEvent(event TraceEvent) {
	fmt.Printf("\n[%s] %s | %s\n", event.Time.Format("15:04:05.000"), event.Type, event.Message)

	if event.Data == nil {
		return
	}

	data, err := json.MarshalIndent(event.Data, "  ", "  ")
	if err != nil {
		fmt.Printf("  data: %v\n", event.Data)
		return
	}

	fmt.Println(truncateEventText(string(data)))
}

func toolNames(tools map[string]Tool) []string {
	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func summarizeToolCalls(calls []ToolCall) []map[string]string {
	result := make([]map[string]string, 0, len(calls))
	for _, call := range calls {
		result = append(result, map[string]string{
			"id":        call.ID,
			"type":      call.Type,
			"name":      call.Function.Name,
			"arguments": call.Function.Arguments,
		})
	}
	return result
}

func summarizeMessages(messages []Message) []map[string]any {
	result := make([]map[string]any, 0, len(messages))
	for index, message := range messages {
		result = append(result, map[string]any{
			"index":                 index,
			"role":                  message.Role,
			"content_len":           len(message.Content),
			"reasoning_content_len": len(message.ReasoningContent),
			"tool_call_count":       len(message.ToolCalls),
			"tool_call_id":          message.ToolCallID,
		})
	}
	return result
}

func truncateEventText(text string) string {
	if len(text) <= maxEventPreviewLength {
		return text
	}

	return strings.TrimRight(text[:maxEventPreviewLength], "\n") +
		fmt.Sprintf("\n  ... 日志预览已截断，原始长度 %d 字节", len(text))
}
