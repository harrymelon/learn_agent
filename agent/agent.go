package agent

import (
	"context"
	"fmt"
	"time"

	"learn_agent/model"
)

type Agent struct {
	Session  *model.Session
	Tools    *ToolRegistry
	LLM      LLMClient
	Store    SessionStore
	Tracer   Tracer
	MaxSteps int
}

func (a *Agent) RunTurn(ctx context.Context, prompt string) (string, error) {
	if len(a.Session.Events) == 0 {
		a.tracer().SessionStart(a.Session, a.Tools.ListForLLM())
	}

	a.appendMessage(model.Message{
		Role:    "user",
		Content: prompt,
	})

	defer a.saveSession()

	for step := 1; step <= a.MaxSteps; step++ {
		answer, done, err := a.runStep(ctx, step)
		if err != nil {
			return "", err
		}

		if done {
			return answer, nil
		}
	}

	a.tracer().MaxSteps(a.Session, a.MaxSteps)
	return "", fmt.Errorf("达到最大循环次数，Agent 没有生成最终回答")
}

func (a *Agent) Close() {
	now := time.Now()
	a.Session.EndedAt = &now
	a.saveSession()
}

func (a *Agent) runStep(ctx context.Context, step int) (string, bool, error) {
	tools := a.Tools.ListForLLM()
	a.tracer().LLMRequest(a.Session, step, a.LLM, tools)

	assistantMessage, err := a.LLM.Chat(ctx, a.Session.Messages, tools)
	if err != nil {
		a.tracer().Error(a.Session, step, err)
		return "", false, err
	}

	a.appendMessage(assistantMessage)
	a.tracer().LLMResponse(a.Session, step, assistantMessage)

	if isFinalMessage(assistantMessage) {
		a.tracer().FinalAnswer(a.Session, assistantMessage.Content)
		return assistantMessage.Content, true, nil
	}

	a.executeToolCalls(ctx, step, assistantMessage.ToolCalls)
	return "", false, nil
}

func (a *Agent) executeToolCalls(ctx context.Context, step int, calls []model.ToolCall) {
	for _, call := range calls {
		a.tracer().ToolCall(a.Session, step, call)

		result := a.Tools.Execute(ctx, call)

		a.tracer().ToolResult(a.Session, step, call, result)
		a.appendMessage(model.Message{
			Role:       "tool",
			ToolCallID: call.ID,
			Content:    result.LLMContent,
		})
	}
}

func (a *Agent) appendMessage(message model.Message) {
	a.Session.Messages = append(a.Session.Messages, message)
}

func (a *Agent) saveSession() {
	if a.Store == nil {
		return
	}

	path, err := a.Store.Save(a.Session)
	if err != nil {
		fmt.Println("model.Session 保存失败:", err)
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

func isFinalMessage(message model.Message) bool {
	return len(message.ToolCalls) == 0
}
