package knowledge

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"learn_agent/model"
)

// SplitResult 一次 split 的报告。
type SplitResult struct {
	Path        string   `json:"path"`
	InputCount  int      `json:"input_count"`
	GroupCount  int      `json:"group_count"`
	MovedCount  int      `json:"moved_count"`   // 被分到子目录的题数
	RemainCount int      `json:"remain_count"`  // 留在父 pool 的题数（兜底未归组）
	NewPaths    []string `json:"new_paths"`     // 本次新建的子路径
	Err         string   `json:"err,omitempty"` // 失败原因（不致命，单条 split 失败不影响其他）
}

// llmSplitGroup LLM 输出的分组结果。
type llmSplitGroup struct {
	LeafName string   `json:"leaf_name"`
	QIDs     []string `json:"qids"`
}

// AutoSplit 扫所有 pool，对超阈值的递归 split。
// 每次 split 完后再 walk 一次，捕获新生成的子 pool（可能也超阈值）。
//
// 公开版本：CLI 和 agent tool 都直接调它，不依赖 ingest 流程。
func (p *Pipeline) AutoSplit(ctx context.Context) ([]SplitResult, error) {
	return p.autoSplit(ctx)
}

func (p *Pipeline) autoSplit(ctx context.Context) ([]SplitResult, error) {
	var all []SplitResult
	visited := map[string]struct{}{}

	for range 10 {
		paths, err := WalkAllPaths(p.TreeDir)
		if err != nil {
			return all, err
		}
		// 找本轮要 split 的：超阈值（深层放宽）+ 没访问过 + 深度未到上限
		var todo []PoolInfo
		for _, info := range paths {
			if info.Count < thresholdForDepth(p.SplitThreshold, pathDepth(info.Path)) {
				continue
			}
			if _, ok := visited[info.Path]; ok {
				continue
			}
			if pathDepth(info.Path) >= p.MaxSplitDepth {
				continue
			}
			todo = append(todo, info)
		}
		if len(todo) == 0 {
			break
		}
		for _, info := range todo {
			visited[info.Path] = struct{}{}
			res := p.splitOne(ctx, info.Path)
			all = append(all, res)
		}
	}
	return all, nil
}

// splitOne 对单个 pool 路径执行 split：
//  1. 读 pool 全量
//  2. 调 LLM：把 qids 分成 N 组，每组起 leaf_name
//  3. 校验 + 执行：建子目录，写子 pool；父 pool 保留未归组的题（兜底）
func (p *Pipeline) splitOne(ctx context.Context, parentPath string) SplitResult {
	res := SplitResult{Path: parentPath}

	items, err := LoadPool(p.TreeDir, parentPath)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	res.InputCount = len(items)
	if len(items) == 0 {
		return res
	}

	groups, err := p.callSplitLLM(ctx, parentPath, items)
	if err != nil {
		res.Err = err.Error()
		return res
	}

	// 收集已归组的 qids
	moved := map[string]struct{}{}
	itemByQID := map[string]PoolItem{}
	for _, it := range items {
		itemByQID[it.QID] = it
	}

	for _, g := range groups {
		leaf := sanitizeFsName(g.LeafName)
		if leaf == "" || len(g.QIDs) == 0 {
			continue
		}
		var batch []PoolItem
		for _, qid := range g.QIDs {
			if it, ok := itemByQID[qid]; ok {
				if _, dup := moved[qid]; !dup {
					batch = append(batch, it)
					moved[qid] = struct{}{}
				}
			}
		}
		if len(batch) == 0 {
			continue
		}
		childPath := parentPath + "/" + leaf
		if err := AppendToPool(p.TreeDir, childPath, batch); err != nil {
			res.Err = fmt.Sprintf("写子 pool %s 失败: %v", childPath, err)
			return res
		}
		res.NewPaths = append(res.NewPaths, childPath)
		res.MovedCount += len(batch)
	}
	res.GroupCount = len(res.NewPaths)

	// 父 pool 保留未归组的题（兜底）
	var remain []PoolItem
	for _, it := range items {
		if _, ok := moved[it.QID]; !ok {
			remain = append(remain, it)
		}
	}
	if err := WritePool(p.TreeDir, parentPath, remain); err != nil {
		res.Err = fmt.Sprintf("回写父 pool 失败: %v", err)
		return res
	}
	res.RemainCount = len(remain)
	return res
}

