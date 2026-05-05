package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"learn_agent/model"
)

const maxEventPreviewLength = 20000
const logLLMRequestMessages = false
const logLLMRequestMessageSummary = true
const logLLMReasoningContent = true

type ConsoleTraceMode string

const (
	ConsoleTraceCompact ConsoleTraceMode = "compact"
	ConsoleTraceVerbose ConsoleTraceMode = "verbose"
	ConsoleTraceSilent  ConsoleTraceMode = "silent"
)

type ConsoleTracer struct {
	Mode ConsoleTraceMode
}

func (t ConsoleTracer) SessionStart(session *model.Session, tools []model.Tool) {
	t.record(session, "session_start", "model.Session 开始", map[string]any{
		"session_id":    session.ID,
		"started_at":    session.StartedAt.Format("2006-01-02 15:04:05"),
		"message_count": len(session.Messages),
		"tools":         toolNames(tools),
	})
}

func (t ConsoleTracer) LLMRequest(session *model.Session, step int, llm LLMClient, tools []model.Tool) {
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

func (t ConsoleTracer) LLMResponse(session *model.Session, step int, message model.Message) {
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

func (t ConsoleTracer) ToolCall(session *model.Session, step int, call model.ToolCall) {
	t.record(session, "tool_call", "开始执行工具", map[string]any{
		"step":         step,
		"tool_call_id": call.ID,
		"tool_type":    call.Type,
		"tool_name":    call.Function.Name,
		"arguments":    call.Function.Arguments,
	})
}

func (t ConsoleTracer) ToolResult(session *model.Session, step int, call model.ToolCall, result model.ToolExecution) {
	t.record(session, "tool_result", "工具执行完成", map[string]any{
		"step":           step,
		"tool_call_id":   call.ID,
		"tool_name":      call.Function.Name,
		"result":         result.Content,
		"llm_result":     result.LLMContent,
		"truncated":      result.Truncated,
		"original_bytes": result.OriginalBytes,
		"error":          result.Error,
	})
}

func (t ConsoleTracer) FinalAnswer(session *model.Session, content string) {
	t.record(session, "final_answer", "生成最终回答", map[string]any{
		"content": content,
	})
}

func (t ConsoleTracer) Error(session *model.Session, step int, err error) {
	t.record(session, "error", "LLM 调用失败", map[string]any{
		"step":  step,
		"error": err.Error(),
	})
}

func (t ConsoleTracer) MaxSteps(session *model.Session, maxSteps int) {
	t.record(session, "max_steps", "达到最大循环次数，Agent 没有生成最终回答", map[string]any{
		"max_steps": maxSteps,
	})
}

func (t ConsoleTracer) record(session *model.Session, eventType string, message string, data any) {
	event := model.TraceEvent{
		Time:    time.Now(),
		Type:    eventType,
		Message: message,
		Data:    data,
	}

	session.Events = append(session.Events, event)

	switch t.mode() {
	case ConsoleTraceCompact:
		printCompactEvent(event)
	case ConsoleTraceVerbose:
		printEvent(event)
	case ConsoleTraceSilent:
		return
	}
}

func (t ConsoleTracer) mode() ConsoleTraceMode {
	if t.Mode == "" {
		return ConsoleTraceCompact
	}
	return t.Mode
}

type NoopTracer struct{}

func (NoopTracer) SessionStart(session *model.Session, tools []model.Tool)                        {}
func (NoopTracer) LLMRequest(session *model.Session, step int, llm LLMClient, tools []model.Tool) {}
func (NoopTracer) LLMResponse(session *model.Session, step int, message model.Message)            {}
func (NoopTracer) ToolCall(session *model.Session, step int, call model.ToolCall)                 {}
func (NoopTracer) ToolResult(session *model.Session, step int, call model.ToolCall, result model.ToolExecution) {
}
func (NoopTracer) FinalAnswer(session *model.Session, content string) {}
func (NoopTracer) Error(session *model.Session, step int, err error)  {}
func (NoopTracer) MaxSteps(session *model.Session, maxSteps int)      {}

func printEvent(event model.TraceEvent) {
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

func printCompactEvent(event model.TraceEvent) {
	switch event.Type {
	case "session_start":
		fmt.Println("session:", compactString(event, "session_id"))

	case "llm_request":
		fmt.Println("thinking...")

	case "llm_response":
		toolCount := compactInt(event, "tool_call_count")
		if toolCount > 0 {
			fmt.Printf("planning: %d tool call(s)\n", toolCount)
		}

	case "tool_call":
		name := compactString(event, "tool_name")
		args := compactToolArgs(compactString(event, "arguments"))
		if args == "" {
			fmt.Println("tool:", name)
			return
		}
		fmt.Printf("tool: %s %s\n", name, args)

	case "tool_result":
		fmt.Println("done:", compactString(event, "tool_name"))

	case "final_answer":
		return

	case "error":
		fmt.Println("error:", compactString(event, "error"))

	case "max_steps":
		fmt.Println("max steps reached")
	}
}

func toolNames(tools []model.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Function.Name)
	}
	sort.Strings(names)
	return names
}

func summarizeToolCalls(calls []model.ToolCall) []map[string]string {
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

func summarizeMessages(messages []model.Message) []map[string]any {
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

func compactString(event model.TraceEvent, key string) string {
	data, ok := event.Data.(map[string]any)
	if !ok {
		return ""
	}

	value, ok := data[key]
	if !ok || value == nil {
		return ""
	}

	return fmt.Sprint(value)
}

func compactInt(event model.TraceEvent, key string) int {
	data, ok := event.Data.(map[string]any)
	if !ok {
		return 0
	}

	value, ok := data[key]
	if !ok || value == nil {
		return 0
	}

	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func compactToolArgs(args string) string {
	if args == "" || args == "{}" {
		return ""
	}

	if len(args) > 80 {
		return args[:80] + "..."
	}

	return args
}

func truncateEventText(text string) string {
	if len(text) <= maxEventPreviewLength {
		return text
	}

	return strings.TrimRight(text[:maxEventPreviewLength], "\n") +
		fmt.Sprintf("\n  ... 日志预览已截断，原始长度 %d 字节", len(text))
}
