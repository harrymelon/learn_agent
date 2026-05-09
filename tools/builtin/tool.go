package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"learn_agent/model"
)

func Tools() []model.Tool {
	return []model.Tool{
		{
			Type: "function",
			Function: model.ToolSpec{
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
		},
		{
			Type: "function",
			Function: model.ToolSpec{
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
		},
		{
			Type: "function",
			Function: model.ToolSpec{
				Name:        "current_time",
				Description: "获取当前本地时间。",
				Parameters: map[string]any{
					"type":                 "object",
					"properties":           map[string]any{},
					"additionalProperties": false,
				},
			},
			Handler: currentTimeTool,
		},
	}
}

func listFilesTool(ctx context.Context, args map[string]any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	dirPath := "."
	if rawPath, ok := args["path"].(string); ok && strings.TrimSpace(rawPath) != "" {
		dirPath = strings.TrimSpace(rawPath)
	}

	if filepath.IsAbs(dirPath) || strings.Contains(dirPath, "..") {
		return "", fmt.Errorf("只允许查看当前项目内的相对目录")
	}

	info, err := os.Stat(dirPath)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("path 不是目录: %s", dirPath)
	}

	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return "", err
	}

	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			name += "/"
		}
		files = append(files, name)
	}

	return strings.Join(files, "\n"), nil
}

func readGoFileTool(ctx context.Context, args map[string]any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	path, ok := args["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("缺少 path 参数")
	}

	if filepath.IsAbs(path) || strings.Contains(path, "..") {
		return "", fmt.Errorf("只允许读取当前目录下的相对路径")
	}

	if filepath.Ext(path) != ".go" {
		return "", fmt.Errorf("只允许读取 .go 文件")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}

	return string(content), nil
}

func currentTimeTool(ctx context.Context, args map[string]any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	return time.Now().Format("2006-01-02 15:04:05 MST"), nil
}