// callSplitLLM 喂全部 qids + question 给 LLM，要求分组。
//
// split 单次调用比 ingest 慢得多：input 包含整个 pool 的 qid+question（可能 100+ 题，
// 数千 token），output 包含完整分组结果。所以 split 单独用 240s timeout，不复用
// ingest 的 LLMTimeoutSec（一般 90s）。
func (p *Pipeline) callSplitLLM(ctx context.Context, parentPath string, items []PoolItem) ([]llmSplitGroup, error) {
	system := buildSplitSystem(parentPath)
	user := buildSplitUser(items)

	messages := []model.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}

	splitTimeout := 240 * time.Second
	if p.LLMTimeoutSec > 240 {
		splitTimeout = time.Duration(p.LLMTimeoutSec) * time.Second
	}

	var lastErr error
	for attempt := 1; attempt <= p.MaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		callCtx, cancel := context.WithTimeout(ctx, splitTimeout)
		msg, err := p.LLM.Chat(callCtx, messages, nil)
		cancel()
		if err != nil {
			lastErr = fmt.Errorf("attempt %d LLM 调用失败: %w", attempt, err)
			continue
		}
		var groups []llmSplitGroup
		if perr := unmarshalJSONArray(msg.Content, &groups); perr != nil {
			lastErr = fmt.Errorf("attempt %d 解析失败: %w (响应前 80 字: %q)", attempt, perr, capRunes(msg.Content, 80))
			continue
		}
		return groups, nil
	}
	return nil, fmt.Errorf("split LLM 调用失败 (尝试 %d 次): %w", p.MaxRetries, lastErr)
}

func buildSplitSystem(parentPath string) string {
	var sb strings.Builder
	sb.WriteString("你是后端面试题归类助手。任务：把下面这一批同主题的题目分组，每组起一个具体的子标题（leaf_name）。\n\n")

	sb.WriteString("【上下文】这些题都属于路径：")
	sb.WriteString(parentPath)
	if hint := HintForPath(parentPath); hint != "" {
		sb.WriteString("（")
		sb.WriteString(hint)
		sb.WriteString("）")
	}
	sb.WriteString("\n\n")

	sb.WriteString("【输出格式】严格 JSON 数组。第一字符必须是 [，最后一字符必须是 ]。无任何解释、无 Markdown 围栏。每个元素：\n")
	sb.WriteString(`{"leaf_name": "...", "qids": ["q-...", "q-..."]}`)
	sb.WriteString("\n\n")

	sb.WriteString("【分组规则】\n")
	sb.WriteString("- 每组目标 5-25 题。宁少分组（粗粒度合一起）也别每题一组。\n")
	sb.WriteString("- leaf_name：朴素具体的知识点名（如『B+树原理』『索引失效场景』『主从复制』），不要营销词，不要太宽（『MySQL 杂项』）也不要太窄（『B+树高度计算』这种单题除非真的孤立）。\n")
	sb.WriteString("- 同一个 qid 不要出现在多组。\n")
	sb.WriteString("- 如果某些 qid 你拿不准归哪组，不要硬塞，省略它，代码会留在父 pool 兜底。\n")
	sb.WriteString("- 至少分 2 组（否则不需要 split），最多分 12 组。\n")
	return sb.String()
}

func buildSplitUser(items []PoolItem) string {
	var sb strings.Builder
	sb.WriteString("【题目清单】共 ")
	fmt.Fprintf(&sb, "%d 题：\n", len(items))
	for _, it := range items {
		fmt.Fprintf(&sb, "- %s: %s\n", it.QID, it.Question)
	}
	return sb.String()
}

func pathDepth(p string) int {
	if p == "" {
		return 0
	}
	return strings.Count(p, "/") + 1
}

// thresholdForDepth 深层放宽：浅层（锁定 + 一次 split）保持 base，
// 越深题量得越多才值得再拆。公式：base + max(0, depth-4) * 25。
//
//	depth 1-4: base
//	depth 5:   base + 25
//	depth 6:   base + 50
//
// 设计意图：深层 leaf 已经很专题，再硬拆未必能拆出有意义的子分组。
func thresholdForDepth(base, depth int) int {
	bonus := depth - 4
	if bonus <= 0 {
		return base
	}
	return base + bonus*25
}

// pathBaseName 路径最后一段（用于命名 split 后的 leaf 时避重）
func pathBaseName(p string) string {
	return path.Base(p)
}
