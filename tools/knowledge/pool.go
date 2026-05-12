package knowledge

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// PoolItem 一道题在 pool 里的形态。qid 稳定，跨 split 不变（split 只是把题在文件夹间搬）。
type PoolItem struct {
	QID       string `json:"qid"`        // q-{content_id}-{seq}，全局唯一
	Question  string `json:"question"`   // LLM 改写后的完整问句
	ContentID string `json:"content_id"` // 来源 content_id，回溯用
	Title     string `json:"title"`      // 来源面经标题，给后续 split LLM 当 hint
}

// MakeQID 给一道题生成稳定 ID。seq 是 content 内题目顺序。
func MakeQID(contentID string, seq int) string {
	return fmt.Sprintf("q-%s-%d", contentID, seq)
}

// AppendToPool 把一批题追加写到 {treeDir}/{path}/questions.jsonl。
// path 用 "/" 分隔，转换成跨平台文件路径。文件不存在自动建目录。
func AppendToPool(treeDir, path string, items []PoolItem) error {
	if len(items) == 0 {
		return nil
	}
	dir := filepath.Join(treeDir, filepath.FromSlash(path))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(dir, "questions.jsonl")
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, item := range items {
		line, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(f, string(line)); err != nil {
			return err
		}
	}
	return nil
}

// LoadPool 读一个 path 的 questions.jsonl 全量。文件不存在返回 nil。
func LoadPool(treeDir, path string) ([]PoolItem, error) {
	file := filepath.Join(treeDir, filepath.FromSlash(path), "questions.jsonl")
	data, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []PoolItem
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var item PoolItem
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			return nil, fmt.Errorf("解析 %s 失败: %w", file, err)
		}
		out = append(out, item)
	}
	return out, nil
}

// WritePool 全量覆盖写。split 把父 pool 重新整理后用这个落盘。
func WritePool(treeDir, path string, items []PoolItem) error {
	dir := filepath.Join(treeDir, filepath.FromSlash(path))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(dir, "questions.jsonl")
	tmp := file + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	for _, item := range items {
		line, err := json.Marshal(item)
		if err != nil {
			f.Close()
			return err
		}
		if _, err := fmt.Fprintln(f, string(line)); err != nil {
			f.Close()
			return err
		}
	}
	f.Close()
	return os.Rename(tmp, file)
}

// PoolInfo 一个路径的 pool 摘要。
type PoolInfo struct {
	Path  string
	Count int // 该路径直挂的题数（不含子目录）
}

// WalkAllPaths 扫整个 tree，返回所有有 questions.jsonl 的路径 + 题数。
// 用于：
//   - ingest 前给 LLM 注入 "现存路径清单"
//   - 决定哪些 pool 需要 split
//
// 路径相对 treeDir，用 "/" 分隔。
func WalkAllPaths(treeDir string) ([]PoolInfo, error) {
	var out []PoolInfo
	err := filepath.Walk(treeDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if info.Name() != "questions.jsonl" {
			return nil
		}
		rel, err := filepath.Rel(treeDir, filepath.Dir(p))
		if err != nil {
			return err
		}
		path := filepath.ToSlash(rel)
		count, err := countLines(p)
		if err != nil {
			return err
		}
		out = append(out, PoolInfo{Path: path, Count: count})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func countLines(file string) (int, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	n := 0
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n, nil
}
