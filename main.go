package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"learn_agent/agent"
	"learn_agent/cli"
	"learn_agent/job"
	"learn_agent/llm"
	"learn_agent/model"
	"learn_agent/server"
	"learn_agent/service"
	"learn_agent/tools/interview"
	"learn_agent/tools/jobs"
	"learn_agent/tools/knowledge"
)

func main() {
	agentService := newAgentService()
	defer agentService.Shutdown()

	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve":
			if err := runHTTPServer(agentService); err != nil {
				fmt.Println("HTTP 服务启动失败:", err)
			}
			return
		case "repl":
			if err := runCLI(agentService); err != nil {
				fmt.Println("CLI 执行失败:", err)
			}
			return
		case "knowledge-ingest":
			if err := runKnowledgeIngest(os.Args[2:]); err != nil {
				fmt.Println("knowledge-ingest 失败:", err)
				os.Exit(1)
			}
			return
		case "knowledge-tree":
			if err := runKnowledgeTree(os.Args[2:]); err != nil {
				fmt.Println("knowledge-tree 失败:", err)
				os.Exit(1)
			}
			return
		case "knowledge-reroute":
			if err := runKnowledgeReroute(os.Args[2:]); err != nil {
				fmt.Println("knowledge-reroute 失败:", err)
				os.Exit(1)
			}
			return
		case "knowledge-split":
			if err := runKnowledgeSplit(os.Args[2:]); err != nil {
				fmt.Println("knowledge-split 失败:", err)
				os.Exit(1)
			}
			return
		default:
			fmt.Println("未知命令:", os.Args[1])
			fmt.Println("可用命令: repl, serve, knowledge-ingest, knowledge-tree, knowledge-reroute, knowledge-split")
			return
		}
	}

	if err := runCLI(agentService); err != nil {
		fmt.Println("CLI 执行失败:", err)
	}
}

func newAgentService() *service.AgentService {
	jobManager := job.NewManager("")
	llmClient := llm.NewDeepSeekClient()
	return service.NewAgentServiceWithJobs(func() *agent.Agent {
		return agent.NewDefaultAgent(llmClient, defaultTools(jobManager, llmClient)...)
	}, jobManager, service.DefaultIdleTimeout, service.DefaultCleanupInterval)
}

func defaultTools(jobManager *job.Manager, llmClient *llm.DeepSeekClient) []model.Tool {
	tools := []model.Tool{
		interview.NewStartInterviewNotesJobTool(jobManager, llmClient),
	}
	tools = append(tools, jobs.Tools(jobManager)...)
	tools = append(tools, knowledge.Tools(
		llmClient,
		"/Users/xukangcheng/projects/agent/knowledge/tree",
		"/Users/xukangcheng/projects/agent/knowledge/_state",
	)...)
	return tools
}

func runCLI(agentService *service.AgentService) error {
	return cli.Run(agentService)
}

