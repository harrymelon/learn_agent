package interview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"learn_agent/job"
	"learn_agent/model"
)

// ---------------- timing ----------------

// 给 LLM 与 RAG 调用挂秒表。每次调用的 duration 通过 reporter 实时打到事件流，
// 同时累积到 timer 内部，workflow 结束写进 result.timing，便于复盘。
type timingRecord struct {
	Label      string `json:"label"`
	Stage      string `json:"stage,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	OK         bool   `json:"ok"`
	Err        string `json:"err,omitempty"`
}

type workflowTimer struct {
	mu       sync.Mutex
	started  time.Time
	stages   map[string]int64
	records  []timingRecord
	reporter job.Reporter
}

func newWorkflowTimer(reporter job.Reporter) *workflowTimer {
	return &workflowTimer{
		started:  time.Now(),
		stages:   map[string]int64{},
		reporter: reporter,
	}
}

func (t *workflowTimer) record(stage, label string, duration time.Duration, err error) {
	if t == nil {
		return
	}
	ms := duration.Milliseconds()
	rec := timingRecord{Label: label, Stage: stage, DurationMs: ms, OK: err == nil}
	if err != nil {
		rec.Err = err.Error()
	}
	t.mu.Lock()
	t.stages[stage] += ms
	t.records = append(t.records, rec)
	t.mu.Unlock()
	if t.reporter != nil {
		data := map[string]any{"label": label, "duration_ms": ms, "ok": err == nil}
		if err != nil {
			data["err"] = err.Error()
		}
		t.reporter.Progress(stage, fmt.Sprintf("%s 耗时 %dms", label, ms), data)
	}
}

func (t *workflowTimer) summary() map[string]any {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	stages := make(map[string]int64, len(t.stages))
	for k, v := range t.stages {
		stages[k] = v
	}
	calls := make([]timingRecord, len(t.records))
	copy(calls, t.records)
	return map[string]any{
		"total_ms":   time.Since(t.started).Milliseconds(),
		"stages_ms":  stages,
		"calls":      calls,
		"n_calls":    len(calls),
	}
}

// timed 包住一段 fn，结束记录 (stage, label, duration)。
func timed[T any](timer *workflowTimer, stage, label string, fn func() (T, error)) (T, error) {
	start := time.Now()
	result, err := fn()
	timer.record(stage, label, time.Since(start), err)
	return result, err
}

// 面经题集生成走 two-pass：
//   - fetch_interview_notes：调 RAG → 按 doc_id 去重 → 行切清洗 → 写 raw JSON → 返回 section_index 给 LLM。
//   - assemble_interview_notes：吃 LLM 给的目录与引言，套模板写最终 MD 文件。
//
// LLM 全程不接触全部题目正文，只看 section_index 摘要，避免大输出 token 时长导致超时。

// 真正固定的常量（非调参，不需要 Tuning）。
// 业务可调参数都在 tuning.go::Tuning。
const (
	interviewRAGURL         = "http://127.0.0.1:18080/search"
	interviewRAGTimeout     = 30 * time.Second
	interviewSampleSize     = 3
	interviewLLMResultBytes = 64 * 1024
	interviewOutputDir      = "data"
)

// ---------------- tool 注册 ----------------

type LLMClient interface {
	Chat(ctx context.Context, messages []model.Message, tools []model.Tool) (model.Message, error)
	ModelName() string
	Endpoint() string
}

func Tools() []model.Tool {
	return []model.Tool{
		NewFetchInterviewNotesTool(),
		NewAssembleInterviewNotesTool(),
	}
}

func NewStartInterviewNotesJobTool(manager *job.Manager, llm LLMClient) model.Tool {
	return model.Tool{
		Type: "function",
		Function: model.ToolSpec{
			Name:        "start_interview_notes_job",
			Description: "异步生成面经/面试题集 Markdown。适合题目很多、groupings 很长、可能超过单轮 Agent MaxSteps 的长任务。工具立即返回 job_id，后台 workflow 负责多轮检索、判断是否继续搜索、批量分类、渲染 MD。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"topic": map[string]any{
						"type":        "string",
						"description": "用户主题，例如 Agent、Java 并发、RAG。",
					},
					"query": map[string]any{
						"type":        "string",
						"description": "完整语义检索串。",
					},
					"keywords": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "初始关键词，3-8 个核心词。",
					},
					"top_k": map[string]any{
						"type":        "number",
						"description": "每轮 RAG 返回 chunk 数，默认 20。",
					},
				},
				"required":             []string{"topic", "query"},
				"additionalProperties": false,
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			if manager == nil {
				return "", fmt.Errorf("job manager 未配置")
			}
			if llm == nil {
				return "", fmt.Errorf("workflow LLM 未配置")
			}
			tuning := DefaultTuning()
			spec := interviewNotesWorkflowSpec{
				Topic:    strings.TrimSpace(asString(args, "topic")),
				Query:    strings.TrimSpace(asString(args, "query")),
				Keywords: asStringSlice(args, "keywords"),
				TopK:     asInt(args, "top_k", tuning.DefaultTopK),
			}
			if spec.Topic == "" {
				return "", fmt.Errorf("缺少参数: topic")
			}
			if spec.Query == "" {
				return "", fmt.Errorf("缺少参数: query")
			}

			started := manager.Start(context.Background(), "interview_notes", func(jobCtx context.Context, reporter job.Reporter) (map[string]any, error) {
				return runInterviewNotesWorkflow(jobCtx, reporter, llm, spec, tuning)
			})
			out := map[string]any{
				"job_id":         started.ID,
				"status":         started.Status,
				"type":           started.Type,
				"next_step_hint": "任务已在后台执行。CLI 会打印进度；HTTP 可通过 jobs API 查看状态和结果。",
			}
			data, _ := json.MarshalIndent(out, "", "  ")
			return string(data), nil
		},
	}
}

func NewFetchInterviewNotesTool() model.Tool {
	return model.Tool{
		Type: "function",
		Function: model.ToolSpec{
			Name:        "fetch_interview_notes",
			Description: "迭代检索面经知识库。第一轮 fetch（不传 previous_raw_path）建立基线，返回完整 questions 列表 + candidate_keywords。后续轮次必须传 previous_raw_path 复用同一份 raw，仅返回 new_questions（增量）+ 当轮 candidate_keywords。LLM 每轮判断哪些 candidate_keywords 仍在用户原意范围内，决定是否再来一轮。代码硬上限 3 轮。收敛后调用 assemble_interview_notes。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"topic": map[string]any{
						"type":        "string",
						"description": "用户原始诉求中的主题，进最终 MD 顶部标题，例如 \"Java HashMap 与并发\"。每一轮 fetch 必须传同一个 topic。",
					},
					"query": map[string]any{
						"type":        "string",
						"description": "完整语义检索串。每轮可以微调，但应仍围绕 topic。",
					},
					"keywords": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "本轮使用的 keyword 列表。第一轮 3-8 个核心词；后续轮加上判定为相关的 candidate_keywords。",
					},
					"top_k": map[string]any{
						"type":        "number",
						"description": "RAG 返回 chunk 数，默认 20。",
					},
					"previous_raw_path": map[string]any{
						"type":        "string",
						"description": "（仅迭代时填）上一轮 fetch 返回的 raw_path。传入则把本轮新 chunks 增量合并进同一份 raw；不传则视为全新主题，新建 raw 文件。",
					},
				},
				"required":             []string{"topic", "query"},
				"additionalProperties": false,
			},
		},
		Handler:           fetchInterviewNotesHandler,
		LLMResultMaxBytes: interviewLLMResultBytes,
	}
}

func NewAssembleInterviewNotesTool() model.Tool {
	return model.Tool{
		Type: "function",
		Function: model.ToolSpec{
			Name:        "assemble_interview_notes",
			Description: "把 fetch_interview_notes 写出的 raw JSON 按 LLM 提供的目录结构组装成两个 MD 文件：主文档（包含分组）和『其它』文档（未被任何分组引用的题）。LLM 提供 intro（开篇引言）和 groupings（每组的标题 + 该组的 question_ids 列表，逐题分类），代码负责模板填充、文件写入、未引用 id 的兜底。返回主文档路径、其它文档路径和分类统计。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"raw_path": map[string]any{
						"type":        "string",
						"description": "fetch_interview_notes 返回的 raw_path，原样回传。",
					},
					"intro": map[string]any{
						"type":        "string",
						"description": "开篇引言，5-10 句，工程化语气，不出现 emoji 和鸡汤。原样写入 MD。",
					},
					"groupings": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"title":        map[string]any{"type": "string"},
								"question_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
							},
							"required":             []string{"title", "question_ids"},
							"additionalProperties": false,
						},
						"description": "目录分组。每组一个朴素具体的小标题（如『HashMap 扩容机制』而非『Java 基础』）+ 该组聚合的 question_id 列表。LLM 必须逐题分类。建议至少 5-8 组，宁多勿少。同一 id 不应出现在多组（重复会被忽略）。未被任何组引用的题代码自动归入 other 文档。",
					},
				},
				"required":             []string{"raw_path", "intro", "groupings"},
				"additionalProperties": false,
			},
		},
		Handler: assembleInterviewNotesHandler,
	}
}

// ---------------- fetch ----------------

type ragSearchRequest struct {
	Query           string   `json:"query"`
	Keywords        []string `json:"keywords,omitempty"`
	TopK            int      `json:"top_k"`
	ExcludeChunkIDs []string `json:"exclude_chunk_ids,omitempty"`
}

// chunkIDsAsList 把 seenChunks map 拍平成稳定顺序的 list，用于 RAG 服务端过滤。
func chunkIDsAsList(seen map[string]struct{}) []string {
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

type ragChunkPayload struct {
	ChunkID    string `json:"chunk_id"`
	DocID      string `json:"doc_id"`
	ChunkIndex int    `json:"chunk_index"`
	Text       string `json:"text"`
}

type ragDocPayload struct {
	DocID       string `json:"doc_id"`
	Title       string `json:"title"`
	SourceURL   string `json:"source_url"`
	AuthorName  string `json:"author_name"`
	PublishedAt string `json:"published_at"`
}

type ragResultEntry struct {
	Score float64         `json:"score"`
	Chunk ragChunkPayload `json:"chunk"`
	Doc   ragDocPayload   `json:"doc"`
}

// candidateKeyword 由 RAG 服务从高相关 chunks 中统计抽取，用于迭代检索的扩词。
// RAG 服务尚未实现该字段时反序列化为空，迭代逻辑会优雅降级。
type candidateKeyword struct {
	Term      string `json:"term"`
	Frequency int    `json:"frequency"`
	Lang      string `json:"lang,omitempty"`
}

type ragSearchResponse struct {
	Results           []ragResultEntry   `json:"results"`
	CandidateKeywords []candidateKeyword `json:"candidate_keywords,omitempty"`
}

type interviewSection struct {
	DocID       string   `json:"doc_id"`
	Title       string   `json:"title"`
	SourceURL   string   `json:"source_url"`
	Author      string   `json:"author"`
	PublishedAt string   `json:"published_at"`
	Questions   []string `json:"questions"`
}

// 全局去重后的题目，分配稳定 ID（q1、q2…），LLM 用 ID 引用，assemble 按 ID 派发。
type interviewQuestion struct {
	ID         string   `json:"id"`
	Text       string   `json:"text"`
	SourceURL  string   `json:"source_url"`
	Count      int      `json:"count"`
	SourceDocs []string `json:"source_docs,omitempty"`
}

// rawChunk 存储 RAG 返回的单个 chunk，附加 round 标记便于追踪是哪一轮加入的。
type rawChunk struct {
	ChunkID    string `json:"chunk_id"`
	DocID      string `json:"doc_id"`
	ChunkIndex int    `json:"chunk_index"`
	Text       string `json:"text"`
	Round      int    `json:"round"`
}

// rawDoc 单条面经的元信息，按 doc_id 唯一。
type rawDoc struct {
	DocID       string `json:"doc_id"`
	Title       string `json:"title"`
	SourceURL   string `json:"source_url"`
	AuthorName  string `json:"author_name"`
	PublishedAt string `json:"published_at"`
}

// fetchRound 记录每一轮迭代检索的 query / keywords / 结果 / 候选扩词。
// 全部 round 串起来就是检索决策的审计轨迹。
type fetchRound struct {
	Round             int                `json:"round"`
	Query             string             `json:"query"`
	Keywords          []string           `json:"keywords"`
	TopK              int                `json:"top_k"`
	NReturned         int                `json:"n_returned"`
	NNewChunks        int                `json:"n_new_chunks"`
	NNewQuestions     int                `json:"n_new_questions"`
	CandidateKeywords []candidateKeyword `json:"candidate_keywords"`
	Timestamp         string             `json:"timestamp"`
}

type interviewRaw struct {
	Topic     string              `json:"topic"`
	Rounds    []fetchRound        `json:"rounds"`
	Chunks    []rawChunk          `json:"chunks"`
	Docs      []rawDoc            `json:"docs"`
	Sections  []interviewSection  `json:"sections"`
	Questions []interviewQuestion `json:"questions"`
}

func fetchInterviewNotesHandler(ctx context.Context, args map[string]any) (string, error) {
	topic := strings.TrimSpace(asString(args, "topic"))
	query := strings.TrimSpace(asString(args, "query"))
	if topic == "" {
		return "", fmt.Errorf("缺少参数: topic")
	}
	if query == "" {
		return "", fmt.Errorf("缺少参数: query")
	}
	keywords := asStringSlice(args, "keywords")
	topK := asInt(args, "top_k", DefaultTuning().DefaultTopK)
	previousPath := strings.TrimSpace(asString(args, "previous_raw_path"))

	raw, rawPath, seenChunks, seenDocs, err := loadOrInitRaw(topic, previousPath)
	if err != nil {
		return "", err
	}
	nQuestionsBefore := len(raw.Questions)

	response, err := callRAGSearch(ctx, ragSearchRequest{
		Query:           query,
		Keywords:        keywords,
		TopK:            topK,
		ExcludeChunkIDs: chunkIDsAsList(seenChunks),
	})
	if err != nil {
		return "", err
	}

	roundIndex := len(raw.Rounds) + 1
	nNewChunks := mergeRAGResults(raw, response, seenChunks, seenDocs, roundIndex)

	// 用全量 chunks/docs 重建 sections 和 questions。
	// 确定性顺序遍历，保证已有 question id（q1, q2 ...）跨轮稳定。
	raw.Sections = buildSectionsFromChunks(raw.Chunks, raw.Docs)
	raw.Questions = flattenAndDedupe(raw.Sections)
	nNewQuestions := len(raw.Questions) - nQuestionsBefore

	round := fetchRound{
		Round:             roundIndex,
		Query:             query,
		Keywords:          keywords,
		TopK:              topK,
		NReturned:         len(response.Results),
		NNewChunks:        nNewChunks,
		NNewQuestions:     nNewQuestions,
		CandidateKeywords: filterCandidateKeywords(response.CandidateKeywords, keywords),
		Timestamp:         time.Now().Format(time.RFC3339),
	}
	raw.Rounds = append(raw.Rounds, round)

	if rawPath == "" {
		ts := time.Now().Format("20060102-150405")
		rawPath = filepath.Join(interviewOutputDir, fmt.Sprintf("notes-raw-%s.json", ts))
	}
	if err := writeInterviewRawTo(rawPath, *raw); err != nil {
		return "", err
	}

	return buildFetchSummary(*raw, rawPath, round, nQuestionsBefore), nil
}

// loadOrInitRaw 处理 previous_raw_path 的两种情况：传入则加载并校验；不传则新建。
// 校验：topic 必须一致，rounds 数不超过上限。
func loadOrInitRaw(topic, previousPath string) (*interviewRaw, string, map[string]struct{}, map[string]struct{}, error) {
	seenChunks := map[string]struct{}{}
	seenDocs := map[string]struct{}{}

	if previousPath == "" {
		return &interviewRaw{Topic: topic}, "", seenChunks, seenDocs, nil
	}

	existing, err := loadInterviewRaw(previousPath)
	if err != nil {
		return nil, "", nil, nil, fmt.Errorf("加载 previous_raw_path 失败: %w", err)
	}
	if existing.Topic != topic {
		return nil, "", nil, nil, fmt.Errorf("topic 与既有 raw 不一致：previous=%q current=%q", existing.Topic, topic)
	}
	maxRounds := DefaultTuning().MaxRounds
	if len(existing.Rounds) >= maxRounds {
		return nil, "", nil, nil, fmt.Errorf("已达迭代上限 %d 轮，请直接调 assemble_interview_notes", maxRounds)
	}

	for _, c := range existing.Chunks {
		seenChunks[c.ChunkID] = struct{}{}
	}
	for _, d := range existing.Docs {
		seenDocs[d.DocID] = struct{}{}
	}
	return existing, previousPath, seenChunks, seenDocs, nil
}

// mergeRAGResults 把本轮 RAG 返回的 chunks 按 chunk_id 全局去重后追加到 raw。
// 返回本轮真正新增的 chunk 数。
func mergeRAGResults(raw *interviewRaw, response *ragSearchResponse, seenChunks, seenDocs map[string]struct{}, round int) int {
	nNew := 0
	for _, r := range response.Results {
		if _, dup := seenChunks[r.Chunk.ChunkID]; dup {
			continue
		}
		seenChunks[r.Chunk.ChunkID] = struct{}{}
		raw.Chunks = append(raw.Chunks, rawChunk{
			ChunkID:    r.Chunk.ChunkID,
			DocID:      r.Chunk.DocID,
			ChunkIndex: r.Chunk.ChunkIndex,
			Text:       r.Chunk.Text,
			Round:      round,
		})
		nNew++

		if _, dup := seenDocs[r.Doc.DocID]; !dup {
			seenDocs[r.Doc.DocID] = struct{}{}
			raw.Docs = append(raw.Docs, rawDoc{
				DocID:       r.Doc.DocID,
				Title:       r.Doc.Title,
				SourceURL:   r.Doc.SourceURL,
				AuthorName:  r.Doc.AuthorName,
				PublishedAt: shortDate(r.Doc.PublishedAt),
			})
		}
	}
	return nNew
}

// filterCandidateKeywords 把已经在 keywords 里的词从候选词中去掉，避免回灌。
func filterCandidateKeywords(candidates []candidateKeyword, current []string) []candidateKeyword {
	if len(candidates) == 0 {
		return nil
	}
	used := map[string]struct{}{}
	for _, k := range current {
		used[strings.ToLower(strings.TrimSpace(k))] = struct{}{}
	}
	out := make([]candidateKeyword, 0, len(candidates))
	for _, c := range candidates {
		if _, dup := used[strings.ToLower(c.Term)]; dup {
			continue
		}
		out = append(out, c)
	}
	return out
}

// flattenAndDedupe 跨 section 去重并分配稳定 ID。LLM 后续按 ID 引用，assemble 按 ID 派发。
func flattenAndDedupe(sections []interviewSection) []interviewQuestion {
	bucket := map[string]*interviewQuestion{}
	order := []string{}
	for _, s := range sections {
		for _, q := range s.Questions {
			norm := normalizeQuestion(q)
			if norm == "" {
				continue
			}
			if entry, ok := bucket[norm]; ok {
				entry.Count++
				if !containsString(entry.SourceDocs, s.DocID) {
					entry.SourceDocs = append(entry.SourceDocs, s.DocID)
				}
				continue
			}
			bucket[norm] = &interviewQuestion{
				Text:       q,
				SourceURL:  s.SourceURL,
				Count:      1,
				SourceDocs: []string{s.DocID},
			}
			order = append(order, norm)
		}
	}
	out := make([]interviewQuestion, 0, len(order))
	for i, norm := range order {
		entry := bucket[norm]
		entry.ID = fmt.Sprintf("q%d", i+1)
		out = append(out, *entry)
	}
	return out
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func callRAGSearch(ctx context.Context, body ragSearchRequest) (*ragSearchResponse, error) {
	if body.TopK <= 0 {
		body.TopK = DefaultTuning().DefaultTopK
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, interviewRAGTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, interviewRAGURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("RAG 返回非 2xx: %d, body: %s", resp.StatusCode, string(rawBody))
	}

	var parsed ragSearchResponse
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return nil, fmt.Errorf("RAG 响应解析失败: %w", err)
	}
	return &parsed, nil
}

// buildSectionsFromChunks 用全量 chunks 和 docs 元信息重建 sections。
// 每轮 fetch 调用，保证 sections / questions 顺序对所有累积数据是确定性的——
// 这是跨轮 question id 稳定的前提（q1, q2 ... 不会因为新增数据洗牌）。
func buildSectionsFromChunks(chunks []rawChunk, docs []rawDoc) []interviewSection {
	docByID := make(map[string]rawDoc, len(docs))
	for _, d := range docs {
		docByID[d.DocID] = d
	}

	type bucket struct {
		section interviewSection
		chunks  []rawChunk
	}
	grouped := map[string]*bucket{}
	order := []string{}

	for _, c := range chunks {
		docID := c.DocID
		if docID == "" {
			continue
		}
		b, ok := grouped[docID]
		if !ok {
			d := docByID[docID]
			b = &bucket{
				section: interviewSection{
					DocID:       docID,
					Title:       d.Title,
					SourceURL:   d.SourceURL,
					Author:      d.AuthorName,
					PublishedAt: shortDate(d.PublishedAt),
				},
			}
			grouped[docID] = b
			order = append(order, docID)
		}
		b.chunks = append(b.chunks, c)
	}

	sections := make([]interviewSection, 0, len(order))
	for _, docID := range order {
		b := grouped[docID]
		sort.Slice(b.chunks, func(i, j int) bool { return b.chunks[i].ChunkIndex < b.chunks[j].ChunkIndex })

		var combined strings.Builder
		for i, c := range b.chunks {
			if i > 0 {
				combined.WriteString("\n")
			}
			combined.WriteString(c.Text)
		}
		b.section.Questions = cleanQuestionLines(combined.String())
		sections = append(sections, b.section)
	}
	return sections
}

var (
	questionPrefixRE = regexp.MustCompile(`^(?:Q\d+[:：.\s]\s*|\d+[.、)]\s*|[一二三四五六七八九十]+[.、)]\s*|[-•·]\s*)`)
	punctOnlyRE      = regexp.MustCompile(`^[\p{P}\s]+$`)
)

var noiseLineSet = map[string]struct{}{
	"一面": {}, "二面": {}, "三面": {}, "四面": {},
	"hr面": {}, "HR面": {}, "技术面": {}, "主管面": {}, "BOSS面": {}, "boss面": {},
	"笔试": {}, "面试": {}, "反问": {}, "反问环节": {},
	"自我介绍": {}, "项目介绍": {},
}

func cleanQuestionLines(text string) []string {
	out := []string{}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if punctOnlyRE.MatchString(line) {
			continue
		}
		line = strings.TrimSpace(questionPrefixRE.ReplaceAllString(line, ""))
		if line == "" {
			continue
		}
		if _, isNoise := noiseLineSet[line]; isNoise {
			continue
		}
		out = append(out, line)
	}
	return out
}

func shortDate(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

// writeInterviewRawTo 把 raw 写到指定路径。迭代时复用第一轮的路径，覆盖更新。
func writeInterviewRawTo(path string, raw interviewRaw) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// buildFetchSummary 给 LLM 的迭代回包。
// 第 1 轮：返回全量 questions，让 LLM 建立基线。
// 第 2/3 轮：只返回 new_questions（delta），LLM 从对话历史里拼出累积视图，省 token。
// 始终返回 candidate_keywords 和当前 round 元信息，供 LLM 决定是否扩词再来一轮。
func buildFetchSummary(raw interviewRaw, rawPath string, current fetchRound, nQuestionsBefore int) string {
	type questionView struct {
		ID        string `json:"id"`
		Text      string `json:"text"`
		SourceURL string `json:"source_url"`
		Count     int    `json:"count"`
	}
	type roundView struct {
		Round             int                `json:"round"`
		Keywords          []string           `json:"keywords"`
		NReturned         int                `json:"n_returned"`
		NNewChunks        int                `json:"n_new_chunks"`
		NNewQuestions     int                `json:"n_new_questions"`
		CandidateKeywords []candidateKeyword `json:"candidate_keywords"`
	}
	type summary struct {
		Mode            string         `json:"mode"`
		RawPath         string         `json:"raw_path"`
		Topic           string         `json:"topic"`
		Round           int            `json:"round"`
		MaxRounds       int            `json:"max_rounds"`
		NTotalQuestions int            `json:"n_total_questions"`
		NTotalDocs      int            `json:"n_total_docs"`
		Current         roundView      `json:"current_round"`
		AllRounds       []roundView    `json:"all_rounds,omitempty"`
		Questions       []questionView `json:"questions,omitempty"`
		NewQuestions    []questionView `json:"new_questions,omitempty"`
		NextStep        string         `json:"next_step_hint"`
	}

	tuning := DefaultTuning()
	allViews := make([]questionView, 0, len(raw.Questions))
	for _, q := range raw.Questions {
		allViews = append(allViews, questionView{
			ID:        q.ID,
			Text:      capRunes(q.Text, tuning.LLMQuestionRuneLimit),
			SourceURL: q.SourceURL,
			Count:     q.Count,
		})
	}

	allRounds := make([]roundView, 0, len(raw.Rounds))
	for _, r := range raw.Rounds {
		allRounds = append(allRounds, roundView{
			Round:             r.Round,
			Keywords:          r.Keywords,
			NReturned:         r.NReturned,
			NNewChunks:        r.NNewChunks,
			NNewQuestions:     r.NNewQuestions,
			CandidateKeywords: r.CandidateKeywords,
		})
	}

	out := summary{
		RawPath:         rawPath,
		Topic:           raw.Topic,
		Round:           current.Round,
		MaxRounds:       tuning.MaxRounds,
		NTotalQuestions: len(raw.Questions),
		NTotalDocs:      len(raw.Docs),
		Current: roundView{
			Round:             current.Round,
			Keywords:          current.Keywords,
			NReturned:         current.NReturned,
			NNewChunks:        current.NNewChunks,
			NNewQuestions:     current.NNewQuestions,
			CandidateKeywords: current.CandidateKeywords,
		},
	}

	if current.Round == 1 {
		out.Mode = "first_round"
		out.Questions = allViews
		// 仅 round 1 全量给一次审计轨迹（其实只有 round 1 自己），后续轮 LLM 可从对话历史重建。
		out.AllRounds = allRounds
		out.NextStep = nextStepHintFirstRound(current)
	} else {
		out.Mode = "delta_round"
		if nQuestionsBefore < len(allViews) {
			out.NewQuestions = allViews[nQuestionsBefore:]
		}
		// 不再下发 AllRounds：round 2/3 的轨迹历史里已经有 round 1 / round 1+2 的旧响应，重复发等于浪费 input token。
		out.NextStep = nextStepHintLaterRound(current)
	}

	data, _ := json.MarshalIndent(out, "", "  ")
	return string(data)
}

func nextStepHintFirstRound(r fetchRound) string {
	return strings.Join([]string{
		"评估 candidate_keywords。对每个候选词显式判断：是否仍在用户原始诉求范围内？",
		"在范围内 → 加入下一轮 keywords，调 fetch_interview_notes 时传 previous_raw_path 复用本 raw。",
		"偏题（如用户问 Java 并发，candidate 出现 Spring/MyBatis）→ 直接丢弃。",
		"无新相关词 → 直接进入分类，调 assemble_interview_notes。",
		fmt.Sprintf("硬上限 %d 轮，超过后代码会拒绝继续。", DefaultTuning().MaxRounds),
	}, " ")
}

func nextStepHintLaterRound(r fetchRound) string {
	tuning := DefaultTuning()
	if r.Round >= tuning.MaxRounds {
		return "已到迭代上限，无论 candidate_keywords 如何，都必须直接进入分类阶段调 assemble_interview_notes。"
	}
	return strings.Join([]string{
		"再次评估 candidate_keywords。注意：本轮只返回 new_questions（增量），完整列表你已经在 round 1 的对话历史里见过。",
		"若仍有用户原意范围内的新词 → 再调一轮 fetch（previous_raw_path 仍传同一个）。",
		fmt.Sprintf("若新增题数 < %d 或无相关候选 → 收敛，调 assemble_interview_notes。", tuning.MinNewQuestionsToContinue),
	}, " ")
}

// ---------------- async workflow ----------------

type interviewNotesWorkflowSpec struct {
	Topic    string
	Query    string
	Keywords []string
	TopK     int
}

type searchDecision struct {
	ContinueSearch bool     `json:"continue_search"`
	NextKeywords   []string `json:"next_keywords"`
	Reason         string   `json:"reason"`
}

// 题数超过该阈值的细分组要在渲染时拆子段；细分组数量超过该阈值要再聚成父组（H2 父 / H3 细）。
// 默认值见 tuning.go::DefaultTuning（MaxQuestionsPerLeaf / FlatGroupThreshold）。

func runInterviewNotesWorkflow(ctx context.Context, reporter job.Reporter, llm LLMClient, spec interviewNotesWorkflowSpec, tuning Tuning) (map[string]any, error) {
	timer := newWorkflowTimer(reporter)
	rawPath := filepath.Join(interviewOutputDir, fmt.Sprintf("notes-raw-%s.json", time.Now().Format("20060102-150405")))
	raw := &interviewRaw{Topic: spec.Topic}
	seenChunks := map[string]struct{}{}
	seenDocs := map[string]struct{}{}
	keywords := uniqueStrings(spec.Keywords)
	if spec.TopK <= 0 {
		spec.TopK = tuning.DefaultTopK
	}

	for roundIndex := 1; roundIndex <= tuning.MaxRounds; roundIndex++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reporter.Progress("retrieve", fmt.Sprintf("检索第 %d 轮", roundIndex), map[string]any{
			"round":    roundIndex,
			"keywords": keywords,
		})

		nQuestionsBefore := len(raw.Questions)
		response, err := timed(timer, "retrieve", fmt.Sprintf("rag_round_%d", roundIndex), func() (*ragSearchResponse, error) {
			return callRAGSearch(ctx, ragSearchRequest{
				Query:           spec.Query,
				Keywords:        keywords,
				TopK:            spec.TopK,
				ExcludeChunkIDs: chunkIDsAsList(seenChunks),
			})
		})
		if err != nil {
			return nil, err
		}
		nNewChunks := mergeRAGResults(raw, response, seenChunks, seenDocs, roundIndex)
		raw.Sections = buildSectionsFromChunks(raw.Chunks, raw.Docs)
		raw.Questions = flattenAndDedupe(raw.Sections)
		nNewQuestions := len(raw.Questions) - nQuestionsBefore

		round := fetchRound{
			Round:             roundIndex,
			Query:             spec.Query,
			Keywords:          keywords,
			TopK:              spec.TopK,
			NReturned:         len(response.Results),
			NNewChunks:        nNewChunks,
			NNewQuestions:     nNewQuestions,
			CandidateKeywords: filterCandidateKeywords(response.CandidateKeywords, keywords),
			Timestamp:         time.Now().Format(time.RFC3339),
		}
		raw.Rounds = append(raw.Rounds, round)
		if err := writeInterviewRawTo(rawPath, *raw); err != nil {
			return nil, err
		}
		reporter.Progress("retrieve", fmt.Sprintf("第 %d 轮完成，新增 %d 题", roundIndex, nNewQuestions), map[string]any{
			"round":             roundIndex,
			"n_total_questions": len(raw.Questions),
			"n_new_questions":   nNewQuestions,
			"raw_path":          rawPath,
		})

		if roundIndex >= tuning.MaxRounds || nNewQuestions < tuning.MinNewQuestionsToContinue || len(round.CandidateKeywords) == 0 {
			break
		}
		decision, err := timed(timer, "judge", fmt.Sprintf("judge_round_%d", roundIndex), func() (searchDecision, error) {
			return judgeSearchDecision(ctx, llm, spec.Topic, keywords, round)
		})
		if err != nil || !decision.ContinueSearch {
			break
		}
		nextKeywords := uniqueStrings(append(keywords, decision.NextKeywords...))
		if len(nextKeywords) == len(keywords) {
			break
		}
		keywords = nextKeywords
	}

	if len(raw.Questions) == 0 {
		return nil, fmt.Errorf("未检索到可生成面经的题目")
	}

	nBatches := (len(raw.Questions) + tuning.BatchSize - 1) / tuning.BatchSize
	reporter.Progress("classify", "开始批量分类题目（细标题由 LLM 自由生成）", map[string]any{
		"batch_size":  tuning.BatchSize,
		"n_batches":   nBatches,
		"n_questions": len(raw.Questions),
	})

	groupings := []assembleGrouping{}
	batchIdx := 0
	for start := 0; start < len(raw.Questions); start += tuning.BatchSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batchIdx++
		end := start + tuning.BatchSize
		if end > len(raw.Questions) {
			end = len(raw.Questions)
		}
		batch := raw.Questions[start:end]
		existingTitles := groupingTitles(groupings)
		label := fmt.Sprintf("classify_batch_%d", batchIdx)
		batchGroupings, err := timed(timer, "classify", label, func() ([]assembleGrouping, error) {
			return classifyQuestionBatch(ctx, llm, spec.Topic, existingTitles, batch, tuning.LLMQuestionRuneLimit)
		})
		if err != nil {
			return nil, err
		}
		groupings = mergeGroupings(groupings, batchGroupings)
		reporter.Progress("classify", fmt.Sprintf("已分类 %d/%d 题", end, len(raw.Questions)), map[string]any{
			"done":           end,
			"total":          len(raw.Questions),
			"n_fine_groups":  len(groupings),
			"existing_titles": len(existingTitles),
		})
	}

	parents, err := timed(timer, "organize", "organize_parents", func() ([]parentGroup, error) {
		return organizeFineGroups(ctx, llm, spec.Topic, groupings, tuning.FlatGroupThreshold)
	})
	if err != nil {
		return nil, err
	}

	mainPath, otherPath, stats, err := writeInterviewFinalMarkdown(raw, defaultIntro(spec.Topic, len(raw.Questions), len(groupings)), groupings, parents, tuning.MaxQuestionsPerLeaf)
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"main_path":      mainPath,
		"other_path":     otherPath,
		"raw_path":       rawPath,
		"topic":          raw.Topic,
		"n_total":        stats.total,
		"n_assigned":     stats.assigned,
		"n_other":        stats.other,
		"n_fine_groups":  stats.groups,
		"n_parents":      len(parents),
		"n_rounds":       len(raw.Rounds),
		"n_unknown_ids":  stats.unknownIDs,
		"llm_model":      llm.ModelName(),
		"workflow_kind":  "interview_notes",
		"workflow_stage": "done",
		"timing":         timer.summary(),
	}, nil
}

func judgeSearchDecision(ctx context.Context, llm LLMClient, topic string, keywords []string, round fetchRound) (searchDecision, error) {
	candidates, _ := json.Marshal(round.CandidateKeywords)
	messages := []model.Message{
		{Role: "system", Content: "你只输出 JSON，不输出解释。判断候选扩词是否仍在用户主题范围内。"},
		{Role: "user", Content: fmt.Sprintf("主题: %s\n当前关键词: %s\n候选扩词: %s\n新增题数: %d\n请输出 JSON: {\"continue_search\":bool,\"next_keywords\":[\"...\"],\"reason\":\"...\"}", topic, strings.Join(keywords, ","), string(candidates), round.NNewQuestions)},
	}
	message, err := llm.Chat(ctx, messages, nil)
	if err != nil {
		return searchDecision{}, err
	}
	var decision searchDecision
	if err := unmarshalJSONFromText(message.Content, &decision); err != nil {
		return searchDecision{}, err
	}
	decision.NextKeywords = uniqueStrings(decision.NextKeywords)
	return decision, nil
}

// classifyQuestionBatch 让 LLM 自由生成细粒度知识点标题并分配题目。
// existingTitles：之前 batch 已经产出的标题表，告诉 LLM 优先复用以减少跨批 fragmentation。
// 第一个 batch 调用时 existingTitles 为空，纯自由生成。
// runeLimit：题目正文给 LLM 看的截断长度。
func classifyQuestionBatch(ctx context.Context, llm LLMClient, topic string, existingTitles []string, questions []interviewQuestion, runeLimit int) ([]assembleGrouping, error) {
	system := "你只输出 JSON，不输出解释和 Markdown 包裹。" +
		"任务：把每个 question_id 分到一个具体的细粒度知识点标题（如『HashMap 扩容机制』而非『Java 基础』）。" +
		"标题朴素具体、不互相覆盖、不出现营销词。" +
		"无法判断的题不要输出，代码会归入其它。"

	var existingBlock string
	if len(existingTitles) > 0 {
		existingBlock = "已有细标题（请优先复用，仅在题目明显不属于任何已有标题时新增）:\n" +
			"- " + strings.Join(existingTitles, "\n- ") + "\n\n"
	}

	user := fmt.Sprintf("主题: %s\n\n%s待分类题目:\n%s\n\n输出 JSON 数组: [{\"title\":\"细标题\",\"question_ids\":[\"q1\",\"q2\"]}]",
		topic, existingBlock, renderQuestionIndex(questions, runeLimit))

	messages := []model.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}
	message, err := llm.Chat(ctx, messages, nil)
	if err != nil {
		return nil, err
	}
	var groupings []assembleGrouping
	if err := unmarshalJSONFromText(message.Content, &groupings); err != nil {
		return nil, err
	}
	return groupings, nil
}

// parentGroup 描述渲染时的两层结构：父标题 H2 下挂多个细标题 H3。
// Children 是细标题字符串，对应 groupings 里的 title。
type parentGroup struct {
	Parent   string   `json:"parent"`
	Children []string `json:"children"`
}

// organizeFineGroups 把细标题（classify 阶段产出）聚成父组。
// 细标题数 <= flatThreshold：不聚，直接 nil 表示扁平 H2 渲染。
// 否则：调一次 LLM，输入仅是细标题字符串列表，输出父→子映射。
// 这一调用很便宜（输入只有 N 个 title 字符串，没有题目正文）。
func organizeFineGroups(ctx context.Context, llm LLMClient, topic string, groupings []assembleGrouping, flatThreshold int) ([]parentGroup, error) {
	if len(groupings) <= flatThreshold {
		return nil, nil
	}

	titles := make([]string, 0, len(groupings))
	for _, g := range groupings {
		titles = append(titles, fmt.Sprintf("%s (%d 题)", g.Title, len(g.QuestionIDs)))
	}
	system := "你只输出 JSON，不输出解释和 Markdown 包裹。" +
		"任务：把一组细粒度知识点标题聚成 3-8 个父分类。" +
		"父分类名要朴素具体、覆盖均衡。" +
		"每个细标题必须出现且仅出现一次。"
	user := fmt.Sprintf("主题: %s\n\n细标题:\n- %s\n\n输出 JSON: {\"parents\":[{\"parent\":\"父分类\",\"children\":[\"细标题（不带题数后缀）\"]}]}",
		topic, strings.Join(titles, "\n- "))

	messages := []model.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}
	message, err := llm.Chat(ctx, messages, nil)
	if err != nil {
		return nil, err
	}
	var wrap struct {
		Parents []parentGroup `json:"parents"`
	}
	if err := unmarshalJSONFromText(message.Content, &wrap); err != nil {
		return nil, err
	}
	if len(wrap.Parents) == 0 {
		return nil, nil
	}

	// 校验：所有 children 必须在 groupings 里（容错：strip 题数后缀）。
	knownTitles := map[string]struct{}{}
	for _, g := range groupings {
		knownTitles[g.Title] = struct{}{}
	}
	used := map[string]struct{}{}
	out := make([]parentGroup, 0, len(wrap.Parents))
	for _, p := range wrap.Parents {
		clean := parentGroup{Parent: strings.TrimSpace(p.Parent)}
		if clean.Parent == "" {
			continue
		}
		for _, child := range p.Children {
			child = stripCountSuffix(strings.TrimSpace(child))
			if child == "" {
				continue
			}
			if _, ok := knownTitles[child]; !ok {
				continue
			}
			if _, dup := used[child]; dup {
				continue
			}
			used[child] = struct{}{}
			clean.Children = append(clean.Children, child)
		}
		if len(clean.Children) > 0 {
			out = append(out, clean)
		}
	}
	// 兜底：未被任何父组引用的细标题挂到「其他」父组下，避免丢失。
	leftovers := []string{}
	for _, g := range groupings {
		if _, ok := used[g.Title]; ok {
			continue
		}
		leftovers = append(leftovers, g.Title)
	}
	if len(leftovers) > 0 {
		out = append(out, parentGroup{Parent: "其他知识点", Children: leftovers})
	}
	return out, nil
}

func groupingTitles(groupings []assembleGrouping) []string {
	out := make([]string, 0, len(groupings))
	for _, g := range groupings {
		if g.Title != "" {
			out = append(out, g.Title)
		}
	}
	return out
}

// stripCountSuffix 从 "标题 (N 题)" 还原回 "标题"。LLM 偶尔会把后缀也带回来。
var countSuffixRE = regexp.MustCompile(`\s*\([\d]+\s*题\)\s*$`)

func stripCountSuffix(s string) string {
	return countSuffixRE.ReplaceAllString(s, "")
}

func defaultIntro(topic string, nQuestions, nGroups int) string {
	return fmt.Sprintf("本文档围绕 %s 整理 %d 道去重面试题，分 %d 个细粒度知识点。题目来自本地 RAG 知识库（牛客面经），保留原始问法，按知识点聚合用于复习路径建立。",
		topic, nQuestions, nGroups)
}

func renderQuestionIndex(questions []interviewQuestion, runeLimit int) string {
	lines := make([]string, 0, len(questions))
	for _, q := range questions {
		lines = append(lines, fmt.Sprintf("- %s: %s", q.ID, capRunes(q.Text, runeLimit)))
	}
	return strings.Join(lines, "\n")
}

func mergeGroupings(existing []assembleGrouping, next []assembleGrouping) []assembleGrouping {
	indexByTitle := map[string]int{}
	seenByTitle := map[string]map[string]struct{}{}
	out := make([]assembleGrouping, 0, len(existing)+len(next))

	for _, group := range existing {
		title := strings.TrimSpace(group.Title)
		if title == "" {
			continue
		}
		key := strings.ToLower(title)
		indexByTitle[key] = len(out)
		seenByTitle[key] = map[string]struct{}{}
		clean := assembleGrouping{Title: title}
		for _, id := range group.QuestionIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			seenByTitle[key][id] = struct{}{}
			clean.QuestionIDs = append(clean.QuestionIDs, id)
		}
		out = append(out, clean)
	}

	for _, group := range next {
		title := strings.TrimSpace(group.Title)
		if title == "" {
			continue
		}
		key := strings.ToLower(title)
		idx, ok := indexByTitle[key]
		if !ok {
			indexByTitle[key] = len(out)
			seenByTitle[key] = map[string]struct{}{}
			out = append(out, assembleGrouping{Title: title})
			idx = len(out) - 1
		}
		for _, id := range group.QuestionIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, exists := seenByTitle[key][id]; exists {
				continue
			}
			seenByTitle[key][id] = struct{}{}
			out[idx].QuestionIDs = append(out[idx].QuestionIDs, id)
		}
	}
	return out
}

func uniqueStrings(values []string) []string {
	seen := map[string]struct{}{}
	out := []string{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, value)
	}
	return out
}

func unmarshalJSONFromText(text string, target any) error {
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
	startObj := strings.Index(text, "{")
	startArr := strings.Index(text, "[")
	start := -1
	if startObj >= 0 && startArr >= 0 {
		start = min(startObj, startArr)
	} else if startObj >= 0 {
		start = startObj
	} else {
		start = startArr
	}
	if start < 0 {
		return fmt.Errorf("未找到 JSON 内容")
	}
	end := strings.LastIndex(text, "}")
	if startArr == start {
		end = strings.LastIndex(text, "]")
	}
	if end < start {
		return fmt.Errorf("JSON 内容不完整")
	}
	return json.Unmarshal([]byte(text[start:end+1]), target)
}

// ---------------- assemble ----------------

type assembleGrouping struct {
	Title       string   `json:"title"`
	QuestionIDs []string `json:"question_ids"`
}

func assembleInterviewNotesHandler(ctx context.Context, args map[string]any) (string, error) {
	_ = ctx

	rawPath := strings.TrimSpace(asString(args, "raw_path"))
	if rawPath == "" {
		return "", fmt.Errorf("缺少参数: raw_path")
	}
	intro := strings.TrimSpace(asString(args, "intro"))

	groupings, err := parseGroupings(args["groupings"])
	if err != nil {
		return "", err
	}

	raw, err := loadInterviewRaw(rawPath)
	if err != nil {
		return "", err
	}

	mainPath, otherPath, stats, err := writeInterviewFinalMarkdown(raw, intro, groupings, nil, DefaultTuning().MaxQuestionsPerLeaf)
	if err != nil {
		return "", err
	}

	out := map[string]any{
		"main_path":           mainPath,
		"other_path":          otherPath,
		"topic":               raw.Topic,
		"n_total":             stats.total,
		"n_assigned":          stats.assigned,
		"n_other":             stats.other,
		"n_unknown_ids":       stats.unknownIDs,
		"n_groups":            stats.groups,
		"unknown_id_examples": stats.unknownIDExamples,
	}
	data, _ := json.MarshalIndent(out, "", "  ")
	return string(data), nil
}

type assembleStats struct {
	total             int
	assigned          int
	other             int
	groups            int
	unknownIDs        int
	unknownIDExamples []string
}

func parseGroupings(v any) ([]assembleGrouping, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out []assembleGrouping
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("groupings 解析失败: %w", err)
	}
	return out, nil
}

func loadInterviewRaw(path string) (*interviewRaw, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw interviewRaw
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("raw 文件解析失败: %w", err)
	}
	return &raw, nil
}

// writeInterviewFinalMarkdown 按 LLM 提供的 question_ids 派发，输出两个文件：
//   - 主文档（不含『其它』）
//   - other 文档（仅『其它』）
//
// parents：可选父分组（H2 父 / H3 细两层渲染）。nil 表示扁平 H2 渲染。
// 未被任何 grouping 引用的题目自动进 other 文档，方便检查知识点是否还有缺漏。
// LLM 给的 id 在 raw 里找不到时记入 unknownIDs，向 LLM 反馈但不阻断生成。
func writeInterviewFinalMarkdown(raw *interviewRaw, intro string, groupings []assembleGrouping, parents []parentGroup, maxQuestionsPerLeaf int) (string, string, assembleStats, error) {
	indexByID := make(map[string]interviewQuestion, len(raw.Questions))
	for _, q := range raw.Questions {
		indexByID[q.ID] = q
	}

	stats := assembleStats{
		total:  len(raw.Questions),
		groups: len(groupings),
	}
	used := map[string]struct{}{}
	groupBuckets := make([][]interviewQuestion, len(groupings))

	for i, g := range groupings {
		for _, id := range g.QuestionIDs {
			question, ok := indexByID[id]
			if !ok {
				stats.unknownIDs++
				if len(stats.unknownIDExamples) < 5 {
					stats.unknownIDExamples = append(stats.unknownIDExamples, id)
				}
				continue
			}
			if _, dup := used[id]; dup {
				continue
			}
			used[id] = struct{}{}
			groupBuckets[i] = append(groupBuckets[i], question)
		}
	}

	var leftover []interviewQuestion
	for _, q := range raw.Questions {
		if _, ok := used[q.ID]; ok {
			continue
		}
		leftover = append(leftover, q)
	}

	for i := range groupBuckets {
		sortQuestionsByCountDesc(groupBuckets[i])
	}
	sortQuestionsByCountDesc(leftover)

	stats.assigned = countAcrossGroups(groupBuckets)
	stats.other = len(leftover)

	if err := os.MkdirAll(interviewOutputDir, 0o755); err != nil {
		return "", "", stats, err
	}
	ts := time.Now().Format("20060102-150405")
	mainPath := filepath.Join(interviewOutputDir, fmt.Sprintf("notes-%s.md", ts))
	otherPath := filepath.Join(interviewOutputDir, fmt.Sprintf("notes-%s-other.md", ts))

	mainContent := renderMainMarkdown(raw, intro, groupings, groupBuckets, parents, stats, maxQuestionsPerLeaf)
	if err := os.WriteFile(mainPath, []byte(mainContent), 0o644); err != nil {
		return "", "", stats, err
	}

	otherContent := renderOtherMarkdown(raw, leftover, stats)
	if err := os.WriteFile(otherPath, []byte(otherContent), 0o644); err != nil {
		return "", "", stats, err
	}
	return mainPath, otherPath, stats, nil
}

// renderMainMarkdown 支持两种渲染：
//   - parents == nil 或空：扁平 H2 模式，每个 grouping 一个 H2，单组超过 maxQuestionsPerLeaf 拆 ### 子段。
//   - parents 非空：两层 H2 父 / H3 细，每个细标题对应一个 grouping。
func renderMainMarkdown(raw *interviewRaw, intro string, groupings []assembleGrouping, buckets [][]interviewQuestion, parents []parentGroup, stats assembleStats, maxQuestionsPerLeaf int) string {
	bucketByTitle := make(map[string][]interviewQuestion, len(groupings))
	groupingByTitle := make(map[string]int, len(groupings))
	for i, g := range groupings {
		bucketByTitle[g.Title] = buckets[i]
		groupingByTitle[g.Title] = i
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s 面试题集\n\n", raw.Topic)
	fmt.Fprintf(&b, "> 已分类 %d / %d 道去重原题，分 %d 组（其余 %d 道见 `notes-...-other.md`）\n",
		stats.assigned, stats.total, len(groupings), stats.other)
	b.WriteString("> 数据来源：本地 RAG 知识库（牛客面经）\n\n")

	if intro != "" {
		b.WriteString(intro)
		b.WriteString("\n\n")
	}

	if len(parents) > 0 {
		renderHierarchical(&b, parents, bucketByTitle, maxQuestionsPerLeaf)
	} else {
		renderFlat(&b, groupings, buckets, maxQuestionsPerLeaf)
	}
	return b.String()
}

func renderFlat(b *strings.Builder, groupings []assembleGrouping, buckets [][]interviewQuestion, maxQuestionsPerLeaf int) {
	b.WriteString("## 目录\n\n")
	for i, g := range groupings {
		fmt.Fprintf(b, "%d. %s（%d 题）\n", i+1, g.Title, len(buckets[i]))
	}
	b.WriteString("\n")

	for i, g := range groupings {
		fmt.Fprintf(b, "## %s\n\n", g.Title)
		writeQuestionsWithSubBins(b, buckets[i], g.Title, "###", maxQuestionsPerLeaf)
	}
}

func renderHierarchical(b *strings.Builder, parents []parentGroup, bucketByTitle map[string][]interviewQuestion, maxQuestionsPerLeaf int) {
	b.WriteString("## 目录\n\n")
	for i, p := range parents {
		total := 0
		for _, child := range p.Children {
			total += len(bucketByTitle[child])
		}
		fmt.Fprintf(b, "%d. %s（%d 题，%d 个细分）\n", i+1, p.Parent, total, len(p.Children))
		for _, child := range p.Children {
			fmt.Fprintf(b, "   - %s（%d 题）\n", child, len(bucketByTitle[child]))
		}
	}
	b.WriteString("\n")

	for _, p := range parents {
		fmt.Fprintf(b, "## %s\n\n", p.Parent)
		for _, child := range p.Children {
			questions := bucketByTitle[child]
			fmt.Fprintf(b, "### %s\n\n", child)
			writeQuestionsWithSubBins(b, questions, child, "####", maxQuestionsPerLeaf)
		}
	}
}

// writeQuestionsWithSubBins 单组超过 maxPerLeaf 时机械分桶，subHeaderPrefix 决定子标题层级（### 或 ####）。
func writeQuestionsWithSubBins(b *strings.Builder, entries []interviewQuestion, title, subHeaderPrefix string, maxPerLeaf int) {
	if len(entries) <= maxPerLeaf {
		writeQuestionList(b, entries)
		return
	}
	binCount := (len(entries) + maxPerLeaf - 1) / maxPerLeaf
	for i := 0; i < binCount; i++ {
		start := i * maxPerLeaf
		end := start + maxPerLeaf
		if end > len(entries) {
			end = len(entries)
		}
		fmt.Fprintf(b, "%s %s（%d/%d）\n\n", subHeaderPrefix, title, i+1, binCount)
		writeQuestionList(b, entries[start:end])
	}
}

func renderOtherMarkdown(raw *interviewRaw, leftover []interviewQuestion, stats assembleStats) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s 未分类题目\n\n", raw.Topic)
	fmt.Fprintf(&b, "> %d / %d 道题没有被任何 grouping 引用。检查这里看是否有遗漏的知识点。\n", stats.other, stats.total)
	b.WriteString("> 数据来源：本地 RAG 知识库（牛客面经）\n\n")

	if stats.unknownIDs > 0 {
		fmt.Fprintf(&b, "> ⚠ LLM 引用了 %d 个 raw 中不存在的 id（示例：%s），可能是输出截断或拼写错误。\n\n",
			stats.unknownIDs,
			strings.Join(stats.unknownIDExamples, ", "),
		)
	}

	writeQuestionList(&b, leftover)
	return b.String()
}

func writeQuestionList(b *strings.Builder, entries []interviewQuestion) {
	for _, e := range entries {
		fmt.Fprintf(b, "- %s\n", e.Text)
		// 暂时不输出来源链接（每条都带 [来源](url) 视觉嘈杂）。
		// raw JSON 中 SourceURL 仍保留，需要时打开下面这段即可。
		// if strings.TrimSpace(e.SourceURL) == "" {
		// 	fmt.Fprintf(b, "- %s\n", e.Text)
		// 	continue
		// }
		// fmt.Fprintf(b, "- %s [来源](%s)\n", e.Text, e.SourceURL)
	}
	b.WriteString("\n")
}

func sortQuestionsByCountDesc(list []interviewQuestion) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Count != list[j].Count {
			return list[i].Count > list[j].Count
		}
		return list[i].ID < list[j].ID
	})
}

func countAcrossGroups(groups [][]interviewQuestion) int {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	return total
}

// capRunes 把字符串按 rune 截到上限，超过加省略号。中文 1 rune ≈ 1 字（≈3 字节 UTF-8）。
// 仅用于给 LLM 的视图层防御，不修改 raw 落盘内容。
func capRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

// normalizeQuestion 用于跨帖去重：去空白、统一小写、去尾部标点和编号残留。
// 不做语义级合并（"介绍下 HashMap" 与 "讲讲 HashMap" 视为不同），保留原题面貌。
func normalizeQuestion(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Join(strings.Fields(s), "")
	s = strings.TrimRight(s, "?？。.,，;；:：")
	return s
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// ---------------- arg helpers ----------------

func asString(args map[string]any, key string) string {
	if v, ok := args[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func asStringSlice(args map[string]any, key string) []string {
	v, ok := args[key]
	if !ok {
		return nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func asInt(args map[string]any, key string, fallback int) int {
	v, ok := args[key]
	if !ok {
		return fallback
	}
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	}
	return fallback
}
