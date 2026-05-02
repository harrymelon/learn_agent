package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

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
