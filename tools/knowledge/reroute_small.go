package knowledge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"learn_agent/process"
)

type RerouteSmallCandidate struct {
	Path                string  `json:"path"`
	Count               int     `json:"count"`
	Docs                int     `json:"docs"`
	Parent              string  `json:"parent"`
	SiblingTotal        int     `json:"sibling_total"`
	MaxSiblingCount     int     `json:"max_sibling_count"`
	SiblingRatio        float64 `json:"sibling_ratio"`
	SiblingRatioPercent string  `json:"sibling_ratio_percent"`
}

type RerouteSmallResult struct {
	DryRun     bool                    `json:"dry_run"`
	Candidates []RerouteSmallCandidate `json:"candidates"`
	Reroutes   []RerouteResult         `json:"reroutes,omitempty"`
	Splits     []SplitResult           `json:"splits,omitempty"`
	Deleted    []string                `json:"deleted,omitempty"`
	Err        string                  `json:"err,omitempty"`
}

// RerouteSmall 找出明显偏小的 pool，复用现有 reroute 逻辑搬题，并清理空节点。
func (p *Pipeline) RerouteSmall(ctx context.Context, opts RerouteSmallOptions) (res RerouteSmallResult, err error) {
	opts = normalizeRerouteSmallOptions(opts)
	res.DryRun = opts.DryRun

	ctx, span := process.StartSpan(ctx, "workflow", "knowledge.reroute_small", map[string]any{
		"max_items":         opts.MaxItems,
		"max_docs":          opts.MaxDocs,
		"max_sibling_ratio": opts.MaxSiblingRatio,
		"min_sibling_total": opts.MinSiblingTotal,
		"limit":             opts.Limit,
		"dry_run":           opts.DryRun,
	})
	defer func() {
		span.End(err, map[string]any{
			"candidates": len(res.Candidates),
			"rerouted":   len(res.Reroutes),
			"deleted":    len(res.Deleted),
			"splits":     len(res.Splits),
		})
	}()

	candidates, err := p.FindSmallRerouteCandidates(opts)
	if err != nil {
		res.Err = err.Error()
		return res, err
	}
	res.Candidates = candidates
	if opts.DryRun || len(candidates) == 0 {
		return res, nil
	}

	splitThreshold := p.SplitThreshold
	p.SplitThreshold = 0
	defer func() { p.SplitThreshold = splitThreshold }()

	for _, c := range candidates {
		if err := ctx.Err(); err != nil {
			res.Err = err.Error()
			return res, err
		}
		process.Emit(ctx, "knowledge.reroute_small.candidate", map[string]any{
			"path":          c.Path,
			"count":         c.Count,
			"docs":          c.Docs,
			"sibling_total": c.SiblingTotal,
			"sibling_ratio": c.SiblingRatio,
		})
		rr, rrErr := p.Reroute(ctx, c.Path)
		res.Reroutes = append(res.Reroutes, rr)
		if rrErr != nil {
			deleted, cleanupErr := CleanupEmptyPools(p.TreeDir)
			res.Deleted = append(res.Deleted, deleted...)
			if cleanupErr != nil {
				res.Err = cleanupErr.Error()
				return res, cleanupErr
			}
			res.Err = rrErr.Error()
			return res, rrErr
		}
		deleted, cleanupErr := CleanupEmptyPools(p.TreeDir)
		res.Deleted = append(res.Deleted, deleted...)
		if cleanupErr != nil {
			res.Err = cleanupErr.Error()
			return res, cleanupErr
		}
	}

	if splitThreshold > 0 {
		p.SplitThreshold = splitThreshold
		splits, splitErr := p.autoSplit(ctx)
		res.Splits = splits
		if splitErr != nil {
			res.Err = splitErr.Error()
			return res, splitErr
		}
		p.SplitThreshold = 0
	}

	deleted, err := CleanupEmptyPools(p.TreeDir)
	res.Deleted = append(res.Deleted, deleted...)
	if err != nil {
		res.Err = err.Error()
		return res, err
	}
	return res, nil
}

