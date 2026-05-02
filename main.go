package main

import (
	"fmt"

	"learn_agent/agent"
	"learn_agent/cli"
	"learn_agent/llm"
)

func main() {
	err := cli.Run(func() *agent.Agent {
		return agent.NewDefaultAgent(llm.NewDeepSeekClient())
	})

	if err != nil {
		fmt.Println("CLI 执行失败:", err)
	}
}
