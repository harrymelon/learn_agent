package agent

import (
	"fmt"
	"sync"
	"time"
)

const DefaultMaxSteps = 8

var sessionIDGenerator = struct {
	sync.Mutex
	second string
	seq    int
}{}

func NewDefaultAgent(llm LLMClient) *Agent {
	messages := initMessages()

	return &Agent{
		Session:  newSession(messages),
		Tools:    initTools(),
		LLM:      llm,
		Store:    FileSessionStore{Dir: "data"},
		Tracer:   ConsoleTracer{Mode: ConsoleTraceCompact},
		MaxSteps: DefaultMaxSteps,
	}
}

func newSession(messages []Message) *Session {
	now := time.Now()

	return &Session{
		ID:        newSessionID(now),
		StartedAt: now,
		Messages:  messages,
		Events:    []TraceEvent{},
	}
}

func newSessionID(now time.Time) string {
	second := now.Format("20060102-150405")

	sessionIDGenerator.Lock()
	defer sessionIDGenerator.Unlock()

	if sessionIDGenerator.second != second {
		sessionIDGenerator.second = second
		sessionIDGenerator.seq = 0
	}

	sessionIDGenerator.seq++
	return fmt.Sprintf("%s-%03d", second, sessionIDGenerator.seq)
}

func initMessages() []Message {
	return []Message{
		{
			Role:    "system",
			Content: "你是一个本地 Agent。你可以通过工具查看当前目录文件、读取 Go 文件、查看当前时间。你不能假装看过文件，必须先调用工具获得信息。",
		},
	}
}

func initTools() *ToolRegistry {
	registry := NewToolRegistry(DefaultToolResultMaxBytes)

	mustRegisterTool(registry, Tool{
		Type: "function",
		Function: ToolSpec{
			Name:        "list_files",
			Description: "查看当前项目目录或指定子目录下有哪些文件。path 不传或传空字符串时表示当前目录。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "要查看的目录相对路径，例如 .、agent、llm。只能是当前项目内的相对路径。",
					},
				},
				"additionalProperties": false,
			},
		},
		Handler: listFilesTool,
	})

	mustRegisterTool(registry, Tool{
		Type: "function",
		Function: ToolSpec{
			Name:        "read_go_file",
			Description: "读取当前目录下指定 Go 文件的内容。只允许读取 .go 文件。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Go 文件相对路径，例如 main.go",
					},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
		},
		Handler: readGoFileTool,
	})

	mustRegisterTool(registry, Tool{
		Type: "function",
		Function: ToolSpec{
			Name:        "current_time",
			Description: "获取当前本地时间。",
			Parameters: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		Handler: currentTimeTool,
	})

	return registry
}

func mustRegisterTool(registry *ToolRegistry, tool Tool) {
	if err := registry.Register(tool); err != nil {
		panic(err)
	}
}
