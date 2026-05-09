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
	"time"

	"learn_agent/job"
	"learn_agent/model"
)

// 面经题集生成走 two-pass：
//   - fetch_interview_notes：调 RAG → 按 doc_id 去重 → 行切清洗 → 写 raw JSON → 返回 section_index 给 LLM。
//   - assemble_interview_notes：吃 LLM 给的目录与引言，套模板写最终 MD 文件。
//
// LLM 全程不接触全部题目正文，只看 section_index 摘要，避免大输出 token 时长导致超时。

const (
	interviewRAGURL         = "http://127.0.0.1:18080/search"
	interviewRAGTimeout     = 30 * time.Second
	interviewDefaultTopK    = 20
	interviewSampleSize     = 3
	interviewLLMResultBytes = 64 * 1024
	interviewOutputDir      = "data"
	// 给 LLM 看的题目正文 rune 上限。原文超长（往往是 chunk 没切干净混入元信息）会被截断加省略号。
	// raw 文件仍保留原文，assemble 写最终 MD 时用原文；这里 cap 仅作用于 LLM 分类视图。
	// 80 char 已足够 LLM 识别题目主题做分类，超过就是为了"读完整题"，不是分类需要。
	interviewLLMQuestionRuneLimit = 80
	// 迭代检索硬上限。LLM 在 Skill 里被指示 3 轮内收敛；代码 enforce 防失控。
	interviewMaxRounds = 3
	interviewBatchSize = 40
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
			spec := interviewNotesWorkflowSpec{
				Topic:    strings.TrimSpace(asString(args, "topic")),
				Query:    strings.TrimSpace(asString(args, "query")),
				Keywords: asStringSlice(args, "keywords"),
				TopK:     asInt(args, "top_k", interviewDefaultTopK),
			}
			if spec.Topic == "" {
				return "", fmt.Errorf("缺少参数: topic")
			}
			if spec.Query == "" {
				return "", fmt.Errorf("缺少参数: query")
			}

			started := manager.Start(context.Background(), "interview_notes", func(jobCtx context.Context, reporter job.Reporter) (map[string]any, error) {
				return runInterviewNotesWorkflow(jobCtx, reporter, llm, spec)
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
	Query    string   `json:"query"`
	Keywords []string `json:"keywords,omitempty"`
	TopK     int      `json:"top_k"`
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
	topK := asInt(args, "top_k", interviewDefaultTopK)
	previousPath := strings.TrimSpace(asString(args, "previous_raw_path"))

	raw, rawPath, seenChunks, seenDocs, err := loadOrInitRaw(topic, previousPath)
	if err != nil {
		return "", err
	}
	nQuestionsBefore := len(raw.Questions)

	response, err := callRAGSearch(ctx, ragSearchRequest{Query: query, Keywords: keywords, TopK: topK})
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
	if len(existing.Rounds) >= interviewMaxRounds {
		return nil, "", nil, nil, fmt.Errorf("已达迭代上限 %d 轮，请直接调 assemble_interview_notes", interviewMaxRounds)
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
		body.TopK = interviewDefaultTopK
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

	allViews := make([]questionView, 0, len(raw.Questions))
	for _, q := range raw.Questions {
		allViews = append(allViews, questionView{
			ID:        q.ID,
			Text:      capRunes(q.Text, interviewLLMQuestionRuneLimit),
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
		MaxRounds:       interviewMaxRounds,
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
		"硬上限 3 轮，超过后代码会拒绝继续。",
	}, " ")
}

func nextStepHintLaterRound(r fetchRound) string {
	if r.Round >= interviewMaxRounds {
		return "已到迭代上限，无论 candidate_keywords 如何，都必须直接进入分类阶段调 assemble_interview_notes。"
	}
	return strings.Join([]string{
		"再次评估 candidate_keywords。注意：本轮只返回 new_questions（增量），完整列表你已经在 round 1 的对话历史里见过。",
		"若仍有用户原意范围内的新词 → 再调一轮 fetch（previous_raw_path 仍传同一个）。",
		"若新增题数 < 5 或无相关候选 → 收敛，调 assemble_interview_notes。",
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

type taxonomyPlan struct {
	Titles []string `json:"titles"`
}

func runInterviewNotesWorkflow(ctx context.Context, reporter job.Reporter, llm LLMClient, spec interviewNotesWorkflowSpec) (map[string]any, error) {
	rawPath := filepath.Join(interviewOutputDir, fmt.Sprintf("notes-raw-%s.json", time.Now().Format("20060102-150405")))
	raw := &interviewRaw{Topic: spec.Topic}
	seenChunks := map[string]struct{}{}
	seenDocs := map[string]struct{}{}
	keywords := uniqueStrings(spec.Keywords)
	if spec.TopK <= 0 {
		spec.TopK = interviewDefaultTopK
	}

	for roundIndex := 1; roundIndex <= interviewMaxRounds; roundIndex++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reporter.Progress("retrieve", fmt.Sprintf("检索第 %d 轮", roundIndex), map[string]any{
			"round":    roundIndex,
			"keywords": keywords,
		})

		nQuestionsBefore := len(raw.Questions)
		response, err := callRAGSearch(ctx, ragSearchRequest{Query: spec.Query, Keywords: keywords, TopK: spec.TopK})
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

		if roundIndex >= interviewMaxRounds || nNewQuestions < 5 || len(round.CandidateKeywords) == 0 {
			break
		}
		decision, err := judgeSearchDecision(ctx, llm, spec.Topic, keywords, round)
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

	reporter.Progress("taxonomy", "规划分类目录", map[string]any{
		"n_questions": len(raw.Questions),
	})
	taxonomy := planTaxonomy(ctx, llm, spec.Topic, raw.Questions)
	reporter.Progress("classify", "开始批量分类题目", map[string]any{
		"batch_size": interviewBatchSize,
		"n_batches":  (len(raw.Questions) + interviewBatchSize - 1) / interviewBatchSize,
	})

	groupings := []assembleGrouping{}
	for start := 0; start < len(raw.Questions); start += interviewBatchSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := start + interviewBatchSize
		if end > len(raw.Questions) {
			end = len(raw.Questions)
		}
		batch := raw.Questions[start:end]
		batchGroupings, err := classifyQuestionBatch(ctx, llm, spec.Topic, taxonomy, batch)
		if err != nil {
			return nil, err
		}
		groupings = mergeGroupings(groupings, batchGroupings)
		reporter.Progress("classify", fmt.Sprintf("已分类 %d/%d 题", end, len(raw.Questions)), map[string]any{
			"done":     end,
			"total":    len(raw.Questions),
			"n_groups": len(groupings),
		})
	}

	intro := writeWorkflowIntro(ctx, llm, spec.Topic, raw, groupings)
	mainPath, otherPath, stats, err := writeInterviewFinalMarkdown(raw, intro, groupings)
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
		"n_groups":       stats.groups,
		"n_rounds":       len(raw.Rounds),
		"n_unknown_ids":  stats.unknownIDs,
		"llm_model":      llm.ModelName(),
		"workflow_kind":  "interview_notes",
		"workflow_stage": "done",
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

func planTaxonomy(ctx context.Context, llm LLMClient, topic string, questions []interviewQuestion) []string {
	sample := questions
	if len(sample) > 40 {
		sample = sample[:40]
	}
	messages := []model.Message{
		{Role: "system", Content: "你只输出 JSON，不输出解释。为面经题集规划 6-10 个具体知识点分类标题。"},
		{Role: "user", Content: fmt.Sprintf("主题: %s\n题目样本:\n%s\n输出 JSON: {\"titles\":[\"分类标题\"]}", topic, renderQuestionIndex(sample))},
	}
	message, err := llm.Chat(ctx, messages, nil)
	if err != nil {
		return defaultTaxonomy(topic)
	}
	var plan taxonomyPlan
	if err := unmarshalJSONFromText(message.Content, &plan); err != nil || len(plan.Titles) == 0 {
		return defaultTaxonomy(topic)
	}
	return uniqueStrings(plan.Titles)
}

func classifyQuestionBatch(ctx context.Context, llm LLMClient, topic string, taxonomy []string, questions []interviewQuestion) ([]assembleGrouping, error) {
	messages := []model.Message{
		{Role: "system", Content: "你只输出 JSON，不输出解释。把每个 question_id 分到最合适的分类标题；无法判断的不要输出，代码会放入其它。"},
		{Role: "user", Content: fmt.Sprintf("主题: %s\n可用分类:\n%s\n待分类题目:\n%s\n输出 JSON 数组: [{\"title\":\"分类标题\",\"question_ids\":[\"q1\"]}]", topic, strings.Join(taxonomy, "\n"), renderQuestionIndex(questions))},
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

func writeWorkflowIntro(ctx context.Context, llm LLMClient, topic string, raw *interviewRaw, groupings []assembleGrouping) string {
	messages := []model.Message{
		{Role: "system", Content: "输出 5-8 句中文引言，工程化语气，不要 emoji，不要标题。"},
		{Role: "user", Content: fmt.Sprintf("主题: %s\n题目数: %d\n分组数: %d\n请写面经题集开篇引言。", topic, len(raw.Questions), len(groupings))},
	}
	message, err := llm.Chat(ctx, messages, nil)
	if err != nil || strings.TrimSpace(message.Content) == "" {
		return fmt.Sprintf("本文档围绕 %s 相关面试题进行整理，按知识点聚合题目，便于按模块复习和查漏补缺。题目来源于检索到的面经片段，保留原始问法，分类结果用于辅助建立复习路径。", topic)
	}
	return strings.TrimSpace(message.Content)
}

func renderQuestionIndex(questions []interviewQuestion) string {
	lines := make([]string, 0, len(questions))
	for _, q := range questions {
		lines = append(lines, fmt.Sprintf("- %s: %s", q.ID, capRunes(q.Text, interviewLLMQuestionRuneLimit)))
	}
	return strings.Join(lines, "\n")
}

func defaultTaxonomy(topic string) []string {
	return []string{
		topic + " 基础概念",
		topic + " 架构设计",
		topic + " 工程实现",
		topic + " 工具调用",
		topic + " RAG 与记忆",
		topic + " 生产问题",
		topic + " 评估与优化",
	}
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

	mainPath, otherPath, stats, err := writeInterviewFinalMarkdown(raw, intro, groupings)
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
// 未被任何 grouping 引用的题目自动进 other 文档，方便检查知识点是否还有缺漏。
// LLM 给的 id 在 raw 里找不到时记入 unknownIDs，向 LLM 反馈但不阻断生成。
func writeInterviewFinalMarkdown(raw *interviewRaw, intro string, groupings []assembleGrouping) (string, string, assembleStats, error) {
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

	mainContent := renderMainMarkdown(raw, intro, groupings, groupBuckets, stats)
	if err := os.WriteFile(mainPath, []byte(mainContent), 0o644); err != nil {
		return "", "", stats, err
	}

	otherContent := renderOtherMarkdown(raw, leftover, stats)
	if err := os.WriteFile(otherPath, []byte(otherContent), 0o644); err != nil {
		return "", "", stats, err
	}
	return mainPath, otherPath, stats, nil
}

func renderMainMarkdown(raw *interviewRaw, intro string, groupings []assembleGrouping, buckets [][]interviewQuestion, stats assembleStats) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s 面试题集\n\n", raw.Topic)
	fmt.Fprintf(&b, "> 已分类 %d / %d 道去重原题，分 %d 组（其余 %d 道见 `notes-...-other.md`）\n", stats.assigned, stats.total, len(groupings), stats.other)
	b.WriteString("> 数据来源：本地 RAG 知识库（牛客面经）\n\n")

	if intro != "" {
		b.WriteString(intro)
		b.WriteString("\n\n")
	}

	b.WriteString("## 目录\n\n")
	for i, g := range groupings {
		fmt.Fprintf(&b, "%d. %s（%d 题）\n", i+1, g.Title, len(buckets[i]))
	}
	b.WriteString("\n")

	for i, g := range groupings {
		fmt.Fprintf(&b, "## %s\n\n", g.Title)
		writeQuestionList(&b, buckets[i])
	}
	return b.String()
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
