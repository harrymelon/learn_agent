package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const DefaultToolResultMaxBytes = 20 * 1024

type ToolRegistry struct {
	tools          map[string]Tool
	resultMaxBytes int
}

func NewToolRegistry(resultMaxBytes int) *ToolRegistry {
	if resultMaxBytes <= 0 {
		resultMaxBytes = DefaultToolResultMaxBytes
	}

	return &ToolRegistry{
		tools:          map[string]Tool{},
		resultMaxBytes: resultMaxBytes,
	}
}

func (r *ToolRegistry) Register(tool Tool) error {
	name := strings.TrimSpace(tool.Function.Name)
	if name == "" {
		return fmt.Errorf("工具名不能为空")
	}

	if tool.Handler == nil {
		return fmt.Errorf("工具 %s 缺少 Handler", name)
	}

	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("工具重复注册: %s", name)
	}

	r.tools[name] = tool
	return nil
}

func (r *ToolRegistry) ListForLLM() []Tool {
	tools := make([]Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		tools = append(tools, tool)
	}

	sort.Slice(tools, func(i, j int) bool {
		return tools[i].Function.Name < tools[j].Function.Name
	})

	return tools
}

func (r *ToolRegistry) Execute(ctx context.Context, call ToolCall) ToolExecution {
	tool, ok := r.tools[call.Function.Name]
	if !ok {
		return r.failed(call, fmt.Sprintf("工具不存在: %s", call.Function.Name))
	}

	args, failed := r.parseArgs(call)
	if failed != nil {
		return *failed
	}

	content, err := tool.Handler(ctx, args)
	if err != nil {
		return r.failed(call, fmt.Sprintf("工具执行失败: %v", err))
	}

	return r.success(call, content)
}

func (r *ToolRegistry) parseArgs(call ToolCall) (map[string]any, *ToolExecution) {
	args := map[string]any{}
	if strings.TrimSpace(call.Function.Arguments) == "" {
		return args, nil
	}

	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		execution := r.failed(call, fmt.Sprintf("工具参数解析失败: %v", err))
		return nil, &execution
	}

	return args, nil
}

func (r *ToolRegistry) failed(call ToolCall, message string) ToolExecution {
	return ToolExecution{
		ToolName:      call.Function.Name,
		Arguments:     call.Function.Arguments,
		Content:       message,
		LLMContent:    message,
		OriginalBytes: len([]byte(message)),
		Error:         message,
	}
}

func (r *ToolRegistry) success(call ToolCall, content string) ToolExecution {
	llmContent, truncated := r.limitForLLM(content)

	return ToolExecution{
		ToolName:      call.Function.Name,
		Arguments:     call.Function.Arguments,
		Content:       content,
		LLMContent:    llmContent,
		Truncated:     truncated,
		OriginalBytes: len([]byte(content)),
	}
}

func (r *ToolRegistry) limitForLLM(content string) (string, bool) {
	data := []byte(content)
	if len(data) <= r.resultMaxBytes {
		return content, false
	}

	prefix := string(data[:r.resultMaxBytes])
	return fmt.Sprintf(
		"%s\n\n[工具结果已截断，原始长度 %d bytes，仅返回前 %d bytes。完整结果保存在 session events 中。]",
		prefix,
		len(data),
		r.resultMaxBytes,
	), true
}
