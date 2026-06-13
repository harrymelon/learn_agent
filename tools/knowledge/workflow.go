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
	Result     *IngestResult `json:"result"`
	Input      string        `json:"input"`
	Records    int           `json:"records"`
	ElapsedSec float64       `json:"elapsed_sec"`
}

type SplitOptions struct {
	SplitThreshold int
	MaxSplitDepth  int
}

type SplitWorkflowResult struct {
	Splits     []SplitResult `json:"splits"`
	Count      int           `json:"n_splits"`
	ElapsedSec float64       `json:"elapsed_sec"`
}

type RerouteOptions struct {
	SourcePath     string
	SplitThreshold int
	MaxSplitDepth  int
}

type RerouteSmallOptions struct {
	MaxItems        int
	MaxDocs         int
	MaxSiblingRatio float64
	MinSiblingTotal int
	Limit           int
	DryRun          bool
	SplitThreshold  int
	MaxSplitDepth   int
}

type RerouteWorkflowResult struct {
	Result     RerouteResult `json:"result"`
	ElapsedSec float64       `json:"elapsed_sec"`
}

type RerouteSmallWorkflowResult struct {
	Result     RerouteSmallResult `json:"result"`
	ElapsedSec float64            `json:"elapsed_sec"`
}

func RunIngestWorkflow(ctx context.Context, cfg WorkflowConfig, opts IngestOptions, proc ProcessOptions) (out IngestWorkflowResult, err error) {
	records, state, err := prepareIngestInput(cfg, opts, &out)
	if err != nil {
		return out, err
	}

	runCtx, endRun := beginKnowledgeWorkflow(ctx, "knowledge.ingest", proc, ingestStartAttrs(opts, len(records)))
	defer func() {
		endRun(err, ingestRunAttrs(out.Result))
	}()

	pipeline := newPipeline(cfg, opts.Concurrency, opts.SplitThreshold, opts.MaxSplitDepth)
	start := time.Now()
	out.Result, err = pipeline.IngestRecords(runCtx, state, records)
	out.ElapsedSec = time.Since(start).Seconds()
	return out, err
}

func prepareIngestInput(cfg WorkflowConfig, opts IngestOptions, out *IngestWorkflowResult) ([]RawRecord, *State, error) {
	records, err := ReadRawJSONL(opts.Input)
	if err != nil {
		return nil, nil, err
	}
	if opts.Limit > 0 && opts.Limit < len(records) {
		records = records[:opts.Limit]
	}
	out.Input = opts.Input
	out.Records = len(records)

	state, err := NewState(cfg.StateDir)
	if err != nil {
		return nil, nil, err
	}
	return records, state, nil
}

func RunSplitWorkflow(ctx context.Context, cfg WorkflowConfig, opts SplitOptions, proc ProcessOptions) (out SplitWorkflowResult, err error) {
	runCtx, endRun := beginKnowledgeWorkflow(ctx, "knowledge.split", proc, splitStartAttrs(opts))
	defer func() {
		endRun(err, map[string]any{"splits": len(out.Splits)})
	}()

	pipeline := newPipeline(cfg, 1, opts.SplitThreshold, opts.MaxSplitDepth)
	start := time.Now()
	out.Splits, err = pipeline.AutoSplit(runCtx)
	out.Count = len(out.Splits)
	out.ElapsedSec = time.Since(start).Seconds()
	return out, err
}

func RunRerouteWorkflow(ctx context.Context, cfg WorkflowConfig, opts RerouteOptions, proc ProcessOptions) (out RerouteWorkflowResult, err error) {
	runCtx, endRun := beginKnowledgeWorkflow(ctx, "knowledge.reroute", proc, rerouteStartAttrs(opts))
	defer func() {
		endRun(err, map[string]any{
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

func RunRerouteSmallWorkflow(ctx context.Context, cfg WorkflowConfig, opts RerouteSmallOptions, proc ProcessOptions) (out RerouteSmallWorkflowResult, err error) {
	runCtx, endRun := beginKnowledgeWorkflow(ctx, "knowledge.reroute_small", proc, rerouteSmallStartAttrs(opts))
	defer func() {
		endRun(err, map[string]any{
			"candidates": len(out.Result.Candidates),
			"rerouted":   len(out.Result.Reroutes),
			"deleted":    len(out.Result.Deleted),
		})
	}()

	pipeline := newPipeline(cfg, 1, opts.SplitThreshold, opts.MaxSplitDepth)
	start := time.Now()
	out.Result, err = pipeline.RerouteSmall(runCtx, opts)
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

func beginKnowledgeWorkflow(ctx context.Context, name string, proc ProcessOptions, attrs map[string]any) (context.Context, func(error, map[string]any)) {
	runCtx, cancel := workflowContext(ctx, proc.Timeout)
	runCtx, run := process.StartRun(runCtx, process.RunConfig{
		Workflow:   name,
		Entrypoint: proc.Entrypoint,
		Attrs:      attrs,
		Sinks:      consoleSinks(proc.Console),
	})
	end := func(err error, attrs map[string]any) {
		run.End(err, attrs)
		cancel()
	}
	return runCtx, end
}

func ingestStartAttrs(opts IngestOptions, records int) map[string]any {
	return map[string]any{
		"input":           opts.Input,
		"records":         records,
		"limit":           opts.Limit,
		"concurrency":     opts.Concurrency,
		"split_threshold": opts.SplitThreshold,
		"max_split_depth": opts.MaxSplitDepth,
	}
}

func splitStartAttrs(opts SplitOptions) map[string]any {
	return map[string]any{
		"split_threshold": opts.SplitThreshold,
		"max_split_depth": opts.MaxSplitDepth,
	}
}

func rerouteStartAttrs(opts RerouteOptions) map[string]any {
	return map[string]any{
		"source_path":     opts.SourcePath,
		"split_threshold": opts.SplitThreshold,
		"max_split_depth": opts.MaxSplitDepth,
	}
}

func rerouteSmallStartAttrs(opts RerouteSmallOptions) map[string]any {
	return map[string]any{
		"max_items":         opts.MaxItems,
		"max_docs":          opts.MaxDocs,
		"max_sibling_ratio": opts.MaxSiblingRatio,
		"min_sibling_total": opts.MinSiblingTotal,
		"limit":             opts.Limit,
		"dry_run":           opts.DryRun,
		"split_threshold":   opts.SplitThreshold,
		"max_split_depth":   opts.MaxSplitDepth,
	}
}

func consoleSinks(enabled bool) []process.Sink {
	if !enabled {
		return nil
	}
	return []process.Sink{process.NewConsoleSink()}
}
