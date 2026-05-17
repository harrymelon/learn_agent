package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"learn_agent/model"
	"learn_agent/process"
)

// Tools 把 knowledge 包内的能力暴露给 agent。
//
// 注册三件：
//   - knowledge_tree：打印目录架构 + 题数
//   - knowledge_ingest：从 raw jsonl 拉新批入 ledger（自带 split）
//   - knowledge_reroute：把指定 pool 重新路由到当前 taxonomy
//
// llm 用于 ingest/reroute 的 LLM 抽取与 split。treeDir/stateDir 是固定路径，
// agent 调用时不需要传，避免 LLM 误传错路径。
func Tools(llm LLMClient, treeDir, stateDir string) []model.Tool {
	return []model.Tool{
		{
			Type: "function",
			Function: model.ToolSpec{
				Name:        "knowledge_tree",
				Description: "打印 knowledge 仓当前完整目录结构 + 每个节点的题数。无参数。",
				Parameters: map[string]any{
					"type":                 "object",
					"properties":           map[string]any{},
					"additionalProperties": false,
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (string, error) {
				return RenderTree(treeDir)
			},
		},
		{
			Type: "function",
			Function: model.ToolSpec{
				Name: "knowledge_ingest",
				Description: "从 raw jsonl 增量 ingest 一批面经数据到 knowledge ledger。" +
					"已处理过的 content_id 自动跳过；超阈值的 pool 自动 LLM 分组 split。" +
					"建议 limit 控制在 50-200，concurrency 1-4。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"input": map[string]any{
							"type":        "string",
							"description": "raw jsonl 路径，默认 data/list_data_full.jsonl",
						},
						"limit": map[string]any{
							"type":        "integer",
							"description": "处理前 N 条 raw record（含已处理的，会被跳过），0 表示全量。建议先 50。",
						},
						"concurrency": map[string]any{
							"type":        "integer",
							"description": "并行 LLM 调用数，1-8，默认 4。",
						},
						"split_threshold": map[string]any{
							"type":        "integer",
							"description": "pool 题数 ≥ 此值触发 split，默认 30。",
						},
					},
					"additionalProperties": false,
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (string, error) {
				input := asStringDefault(args, "input", "data/list_data_full.jsonl")
				limit := asIntDefault(args, "limit", 50)
				concurrency := asIntDefault(args, "concurrency", 4)
				threshold := asIntDefault(args, "split_threshold", 30)

				records, err := ReadRawJSONL(input)
				if err != nil {
					return "", err
				}
				if limit > 0 && limit < len(records) {
					records = records[:limit]
				}

				state, err := NewState(stateDir)
				if err != nil {
					return "", err
				}

				pipeline := &Pipeline{
					LLM:            llm,
					StateDir:       stateDir,
					TreeDir:        treeDir,
					Concurrency:    concurrency,
					LLMTimeoutSec:  90,
					MaxRetries:     3,
					SplitThreshold: threshold,
					MaxSplitDepth:  6,
				}

				runCtx, cancel := context.WithTimeout(ctx, 2*time.Hour)
				defer cancel()
				localSink, err := process.NewLocalSink("")
				if err != nil {
					return "", err
				}
				runCtx, run := process.StartRun(runCtx, process.RunConfig{
					Workflow:   "knowledge.ingest",
					Entrypoint: "agent_tool",
					Attrs: map[string]any{
						"input":           input,
						"records":         len(records),
						"limit":           limit,
						"concurrency":     concurrency,
						"split_threshold": threshold,
					},
					Sinks: []process.Sink{localSink},
				})

				start := time.Now()
				res, err := pipeline.IngestRecords(runCtx, state, records)
				if res == nil {
					res = &IngestResult{}
				}
				run.End(err, map[string]any{
					"processed": res.Processed,
					"skipped":   res.Skipped,
					"failed":    res.Failed,
					"questions": res.Questions,
					"splits":    len(res.Splits),
				})
				blob, _ := json.MarshalIndent(map[string]any{
					"input":          input,
					"records_in_run": len(records),
					"processed":      res.Processed,
					"skipped":        res.Skipped,
					"failed":         res.Failed,
					"questions":      res.Questions,
					"failed_ids":     res.FailedIDs,
					"splits":         res.Splits,
					"process_run_id": run.ID(),
					"process_path":   localSink.Path(run.ID()),
					"elapsed_sec":    time.Since(start).Seconds(),
				}, "", "  ")
				return string(blob), err
			},
		},
		{
			Type: "function",
			Function: model.ToolSpec{
				Name:        "knowledge_split",
				Description: "扫所有 pool，对超阈值的递归 LLM 分组 split。用于：上次 ingest 因超时漏拆 / 单独触发拆分。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"split_threshold": map[string]any{
							"type":        "integer",
							"description": "pool 题数 ≥ 此值触发 split，默认 30",
						},
					},
					"additionalProperties": false,
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (string, error) {
				threshold := asIntDefault(args, "split_threshold", 30)
				pipeline := &Pipeline{
					LLM:            llm,
					StateDir:       stateDir,
					TreeDir:        treeDir,
					LLMTimeoutSec:  90,
					MaxRetries:     3,
					SplitThreshold: threshold,
					MaxSplitDepth:  6,
				}
				localSink, err := process.NewLocalSink("")
				if err != nil {
					return "", err
				}
				runCtx, run := process.StartRun(ctx, process.RunConfig{
					Workflow:   "knowledge.split",
					Entrypoint: "agent_tool",
					Attrs: map[string]any{
						"split_threshold": threshold,
					},
					Sinks: []process.Sink{localSink},
				})
				splits, err := pipeline.AutoSplit(runCtx)
				run.End(err, map[string]any{"splits": len(splits)})
				blob, _ := json.MarshalIndent(map[string]any{
					"splits":         splits,
					"n_splits":       len(splits),
					"process_run_id": run.ID(),
					"process_path":   localSink.Path(run.ID()),
				}, "", "  ")
				return string(blob), err
			},
		},
		{
			Type: "function",
			Function: model.ToolSpec{
				Name: "knowledge_reroute",
				Description: "把指定 pool 路径里的题重新路由到当前 taxonomy。" +
					"用于：taxonomy 改了之后修旧路由 / 某个 leaf 装错了内容。" +
					"reroute 后会自动触发 split。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"source_path": map[string]any{
							"type":        "string",
							"description": "要 reroute 的 pool 路径，例如『其他』或『服务端技术/系统设计/Elasticsearch原理与优化』。先调 knowledge_tree 看现有路径。",
						},
						"split_threshold": map[string]any{
							"type":        "integer",
							"description": "reroute 后自动 split 的阈值，默认 30，0 表示不 split。",
						},
					},
					"required":             []string{"source_path"},
					"additionalProperties": false,
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (string, error) {
				source := strings.TrimSpace(asStringDefault(args, "source_path", ""))
				if source == "" {
					return "", fmt.Errorf("source_path 不能为空")
				}
				threshold := asIntDefault(args, "split_threshold", 30)

				pipeline := &Pipeline{
					LLM:            llm,
					StateDir:       stateDir,
					TreeDir:        treeDir,
					LLMTimeoutSec:  90,
					MaxRetries:     3,
					SplitThreshold: threshold,
					MaxSplitDepth:  6,
				}

				runCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
				defer cancel()

				localSink, err := process.NewLocalSink("")
				if err != nil {
					return "", err
				}
				runCtx, run := process.StartRun(runCtx, process.RunConfig{
					Workflow:   "knowledge.reroute",
					Entrypoint: "agent_tool",
					Attrs: map[string]any{
						"source_path":     source,
						"split_threshold": threshold,
					},
					Sinks: []process.Sink{localSink},
				})
				res, err := pipeline.Reroute(runCtx, source)
				run.End(err, map[string]any{
					"moved":  res.MovedCount,
					"stayed": res.StayedCount,
					"splits": len(res.Splits),
				})
				blob, _ := json.MarshalIndent(res, "", "  ")
				var payload map[string]any
				_ = json.Unmarshal(blob, &payload)
				payload["process_run_id"] = run.ID()
				payload["process_path"] = localSink.Path(run.ID())
				out, _ := json.MarshalIndent(payload, "", "  ")
				return string(out), err
			},
		},
	}
}

func asStringDefault(args map[string]any, key, def string) string {
	if v, ok := args[key].(string); ok && v != "" {
		return v
	}
	return def
}

func asIntDefault(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return def
}
