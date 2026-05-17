package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"learn_agent/model"
	"learn_agent/process"
)

// LLMClient 复用 interview 那边的形态，独立定义避免 import cycle。
type LLMClient interface {
	Chat(ctx context.Context, messages []model.Message, tools []model.Tool) (model.Message, error)
}

// Pipeline 一次 ingest 的入口配置。
type Pipeline struct {
	LLM           LLMClient
	StateDir      string // knowledge/_state
	TreeDir       string // knowledge/tree
	Concurrency   int    // 并行 LLM 调用数（第一版默认 1，让 catalog 滚雪球）
	LLMTimeoutSec int    // 单次 LLM 调用超时秒数
	MaxRetries    int    // LLM 解析失败重试次数

	// SplitThreshold pool 行数 ≥ 此值且距上次 split 增长足够时触发 split。
	// 0 表示不自动 split（只 ingest）。
	SplitThreshold int

	// MaxSplitDepth 路径深度上限。"服务端技术/语言/Java" = 3 层；超此值不再继续 split。
	MaxSplitDepth int
}

// IngestResult 给上层报告统计。
type IngestResult struct {
	Processed int
	Skipped   int
	Failed    int
	Questions int      // 写入 pool 的题数
	FailedIDs []string // ingest 失败的 content_id
	Splits    []SplitResult
}

// extracted 是 LLM 单次调用对一条 content 抽取出的全部题。
type extracted struct {
	Question   string `json:"question"`
	TargetPath string `json:"target_path"` // 必须是 LeafBuckets() 之一，或者已存在的某个 path
}

