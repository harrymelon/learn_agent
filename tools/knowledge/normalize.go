package knowledge

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// 翻译自 question_search/src/nowcoder_tool/normalize.py。
// 只保留我们 ingest pipeline 真正需要的清洗 + 拆行能力，省掉那边的 doc/chunk 数据模型。

var (
	imgTagRe       = regexp.MustCompile(`(?i)<img\b.*`)
	aTagOpenRe     = regexp.MustCompile(`(?i)<a\b[^>]*>`)
	aTagCloseRe    = regexp.MustCompile(`(?i)</a>`)
	inlineNumberRe = regexp.MustCompile(`(\d+\s*[\.、])\s*`)
	emojiRe        = regexp.MustCompile("[\U0001F300-\U0001FAFF\U00002600-\U000027BF\U0001F000-\U0001F2FF]+")
)

// RawRecord 对应 list_data_full.jsonl 一行。其它字段对 ingest 没用，丢掉。
type RawRecord struct {
	ContentID      string `json:"content_id"`
	Title          string `json:"title"`
	ContentPreview string `json:"content_preview"`
	ContentType    int    `json:"content_type"`
}

// ReadRawJSONL 流式读取 list_data_full.jsonl。
// 把 content_id 缺失或 content_preview 全空的行丢掉（不可分类）。
func ReadRawJSONL(path string) ([]RawRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败: %w", path, err)
	}
	var out []RawRecord
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec RawRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("第 %d 行 JSON 解析失败: %w", i+1, err)
		}
		if rec.ContentID == "" {
			continue
		}
		if strings.TrimSpace(rec.ContentPreview) == "" {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

// CleanLine 去掉牛客表情和用户卡片 HTML 标签，emoji 也丢掉（不影响题目识别）。
func CleanLine(line string) string {
	line = imgTagRe.ReplaceAllString(line, "")
	line = aTagOpenRe.ReplaceAllString(line, "")
	line = aTagCloseRe.ReplaceAllString(line, "")
	line = emojiRe.ReplaceAllString(line, "")
	return strings.TrimSpace(line)
}

// SplitToCandidateLines 把 content_preview 切成"候选问题行"。
// 三步走：
//  1. 按 \n 切（73% 的 row 自带换行）
//  2. 每段再按 "1. 2. 3." 内联编号切（cover 27% 无换行的口水文）
//  3. 每段清洗 + 丢空
//
// 输出仍可能不是干净的"原子问题"——口水段、回答陈述都会混在里面，
// 后续走 LLM 抽取阶段再过滤。这里只负责把超长段落切成可处理的片段。
func SplitToCandidateLines(preview string) []string {
	var out []string
	for raw := range strings.SplitSeq(preview, "\n") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		// 内联编号切：1. 自我介绍 2. 项目深挖 → 两段
		parts := inlineNumberRe.Split(raw, -1)
		for _, p := range parts {
			p = CleanLine(p)
			if p == "" {
				continue
			}
			out = append(out, p)
		}
	}
	return out
}
