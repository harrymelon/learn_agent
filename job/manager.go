package job

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Status string

const (
	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusCanceled  Status = "canceled"
)

type Runner func(ctx context.Context, reporter Reporter) (map[string]any, error)

type Reporter interface {
	Progress(stage string, message string, data map[string]any)
}

type Job struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Status    Status         `json:"status"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	StartedAt *time.Time     `json:"started_at,omitempty"`
	EndedAt   *time.Time     `json:"ended_at,omitempty"`
	Result    map[string]any `json:"result,omitempty"`
	Error     string         `json:"error,omitempty"`
}

type Event struct {
	Time    time.Time      `json:"time"`
	JobID   string         `json:"job_id"`
	Type    string         `json:"type"`
	Status  Status         `json:"status"`
	Stage   string         `json:"stage,omitempty"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

type Manager struct {
	mu          sync.Mutex
	dir         string
	seq         int
	jobs        map[string]*jobState
	subscribers map[chan Event]struct{}
}

type jobState struct {
	job    Job
	cancel context.CancelFunc
}

type managerReporter struct {
	manager *Manager
	jobID   string
}

func NewManager(dir string) *Manager {
	if dir == "" {
		dir = filepath.Join("data", "jobs")
	}
	return &Manager{
		dir:         dir,
		jobs:        map[string]*jobState{},
		subscribers: map[chan Event]struct{}{},
	}
}

func (m *Manager) Start(ctx context.Context, jobType string, runner Runner) Job {
	now := time.Now()
	ctx, cancel := context.WithCancel(ctx)

	m.mu.Lock()
	m.seq++
	id := fmt.Sprintf("%s-%03d", now.Format("20060102-150405"), m.seq)
	job := Job{
		ID:        id,
		Type:      jobType,
		Status:    StatusQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	m.jobs[id] = &jobState{job: job, cancel: cancel}
	m.mu.Unlock()

	m.emit(Event{
		Time:    now,
		JobID:   id,
		Type:    "status",
		Status:  StatusQueued,
		Message: "任务已创建",
	})
	m.save(job)

	go m.run(ctx, id, runner)
	return job
}

func (m *Manager) Get(id string) (Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	state, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return state.job, true
}

func (m *Manager) Cancel(id string) bool {
	m.mu.Lock()
	state, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return false
	}
	state.cancel()
	return true
}

func (m *Manager) SubscribeAll() (<-chan Event, func()) {
	ch := make(chan Event, 64)

	m.mu.Lock()
	m.subscribers[ch] = struct{}{}
	m.mu.Unlock()

	cancel := func() {
		m.mu.Lock()
		if _, ok := m.subscribers[ch]; ok {
			delete(m.subscribers, ch)
			close(ch)
		}
		m.mu.Unlock()
	}
	return ch, cancel
}

func (m *Manager) Subscribe(id string) (<-chan Event, func()) {
	events, cancelAll := m.SubscribeAll()
	filtered := make(chan Event, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(filtered)
		for event := range events {
			if event.JobID != id {
				continue
			}
			select {
			case filtered <- event:
			default:
			}
		}
	}()
	cancel := func() {
		cancelAll()
		<-done
	}
	return filtered, cancel
}

func (m *Manager) Shutdown() {
	m.mu.Lock()
	states := make([]*jobState, 0, len(m.jobs))
	for _, state := range m.jobs {
		states = append(states, state)
	}
	for ch := range m.subscribers {
		delete(m.subscribers, ch)
		close(ch)
	}
	m.mu.Unlock()

	for _, state := range states {
		state.cancel()
	}
}

func (m *Manager) run(ctx context.Context, id string, runner Runner) {
	startedAt := time.Now()
	m.update(id, func(job *Job) {
		job.Status = StatusRunning
		job.StartedAt = &startedAt
		job.UpdatedAt = startedAt
	})
	m.emit(Event{
		Time:    startedAt,
		JobID:   id,
		Type:    "status",
		Status:  StatusRunning,
		Message: "任务开始执行",
	})

	result, err := runner(ctx, managerReporter{manager: m, jobID: id})
	endedAt := time.Now()
	if err != nil {
		status := StatusFailed
		if ctx.Err() != nil {
			status = StatusCanceled
			err = ctx.Err()
		}
		m.update(id, func(job *Job) {
			job.Status = status
			job.Error = err.Error()
			job.EndedAt = &endedAt
			job.UpdatedAt = endedAt
		})
		m.emit(Event{
			Time:    endedAt,
			JobID:   id,
			Type:    "status",
			Status:  status,
			Message: err.Error(),
		})
		return
	}

	m.update(id, func(job *Job) {
		job.Status = StatusSucceeded
		job.Result = result
		job.EndedAt = &endedAt
		job.UpdatedAt = endedAt
	})
	m.emit(Event{
		Time:    endedAt,
		JobID:   id,
		Type:    "status",
		Status:  StatusSucceeded,
		Message: "任务执行完成",
		Data:    result,
	})
}

func (r managerReporter) Progress(stage string, message string, data map[string]any) {
	r.manager.emit(Event{
		Time:    time.Now(),
		JobID:   r.jobID,
		Type:    "progress",
		Status:  StatusRunning,
		Stage:   stage,
		Message: message,
		Data:    data,
	})
}

func (m *Manager) update(id string, mutate func(*Job)) {
	m.mu.Lock()
	state, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	mutate(&state.job)
	job := state.job
	m.mu.Unlock()

	m.save(job)
}

func (m *Manager) emit(event Event) {
	m.mu.Lock()
	subscribers := make([]chan Event, 0, len(m.subscribers))
	for ch := range m.subscribers {
		subscribers = append(subscribers, ch)
	}
	m.mu.Unlock()

	for _, ch := range subscribers {
		select {
		case ch <- event:
		default:
		}
	}
}

func (m *Manager) save(job Job) {
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(m.dir, job.ID+".json"), data, 0o644)
}
