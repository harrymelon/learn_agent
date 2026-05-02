package main

import (
	"fmt"
	"net/http"
	"os"

	"learn_agent/agent"
	"learn_agent/cli"
	"learn_agent/llm"
	"learn_agent/server"
	"learn_agent/service"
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
		default:
			fmt.Println("未知命令:", os.Args[1])
			fmt.Println("可用命令: repl, serve")
			return
		}
	}

	if err := runCLI(agentService); err != nil {
		fmt.Println("CLI 执行失败:", err)
	}
}

func newAgentService() *service.AgentService {
	return service.NewAgentService(func() *agent.Agent {
		return agent.NewDefaultAgent(llm.NewDeepSeekClient())
	})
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
