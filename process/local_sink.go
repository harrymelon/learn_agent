package process

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type LocalSink struct {
	mu      sync.Mutex
	baseDir string
	files   map[string]*os.File
	runs    map[string]runRecord
}

type runRecord struct {
	RunID      string         `json:"run_id"`
	Workflow   string         `json:"workflow"`
	Entrypoint string         `json:"entrypoint"`
	Status     string         `json:"status"`
	StartedAt  time.Time      `json:"started_at"`
	EndedAt    *time.Time     `json:"ended_at,omitempty"`
	DurationMS int64          `json:"duration_ms,omitempty"`
	Attrs      map[string]any `json:"attrs,omitempty"`
	Error      string         `json:"error,omitempty"`
}

func NewLocalSink(baseDir string) (*LocalSink, error) {
	if baseDir == "" {
		baseDir = filepath.Join("data", "process")
	}
	if err := os.MkdirAll(filepath.Join(baseDir, "runs"), 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(baseDir, "events"), 0o755); err != nil {
		return nil, err
	}
	return &LocalSink{
		baseDir: baseDir,
		files:   map[string]*os.File{},
		runs:    map[string]runRecord{},
	}, nil
}

func (s *LocalSink) Emit(ev Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.writeEvent(ev); err != nil {
		return err
	}
	if ev.Kind == "run" {
		return s.writeRun(ev)
	}
	return nil
}

func (s *LocalSink) Path(runID string) string {
	if s == nil || runID == "" {
		return ""
	}
	return filepath.Join(s.baseDir, "events", runID+".jsonl")
}

func (s *LocalSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var err error
	for runID, file := range s.files {
		if e := file.Close(); e != nil && err == nil {
			err = fmt.Errorf("close process event file %s: %w", runID, e)
		}
		delete(s.files, runID)
	}
	return err
}

func (s *LocalSink) writeEvent(ev Event) error {
	file, err := s.eventFile(ev.RunID)
	if err != nil {
		return err
	}
	blob, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, string(blob))
	return err
}

func (s *LocalSink) eventFile(runID string) (*os.File, error) {
	if file, ok := s.files[runID]; ok {
		return file, nil
	}
	path := filepath.Join(s.baseDir, "events", runID+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	s.files[runID] = file
	return file, nil
}

func (s *LocalSink) writeRun(ev Event) error {
	rec := s.runs[ev.RunID]
	switch ev.Phase {
	case "start":
		rec = runRecord{
			RunID:      ev.RunID,
			Workflow:   ev.Workflow,
			Entrypoint: ev.Entrypoint,
			Status:     "running",
			StartedAt:  ev.Time,
			Attrs:      ev.Attrs,
		}
	case "done", "error":
		if rec.RunID == "" {
			rec = runRecord{
				RunID:      ev.RunID,
				Workflow:   ev.Workflow,
				Entrypoint: ev.Entrypoint,
				StartedAt:  ev.Time,
			}
		}
		rec.Status = ev.Phase
		rec.EndedAt = &ev.Time
		rec.DurationMS = ev.DurationMS
		rec.Error = ev.Error
	}
	s.runs[ev.RunID] = rec
	blob, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.baseDir, "runs", ev.RunID+".json"), blob, 0o644)
}
