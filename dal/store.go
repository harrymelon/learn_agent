package dal

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"learn_agent/model"
	"learn_agent/process"
)

const defaultPath = "data/runtime.sqlite"

type Store struct {
	db   *sql.DB
	path string
}

type EvalResult struct {
	EvalRunID string
	CaseID    string
	Pass      bool
	Score     float64
	Tokens    int
	Cost      float64
	ElapsedMS int64
	Status    string
	TraceRef  string
	Output    string
	Failures  []string
}

type EvalDiff struct {
	PreviousRunID string
	CurrentRunID  string
	NewFailures   []string
	Fixed         []string
	ScoreChanges  []EvalScoreChange
}

type EvalScoreChange struct {
	CaseID string
	Before float64
	After  float64
}

type RuntimeSnapshot struct {
	Ref           string               `json:"ref"`
	ProcessRuns   []ProcessRunRecord   `json:"process_runs"`
	ProcessEvents []ProcessEventRecord `json:"process_events"`
	AgentSessions []AgentSessionRecord `json:"agent_sessions"`
	EvalResults   []EvalResultRecord   `json:"eval_results"`
}

type ProcessRunRecord struct {
	RunID      string `json:"run_id"`
	Workflow   string `json:"workflow"`
	Entrypoint string `json:"entrypoint"`
	Status     string `json:"status"`
	StartedAt  string `json:"started_at"`
	EndedAt    string `json:"ended_at,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Attrs      any    `json:"attrs,omitempty"`
	Error      string `json:"error,omitempty"`
}

type ProcessEventRecord struct {
	ID           int64  `json:"id"`
	RunID        string `json:"run_id"`
	Workflow     string `json:"workflow"`
	Entrypoint   string `json:"entrypoint"`
	SpanID       string `json:"span_id,omitempty"`
	ParentSpanID string `json:"parent_span_id,omitempty"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Phase        string `json:"phase"`
	Time         string `json:"time"`
	DurationMS   int64  `json:"duration_ms,omitempty"`
	Message      string `json:"message,omitempty"`
	Attrs        any    `json:"attrs,omitempty"`
	Error        string `json:"error,omitempty"`
}

type AgentSessionRecord struct {
	SessionID string `json:"session_id"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at,omitempty"`
	UpdatedAt string `json:"updated_at"`
	Session   any    `json:"session,omitempty"`
}

type EvalResultRecord struct {
	ID        int64    `json:"id"`
	EvalRunID string   `json:"eval_run_id"`
	CaseID    string   `json:"case_id"`
	Pass      bool     `json:"pass"`
	Score     float64  `json:"score"`
	Tokens    int      `json:"tokens"`
	Cost      float64  `json:"cost"`
	ElapsedMS int64    `json:"elapsed_ms"`
	Status    string   `json:"status"`
	TracePath string   `json:"trace_path,omitempty"`
	Output    string   `json:"output,omitempty"`
	Failures  []string `json:"failures,omitempty"`
	CreatedAt string   `json:"created_at"`
}

