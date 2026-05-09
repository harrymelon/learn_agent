package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"learn_agent/model"
)

type deepSeekStreamChunk struct {
	Choices []struct {
		Delta struct {
			Role             string                  `json:"role"`
			Content          string                  `json:"content"`
			ReasoningContent string                  `json:"reasoning_content"`
			ToolCalls        []deepSeekToolCallDelta `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

type deepSeekToolCallDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type deepSeekStreamAccumulator struct {
	message          model.Message
	toolCallsByIndex map[int]*model.ToolCall
	toolCallOrder    []int
}

func readDeepSeekStream(body io.Reader) (model.Message, error) {
	accumulator := newDeepSeekStreamAccumulator()
	doneSeen, err := readSSE(body, accumulator.Apply)
	message := accumulator.Message()
	if err != nil {
		if isRecoverableDeepSeekStreamEOF(err, message) {
			message.FinishReason = "stream_eof"
			return message, nil
		}
		return model.Message{}, fmt.Errorf("读取 SSE 流失败: %w", err)
	}
	if !doneSeen && message.FinishReason == "" && hasAssistantDelta(message) {
		message.FinishReason = "stream_eof"
	}
	return message, nil
}

func newDeepSeekStreamAccumulator() *deepSeekStreamAccumulator {
	return &deepSeekStreamAccumulator{
		message:          model.Message{Role: "assistant"},
		toolCallsByIndex: map[int]*model.ToolCall{},
	}
}

func (a *deepSeekStreamAccumulator) Apply(event sseEvent) error {
	var chunk deepSeekStreamChunk
	if err := json.Unmarshal([]byte(event.Data), &chunk); err != nil {
		return fmt.Errorf("解析 SSE chunk 失败: %w (payload=%s)", err, event.Data)
	}
	if len(chunk.Choices) == 0 {
		return nil
	}

	delta := chunk.Choices[0].Delta
	a.message.Content += delta.Content
	a.message.ReasoningContent += delta.ReasoningContent
	if chunk.Choices[0].FinishReason != "" {
		a.message.FinishReason = chunk.Choices[0].FinishReason
	}

	for _, tcDelta := range delta.ToolCalls {
		tc, ok := a.toolCallsByIndex[tcDelta.Index]
		if !ok {
			tc = &model.ToolCall{}
			a.toolCallsByIndex[tcDelta.Index] = tc
			a.toolCallOrder = append(a.toolCallOrder, tcDelta.Index)
		}
		if tcDelta.ID != "" {
			tc.ID = tcDelta.ID
		}
		if tcDelta.Type != "" {
			tc.Type = tcDelta.Type
		}
		if tcDelta.Function.Name != "" {
			tc.Function.Name = tcDelta.Function.Name
		}
		tc.Function.Arguments += tcDelta.Function.Arguments
	}
	return nil
}

func (a *deepSeekStreamAccumulator) Message() model.Message {
	message := a.message
	for _, idx := range a.toolCallOrder {
		message.ToolCalls = append(message.ToolCalls, *a.toolCallsByIndex[idx])
	}
	return message
}

func isRecoverableDeepSeekStreamEOF(err error, message model.Message) bool {
	if !isUnexpectedEOF(err) || !hasAssistantDelta(message) {
		return false
	}
	if len(message.ToolCalls) == 0 {
		return strings.TrimSpace(message.Content) != "" || strings.TrimSpace(message.ReasoningContent) != ""
	}
	return toolCallsComplete(message.ToolCalls)
}

func hasAssistantDelta(message model.Message) bool {
	return strings.TrimSpace(message.Content) != "" ||
		strings.TrimSpace(message.ReasoningContent) != "" ||
		len(message.ToolCalls) > 0
}

func toolCallsComplete(calls []model.ToolCall) bool {
	if len(calls) == 0 {
		return false
	}
	for _, call := range calls {
		if strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Function.Name) == "" {
			return false
		}
		if strings.TrimSpace(call.Type) == "" {
			return false
		}
		if strings.TrimSpace(call.Function.Arguments) == "" || !json.Valid([]byte(call.Function.Arguments)) {
			return false
		}
	}
	return true
}
