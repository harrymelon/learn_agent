package httpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"learn_agent/model"
)

const (
	defaultHTTPToolTimeout  = 15 * time.Second
	defaultHTTPToolMaxBytes = 12 * 1024
)

type HTTPToolConfig struct {
	Name        string
	Description string
	Parameters  map[string]any

	Method     string
	URL        string
	URLEnv     string
	Headers    map[string]string
	Timeout    time.Duration
	MaxBytes   int
	RequireAny []string
	FixedArgs  map[string]any
}

func NewHTTPTool(config HTTPToolConfig) model.Tool {
	return model.Tool{
		Type: "function",
		Function: model.ToolSpec{
			Name:        config.Name,
			Description: config.Description,
			Parameters:  config.Parameters,
		},
		Handler: newHTTPToolHandler(config),
	}
}

func newHTTPToolHandler(config HTTPToolConfig) model.ToolHandler {
	return func(ctx context.Context, args map[string]any) (string, error) {
		endpoint := resolveHTTPToolURL(config)
		if endpoint == "" {
			return "", fmt.Errorf("工具 %s 缺少 URL 配置", config.Name)
		}

		if err := validateHTTPToolArgs(config, args); err != nil {
			return "", err
		}

		args = mergeHTTPToolFixedArgs(args, config.FixedArgs)

		// 外部 API 的请求结构由 LLM tool arguments 决定；通用 adapter 只负责透传 JSON 和处理 HTTP 边界。
		body, err := json.Marshal(args)
		if err != nil {
			return "", err
		}

		responseBody, err := callHTTPTool(ctx, config, endpoint, body)
		if err != nil {
			return "", err
		}

		return limitHTTPToolResult(responseBody, config.maxBytes()), nil
	}
}

func mergeHTTPToolFixedArgs(args map[string]any, fixedArgs map[string]any) map[string]any {
	if len(fixedArgs) == 0 {
		return args
	}

	// 固定参数用于 MVP 阶段收敛外部 API 行为，例如第一版 RAG 搜索强制 top_k=5。
	merged := make(map[string]any, len(args)+len(fixedArgs))
	for key, value := range args {
		merged[key] = value
	}
	for key, value := range fixedArgs {
		merged[key] = value
	}
	return merged
}

func resolveHTTPToolURL(config HTTPToolConfig) string {
	if strings.TrimSpace(config.URL) != "" {
		return strings.TrimSpace(config.URL)
	}

	if strings.TrimSpace(config.URLEnv) == "" {
		return ""
	}

	return strings.TrimSpace(os.Getenv(config.URLEnv))
}

func validateHTTPToolArgs(config HTTPToolConfig, args map[string]any) error {
	for _, key := range config.RequireAny {
		value, ok := args[key]
		if !ok || isEmptyHTTPToolValue(value) {
			return fmt.Errorf("工具 %s 缺少参数: %s", config.Name, key)
		}
	}

	return nil
}

func isEmptyHTTPToolValue(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) == ""
}

func callHTTPTool(ctx context.Context, config HTTPToolConfig, endpoint string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, config.timeout())
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, config.method(), endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	for key, value := range config.Headers {
		request.Header.Set(key, value)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()

	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP tool 返回非 2xx 状态码: %d, body: %s", response.StatusCode, string(responseBody))
	}

	return responseBody, nil
}

func limitHTTPToolResult(body []byte, maxBytes int) string {
	if len(body) <= maxBytes {
		return string(body)
	}

	return string(body[:maxBytes]) + fmt.Sprintf("\n\n[HTTP tool 结果已截断，原始长度 %d bytes，仅返回前 %d bytes。]", len(body), maxBytes)
}

func (c HTTPToolConfig) method() string {
	if strings.TrimSpace(c.Method) == "" {
		return http.MethodPost
	}
	return strings.ToUpper(strings.TrimSpace(c.Method))
}

func (c HTTPToolConfig) timeout() time.Duration {
	if c.Timeout <= 0 {
		return defaultHTTPToolTimeout
	}
	return c.Timeout
}

func (c HTTPToolConfig) maxBytes() int {
	if c.MaxBytes <= 0 {
		return defaultHTTPToolMaxBytes
	}
	return c.MaxBytes
}
