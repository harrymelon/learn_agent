package agent

import (
	"context"

	"learn_agent/model"
)

type LLMClient interface {
	Chat(ctx context.Context, messages []model.Message, tools []model.Tool) (model.Message, error)
	ModelName() string
	Endpoint() string
}

type SessionStore interface {
	Save(session *model.Session) (string, error)
}

type Tracer interface {
	SessionStart(session *model.Session, tools []model.Tool)
	LLMRequest(session *model.Session, step int, llm LLMClient, tools []model.Tool)
	LLMResponse(session *model.Session, step int, message model.Message)
	ToolCall(session *model.Session, step int, call model.ToolCall)
	ToolResult(session *model.Session, step int, call model.ToolCall, result model.ToolExecution)
	FinalAnswer(session *model.Session, content string)
	Error(session *model.Session, step int, err error)
	MaxSteps(session *model.Session, maxSteps int)
}
