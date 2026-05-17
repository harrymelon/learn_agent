package knowledge

import (
	"context"
	"time"

	"learn_agent/process"
)

type WorkflowConfig struct {
	LLM      LLMClient
	StateDir string
	TreeDir  string
}

type ProcessOptions struct {
	Entrypoint string
	Console    bool
	Timeout    time.Duration
}

type IngestOptions struct {
	Input          string
	Limit          int
	Concurrency    int
	SplitThreshold int
	MaxSplitDepth  int
}

type IngestWorkflowResult struct {
	Result      *IngestResult `json:"result"`
	Input       string        `json:"input"`
	Records     int           `json:"records"`
	ProcessID   string        `json:"process_run_id"`
	ProcessPath string        `json:"process_path"`
	ElapsedSec  float64       `json:"elapsed_sec"`
}

type SplitOptions struct {
	SplitThreshold int
	MaxSplitDepth  int
}

type SplitWorkflowResult struct {
	Splits      []SplitResult `json:"splits"`
	Count       int           `json:"n_splits"`
	ProcessID   string        `json:"process_run_id"`
	ProcessPath string        `json:"process_path"`
	ElapsedSec  float64       `json:"elapsed_sec"`
}

type RerouteOptions struct {
	SourcePath     string
	SplitThreshold int
	MaxSplitDepth  int
}

type RerouteWorkflowResult struct {
	Result      RerouteResult `json:"result"`
	ProcessID   string        `json:"process_run_id"`
	ProcessPath string        `json:"process_path"`
	ElapsedSec  float64       `json:"elapsed_sec"`
}

func RunIngestWorkflow(ctx context.Context, cfg WorkflowConfig, opts IngestOptions, proc ProcessOptions) (out IngestWorkflowResult, err error) {
	records, err := ReadRawJSONL(opts.Input)
	if err != nil {
		return out, err
	}
	if opts.Limit > 0 && opts.Limit < len(records) {
		records = records[:opts.Limit]
	}
	out.Input = opts.Input
	out.Records = len(records)

	state, err := NewState(cfg.StateDir)
	if err != nil {
		return out, err
	}

	runCtx, cancel := workflowContext(ctx, proc.Timeout)
	defer cancel()

	localSink, err := process.NewLocalSink("")
	if err != nil {
		return out, err
	}
	runCtx, run := process.StartRun(runCtx, process.RunConfig{
		Workflow:   "knowledge.ingest",
		Entrypoint: proc.Entrypoint,
		Attrs: map[string]any{
			"input":           opts.Input,
			"records":         len(records),
			"limit":           opts.Limit,
			"concurrency":     opts.Concurrency,
			"split_threshold": opts.SplitThreshold,
			"max_split_depth": opts.MaxSplitDepth,
		},
		Sinks: workflowSinks(localSink, proc.Console),
	})
	out.ProcessID = run.ID()
	out.ProcessPath = localSink.Path(run.ID())
	defer func() {
		run.End(err, ingestRunAttrs(out.Result))
	}()

	pipeline := newPipeline(cfg, opts.Concurrency, opts.SplitThreshold, opts.MaxSplitDepth)
	start := time.Now()
	out.Result, err = pipeline.IngestRecords(runCtx, state, records)
	out.ElapsedSec = time.Since(start).Seconds()
	return out, err
}

func RunSplitWorkflow(ctx context.Context, cfg WorkflowConfig, opts SplitOptions, proc ProcessOptions) (out SplitWorkflowResult, err error) {
	runCtx, cancel := workflowContext(ctx, proc.Timeout)
	defer cancel()

	localSink, err := process.NewLocalSink("")
	if err != nil {
		return out, err
	}
	runCtx, run := process.StartRun(runCtx, process.RunConfig{
		Workflow:   "knowledge.split",
		Entrypoint: proc.Entrypoint,
		Attrs: map[string]any{
			"split_threshold": opts.SplitThreshold,
			"max_split_depth": opts.MaxSplitDepth,
		},
		Sinks: workflowSinks(localSink, proc.Console),
	})
	out.ProcessID = run.ID()
	out.ProcessPath = localSink.Path(run.ID())
	defer func() {
		run.End(err, map[string]any{"splits": len(out.Splits)})
	}()

	pipeline := newPipeline(cfg, 1, opts.SplitThreshold, opts.MaxSplitDepth)
	start := time.Now()
	out.Splits, err = pipeline.AutoSplit(runCtx)
	out.Count = len(out.Splits)
	out.ElapsedSec = time.Since(start).Seconds()
	return out, err
}

func RunRerouteWorkflow(ctx context.Context, cfg WorkflowConfig, opts RerouteOptions, proc ProcessOptions) (out RerouteWorkflowResult, err error) {
	runCtx, cancel := workflowContext(ctx, proc.Timeout)
	defer cancel()

	localSink, err := process.NewLocalSink("")
	if err != nil {
		return out, err
	}
	runCtx, run := process.StartRun(runCtx, process.RunConfig{
		Workflow:   "knowledge.reroute",
		Entrypoint: proc.Entrypoint,
		Attrs: map[string]any{
			"source_path":     opts.SourcePath,
			"split_threshold": opts.SplitThreshold,
			"max_split_depth": opts.MaxSplitDepth,
		},
		Sinks: workflowSinks(localSink, proc.Console),
	})
	out.ProcessID = run.ID()
	out.ProcessPath = localSink.Path(run.ID())
	defer func() {
		run.End(err, map[string]any{
			"moved":  out.Result.MovedCount,
			"stayed": out.Result.StayedCount,
			"splits": len(out.Result.Splits),
		})
	}()

	pipeline := newPipeline(cfg, 1, opts.SplitThreshold, opts.MaxSplitDepth)
	start := time.Now()
	out.Result, err = pipeline.Reroute(runCtx, opts.SourcePath)
	out.ElapsedSec = time.Since(start).Seconds()
	return out, err
}

func newPipeline(cfg WorkflowConfig, concurrency, splitThreshold, maxSplitDepth int) *Pipeline {
	return &Pipeline{
		LLM:            cfg.LLM,
		StateDir:       cfg.StateDir,
		TreeDir:        cfg.TreeDir,
		Concurrency:    concurrency,
		LLMTimeoutSec:  90,
		MaxRetries:     3,
		SplitThreshold: splitThreshold,
		MaxSplitDepth:  maxSplitDepth,
	}
}

func workflowContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func workflowSinks(localSink *process.LocalSink, console bool) []process.Sink {
	sinks := []process.Sink{localSink}
	if console {
		sinks = append(sinks, process.NewConsoleSink())
	}
	return sinks
}
