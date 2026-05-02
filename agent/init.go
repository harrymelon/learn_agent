package agent

import "time"

const DefaultMaxSteps = 8

const fixedUserPrompt = "帮我查看当前文件夹下有哪些文件。如果有 Go 文件，请读取 Go 文件内容，并总结这个项目现在是什么状态。"

func NewDefaultAgent(llm LLMClient) *Agent {
	messages := initMessages()

	return &Agent{
		Session:  newSession(messages),
		Tools:    initTools(),
		LLM:      llm,
		Store:    FileSessionStore{Dir: "data"},
		Tracer:   ConsoleTracer{},
		MaxSteps: DefaultMaxSteps,
	}
}

func newSession(messages []Message) *Session {
	now := time.Now()

	return &Session{
		ID:        now.Format("20060102-150405"),
		StartedAt: now,
		Messages:  messages,
		Events:    []TraceEvent{},
	}
}

func initMessages() []Message {
	return []Message{
		{
			Role:    "system",
			Content: "你是一个本地 Agent。你可以通过工具查看当前目录文件、读取 Go 文件、查看当前时间。你不能假装看过文件，必须先调用工具获得信息。",
		},
		{
			Role:    "user",
			Content: fixedUserPrompt,
		},
	}
}

func initTools() map[string]Tool {
	tools := map[string]Tool{}

	tools["list_files"] = Tool{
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
	}

	tools["read_go_file"] = Tool{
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
	}

	tools["current_time"] = Tool{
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
	}

	return tools
}