func Open(path string) (*Store, error) {
	if path == "" {
		path = defaultPath
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return nil, err
	}
	store := &Store{db: db, path: path}
	if err := store.init(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) Emit(ev process.Event) error {
	return s.SaveProcessEvent(ev)
}

func (s *Store) Save(session *model.Session) (string, error) {
	return s.SaveAgentSession(session)
}

func (s *Store) AgentSessionRef(sessionID string) string {
	return "sqlite:" + s.path + "#agent_sessions/" + sessionID
}

func (s *Store) SaveProcessEvent(ev process.Event) error {
	attrs, err := jsonText(ev.Attrs)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
INSERT INTO process_events (
  run_id, workflow, entrypoint, span_id, parent_span_id,
  kind, name, phase, time, duration_ms, message, attrs_json, error
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.RunID,
		ev.Workflow,
		ev.Entrypoint,
		ev.SpanID,
		ev.ParentSpanID,
		ev.Kind,
		ev.Name,
		ev.Phase,
		formatTime(ev.Time),
		ev.DurationMS,
		ev.Message,
		attrs,
		ev.Error,
	)
	if err != nil {
		return err
	}
	if ev.Kind == "run" {
		return s.upsertProcessRun(ev)
	}
	return nil
}

func (s *Store) SaveAgentSession(session *model.Session) (string, error) {
	data, err := json.Marshal(session)
	if err != nil {
		return "", err
	}

	endedAt := sql.NullString{}
	if session.EndedAt != nil {
		endedAt = sql.NullString{String: session.EndedAt.Format(time.RFC3339Nano), Valid: true}
	}

	_, err = s.db.Exec(`
INSERT INTO agent_sessions (
  session_id, started_at, ended_at, session_json, updated_at
) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
  ended_at = excluded.ended_at,
  session_json = excluded.session_json,
  updated_at = excluded.updated_at`,
		session.ID,
		session.StartedAt.Format(time.RFC3339Nano),
		endedAt,
		string(data),
		time.Now().Format(time.RFC3339Nano),
	)
	if err != nil {
		return "", err
	}
	return s.AgentSessionRef(session.ID), nil
}

func (s *Store) InsertEvalResult(result EvalResult) error {
	failures, err := json.Marshal(result.Failures)
	if err != nil {
		return err
	}
	pass := 0
	if result.Pass {
		pass = 1
	}
	_, err = s.db.Exec(`
INSERT INTO eval_results (
  eval_run_id, case_id, pass, score, tokens, cost, elapsed_ms,
  status, trace_path, output, failures_json, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		result.EvalRunID,
		result.CaseID,
		pass,
		result.Score,
		result.Tokens,
		result.Cost,
		result.ElapsedMS,
		result.Status,
		result.TraceRef,
		result.Output,
		string(failures),
		time.Now().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) LatestEvalRunID() (string, error) {
	var runID string
	err := s.db.QueryRow(`
SELECT eval_run_id
FROM eval_results
GROUP BY eval_run_id
ORDER BY max(id) DESC
LIMIT 1`).Scan(&runID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return runID, err
}

func (s *Store) DiffEvalRuns(previousRunID, currentRunID string) (EvalDiff, error) {
	diff := EvalDiff{PreviousRunID: previousRunID, CurrentRunID: currentRunID}
	if previousRunID == "" {
		return diff, nil
	}
	prev, err := s.evalResultsByCase(previousRunID)
	if err != nil {
		return diff, err
	}
	curr, err := s.evalResultsByCase(currentRunID)
	if err != nil {
		return diff, err
	}
	for id, current := range curr {
		previous, ok := prev[id]
		if !ok {
			continue
		}
		if previous.Pass && !current.Pass {
			diff.NewFailures = append(diff.NewFailures, id)
		}
		if !previous.Pass && current.Pass {
			diff.Fixed = append(diff.Fixed, id)
		}
		if previous.Score != current.Score {
			diff.ScoreChanges = append(diff.ScoreChanges, EvalScoreChange{
				CaseID: id,
				Before: previous.Score,
				After:  current.Score,
			})
		}
	}
	sort.Strings(diff.NewFailures)
	sort.Strings(diff.Fixed)
	sort.Slice(diff.ScoreChanges, func(i, j int) bool {
		return diff.ScoreChanges[i].CaseID < diff.ScoreChanges[j].CaseID
	})
	return diff, nil
}

func (s *Store) RuntimeSnapshot(ref string, maxEvents int) (RuntimeSnapshot, error) {
	ref = normalizeRuntimeRef(ref)
	if ref == "" {
		return RuntimeSnapshot{}, fmt.Errorf("runtime ref is empty")
	}
	if maxEvents <= 0 {
		maxEvents = 200
	}

	snapshot := RuntimeSnapshot{Ref: ref}
	likeRef := "%" + ref + "%"

	sessions, err := s.agentSessionsByRef(ref, likeRef)
	if err != nil {
		return snapshot, err
	}
	snapshot.AgentSessions = sessions

	evals, err := s.evalResultsByRef(ref, likeRef)
	if err != nil {
		return snapshot, err
	}
	snapshot.EvalResults = evals

	runs, err := s.processRunsByRef(ref, likeRef)
	if err != nil {
		return snapshot, err
	}
	runIDs := map[string]struct{}{}
	for _, run := range runs {
		runIDs[run.RunID] = struct{}{}
	}

	events, err := s.processEventsByRef(ref, likeRef, maxEvents)
	if err != nil {
		return snapshot, err
	}
	for _, event := range events {
		runIDs[event.RunID] = struct{}{}
	}

	for runID := range runIDs {
		if containsProcessRun(runs, runID) {
			continue
		}
		run, ok, err := s.processRunByID(runID)
		if err != nil {
			return snapshot, err
		}
		if ok {
			runs = append(runs, run)
		}
	}

	sort.Slice(runs, func(i, j int) bool {
		return runs[i].StartedAt < runs[j].StartedAt
	})
	sort.Slice(events, func(i, j int) bool {
		return events[i].ID < events[j].ID
	})
	snapshot.ProcessRuns = runs
	snapshot.ProcessEvents = events
	return snapshot, nil
}

func (s *Store) upsertProcessRun(ev process.Event) error {
	attrs, err := jsonText(ev.Attrs)
	if err != nil {
		return err
	}

	status := ev.Phase
	if ev.Phase == "start" {
		status = "running"
	}
	startedAt := formatTime(ev.Time)
	endedAt := ""
	if ev.Phase == "done" || ev.Phase == "error" {
		endedAt = formatTime(ev.Time)
	}

	_, err = s.db.Exec(`
INSERT INTO process_runs (
  run_id, workflow, entrypoint, status, started_at, ended_at,
  duration_ms, attrs_json, error
) VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?)
ON CONFLICT(run_id) DO UPDATE SET
  workflow = excluded.workflow,
  entrypoint = excluded.entrypoint,
  status = excluded.status,
  ended_at = COALESCE(excluded.ended_at, process_runs.ended_at),
  duration_ms = CASE
    WHEN excluded.duration_ms > 0 THEN excluded.duration_ms
    ELSE process_runs.duration_ms
  END,
  attrs_json = COALESCE(process_runs.attrs_json, excluded.attrs_json),
  error = COALESCE(NULLIF(excluded.error, ''), process_runs.error)`,
		ev.RunID,
		ev.Workflow,
		ev.Entrypoint,
		status,
		startedAt,
		endedAt,
		ev.DurationMS,
		attrs,
		ev.Error,
	)
	return err
}

func (s *Store) evalResultsByCase(runID string) (map[string]EvalResult, error) {
	rows, err := s.db.Query(`
SELECT case_id, pass, score
FROM eval_results
WHERE eval_run_id = ?`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	results := map[string]EvalResult{}
	for rows.Next() {
		var id string
		var passInt int
		var score float64
		if err := rows.Scan(&id, &passInt, &score); err != nil {
			return nil, err
		}
		results[id] = EvalResult{
			CaseID: id,
			Pass:   passInt == 1,
			Score:  score,
		}
	}
	return results, rows.Err()
}

func (s *Store) agentSessionsByRef(ref, likeRef string) ([]AgentSessionRecord, error) {
	rows, err := s.db.Query(`
SELECT session_id, started_at, ended_at, updated_at, session_json
FROM agent_sessions
WHERE session_id = ? OR session_id LIKE ? OR ? LIKE '%' || session_id
ORDER BY updated_at`, ref, likeRef, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []AgentSessionRecord
	for rows.Next() {
		var row AgentSessionRecord
		var endedAt sql.NullString
		var sessionJSON string
		if err := rows.Scan(&row.SessionID, &row.StartedAt, &endedAt, &row.UpdatedAt, &sessionJSON); err != nil {
			return nil, err
		}
		row.EndedAt = endedAt.String
		row.Session = jsonValue(sessionJSON)
		sessions = append(sessions, row)
	}
	return sessions, rows.Err()
}

func (s *Store) evalResultsByRef(ref, likeRef string) ([]EvalResultRecord, error) {
	rows, err := s.db.Query(`
SELECT id, eval_run_id, case_id, pass, score, tokens, cost, elapsed_ms,
  status, trace_path, output, failures_json, created_at
FROM eval_results
WHERE eval_run_id = ? OR trace_path = ? OR trace_path LIKE ?
ORDER BY id`, ref, ref, likeRef)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []EvalResultRecord
	for rows.Next() {
		var row EvalResultRecord
		var passInt int
		var tracePath, output, failuresJSON sql.NullString
		if err := rows.Scan(
			&row.ID,
			&row.EvalRunID,
			&row.CaseID,
			&passInt,
			&row.Score,
			&row.Tokens,
			&row.Cost,
			&row.ElapsedMS,
			&row.Status,
			&tracePath,
			&output,
			&failuresJSON,
			&row.CreatedAt,
		); err != nil {
			return nil, err
		}
		row.Pass = passInt == 1
		row.TracePath = tracePath.String
		row.Output = output.String
		row.Failures = stringSliceValue(failuresJSON.String)
		results = append(results, row)
	}
	return results, rows.Err()
}

func (s *Store) processRunsByRef(ref, likeRef string) ([]ProcessRunRecord, error) {
	rows, err := s.db.Query(`
SELECT run_id, workflow, entrypoint, status, started_at, ended_at,
  duration_ms, attrs_json, error
FROM process_runs
WHERE run_id = ? OR attrs_json LIKE ?
ORDER BY started_at`, ref, likeRef)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var runs []ProcessRunRecord
	for rows.Next() {
		run, err := scanProcessRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) processRunByID(runID string) (ProcessRunRecord, bool, error) {
	row := s.db.QueryRow(`
SELECT run_id, workflow, entrypoint, status, started_at, ended_at,
  duration_ms, attrs_json, error
FROM process_runs
WHERE run_id = ?`, runID)
	run, err := scanProcessRun(row)
	if err == sql.ErrNoRows {
		return ProcessRunRecord{}, false, nil
	}
	if err != nil {
		return ProcessRunRecord{}, false, err
	}
	return run, true, nil
}

func (s *Store) processEventsByRef(ref, likeRef string, limit int) ([]ProcessEventRecord, error) {
	rows, err := s.db.Query(`
SELECT id, run_id, workflow, entrypoint, span_id, parent_span_id,
  kind, name, phase, time, duration_ms, message, attrs_json, error
FROM process_events
WHERE run_id = ? OR attrs_json LIKE ?
ORDER BY id
LIMIT ?`, ref, likeRef, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []ProcessEventRecord
	for rows.Next() {
		var row ProcessEventRecord
		var spanID, parentSpanID, message, attrsJSON, errText sql.NullString
		var duration sql.NullInt64
		if err := rows.Scan(
			&row.ID,
			&row.RunID,
			&row.Workflow,
			&row.Entrypoint,
			&spanID,
			&parentSpanID,
			&row.Kind,
			&row.Name,
			&row.Phase,
			&row.Time,
			&duration,
			&message,
			&attrsJSON,
			&errText,
		); err != nil {
			return nil, err
		}
		row.SpanID = spanID.String
		row.ParentSpanID = parentSpanID.String
		row.DurationMS = duration.Int64
		row.Message = message.String
		row.Attrs = jsonValue(attrsJSON.String)
		row.Error = errText.String
		events = append(events, row)
	}
	return events, rows.Err()
}

func (s *Store) init() error {
	_, err := s.db.Exec(`
PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;

CREATE TABLE IF NOT EXISTS process_runs (
  run_id TEXT PRIMARY KEY,
  workflow TEXT NOT NULL,
  entrypoint TEXT NOT NULL,
  status TEXT NOT NULL,
  started_at TEXT NOT NULL,
  ended_at TEXT,
  duration_ms INTEGER,
  attrs_json TEXT,
  error TEXT
);

CREATE TABLE IF NOT EXISTS process_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id TEXT NOT NULL,
  workflow TEXT NOT NULL,
  entrypoint TEXT NOT NULL,
  span_id TEXT,
  parent_span_id TEXT,
  kind TEXT NOT NULL,
  name TEXT NOT NULL,
  phase TEXT NOT NULL,
  time TEXT NOT NULL,
  duration_ms INTEGER,
  message TEXT,
  attrs_json TEXT,
  error TEXT
);

CREATE TABLE IF NOT EXISTS agent_sessions (
  session_id TEXT PRIMARY KEY,
  started_at TEXT NOT NULL,
  ended_at TEXT,
  session_json TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS eval_results (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  eval_run_id TEXT NOT NULL,
  case_id TEXT NOT NULL,
  pass INTEGER NOT NULL,
  score REAL NOT NULL,
  tokens INTEGER NOT NULL,
  cost REAL NOT NULL,
  elapsed_ms INTEGER NOT NULL,
  status TEXT NOT NULL,
  trace_path TEXT,
  output TEXT,
  failures_json TEXT,
  created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_process_events_run_id ON process_events(run_id, id);
CREATE INDEX IF NOT EXISTS idx_process_events_span_id ON process_events(span_id);
CREATE INDEX IF NOT EXISTS idx_process_events_parent_span_id ON process_events(parent_span_id);
CREATE INDEX IF NOT EXISTS idx_process_runs_workflow ON process_runs(workflow, started_at);
CREATE INDEX IF NOT EXISTS idx_agent_sessions_updated_at ON agent_sessions(updated_at);
CREATE INDEX IF NOT EXISTS idx_eval_results_run ON eval_results(eval_run_id, id);
CREATE INDEX IF NOT EXISTS idx_eval_results_case ON eval_results(case_id, id);
`)
	return err
}

func jsonText(attrs map[string]any) (sql.NullString, error) {
	if len(attrs) == 0 {
		return sql.NullString{}, nil
	}
	data, err := json.Marshal(attrs)
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: string(data), Valid: true}, nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}

type processRunScanner interface {
	Scan(dest ...any) error
}

func scanProcessRun(scanner processRunScanner) (ProcessRunRecord, error) {
	var row ProcessRunRecord
	var endedAt, attrsJSON, errText sql.NullString
	var duration sql.NullInt64
	err := scanner.Scan(
		&row.RunID,
		&row.Workflow,
		&row.Entrypoint,
		&row.Status,
		&row.StartedAt,
		&endedAt,
		&duration,
		&attrsJSON,
		&errText,
	)
	if err != nil {
		return ProcessRunRecord{}, err
	}
	row.EndedAt = endedAt.String
	row.DurationMS = duration.Int64
	row.Attrs = jsonValue(attrsJSON.String)
	row.Error = errText.String
	return row, nil
}

func containsProcessRun(runs []ProcessRunRecord, runID string) bool {
	for _, run := range runs {
		if run.RunID == runID {
			return true
		}
	}
	return false
}

func normalizeRuntimeRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if before, after, ok := strings.Cut(ref, "#agent_sessions/"); ok && before != "" {
		return strings.TrimSpace(after)
	}
	return ref
}

func jsonValue(text string) any {
	if text == "" {
		return nil
	}
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		return text
	}
	return value
}

func stringSliceValue(text string) []string {
	if text == "" {
		return nil
	}
	var values []string
	if err := json.Unmarshal([]byte(text), &values); err != nil {
		return []string{text}
	}
	return values
}
