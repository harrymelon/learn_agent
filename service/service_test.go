package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"learn_agent/agent"
	"learn_agent/model"
)

type fakeLLMClient struct{}

func (fakeLLMClient) Chat(ctx context.Context, messages []model.Message, tools []model.Tool) (model.Message, error) {
	return model.Message{
		Role:    "assistant",
		Content: "ok",
	}, nil
}

func (fakeLLMClient) ModelName() string {
	return "fake"
}

func (fakeLLMClient) Endpoint() string {
	return "fake://local"
}

func newTestService(t *testing.T) *AgentService {
	t.Helper()

	service := NewAgentServiceWithConfig(func() *agent.Agent {
		localAgent := agent.NewDefaultAgent(fakeLLMClient{})
		localAgent.Store = nil
		localAgent.Tracer = agent.NoopTracer{}
		return localAgent
	}, time.Hour, time.Hour)

	t.Cleanup(service.Shutdown)
	return service
}

func TestRunTurnCreatesAndContinuesSession(t *testing.T) {
	service := newTestService(t)

	first, err := service.RunTurn(context.Background(), "", "hello")
	if err != nil {
		t.Fatalf("RunTurn with empty session_id failed: %v", err)
	}
	if first.SessionID == "" {
		t.Fatal("expected generated session_id")
	}
	if first.Answer != "ok" || first.Content != "ok" {
		t.Fatalf("unexpected answer: %#v", first)
	}

	second, err := service.RunTurn(context.Background(), first.SessionID, "continue")
	if err != nil {
		t.Fatalf("RunTurn with existing session_id failed: %v", err)
	}
	if second.SessionID != first.SessionID {
		t.Fatalf("expected same session_id, got %q want %q", second.SessionID, first.SessionID)
	}
}

func TestCloseSessionRemovesActiveSession(t *testing.T) {
	service := newTestService(t)
	session := service.NewSession()

	result, err := service.CloseSession(session.SessionID)
	if err != nil {
		t.Fatalf("CloseSession failed: %v", err)
	}
	if !result.Closed {
		t.Fatal("expected closed=true")
	}

	_, err = service.RunTurn(context.Background(), session.SessionID, "hello")
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected ErrSessionNotFound, got %v", err)
	}
}

func TestCleanupIdleSessions(t *testing.T) {
	service := newTestService(t)
	stale := service.NewSession()
	active := service.NewSession()
	running := service.NewSession()
	now := time.Now()

	service.mu.Lock()
	service.sessions[stale.SessionID].lastUsedAt = now.Add(-2 * time.Hour)
	service.sessions[active.SessionID].lastUsedAt = now
	runningRunner := service.sessions[running.SessionID]
	runningRunner.lastUsedAt = now.Add(-2 * time.Hour)
	service.mu.Unlock()

	runningRunner.mu.Lock()
	service.CleanupIdleSessions(now)
	runningRunner.mu.Unlock()

	_, err := service.RunTurn(context.Background(), stale.SessionID, "hello")
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected stale session to be closed, got %v", err)
	}

	_, err = service.RunTurn(context.Background(), active.SessionID, "hello")
	if err != nil {
		t.Fatalf("expected active session to remain open, got %v", err)
	}

	_, err = service.RunTurn(context.Background(), running.SessionID, "hello")
	if err != nil {
		t.Fatalf("expected running session to be skipped by cleanup, got %v", err)
	}
}
