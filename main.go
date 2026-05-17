package main

import (
	"fmt"
	"net/http"
	"os"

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
			if err := knowledge.RunIngestCLI(os.Args[2:], llm.NewDeepSeekClient()); err != nil {
				fmt.Println("knowledge-ingest 失败:", err)
				os.Exit(1)
			}
			return
		case "knowledge-tree":
			if err := knowledge.RunTreeCLI(os.Args[2:]); err != nil {
				fmt.Println("knowledge-tree 失败:", err)
				os.Exit(1)
			}
			return
		case "knowledge-reroute":
			if err := knowledge.RunRerouteCLI(os.Args[2:], llm.NewDeepSeekClient()); err != nil {
				fmt.Println("knowledge-reroute 失败:", err)
				os.Exit(1)
			}
			return
		case "knowledge-split":
			if err := knowledge.RunSplitCLI(os.Args[2:], llm.NewDeepSeekClient()); err != nil {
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

func runHTTPServer(agentService *service.AgentService) error {
	addr := os.Getenv("LEARN_AGENT_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}

	apiServer := server.NewServer(agentService)
	fmt.Println("HTTP 服务已启动:", "http://"+addr)
	return http.ListenAndServe(addr, apiServer.Router())
}
