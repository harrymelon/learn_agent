package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"

	"learn_agent/job"
	"learn_agent/service"
)

const Version = "v0.6.0"

func Run(agentService *service.AgentService) error {
	reader := bufio.NewScanner(os.Stdin)
	session := agentService.NewSession()
	sessionID := session.SessionID
	state := &interruptState{service: agentService, sessionID: sessionID}
	stopInterrupts := handleInterrupts(state)
	defer stopInterrupts()
	stopJobEvents := printJobEvents(agentService.Jobs())
	defer stopJobEvents()

	printBanner(sessionID)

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
			_, _ = agentService.CloseSession(sessionID)
			fmt.Println("bye")
			return nil

		case "/new":
			_, _ = agentService.CloseSession(sessionID)
			session := agentService.NewSession()
			sessionID = session.SessionID
			state.setSession(sessionID)
			clearScreen()
			fmt.Println("已开启新 session。")
			printBanner(sessionID)
			continue

		case "/help":
			printHelp()
			continue
		}

		ctx, cancel := context.WithCancel(context.Background())
		state.start(cancel)
		result, err := agentService.RunTurn(ctx, sessionID, input)
		sessionID = result.SessionID
		state.setSession(sessionID)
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
		fmt.Println(result.Answer)
	}
}

type interruptState struct {
	mu        sync.Mutex
	service   *service.AgentService
	sessionID string
	cancel    context.CancelFunc
	running   bool
}

func (s *interruptState) setSession(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.sessionID = sessionID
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

	if s.service != nil && s.sessionID != "" {
		_, _ = s.service.CloseSession(s.sessionID)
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

func printBanner(sessionID string) {
	fmt.Println("Local Agent " + Version)
	fmt.Println("输入 /help 查看命令，输入 /exit 退出。")
	printSession(sessionID)
}

func printSession(sessionID string) {
	fmt.Println("当前 session:", sessionID)
}

func printHelp() {
	fmt.Println("可用命令：")
	fmt.Println("  /help  查看帮助")
	fmt.Println("  /new   开启新 session")
	fmt.Println("  /exit  退出")
}

func printJobEvents(manager *job.Manager) func() {
	if manager == nil {
		return func() {}
	}
	events, cancel := manager.SubscribeAll()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range events {
			printJobEvent(event)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func printJobEvent(event job.Event) {
	switch event.Type {
	case "progress":
		if event.Stage != "" {
			fmt.Printf("\n[job %s] %s: %s\n", event.JobID, event.Stage, event.Message)
			return
		}
		fmt.Printf("\n[job %s] %s\n", event.JobID, event.Message)
	case "status":
		if event.Status == job.StatusSucceeded {
			fmt.Printf("\n[job %s] completed", event.JobID)
			if path, ok := event.Data["main_path"].(string); ok && path != "" {
				fmt.Printf(": %s", path)
			}
			fmt.Println()
			return
		}
		fmt.Printf("\n[job %s] %s: %s\n", event.JobID, event.Status, event.Message)
	}
}

func clearScreen() {
	fmt.Print("\033[H\033[2J")
}
