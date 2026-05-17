package knowledge

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"time"

	"learn_agent/process"
)

func RunIngestCLI(args []string, llmClient LLMClient) (err error) {
	fs := flag.NewFlagSet("knowledge-ingest", flag.ContinueOnError)
	input := fs.String("input", "data/list_data_full.jsonl", "raw jsonl 输入路径")
	stateDir := fs.String("state", "/Users/xukangcheng/projects/agent/knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "/Users/xukangcheng/projects/agent/knowledge/tree", "knowledge tree 输出目录")
	limit := fs.Int("limit", 0, "只处理前 N 条 raw record，0 表示全量")
	concurrency := fs.Int("concurrency", 1, "并行 LLM 调用数（默认 1，让 catalog 滚雪球）")
	splitThreshold := fs.Int("split-threshold", 30, "pool 题数 >= 此值触发 split，0 表示不自动 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var result *IngestResult
	var run *process.Run
	defer func() {
		if run != nil {
			run.End(err, ingestRunAttrs(result))
		}
	}()

	records, err := ReadRawJSONL(*input)
	if err != nil {
		return err
	}
	fmt.Printf("[ingest] 读到 %d 条 raw record\n", len(records))

	if *limit > 0 && *limit < len(records) {
		records = records[:*limit]
		fmt.Printf("[ingest] 裁剪到前 %d 条\n", *limit)
	}

	state, err := NewState(*stateDir)
	if err != nil {
		return err
	}

	localSink, err := process.NewLocalSink("")
	if err != nil {
		return err
	}
	ctx, run := process.StartRun(context.Background(), process.RunConfig{
		Workflow:   "knowledge.ingest",
		Entrypoint: "cli",
		Attrs: map[string]any{
			"input":           *input,
			"records":         len(records),
			"limit":           *limit,
			"concurrency":     *concurrency,
			"split_threshold": *splitThreshold,
			"max_split_depth": *maxSplitDepth,
		},
		Sinks: []process.Sink{
			localSink,
			process.NewConsoleSink(),
		},
	})
	fmt.Printf("[process] run_id=%s events=%s\n", run.ID(), localSink.Path(run.ID()))

	pipeline := &Pipeline{
		LLM:            llmClient,
		StateDir:       *stateDir,
		TreeDir:        *treeDir,
		Concurrency:    *concurrency,
		LLMTimeoutSec:  90,
		MaxRetries:     3,
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}

	start := time.Now()
	result, err = pipeline.IngestRecords(ctx, state, records)
	printIngestResult(result, time.Since(start))
	return err
}

func RunSplitCLI(args []string, llmClient LLMClient) (err error) {
	fs := flag.NewFlagSet("knowledge-split", flag.ContinueOnError)
	stateDir := fs.String("state", "/Users/xukangcheng/projects/agent/knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "/Users/xukangcheng/projects/agent/knowledge/tree", "knowledge tree 目录")
	splitThreshold := fs.Int("split-threshold", 30, "pool 题数 >= 此值触发 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var splits []SplitResult
	var run *process.Run
	defer func() {
		if run != nil {
			run.End(err, map[string]any{"splits": len(splits)})
		}
	}()

	localSink, err := process.NewLocalSink("")
	if err != nil {
		return err
	}
	ctx, run := process.StartRun(context.Background(), process.RunConfig{
		Workflow:   "knowledge.split",
		Entrypoint: "cli",
		Attrs: map[string]any{
			"split_threshold": *splitThreshold,
			"max_split_depth": *maxSplitDepth,
		},
		Sinks: []process.Sink{
			localSink,
			process.NewConsoleSink(),
		},
	})
	fmt.Printf("[process] run_id=%s events=%s\n", run.ID(), localSink.Path(run.ID()))

	pipeline := &Pipeline{
		LLM:            llmClient,
		StateDir:       *stateDir,
		TreeDir:        *treeDir,
		LLMTimeoutSec:  90,
		MaxRetries:     3,
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}

	start := time.Now()
	splits, err = pipeline.AutoSplit(ctx)
	blob, _ := json.MarshalIndent(map[string]any{
		"splits":      splits,
		"n_splits":    len(splits),
		"elapsed_sec": time.Since(start).Seconds(),
	}, "", "  ")
	fmt.Println(string(blob))
	return err
}

func RunRerouteCLI(args []string, llmClient LLMClient) error {
	fs := flag.NewFlagSet("knowledge-reroute", flag.ContinueOnError)
	stateDir := fs.String("state", "/Users/xukangcheng/projects/agent/knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "/Users/xukangcheng/projects/agent/knowledge/tree", "knowledge tree 目录")
	splitThreshold := fs.Int("split-threshold", 30, "重路由后的自动 split 阈值，0 表示不 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("用法: knowledge-reroute <source_path>，如 knowledge-reroute 其他")
	}

	pipeline := &Pipeline{
		LLM:            llmClient,
		StateDir:       *stateDir,
		TreeDir:        *treeDir,
		LLMTimeoutSec:  90,
		MaxRetries:     3,
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}

	localSink, err := process.NewLocalSink("")
	if err != nil {
		return err
	}
	ctx, run := process.StartRun(context.Background(), process.RunConfig{
		Workflow:   "knowledge.reroute",
		Entrypoint: "cli",
		Attrs: map[string]any{
			"source_path":     fs.Arg(0),
			"split_threshold": *splitThreshold,
			"max_split_depth": *maxSplitDepth,
		},
		Sinks: []process.Sink{
			localSink,
			process.NewConsoleSink(),
		},
	})
	fmt.Printf("[process] run_id=%s events=%s\n", run.ID(), localSink.Path(run.ID()))

	res, err := pipeline.Reroute(ctx, fs.Arg(0))
	run.End(err, map[string]any{
		"moved":  res.MovedCount,
		"stayed": res.StayedCount,
		"splits": len(res.Splits),
	})
	blob, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(blob))
	return err
}

func RunTreeCLI(args []string) error {
	fs := flag.NewFlagSet("knowledge-tree", flag.ContinueOnError)
	treeDir := fs.String("tree", "/Users/xukangcheng/projects/agent/knowledge/tree", "knowledge tree 目录")
	if err := fs.Parse(args); err != nil {
		return err
	}
	out, err := RenderTree(*treeDir)
	if err != nil {
		return err
	}
	fmt.Print(out)
	return nil
}

func ingestRunAttrs(result *IngestResult) map[string]any {
	if result == nil {
		return nil
	}
	return map[string]any{
		"processed": result.Processed,
		"skipped":   result.Skipped,
		"failed":    result.Failed,
		"questions": result.Questions,
		"splits":    len(result.Splits),
	}
}

func printIngestResult(result *IngestResult, elapsed time.Duration) {
	if result == nil {
		return
	}
	questionsPerSec := 0.0
	if elapsed.Seconds() > 0 {
		questionsPerSec = float64(result.Questions) / elapsed.Seconds()
	}
	blob, _ := json.MarshalIndent(map[string]any{
		"processed":         result.Processed,
		"skipped":           result.Skipped,
		"failed":            result.Failed,
		"questions":         result.Questions,
		"failed_ids":        result.FailedIDs,
		"elapsed_sec":       elapsed.Seconds(),
		"questions_per_sec": questionsPerSec,
		"splits":            result.Splits,
	}, "", "  ")
	fmt.Println(string(blob))
}
