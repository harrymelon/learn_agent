package main

import (
	"fmt"

	"learn_agent/agent"
	"learn_agent/llm"
)

func main() {
	localAgent := agent.NewDefaultAgent(llm.NewDeepSeekClient())

	if err := localAgent.Run(); err != nil {
		fmt.Println("Agent 执行失败:", err)
	}
}