func runKnowledgeIngest(args []string) error {
	fs := flag.NewFlagSet("knowledge-ingest", flag.ExitOnError)
	input := fs.String("input", "data/list_data_full.jsonl", "raw jsonl 输入路径")
	stateDir := fs.String("state", "/Users/xukangcheng/projects/agent/knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "/Users/xukangcheng/projects/agent/knowledge/tree", "knowledge tree 输出目录")
	limit := fs.Int("limit", 0, "只处理前 N 条 raw record，0 表示全量")
	concurrency := fs.Int("concurrency", 1, "并行 LLM 调用数（默认 1，让 catalog 滚雪球）")
	splitThreshold := fs.Int("split-threshold", 30, "pool 题数 ≥ 此值触发 split，0 表示不自动 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}

	records, err := knowledge.ReadRawJSONL(*input)
	if err != nil {
		return err
	}
	fmt.Printf("[ingest] 读到 %d 条 raw record\n", len(records))

	if *limit > 0 && *limit < len(records) {
		records = records[:*limit]
		fmt.Printf("[ingest] 裁剪到前 %d 条\n", *limit)
	}

	state, err := knowledge.NewState(*stateDir)
	if err != nil {
		return err
	}

	pipeline := &knowledge.Pipeline{
		LLM:            llm.NewDeepSeekClient(),
		StateDir:       *stateDir,
		TreeDir:        *treeDir,
		Concurrency:    *concurrency,
		LLMTimeoutSec:  90,
		MaxRetries:     3,
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}

	// 不给整体设 timeout：单次 LLM 调用已有 90s 自带超时（pipeline.LLMTimeoutSec），
	// ingest 本身没必要硬截断。Ctrl-C 仍可中断。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()
	result, err := pipeline.IngestRecords(ctx, state, records)
	elapsed := time.Since(start)

	if result != nil {
		blob, _ := json.MarshalIndent(map[string]any{
			"processed":         result.Processed,
			"skipped":           result.Skipped,
			"failed":            result.Failed,
			"questions":         result.Questions,
			"failed_ids":        result.FailedIDs,
			"elapsed_sec":       elapsed.Seconds(),
			"questions_per_sec": float64(result.Questions) / elapsed.Seconds(),
			"splits":            result.Splits,
		}, "", "  ")
		fmt.Println(string(blob))
	}

	if err != nil {
		return err
	}
	return nil
}

func runKnowledgeSplit(args []string) error {
	fs := flag.NewFlagSet("knowledge-split", flag.ExitOnError)
	stateDir := fs.String("state", "/Users/xukangcheng/projects/agent/knowledge/_state", "knowledge _state 目录")
	treeDir := fs.String("tree", "/Users/xukangcheng/projects/agent/knowledge/tree", "knowledge tree 目录")
	splitThreshold := fs.Int("split-threshold", 30, "pool 题数 ≥ 此值触发 split")
	maxSplitDepth := fs.Int("max-split-depth", 6, "split 路径深度上限")
	if err := fs.Parse(args); err != nil {
		return err
	}

	pipeline := &knowledge.Pipeline{
		LLM:            llm.NewDeepSeekClient(),
		StateDir:       *stateDir,
		TreeDir:        *treeDir,
		LLMTimeoutSec:  90,
		MaxRetries:     3,
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()
	splits, err := pipeline.AutoSplit(ctx)
	blob, _ := json.MarshalIndent(map[string]any{
		"splits":      splits,
		"n_splits":    len(splits),
		"elapsed_sec": time.Since(start).Seconds(),
	}, "", "  ")
	fmt.Println(string(blob))
	return err
}

func runKnowledgeReroute(args []string) error {
	fs := flag.NewFlagSet("knowledge-reroute", flag.ExitOnError)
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
	sourcePath := fs.Arg(0)

	pipeline := &knowledge.Pipeline{
		LLM:            llm.NewDeepSeekClient(),
		StateDir:       *stateDir,
		TreeDir:        *treeDir,
		LLMTimeoutSec:  90,
		MaxRetries:     3,
		SplitThreshold: *splitThreshold,
		MaxSplitDepth:  *maxSplitDepth,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	res, err := pipeline.Reroute(ctx, sourcePath)
	blob, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(blob))
	return err
}

func runKnowledgeTree(args []string) error {
	fs := flag.NewFlagSet("knowledge-tree", flag.ExitOnError)
	treeDir := fs.String("tree", "/Users/xukangcheng/projects/agent/knowledge/tree", "knowledge tree 目录")
	if err := fs.Parse(args); err != nil {
		return err
	}
	out, err := knowledge.RenderTree(*treeDir)
	if err != nil {
		return err
	}
	fmt.Print(out)
	return nil
}

func runHTTPServer(agentService *service.AgentService) error {
	addr := os.Getenv("LEARN_AGENT_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}

	apiServer := server.NewServer(agentService)
	fmt.Println("HTTP 服务已启动:", "http://"+addr)
	return http.ListenAndServe(addr, apiServer.Router())
}