func (p *Pipeline) FindSmallRerouteCandidates(opts RerouteSmallOptions) ([]RerouteSmallCandidate, error) {
	opts = normalizeRerouteSmallOptions(opts)

	infos, err := WalkAllPaths(p.TreeDir)
	if err != nil {
		return nil, err
	}

	byPath := make(map[string]PoolInfo, len(infos))
	siblings := map[string][]PoolInfo{}
	for _, info := range infos {
		byPath[info.Path] = info
		parent := parentPoolPath(info.Path)
		siblings[parent] = append(siblings[parent], info)
	}

	docCounts := map[string]int{}
	for _, info := range infos {
		if info.Count <= 0 || info.Count > opts.MaxItems {
			continue
		}
		items, err := LoadPool(p.TreeDir, info.Path)
		if err != nil {
			return nil, err
		}
		docCounts[info.Path] = uniqueDocCount(items)
	}

	var out []RerouteSmallCandidate
	for path, docs := range docCounts {
		info := byPath[path]
		if docs > opts.MaxDocs {
			continue
		}
		parent := parentPoolPath(path)
		if parent == "" {
			continue
		}
		sibs := siblings[parent]
		if len(sibs) < 2 {
			continue
		}
		siblingTotal := 0
		maxSibling := 0
		for _, sib := range sibs {
			siblingTotal += sib.Count
			if sib.Count > maxSibling {
				maxSibling = sib.Count
			}
		}
		if siblingTotal < opts.MinSiblingTotal {
			continue
		}
		ratio := float64(info.Count) / float64(siblingTotal)
		if ratio > opts.MaxSiblingRatio {
			continue
		}
		out = append(out, RerouteSmallCandidate{
			Path:                path,
			Count:               info.Count,
			Docs:                docs,
			Parent:              parent,
			SiblingTotal:        siblingTotal,
			MaxSiblingCount:     maxSibling,
			SiblingRatio:        ratio,
			SiblingRatioPercent: fmt.Sprintf("%.1f%%", ratio*100),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].SiblingRatio != out[j].SiblingRatio {
			return out[i].SiblingRatio < out[j].SiblingRatio
		}
		if out[i].Count != out[j].Count {
			return out[i].Count < out[j].Count
		}
		return out[i].Path < out[j].Path
	})
	if opts.Limit > 0 && len(out) > opts.Limit {
		out = out[:opts.Limit]
	}
	return out, nil
}

func normalizeRerouteSmallOptions(opts RerouteSmallOptions) RerouteSmallOptions {
	if opts.MaxItems <= 0 {
		opts.MaxItems = 5
	}
	if opts.MaxDocs <= 0 {
		opts.MaxDocs = 2
	}
	if opts.MaxSiblingRatio <= 0 {
		opts.MaxSiblingRatio = 0.10
	}
	if opts.MinSiblingTotal <= 0 {
		opts.MinSiblingTotal = 20
	}
	return opts
}

func uniqueDocCount(items []PoolItem) int {
	docs := map[string]struct{}{}
	missing := 0
	for _, item := range items {
		doc := strings.TrimSpace(item.ContentID)
		if doc == "" {
			missing++
			continue
		}
		docs[doc] = struct{}{}
	}
	return len(docs) + missing
}

func parentPoolPath(path string) string {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return ""
	}
	return path[:i]
}

// CleanupEmptyPools 删除空 questions.jsonl；若目录也随之变空，则继续删除空目录。
func CleanupEmptyPools(treeDir string) ([]string, error) {
	var deleted []string
	var dirs []string

	err := filepath.WalkDir(treeDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != treeDir {
				dirs = append(dirs, p)
			}
			return nil
		}
		if d.Name() != "questions.jsonl" {
			return nil
		}
		count, err := countLines(p)
		if err != nil {
			return err
		}
		if count != 0 {
			return nil
		}
		if err := os.Remove(p); err != nil {
			return err
		}
		rel, _ := filepath.Rel(treeDir, p)
		deleted = append(deleted, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return deleted, err
	}

	sort.Slice(dirs, func(i, j int) bool {
		return strings.Count(dirs[i], string(os.PathSeparator)) > strings.Count(dirs[j], string(os.PathSeparator))
	})
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return deleted, err
		}
		if len(entries) > 0 {
			continue
		}
		if err := os.Remove(dir); err != nil {
			return deleted, err
		}
		rel, _ := filepath.Rel(treeDir, dir)
		deleted = append(deleted, filepath.ToSlash(rel)+"/")
	}

	return deleted, nil
}
