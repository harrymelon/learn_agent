package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"learn_agent/model"
)

const DefaultToolResultMaxBytes = 20 * 1024

type ToolRegistry struct {
	tools          map[string]model.Tool
	resultMaxBytes int
}

func NewToolRegistry(resultMaxBytes int) *ToolRegistry {
	if resultMaxBytes <= 0 {
		resultMaxBytes = DefaultToolResultMaxBytes
	}

	return &ToolRegistry{
		tools:          map[string]model.Tool{},
		resultMaxBytes: resultMaxBytes,
	}
}

func (r *ToolRegistry) Register(tool model.Tool) error {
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

func (r *ToolRegistry) ListForLLM() []model.Tool {
	tools := make([]model.Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		tools = append(tools, tool)
	}

	sort.Slice(tools, func(i, j int) bool {
		return tools[i].Function.Name < tools[j].Function.Name
	})

	return tools
}

func (r *ToolRegistry) Execute(ctx context.Context, call model.ToolCall) model.ToolExecution {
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

	return r.success(call, content, tool)
}

func (r *ToolRegistry) parseArgs(call model.ToolCall) (map[string]any, *model.ToolExecution) {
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

func (r *ToolRegistry) failed(call model.ToolCall, message string) model.ToolExecution {
	return model.ToolExecution{
		ToolName:      call.Function.Name,
		Arguments:     call.Function.Arguments,
		Content:       message,
		LLMContent:    message,
		OriginalBytes: len([]byte(message)),
		Error:         message,
	}
}

func (r *ToolRegistry) success(call model.ToolCall, content string, tool model.Tool) model.ToolExecution {
	llmContent, truncated := r.limitForLLM(content, tool.LLMResultMaxBytes)

	return model.ToolExecution{
		ToolName:      call.Function.Name,
		Arguments:     call.Function.Arguments,
		Content:       content,
		LLMContent:    llmContent,
		Truncated:     truncated,
		OriginalBytes: len([]byte(content)),
	}
}

// limitForLLM 决定回填给 LLM 的工具结果上限。
// override > 0 时按工具自报值；否则回退到 registry 的默认值。
// registry 的默认是兜底，不应反过来压住工具自己声明的更大上限。
func (r *ToolRegistry) limitForLLM(content string, override int) (string, bool) {
	maxBytes := r.resultMaxBytes
	if override > 0 {
		maxBytes = override
	}

	data := []byte(content)
	if len(data) <= maxBytes {
		return content, false
	}

	prefix := string(data[:maxBytes])
	return fmt.Sprintf(
		"%s\n\n[工具结果已截断，原始长度 %d bytes，仅返回前 %d bytes。完整结果保存在 session events 中。]",
		prefix,
		len(data),
		maxBytes,
	), true
}
