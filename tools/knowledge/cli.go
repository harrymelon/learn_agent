package knowledge

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"time"
)

func IsCLICommand(name string) bool {
	switch name {
	case "knowledge-ingest", "knowledge-tree", "knowledge-reroute", "knowledge-reroute-small", "knowledge-split", "knowledge-merge-safe":
		return true
	default:
		return false
	}
}

func RunCLI(args []string, llmClient LLMClient) error {
	if len(args) == 0 {
		return fmt.Errorf("用法: knowledge <ingest|tree|reroute|split> ...")
	}
	cmd := args[0]
	if after, ok := strings.CutPrefix(cmd, "knowledge-"); ok {
		cmd = after
	}
	switch cmd {
	case "ingest":
		return RunIngestCLI(args[1:], llmClient)
	case "tree":
		return RunTreeCLI(args[1:])
	case "reroute":
		return RunRerouteCLI(args[1:], llmClient)
	case "reroute-small":
		return RunRerouteSmallCLI(args[1:], llmClient)
	case "split":
		return RunSplitCLI(args[1:], llmClient)
	case "merge-safe":
		return RunMergeSafeCLI(args[1:])
	default:
		return fmt.Errorf("未知 knowledge 命令: %s", args[0])
	}
}

func RunIngestCLI(args []string, llmClient LLMClient) error {
	fs := flag.NewFlagSet("knowledge-ingest", flag.ContinueOnError)
	input := fs.String("input", "data/list_data_full.jsonl", "raw jsonl 输入路径")
	stateDir := fs.String("state", "../knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "../knowledge/tree", "knowledge tree 输出目录")
	limit := fs.Int("limit", 0, "只处理前 N 条 raw record，0 表示全量")
	concurrency := fs.Int("concurrency", 1, "并行 LLM 调用数（默认 1，让 catalog 滚雪球）")
	splitThreshold := fs.Int("split-threshold", 30, "pool 题数 >= 此值触发 split，0 表示不自动 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}

	records, err := ReadRawJSONL(*input)
	if err != nil {
		return err
	}
	fmt.Printf("[ingest] 读到 %d 条 raw record\n", len(records))

	if *limit > 0 && *limit < len(records) {
		fmt.Printf("[ingest] 裁剪到前 %d 条\n", *limit)
	}

	start := time.Now()
	out, err := RunIngestWorkflow(context.Background(), WorkflowConfig{
		LLM:      llmClient,
		StateDir: *stateDir,
		TreeDir:  *treeDir,
	}, IngestOptions{
		Input:          *input,
		Limit:          *limit,
		Concurrency:    *concurrency,
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}, ProcessOptions{
		Entrypoint: "cli",
		Console:    true,
	})
	printIngestResult(out.Result, time.Since(start))
	if err != nil {
		return err
	}
	return nil
}

func RunSplitCLI(args []string, llmClient LLMClient) error {
	fs := flag.NewFlagSet("knowledge-split", flag.ContinueOnError)
	stateDir := fs.String("state", "../knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "../knowledge/tree", "knowledge tree 目录")
	splitThreshold := fs.Int("split-threshold", 30, "pool 题数 >= 此值触发 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}

	out, err := RunSplitWorkflow(context.Background(), WorkflowConfig{
		LLM:      llmClient,
		StateDir: *stateDir,
		TreeDir:  *treeDir,
	}, SplitOptions{
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}, ProcessOptions{
		Entrypoint: "cli",
		Console:    true,
	})
	blob, _ := json.MarshalIndent(map[string]any{
		"splits":      out.Splits,
		"n_splits":    out.Count,
		"elapsed_sec": out.ElapsedSec,
	}, "", "  ")
	fmt.Println(string(blob))
	return err
}

func RunRerouteCLI(args []string, llmClient LLMClient) error {
	fs := flag.NewFlagSet("knowledge-reroute", flag.ContinueOnError)
	stateDir := fs.String("state", "../knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "../knowledge/tree", "knowledge tree 目录")
	splitThreshold := fs.Int("split-threshold", 30, "重路由后的自动 split 阈值，0 表示不 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("用法: knowledge-reroute <source_path>，如 knowledge-reroute 其他")
	}

	out, err := RunRerouteWorkflow(context.Background(), WorkflowConfig{
		LLM:      llmClient,
		StateDir: *stateDir,
		TreeDir:  *treeDir,
	}, RerouteOptions{
		SourcePath:     fs.Arg(0),
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}, ProcessOptions{
		Entrypoint: "cli",
		Console:    true,
	})
	blob, _ := json.MarshalIndent(out.Result, "", "  ")
	fmt.Println(string(blob))
	return err
}

func RunRerouteSmallCLI(args []string, llmClient LLMClient) error {
	fs := flag.NewFlagSet("knowledge-reroute-small", flag.ContinueOnError)
	stateDir := fs.String("state", "../knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "../knowledge/tree", "knowledge tree 目录")
	maxItems := fs.Int("max-items", 5, "候选 pool 最大题数；默认 5 表示条目数 < 6")
	maxDocs := fs.Int("max-docs", 2, "候选 pool 最大来源文档数；默认 2 表示文档数 < 3")
	maxSiblingRatio := fs.Float64("max-sibling-ratio", 0.10, "候选 pool 题数 / 同级直挂总题数 的上限")
	minSiblingTotal := fs.Int("min-sibling-total", 20, "同级直挂总题数至少达到该值才认为小节点远小于同级")
	limit := fs.Int("limit", 0, "最多 reroute 前 N 个候选；0 表示全部")
	dryRun := fs.Bool("dry-run", false, "只打印候选，不调用 LLM、不写 tree")
	splitThreshold := fs.Int("split-threshold", 30, "重路由后的自动 split 阈值，0 表示不 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}

	out, err := RunRerouteSmallWorkflow(context.Background(), WorkflowConfig{
		LLM:      llmClient,
		StateDir: *stateDir,
		TreeDir:  *treeDir,
	}, RerouteSmallOptions{
		MaxItems:        *maxItems,
		MaxDocs:         *maxDocs,
		MaxSiblingRatio: *maxSiblingRatio,
		MinSiblingTotal: *minSiblingTotal,
		Limit:           *limit,
		DryRun:          *dryRun,
		SplitThreshold:  *splitThreshold,
		MaxSplitDepth:   *maxSplitDepth,
	}, ProcessOptions{
		Entrypoint: "cli",
		Console:    true,
	})
	blob, _ := json.MarshalIndent(out.Result, "", "  ")
	fmt.Println(string(blob))
	return err
}

func RunTreeCLI(args []string) error {
	fs := flag.NewFlagSet("knowledge-tree", flag.ContinueOnError)
	treeDir := fs.String("tree", "../knowledge/tree", "knowledge tree 目录")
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

func RunMergeSafeCLI(args []string) error {
	fs := flag.NewFlagSet("knowledge-merge-safe", flag.ContinueOnError)
	treeDir := fs.String("tree", "../knowledge/tree", "knowledge tree 目录")
	apply := fs.Bool("apply", false, "执行合并；默认只 dry-run")
	if err := fs.Parse(args); err != nil {
		return err
	}
	out, err := RunMergeSafe(MergeSafeOptions{
		TreeDir: *treeDir,
		DryRun:  !*apply,
	})
	fmt.Println(FormatMergeSafeResult(out))
	return err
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
