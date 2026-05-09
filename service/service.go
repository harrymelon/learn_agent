package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"learn_agent/agent"
	"learn_agent/job"
)

const (
	DefaultIdleTimeout     = 30 * time.Minute
	DefaultCleanupInterval = 10 * time.Minute
)

var (
	ErrEmptyPrompt     = errors.New("prompt is empty")
	ErrSessionBusy     = errors.New("session is running")
	ErrSessionNotFound = errors.New("session not found")
)

type AgentFactory func() *agent.Agent

type AgentService struct {
	mu              sync.Mutex
	factory         AgentFactory
	sessions        map[string]*sessionRunner
	idleTimeout     time.Duration
	cleanupInterval time.Duration
	jobs            *job.Manager
	stopCleanup     chan struct{}
	stopOnce        sync.Once
}

type sessionRunner struct {
	mu         sync.Mutex
	agent      *agent.Agent
	lastUsedAt time.Time
}

type SessionResult struct {
	SessionID string `json:"session_id"`
}

type CloseSessionResult struct {
	SessionID string `json:"session_id"`
	Closed    bool   `json:"closed"`
}

type TurnResult struct {
	SessionID string `json:"session_id"`
	Answer    string `json:"answer"`
	Content   string `json:"content"`
}

func NewAgentService(factory AgentFactory) *AgentService {
	return NewAgentServiceWithConfig(factory, DefaultIdleTimeout, DefaultCleanupInterval)
}

func NewAgentServiceWithConfig(factory AgentFactory, idleTimeout time.Duration, cleanupInterval time.Duration) *AgentService {
	return NewAgentServiceWithJobs(factory, job.NewManager(""), idleTimeout, cleanupInterval)
}

func NewAgentServiceWithJobs(factory AgentFactory, jobs *job.Manager, idleTimeout time.Duration, cleanupInterval time.Duration) *AgentService {
	if idleTimeout <= 0 {
		idleTimeout = DefaultIdleTimeout
	}
	if cleanupInterval <= 0 {
		cleanupInterval = DefaultCleanupInterval
	}
	if jobs == nil {
		jobs = job.NewManager("")
	}

	s := &AgentService{
		factory:         factory,
		sessions:        map[string]*sessionRunner{},
		idleTimeout:     idleTimeout,
		cleanupInterval: cleanupInterval,
		jobs:            jobs,
		stopCleanup:     make(chan struct{}),
	}

	go s.cleanupLoop()
	return s
}

func (s *AgentService) Jobs() *job.Manager {
	return s.jobs
}

func (s *AgentService) NewSession() SessionResult {
	localAgent := s.factory()
	sessionID := localAgent.Session.ID

	s.mu.Lock()
	s.sessions[sessionID] = &sessionRunner{
		agent:      localAgent,
		lastUsedAt: time.Now(),
	}
	s.mu.Unlock()

	return SessionResult{SessionID: sessionID}
}

func (s *AgentService) RunTurn(ctx context.Context, sessionID string, prompt string) (TurnResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return TurnResult{}, ErrEmptyPrompt
	}

	runner, sessionID, err := s.runner(sessionID)
	if err != nil {
		return TurnResult{}, err
	}

	if !runner.mu.TryLock() {
		return TurnResult{SessionID: sessionID}, ErrSessionBusy
	}
	defer runner.mu.Unlock()

	if !s.isActiveRunner(sessionID, runner) {
		return TurnResult{SessionID: sessionID}, ErrSessionNotFound
	}

	runner.lastUsedAt = time.Now()
	answer, err := runner.agent.RunTurn(ctx, prompt)
	runner.lastUsedAt = time.Now()
	if err != nil {
		return TurnResult{SessionID: sessionID}, err
	}

	return TurnResult{
		SessionID: sessionID,
		Answer:    answer,
		Content:   answer,
	}, nil
}

func (s *AgentService) CloseSession(sessionID string) (CloseSessionResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return CloseSessionResult{}, ErrSessionNotFound
	}

	s.mu.Lock()
	runner, ok := s.sessions[sessionID]
	s.mu.Unlock()

	if !ok {
		return CloseSessionResult{SessionID: sessionID}, ErrSessionNotFound
	}

	if !runner.mu.TryLock() {
		return CloseSessionResult{SessionID: sessionID}, ErrSessionBusy
	}
	defer runner.mu.Unlock()

	s.mu.Lock()
	if s.sessions[sessionID] != runner {
		s.mu.Unlock()
		return CloseSessionResult{SessionID: sessionID}, ErrSessionNotFound
	}
	delete(s.sessions, sessionID)
	s.mu.Unlock()

	runner.agent.Close()
	return CloseSessionResult{SessionID: sessionID, Closed: true}, nil
}

func (s *AgentService) Shutdown() {
	s.stopOnce.Do(func() {
		close(s.stopCleanup)
	})

	s.mu.Lock()
	sessionIDs := make([]string, 0, len(s.sessions))
	for sessionID := range s.sessions {
		sessionIDs = append(sessionIDs, sessionID)
	}
	s.mu.Unlock()

	for _, sessionID := range sessionIDs {
		_, _ = s.CloseSession(sessionID)
	}
	if s.jobs != nil {
		s.jobs.Shutdown()
	}
}

func (s *AgentService) runner(sessionID string) (*sessionRunner, string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		session := s.NewSession()
		sessionID = session.SessionID
	}

	s.mu.Lock()
	runner, ok := s.sessions[sessionID]
	s.mu.Unlock()

	if !ok {
		return nil, sessionID, ErrSessionNotFound
	}

	return runner, sessionID, nil
}

func (s *AgentService) isActiveRunner(sessionID string, runner *sessionRunner) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.sessions[sessionID] == runner
}

func (s *AgentService) cleanupLoop() {
	ticker := time.NewTicker(s.cleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			s.CleanupIdleSessions(time.Now())
		case <-s.stopCleanup:
			return
		}
	}
}

func (s *AgentService) CleanupIdleSessions(now time.Time) {
	s.mu.Lock()
	runners := make(map[string]*sessionRunner, len(s.sessions))
	for sessionID, runner := range s.sessions {
		runners[sessionID] = runner
	}
	s.mu.Unlock()

	for sessionID, runner := range runners {
		if !runner.mu.TryLock() {
			continue
		}

		idle := now.Sub(runner.lastUsedAt) >= s.idleTimeout
		runner.mu.Unlock()

		if idle {
			_, _ = s.CloseSession(sessionID)
		}
	}
}
