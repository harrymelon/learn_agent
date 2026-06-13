package process

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Event struct {
	RunID        string         `json:"run_id"`
	Workflow     string         `json:"workflow"`
	Entrypoint   string         `json:"entrypoint"`
	SpanID       string         `json:"span_id,omitempty"`
	ParentSpanID string         `json:"parent_span_id,omitempty"`
	Kind         string         `json:"kind"`
	Name         string         `json:"name"`
	Phase        string         `json:"phase"`
	Time         time.Time      `json:"time"`
	DurationMS   int64          `json:"duration_ms,omitempty"`
	Message      string         `json:"message,omitempty"`
	Attrs        map[string]any `json:"attrs,omitempty"`
	Error        string         `json:"error,omitempty"`
}

type Sink interface {
	Emit(Event) error
}

type closeSink interface {
	Close() error
}

type RunConfig struct {
	RunID      string
	Workflow   string
	Entrypoint string
	Attrs      map[string]any
	// Sinks 是本次 run 的额外输出目的地。进程级默认 sinks 由 ConfigureDefaultSinks 注册，
	// StartRun 会自动追加，业务 workflow 不需要关心默认写文件还是写 SQLite。
	Sinks []Sink
}

type Run struct {
	recorder *Recorder
	span     *Span
}

type Recorder struct {
	runID      string
	workflow   string
	entrypoint string
	sinks      []Sink
	closeSinks []Sink
	seq        atomic.Uint64
}

type Span struct {
	recorder *Recorder
	id       string
	parentID string
	kind     string
	name     string
	started  time.Time
	ended    atomic.Bool
}

type contextKey string

const (
	recorderKey contextKey = "process_recorder"
	spanKey     contextKey = "process_span_id"
)

var runSeq atomic.Uint64

func StartRun(ctx context.Context, cfg RunConfig) (context.Context, *Run) {
	if cfg.RunID == "" {
		cfg.RunID = newRunID(cfg.Workflow)
	}
	defaultSinks := DefaultSinks()
	sinks := append(defaultSinks, cfg.Sinks...)
	rec := &Recorder{
		runID:      cfg.RunID,
		workflow:   cfg.Workflow,
		entrypoint: cfg.Entrypoint,
		sinks:      sinks,
		closeSinks: cfg.Sinks,
	}
	ctx = context.WithValue(ctx, recorderKey, rec)
	ctx, span := rec.StartSpan(ctx, "run", cfg.Workflow, cfg.Attrs)
	return ctx, &Run{recorder: rec, span: span}
}

func (r *Run) ID() string {
	if r == nil || r.recorder == nil {
		return ""
	}
	return r.recorder.runID
}

func (r *Run) End(err error, attrs map[string]any) {
	if r == nil {
		return
	}
	r.span.End(err, attrs)
	for _, sink := range r.recorder.closeSinks {
		if closer, ok := sink.(closeSink); ok {
			_ = closer.Close()
		}
	}
}

func StartSpan(ctx context.Context, kind, name string, attrs map[string]any) (context.Context, *Span) {
	rec, ok := ctx.Value(recorderKey).(*Recorder)
	if !ok || rec == nil {
		return ctx, noopSpan()
	}
	return rec.StartSpan(ctx, kind, name, attrs)
}

func Emit(ctx context.Context, name string, attrs map[string]any) {
	rec, ok := ctx.Value(recorderKey).(*Recorder)
	if !ok || rec == nil {
		return
	}
	rec.emit(Event{
		SpanID:       currentSpanID(ctx),
		ParentSpanID: "",
		Kind:         "event",
		Name:         name,
		Phase:        "point",
		Time:         time.Now(),
		Attrs:        attrs,
	})
}

func (r *Recorder) StartSpan(ctx context.Context, kind, name string, attrs map[string]any) (context.Context, *Span) {
	parentID := currentSpanID(ctx)
	span := &Span{
		recorder: r,
		id:       r.nextSpanID(),
		parentID: parentID,
		kind:     kind,
		name:     name,
		started:  time.Now(),
	}
	r.emit(Event{
		SpanID:       span.id,
		ParentSpanID: parentID,
		Kind:         kind,
		Name:         name,
		Phase:        "start",
		Time:         span.started,
		Attrs:        attrs,
	})
	return context.WithValue(ctx, spanKey, span.id), span
}

func (s *Span) End(err error, attrs map[string]any) {
	if s == nil || s.recorder == nil || !s.ended.CompareAndSwap(false, true) {
		return
	}
	phase := "done"
	errText := ""
	if err != nil {
		phase = "error"
		errText = err.Error()
	}
	s.recorder.emit(Event{
		SpanID:       s.id,
		ParentSpanID: s.parentID,
		Kind:         s.kind,
		Name:         s.name,
		Phase:        phase,
		Time:         time.Now(),
		DurationMS:   time.Since(s.started).Milliseconds(),
		Attrs:        attrs,
		Error:        errText,
	})
}

func (r *Recorder) emit(ev Event) {
	ev.RunID = r.runID
	ev.Workflow = r.workflow
	ev.Entrypoint = r.entrypoint
	for _, sink := range r.sinks {
		_ = sink.Emit(ev)
	}
}

func (r *Recorder) nextSpanID() string {
	return fmt.Sprintf("s%06d", r.seq.Add(1))
}

func currentSpanID(ctx context.Context) string {
	if id, ok := ctx.Value(spanKey).(string); ok {
		return id
	}
	return ""
}

func noopSpan() *Span {
	span := &Span{}
	span.ended.Store(true)
	return span
}

func newRunID(workflow string) string {
	name := strings.Trim(workflow, ".")
	if name == "" {
		name = "run"
	}
	name = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r
		case r >= 'A' && r <= 'Z':
			return r
		case r >= '0' && r <= '9':
			return r
		case r == '.' || r == '-' || r == '_':
			return '-'
		default:
			return -1
		}
	}, name)
	name = strings.Trim(name, "-")
	if name == "" {
		name = "run"
	}
	return fmt.Sprintf("%s-%s-%03d", time.Now().Format("20060102-150405"), name, runSeq.Add(1))
}

type MultiSink []Sink

func (m MultiSink) Emit(ev Event) error {
	var err error
	for _, sink := range m {
		if e := sink.Emit(ev); e != nil && err == nil {
			err = e
		}
	}
	return err
}

func (m MultiSink) Close() error {
	var err error
	for _, sink := range m {
		if closer, ok := sink.(closeSink); ok {
			if e := closer.Close(); e != nil && err == nil {
				err = e
			}
		}
	}
	return err
}

type MemorySink struct {
	mu     sync.Mutex
	Events []Event
}

func (s *MemorySink) Emit(ev Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Events = append(s.Events, ev)
	return nil
}