// IngestRecords 处理一批 raw record。串行 / 并行视 Pipeline.Concurrency。
//
// 流程：
//  1. 已处理跳过
//  2. 切候选行
//  3. LLM 抽取 + 路由（单次调用同时拿 question 和 target_path）
//  4. 写 pool（{tree}/{target_path}/questions.jsonl 追加）
//  5. ingest 全部完成后，扫所有 pool，对超阈值的逐个 split（递归）
//  6. flush state
func (p *Pipeline) IngestRecords(ctx context.Context, state *State, records []RawRecord) (result *IngestResult, err error) {
	if p.Concurrency <= 0 {
		p.Concurrency = 1
	}
	if p.LLMTimeoutSec <= 0 {
		p.LLMTimeoutSec = 90
	}
	if p.MaxRetries <= 0 {
		p.MaxRetries = 3
	}
	if p.MaxSplitDepth <= 0 {
		p.MaxSplitDepth = 6
	}

	ctx, span := process.StartSpan(ctx, "workflow", "knowledge.ingest", map[string]any{
		"records":         len(records),
		"concurrency":     p.Concurrency,
		"split_threshold": p.SplitThreshold,
	})
	defer func() {
		attrs := map[string]any{}
		if result != nil {
			attrs["processed"] = result.Processed
			attrs["skipped"] = result.Skipped
			attrs["failed"] = result.Failed
			attrs["questions"] = result.Questions
			attrs["splits"] = len(result.Splits)
		}
		span.End(err, attrs)
	}()

	result = &IngestResult{}

	// 先 walk 一次拿初始 catalog（concurrency>1 时所有 worker 共享，省 IO）。
	// 串行模式（concurrency=1）每次刷新，让新 leaf 立刻被下一条看到。
	var initialPaths []PoolInfo
	if p.Concurrency > 1 {
		initialPaths, _ = WalkAllPaths(p.TreeDir)
	}

	sem := make(chan struct{}, p.Concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex // 保护 result + state.Flush 节流

	for _, rec := range records {
		if ctx.Err() != nil {
			break
		}
		if state.IsProcessed(rec.ContentID) {
			result.Skipped++
			process.Emit(ctx, "knowledge.ingest.record_skipped", map[string]any{
				"content_id": rec.ContentID,
				"reason":     "processed",
				"done":       result.Processed + result.Skipped + result.Failed,
				"total":      len(records),
			})
			continue
		}
		lines := SplitToCandidateLines(rec.ContentPreview)
		if len(lines) == 0 {
			state.MarkProcessed(rec.ContentID)
			result.Skipped++
			process.Emit(ctx, "knowledge.ingest.record_skipped", map[string]any{
				"content_id": rec.ContentID,
				"reason":     "no_candidate_lines",
				"done":       result.Processed + result.Skipped + result.Failed,
				"total":      len(records),
			})
			continue
		}

		wg.Add(1)
		sem <- struct{}{}
		go func(rec RawRecord, lines []string) {
			defer wg.Done()
			defer func() { <-sem }()

			paths := initialPaths
			if p.Concurrency == 1 {
				// 串行模式滚雪球：每条都拿最新 catalog
				paths, _ = WalkAllPaths(p.TreeDir)
			}

			recordCtx, recordSpan := process.StartSpan(ctx, "item", "knowledge.ingest.record", map[string]any{
				"content_id":      rec.ContentID,
				"title":           rec.Title,
				"candidate_lines": len(lines),
			})

			items, recErr := p.extractAndRoute(recordCtx, rec, lines, paths)

			mu.Lock()
			defer mu.Unlock()

			if recErr != nil {
				result.Failed++
				result.FailedIDs = append(result.FailedIDs, rec.ContentID)
				recordSpan.End(recErr, map[string]any{
					"status": "failed",
					"done":   result.Processed + result.Skipped + result.Failed,
					"total":  len(records),
				})
				return
			}

			bucket := map[string][]PoolItem{}
			for i, e := range items {
				path, ok := normalizeTargetPath(e.TargetPath)
				if !ok {
					path = "其他"
				}
				bucket[path] = append(bucket[path], PoolItem{
					QID:       MakeQID(rec.ContentID, i),
					Question:  e.Question,
					ContentID: rec.ContentID,
					Title:     rec.Title,
				})
			}
			for path, batch := range bucket {
				if err := AppendToPool(p.TreeDir, path, batch); err != nil {
					result.Failed++
					result.FailedIDs = append(result.FailedIDs, rec.ContentID)
					recordSpan.End(err, map[string]any{
						"status":    "failed",
						"questions": result.Questions,
						"done":      result.Processed + result.Skipped + result.Failed,
						"total":     len(records),
					})
					return
				}
				result.Questions += len(batch)
			}
			state.MarkProcessed(rec.ContentID)
			result.Processed++
			_ = state.Flush()
			recordSpan.End(nil, map[string]any{
				"status":    "processed",
				"questions": len(items),
				"done":      result.Processed + result.Skipped + result.Failed,
				"total":     len(records),
			})
		}(rec, lines)
	}
	wg.Wait()

	// 自动 split：扫所有 pool，对超阈值的递归切
	if p.SplitThreshold > 0 {
		splits, err := p.autoSplit(ctx)
		result.Splits = splits
		if err != nil {
			return result, err
		}
	}

	return result, nil
}

// extractAndRoute 对一条 content 调一次 LLM。
// 返回 [{question, target_path}]。
func (p *Pipeline) extractAndRoute(ctx context.Context, rec RawRecord, lines []string, paths []PoolInfo) (out []extracted, err error) {
	ctx, span := process.StartSpan(ctx, "llm", "knowledge.extract_route.llm", map[string]any{
		"content_id":      rec.ContentID,
		"candidate_lines": len(lines),
		"catalog_paths":   len(paths),
	})
	defer func() {
		span.End(err, map[string]any{"questions": len(out)})
	}()

	system := buildExtractSystem(paths)
	user := buildExtractUser(rec, lines)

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
		var out []extracted
		if perr := unmarshalJSONArray(msg.Content, &out); perr != nil {
			lastErr = fmt.Errorf("attempt %d 解析失败: %w (响应前 80 字: %q)", attempt, perr, capRunes(msg.Content, 80))
			continue
		}
		clean := make([]extracted, 0, len(out))
		for _, q := range out {
			q.Question = strings.TrimSpace(q.Question)
			q.TargetPath = strings.TrimSpace(q.TargetPath)
			if q.Question == "" {
				continue
			}
			clean = append(clean, q)
		}
		return clean, nil
	}
	return nil, fmt.Errorf("LLM 抽取失败 (尝试 %d 次): %w", p.MaxRetries, lastErr)
}

