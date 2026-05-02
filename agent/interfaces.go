package agent

type LLMClient interface {
	Chat(messages []Message, tools map[string]Tool) (Message, error)
	ModelName() string
	Endpoint() string
}

type SessionStore interface {
	Save(session *Session) (string, error)
}

type Tracer interface {
	SessionStart(session *Session, tools map[string]Tool)
	LLMRequest(session *Session, step int, llm LLMClient, tools map[string]Tool)
	LLMResponse(session *Session, step int, message Message)
	ToolCall(session *Session, step int, call ToolCall)
	ToolResult(session *Session, step int, call ToolCall, result string)
	FinalAnswer(session *Session, content string)
	Error(session *Session, step int, err error)
	MaxSteps(session *Session, maxSteps int)
}
