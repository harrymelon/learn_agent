package knowledge

import (
	"context"
	"fmt"
	"strings"
	"time"

	"learn_agent/model"
	"learn_agent/process"
)

// RerouteResult 一次 reroute 的报告。
type RerouteResult struct {
	SourcePath  string         `json:"source_path"`
	InputCount  int            `json:"input_count"`
	MovedCount  int            `json:"moved_count"`
	StayedCount int            `json:"stayed_count"`
	Moves       map[string]int `json:"moves"` // target_path -> 题数
	Splits      []SplitResult  `json:"splits,omitempty"`
	Err         string         `json:"err,omitempty"`
}

// rerouteDecision LLM 输出的单题路由决策。
type rerouteDecision struct {
	QID        string `json:"qid"`
	TargetPath string `json:"target_path"`
}

// Reroute 把指定 source_path pool 里的题重新路由到当前 taxonomy。
//
// 流程：
//  1. 读 source pool
//  2. 喂给 LLM 当前 taxonomy + 已存在路径，要求每题给新 target_path
//  3. 把题搬到新 pool（如果 target == source 就保留原地）
//  4. 触发自动 split（reroute 完可能某 pool 涨过阈值）
func (p *Pipeline) Reroute(ctx context.Context, sourcePath string) (res RerouteResult, err error) {
	ctx, span := process.StartSpan(ctx, "workflow", "knowledge.reroute", map[string]any{
		"source_path": sourcePath,
	})
	defer func() {
		span.End(err, map[string]any{
			"input_count":  res.InputCount,
			"moved_count":  res.MovedCount,
			"stayed_count": res.StayedCount,
			"splits":       len(res.Splits),
		})
	}()

	res = RerouteResult{SourcePath: sourcePath, Moves: map[string]int{}}

	items, err := LoadPool(p.TreeDir, sourcePath)
	if err != nil {
		res.Err = err.Error()
		return res, err
	}
	res.InputCount = len(items)
	if len(items) == 0 {
		return res, nil
	}

	// 收集当前所有路径作为路由 LLM 的 hint
	paths, _ := WalkAllPaths(p.TreeDir)

	decisions, err := p.callRerouteLLM(ctx, items, paths)
	if err != nil {
		res.Err = err.Error()
		return res, err
	}

	// 索引：qid -> new target
	newTarget := map[string]string{}
	for _, d := range decisions {
		path, ok := normalizeTargetPath(strings.TrimSpace(d.TargetPath))
		if !ok {
			continue
		}
		newTarget[d.QID] = path
	}

	// 分桶：按目标 path 分类
	bucket := map[string][]PoolItem{}
	var stayed []PoolItem
	for _, it := range items {
		target, ok := newTarget[it.QID]
		if !ok || target == sourcePath {
			stayed = append(stayed, it)
			continue
		}
		bucket[target] = append(bucket[target], it)
	}

	// 写新 pool
	for target, batch := range bucket {
		if err := AppendToPool(p.TreeDir, target, batch); err != nil {
			res.Err = fmt.Sprintf("append %s 失败: %v", target, err)
			return res, err
		}
		res.Moves[target] = len(batch)
		res.MovedCount += len(batch)
	}

	// 回写源 pool（只剩 stayed）
	if err := WritePool(p.TreeDir, sourcePath, stayed); err != nil {
		res.Err = fmt.Sprintf("回写源 pool 失败: %v", err)
		return res, err
	}
	res.StayedCount = len(stayed)

	// 触发 auto split（如果 reroute 把某 pool 推过阈值）
	if p.SplitThreshold > 0 {
		splits, _ := p.autoSplit(ctx)
		res.Splits = splits
	}

	return res, nil
}

func (p *Pipeline) callRerouteLLM(ctx context.Context, items []PoolItem, paths []PoolInfo) (decisions []rerouteDecision, err error) {
	ctx, span := process.StartSpan(ctx, "llm", "knowledge.reroute.llm", map[string]any{
		"items":         len(items),
		"catalog_paths": len(paths),
	})
	defer func() {
		span.End(err, map[string]any{"decisions": len(decisions)})
	}()

	system := buildRerouteSystem(paths)
	user := buildRerouteUser(items)

	messages := []model.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}

	var lastErr error
	for attempt := 1; attempt <= p.MaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		callCtx, cancel := context.WithTimeout(ctx, time.Duration(p.LLMTimeoutSec)*time.Second)
		msg, err := p.LLM.Chat(callCtx, messages, nil)
		cancel()
		if err != nil {
			lastErr = fmt.Errorf("attempt %d LLM 调用失败: %w", attempt, err)
			continue
		}
		var out []rerouteDecision
		if perr := unmarshalJSONArray(msg.Content, &out); perr != nil {
			lastErr = fmt.Errorf("attempt %d 解析失败: %w (响应前 80 字: %q)", attempt, perr, capRunes(msg.Content, 80))
			continue
		}
		return out, nil
	}
	return nil, fmt.Errorf("reroute LLM 调用失败 (尝试 %d 次): %w", p.MaxRetries, lastErr)
}

func buildRerouteSystem(paths []PoolInfo) string {
	var sb strings.Builder
	sb.WriteString("你是后端面试题归类助手。任务：给一批题目重新分配 target_path（之前路由可能不准）。\n\n")

	sb.WriteString("【输出格式】严格 JSON 数组。第一字符必须是 [，最后一字符必须是 ]。无任何解释、无 Markdown 围栏。每个元素：\n")
	sb.WriteString(`{"qid": "q-...", "target_path": "..."}`)
	sb.WriteString("\n\n")

	sb.WriteString("【规则】\n")
	sb.WriteString("- target_path 必须从下面【可选路径】里精确选一个，字符不可改动。\n")
	sb.WriteString("- 优先选已存在的具体路径；找不到合适具体路径才挂锁定父路径。\n")
	sb.WriteString("- 路径选择参考每个路径后面括号里的含义；实在归不到任何路径，target_path 写『其他』。\n\n")

	sb.WriteString("【可选路径 = 锁定父路径 + 已存在的具体路径】\n")
	sb.WriteString("锁定父路径：\n")
	for _, p := range LeafBuckets() {
		hint := HintForPath(p)
		sb.WriteString("- ")
		sb.WriteString(p)
		if hint != "" {
			sb.WriteString("：")
			sb.WriteString(hint)
		}
		sb.WriteString("\n")
	}

	if len(paths) > 0 {
		sb.WriteString("\n已存在的具体路径：\n")
		limit := min(len(paths), 200)
		for _, info := range paths[:limit] {
			fmt.Fprintf(&sb, "- %s （已有 %d 题）\n", info.Path, info.Count)
		}
	}

	return sb.String()
}

func buildRerouteUser(items []PoolItem) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "【待重路由的题】共 %d 题：\n", len(items))
	for _, it := range items {
		fmt.Fprintf(&sb, "- %s: %s\n", it.QID, it.Question)
	}
	return sb.String()
}
