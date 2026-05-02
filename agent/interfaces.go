package agent

import "context"

type LLMClient interface {
	Chat(ctx context.Context, messages []Message, tools []Tool) (Message, error)
	ModelName() string
	Endpoint() string
}

type SessionStore interface {
	Save(session *Session) (string, error)
}

type Tracer interface {
	SessionStart(session *Session, tools []Tool)
	LLMRequest(session *Session, step int, llm LLMClient, tools []Tool)
	LLMResponse(session *Session, step int, message Message)
	ToolCall(session *Session, step int, call ToolCall)
	ToolResult(session *Session, step int, call ToolCall, result ToolExecution)
	FinalAnswer(session *Session, content string)
	Error(session *Session, step int, err error)
	MaxSteps(session *Session, maxSteps int)
}