func buildExtractSystem(paths []PoolInfo) string {
	var sb strings.Builder
	sb.WriteString("你是后端面试题归类助手。任务：\n")
	sb.WriteString("从一段面经原文中抽出全部独立的【技术问题】或【知识点条目】，每条挂到一个目标路径。\n\n")

	sb.WriteString("【输出格式】严格 JSON 数组。第一字符必须是 [，最后一字符必须是 ]。无任何解释、无 Markdown 围栏。每个元素：\n")
	sb.WriteString(`{"question": "...", "target_path": "..."}`)
	sb.WriteString("\n\n")

	sb.WriteString("【字段含义】\n")
	sb.WriteString("- question: 改写为完整问句或知识点短语（如『MySQL 的 B+ 树为什么不用 B 树』），保留原信息，去口水。\n")
	sb.WriteString("- target_path: 必须从下面【可选路径】里精确选一个，字符不可改动。\n\n")

	sb.WriteString("【路由规则】\n")
	sb.WriteString("- 先看【当前已存在的具体路径】，如果题目命中某个更细 leaf，必须直接选那个 leaf。\n")
	sb.WriteString("- 不要为了省事挂到 Java、算法与数据结构、项目深挖这类父级；只有确实没有合适子路径时才挂父级兜底。\n")
	sb.WriteString("- split 是后续治理兜底，不是主路由。你现在能判断到子节点，就直接放到子节点。\n\n")

	if len(paths) > 0 {
		sb.WriteString("【当前已存在的具体路径（优先选择）】\n")
		for _, info := range routeCatalog(paths, 350) {
			fmt.Fprintf(&sb, "- %s （已有 %d 题）\n", info.Path, info.Count)
		}
		sb.WriteString("\n")
	}

	sb.WriteString("【锁定父路径（找不到合适具体路径时才用）】\n")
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

	sb.WriteString("\n【过滤规则】\n")
	sb.WriteString("- 只收技术问题、知识点、面试经验条目；纯抱怨/抒情/打招呼跳过。\n")
	sb.WriteString("- 一段原文里同主题多次提到的同一题去重，只输出一次。\n")
	sb.WriteString("- 路径选择参考每个路径后面括号里的含义；实在归不到任何路径，target_path 写『其他』。\n")
	return sb.String()
}

func routeCatalog(paths []PoolInfo, limit int) []PoolInfo {
	out := make([]PoolInfo, 0, len(paths))
	for _, info := range paths {
		if info.Path == "." || info.Path == "" {
			continue
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		di := pathDepth(out[i].Path)
		dj := pathDepth(out[j].Path)
		if di != dj {
			return di > dj
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Path < out[j].Path
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func buildExtractUser(rec RawRecord, lines []string) string {
	var sb strings.Builder
	sb.WriteString("【面经标题】")
	sb.WriteString(rec.Title)
	sb.WriteString("\n\n【候选行】（每行一条，可能含噪声）\n")
	for i, line := range lines {
		fmt.Fprintf(&sb, "%d. %s\n", i+1, line)
	}
	return sb.String()
}

// normalizeTargetPath 校验 LLM 给的 target_path 是不是在合法清单里。
// 接受：LeafBuckets 之一、或当前 tree 里已存在的任何路径（这里只校验 LeafBuckets，
// 已存在路径在外层重新 walk 后判定）。
//
// 注：这里只对 LeafBuckets 做硬校验，因为 LLM 也可能返回已 split 出的子路径，
// 那种情况我们走宽松：只要 path 字符串合法（有内容），就接受，相信 LLM 选择。
func normalizeTargetPath(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", false
	}
	// 防 path traversal
	if strings.Contains(p, "..") || strings.HasPrefix(p, "/") {
		return "", false
	}
	// 校验：要么命中 LeafBuckets，要么是合法相对路径（split 后子路径）
	if slices.Contains(LeafBuckets(), p) {
		return p, true
	}
	// 子路径：必须以 LeafBuckets 之一为前缀
	for _, parent := range LeafBuckets() {
		if strings.HasPrefix(p, parent+"/") {
			return p, true
		}
	}
	return "", false
}

// unmarshalJSONArray 容错解析 LLM 输出（剥代码围栏 + 找 [] 范围）。
func unmarshalJSONArray(text string, target any) error {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		text = strings.TrimPrefix(text, "```json")
		text = strings.TrimPrefix(text, "```")
		text = strings.TrimSuffix(text, "```")
		text = strings.TrimSpace(text)
	}
	if err := json.Unmarshal([]byte(text), target); err == nil {
		return nil
	}
	start := strings.Index(text, "[")
	end := strings.LastIndex(text, "]")
	if start < 0 || end < 0 || end < start {
		return fmt.Errorf("未找到 JSON 数组")
	}
	return json.Unmarshal([]byte(text[start:end+1]), target)
}

func capRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return string(r[:limit]) + "…"
}

// sanitizeFsName 给 split 出来的 leaf_name 用，去掉文件系统不安全字符。
func sanitizeFsName(s string) string {
	s = strings.TrimSpace(s)
	bad := `/\:*?"<>|`
	for _, c := range bad {
		s = strings.ReplaceAll(s, string(c), "_")
	}
	return s
}
