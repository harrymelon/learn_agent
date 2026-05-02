package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"learn_agent/agent"
	"learn_agent/llm"
	"learn_agent/service"
)

func TestRealHTTPAgentFlow(t *testing.T) {
	if os.Getenv("DEEPSEEK_API_KEY") == "" {
		t.Skip("DEEPSEEK_API_KEY is not set")
	}

	agentService := service.NewAgentService(func() *agent.Agent {
		localAgent := agent.NewDefaultAgent(llm.NewDeepSeekClient())
		localAgent.Store = agent.FileSessionStore{Dir: "./data"}
		localAgent.Tracer = agent.ConsoleTracer{Mode: agent.ConsoleTraceSilent}
		return localAgent
	})
	t.Cleanup(agentService.Shutdown)

	router := NewServer(agentService).Router()

	health := httptest.NewRecorder()
	router.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/health", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d", health.Code)
	}

	newSession := httptest.NewRecorder()
	router.ServeHTTP(newSession, httptest.NewRequest(http.MethodPost, "/session/new", nil))
	if newSession.Code != http.StatusOK {
		t.Fatalf("POST /session/new status = %d body = %s", newSession.Code, newSession.Body.String())
	}

	var session service.SessionResult
	if err := json.Unmarshal(newSession.Body.Bytes(), &session); err != nil {
		t.Fatalf("decode new session response: %v", err)
	}
	if session.SessionID == "" {
		t.Fatal("expected session_id")
	}

	first := postChat(t, router, session.SessionID, "请只回复 READY，不要输出其他内容。")
	if first.SessionID != session.SessionID {
		t.Fatalf("expected same session_id, got %q want %q", first.SessionID, session.SessionID)
	}
	if first.Answer == "" || first.Content == "" {
		t.Fatalf("expected non-empty first answer: %#v", first)
	}

	second := postChat(t, router, session.SessionID, "继续当前会话。请用一句话说明你还能看到上一轮对话。")
	if second.SessionID != session.SessionID {
		t.Fatalf("expected continued session_id, got %q want %q", second.SessionID, session.SessionID)
	}
	if second.Answer == "" || second.Content == "" {
		t.Fatalf("expected non-empty second answer: %#v", second)
	}

	closeBody := bytes.NewBufferString(`{"session_id":"` + session.SessionID + `"}`)
	closeSession := httptest.NewRecorder()
	router.ServeHTTP(closeSession, httptest.NewRequest(http.MethodPost, "/session/close", closeBody))
	if closeSession.Code != http.StatusOK {
		t.Fatalf("POST /session/close status = %d body = %s", closeSession.Code, closeSession.Body.String())
	}

	fmt.Println("real session file:", "./data/session-"+session.SessionID+".json")
}

func postChat(t *testing.T, router http.Handler, sessionID string, prompt string) service.TurnResult {
	t.Helper()

	body := bytes.NewBufferString(`{"session_id":"` + sessionID + `","prompt":` + mustJSON(t, prompt) + `}`)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/chat", body))
	if response.Code != http.StatusOK {
		t.Fatalf("POST /chat status = %d body = %s", response.Code, response.Body.String())
	}

	var result service.TurnResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode chat response: %v", err)
	}
	return result
}

func mustJSON(t *testing.T, value string) string {
	t.Helper()

	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(data)
}
