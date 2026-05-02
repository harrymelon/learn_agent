package agent

import (
	"fmt"
	"time"
)

type Agent struct {
	Session  *Session
	Tools    map[string]Tool
	LLM      LLMClient
	Store    SessionStore
	Tracer   Tracer
	MaxSteps int

	finished bool
}

func (a *Agent) Run() error {
	defer a.closeSession()

	a.tracer().SessionStart(a.Session, a.Tools)

	for step := 1; step <= a.MaxSteps; step++ {
		if err := a.runStep(step); err != nil {
			return err
		}

		if a.finished {
			return nil
		}
	}

	a.tracer().MaxSteps(a.Session, a.MaxSteps)
	fmt.Println("达到最大循环次数，Agent 没有生成最终回答。")
	return nil
}

func (a *Agent) runStep(step int) error {
	a.tracer().LLMRequest(a.Session, step, a.LLM, a.Tools)

	assistantMessage, err := a.LLM.Chat(a.Session.Messages, a.Tools)
	if err != nil {
		a.tracer().Error(a.Session, step, err)
		return err
	}

	a.appendMessage(assistantMessage)
	a.tracer().LLMResponse(a.Session, step, assistantMessage)

	if isFinalMessage(assistantMessage) {
		a.finish(assistantMessage.Content)
		return nil
	}

	a.executeToolCalls(step, assistantMessage.ToolCalls)
	return nil
}

func (a *Agent) executeToolCalls(step int, calls []ToolCall) {
	for _, call := range calls {
		a.tracer().ToolCall(a.Session, step, call)

		result := executeTool(a.Tools, call)

		a.tracer().ToolResult(a.Session, step, call, result)
		a.appendMessage(Message{
			Role:       "tool",
			ToolCallID: call.ID,
			Content:    result,
		})
	}
}

func (a *Agent) appendMessage(message Message) {
	a.Session.Messages = append(a.Session.Messages, message)
}

func (a *Agent) finish(content string) {
	a.finished = true
	a.tracer().FinalAnswer(a.Session, content)
	fmt.Println(content)
}

func (a *Agent) closeSession() {
	now := time.Now()
	a.Session.EndedAt = &now

	if a.Store == nil {
		return
	}

	path, err := a.Store.Save(a.Session)
	if err != nil {
		fmt.Println("Session 保存失败:", err)
		return
	}

	fmt.Println("\nSession 已保存:", path)
}

func (a *Agent) tracer() Tracer {
	if a.Tracer == nil {
		return NoopTracer{}
	}
	return a.Tracer
}

func isFinalMessage(message Message) bool {
	return len(message.ToolCalls) == 0
}
