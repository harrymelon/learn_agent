package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"learn_agent/job"
	"learn_agent/model"
)

func Tools(manager *job.Manager) []model.Tool {
	return []model.Tool{
		newGetJobStatusTool(manager),
		newCancelJobTool(manager),
	}
}

func newGetJobStatusTool(manager *job.Manager) model.Tool {
	return model.Tool{
		Type: "function",
		Function: model.ToolSpec{
			Name:        "get_job_status",
			Description: "查询异步 job 的当前状态和完成结果。用户询问后台任务结果、进度或文件路径时使用。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"job_id": map[string]any{
						"type":        "string",
						"description": "start_*_job 返回的 job_id。",
					},
				},
				"required":             []string{"job_id"},
				"additionalProperties": false,
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			_ = ctx
			if manager == nil {
				return "", fmt.Errorf("job manager 未配置")
			}
			jobID := strings.TrimSpace(asString(args, "job_id"))
			if jobID == "" {
				return "", fmt.Errorf("缺少参数: job_id")
			}
			current, ok := manager.Get(jobID)
			if !ok {
				return "", fmt.Errorf("job 不存在: %s", jobID)
			}
			data, _ := json.MarshalIndent(current, "", "  ")
			return string(data), nil
		},
	}
}

func newCancelJobTool(manager *job.Manager) model.Tool {
	return model.Tool{
		Type: "function",
		Function: model.ToolSpec{
			Name:        "cancel_job",
			Description: "取消正在运行的异步 job。用户明确要求取消后台任务时使用。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"job_id": map[string]any{
						"type":        "string",
						"description": "要取消的 job_id。",
					},
				},
				"required":             []string{"job_id"},
				"additionalProperties": false,
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			_ = ctx
			if manager == nil {
				return "", fmt.Errorf("job manager 未配置")
			}
			jobID := strings.TrimSpace(asString(args, "job_id"))
			if jobID == "" {
				return "", fmt.Errorf("缺少参数: job_id")
			}
			ok := manager.Cancel(jobID)
			out := map[string]any{
				"job_id":   jobID,
				"canceled": ok,
			}
			data, _ := json.MarshalIndent(out, "", "  ")
			return string(data), nil
		},
	}
}

func asString(args map[string]any, key string) string {
	if v, ok := args[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}
