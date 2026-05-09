package model

import (
	"context"
	"time"
)

type Message struct {
	Role             string     `json:"role"`
	Content          string     `json:"content,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	FinishReason     string     `json:"finish_reason,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type Tool struct {
	Type     string      `json:"type"`
	Function ToolSpec    `json:"function"`
	Handler  ToolHandler `json:"-"`
	// LLMResultMaxBytes 用于覆盖 ToolRegistry 的默认 result 截断阈值。
	// 0 表示走 registry 默认；非 0 表示该工具自报上限（registry 默认是兜底，不是上限）。
	LLMResultMaxBytes int `json:"-"`
}

type ToolHandler func(ctx context.Context, args map[string]any) (string, error)

type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type Session struct {
	ID        string       `json:"id"`
	StartedAt time.Time    `json:"started_at"`
	EndedAt   *time.Time   `json:"ended_at,omitempty"`
	Messages  []Message    `json:"messages"`
	Events    []TraceEvent `json:"events"`
}

type TraceEvent struct {
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`
	Message string    `json:"message"`
	Data    any       `json:"data,omitempty"`
}

type ToolExecution struct {
	ToolName      string `json:"tool_name"`
	Arguments     string `json:"arguments"`
	Content       string `json:"content"`
	LLMContent    string `json:"llm_content"`
	Truncated     bool   `json:"truncated"`
	OriginalBytes int    `json:"original_bytes"`
	Error         string `json:"error,omitempty"`
}
