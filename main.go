package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"

	"learn_agent/agent"
	"learn_agent/cli"
	"learn_agent/dal"
	"learn_agent/evals"
	"learn_agent/job"
	"learn_agent/llm"
	"learn_agent/model"
	"learn_agent/process"
	"learn_agent/server"
	"learn_agent/service"
	"learn_agent/tools/interview"
	"learn_agent/tools/jobs"
	"learn_agent/tools/knowledge"
)

func main() {
	runtimeStore, closeRuntime, err := configureRuntimeStore()
	if err != nil {
		fmt.Println("runtime store 初始化失败:", err)
		os.Exit(1)
	}
	defer closeRuntime()

	agentService := newAgentService(runtimeStore)
	defer agentService.Shutdown()

	if len(os.Args) > 1 {
		if knowledge.IsCLICommand(os.Args[1]) {
			if err := knowledge.RunCLI(os.Args[1:], llm.NewDeepSeekClient()); err != nil {
				fmt.Println("knowledge 命令失败:", err)
				os.Exit(1)
			}
			return
		}
		switch os.Args[1] {
		case "eval":
			if err := evals.RunCLI(context.Background(), os.Args[2:], agentService, runtimeStore); err != nil {
				fmt.Println("eval 执行失败:", err)
				os.Exit(1)
			}
			return
		case "runtime-show", "trace-show":
			if err := runRuntimeShow(runtimeStore, os.Args[2:]); err != nil {
				fmt.Println("runtime-show 执行失败:", err)
				os.Exit(1)
			}
			return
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
		default:
			fmt.Println("未知命令:", os.Args[1])
			fmt.Println("可用命令: repl, serve, eval, runtime-show, trace-show, knowledge-ingest, knowledge-tree, knowledge-reroute, knowledge-reroute-small, knowledge-split, knowledge-merge-safe")
			return
		}
	}

	if err := runCLI(agentService); err != nil {
		fmt.Println("CLI 执行失败:", err)
	}
}

func configureRuntimeStore() (*dal.Store, func(), error) {
	store, err := dal.Open("")
	if err != nil {
		return nil, nil, err
	}
	closeSinks := process.ConfigureDefaultSinks(store)
	return store, closeSinks, nil
}

func newAgentService(sessionStore agent.SessionStore) *service.AgentService {
	jobManager := job.NewManager("")
	llmClient := llm.NewDeepSeekClient()
	return service.NewAgentServiceWithJobs(func() *agent.Agent {
		localAgent := agent.NewDefaultAgent(llmClient, defaultTools(jobManager, llmClient)...)
		localAgent.Store = sessionStore
		return localAgent
	}, jobManager, service.DefaultIdleTimeout, service.DefaultCleanupInterval)
}

func defaultTools(jobManager *job.Manager, llmClient *llm.DeepSeekClient) []model.Tool {
	tools := []model.Tool{
		interview.NewStartInterviewNotesJobTool(jobManager, llmClient),
	}
	tools = append(tools, jobs.Tools(jobManager)...)
	tools = append(tools, knowledge.Tools(
		llmClient,
		"../knowledge/tree",
		"../knowledge/_state",
	)...)
	return tools
}

func runCLI(agentService *service.AgentService) error {
	return cli.Run(agentService)
}

func runRuntimeShow(store *dal.Store, args []string) error {
	if len(args) == 0 || args[0] == "" {
		return fmt.Errorf("用法: runtime-show <run_id|eval_run_id|session_id|sqlite_ref> [max_events]")
	}
	maxEvents := 200
	if len(args) > 1 {
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return fmt.Errorf("max_events 必须是整数: %w", err)
		}
		maxEvents = n
	}

	snapshot, err := store.RuntimeSnapshot(args[0], maxEvents)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(data))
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
