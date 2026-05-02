package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"

	"learn_agent/agent"
)

const Version = "v0.3.0"

type AgentFactory func() *agent.Agent

func Run(factory AgentFactory) error {
	reader := bufio.NewScanner(os.Stdin)
	localAgent := factory()
	state := &interruptState{agent: localAgent}
	stopInterrupts := handleInterrupts(state)
	defer stopInterrupts()

	printBanner(localAgent)

	for {
		fmt.Print("\n你 > ")

		if !reader.Scan() {
			return reader.Err()
		}

		input := strings.TrimSpace(reader.Text())
		if input == "" {
			continue
		}

		switch input {
		case "/exit":
			localAgent.Close()
			fmt.Println("bye")
			return nil

		case "/new":
			localAgent.Close()
			localAgent = factory()
			state.setAgent(localAgent)
			clearScreen()
			fmt.Println("已开启新 session。")
			printBanner(localAgent)
			continue

		case "/help":
			printHelp()
			continue
		}

		ctx, cancel := context.WithCancel(context.Background())
		state.start(cancel)
		answer, err := localAgent.RunTurn(ctx, input)
		state.finish()
		cancel()

		if err != nil {
			if err == context.Canceled {
				fmt.Println("已中断当前任务。")
				continue
			}

			fmt.Println("Agent 执行失败:", err)
			continue
		}

		fmt.Println("\nAgent >")
		fmt.Println(answer)
	}
}

type interruptState struct {
	mu      sync.Mutex
	agent   *agent.Agent
	cancel  context.CancelFunc
	running bool
}

func (s *interruptState) setAgent(localAgent *agent.Agent) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.agent = localAgent
}

func (s *interruptState) start(cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.cancel = cancel
	s.running = true
}

func (s *interruptState) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.cancel = nil
	s.running = false
}

func (s *interruptState) interrupt() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running && s.cancel != nil {
		s.cancel()
		return true
	}

	if s.agent != nil {
		s.agent.Close()
	}
	return false
}

func handleInterrupts(state *interruptState) func() {
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)

	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-interrupts:
				if state.interrupt() {
					fmt.Println("\n正在中断当前任务...")
					continue
				}

				fmt.Println("\nbye")
				os.Exit(0)

			case <-done:
				return
			}
		}
	}()

	return func() {
		signal.Stop(interrupts)
		close(done)
	}
}

func printBanner(localAgent *agent.Agent) {
	fmt.Println("Local Agent " + Version)
	fmt.Println("输入 /help 查看命令，输入 /exit 退出。")
	printSession(localAgent)
}

func printSession(localAgent *agent.Agent) {
	fmt.Println("当前 session:", localAgent.Session.ID)
}

func printHelp() {
	fmt.Println("可用命令：")
	fmt.Println("  /help  查看帮助")
	fmt.Println("  /new   开启新 session")
	fmt.Println("  /exit  退出")
}

func clearScreen() {
	fmt.Print("\033[H\033[2J")
}
