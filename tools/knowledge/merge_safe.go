package knowledge

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

type MergeSafeOptions struct {
	TreeDir string `json:"tree_dir"`
	DryRun  bool   `json:"dry_run"`
}

type MergeSafeCandidate struct {
	Kind        string `json:"kind"`
	SourcePath  string `json:"source_path"`
	SourceCount int    `json:"source_count"`
	TargetPath  string `json:"target_path"`
	TargetCount int    `json:"target_count"`
	Reason      string `json:"reason"`
}

type MergeSafeStats struct {
	PoolCount      int      `json:"pool_count"`
	TotalQuestions int      `json:"total_questions"`
	UniqueQIDs     int      `json:"unique_qids"`
	DuplicateQIDs  []string `json:"duplicate_qids,omitempty"`
	EmptyQIDs      []string `json:"empty_qids,omitempty"`
}

type MergeSafeResult struct {
	DryRun     bool                 `json:"dry_run"`
	Before     MergeSafeStats       `json:"before"`
	After      *MergeSafeStats      `json:"after,omitempty"`
	Candidates []MergeSafeCandidate `json:"candidates"`
	Applied    []MergeSafeCandidate `json:"applied,omitempty"`
	Deleted    []string             `json:"deleted,omitempty"`
}

func RunMergeSafe(opts MergeSafeOptions) (MergeSafeResult, error) {
	if opts.TreeDir == "" {
		opts.TreeDir = "../knowledge/tree"
	}
	res := MergeSafeResult{DryRun: opts.DryRun}

	before, beforeSet, err := snapshotQIDs(opts.TreeDir)
	if err != nil {
		return res, err
	}
	if err := validateStats("before", before); err != nil {
		return res, err
	}
	res.Before = before

	candidates, err := FindMergeSafeCandidates(opts.TreeDir)
	if err != nil {
		return res, err
	}
	res.Candidates = candidates
	if opts.DryRun || len(candidates) == 0 {
		return res, nil
	}

	for _, c := range candidates {
		if err := mergePool(opts.TreeDir, c.SourcePath, c.TargetPath); err != nil {
			return res, err
		}
		res.Applied = append(res.Applied, c)
	}
	deleted, err := CleanupEmptyPools(opts.TreeDir)
	if err != nil {
		return res, err
	}
	res.Deleted = deleted

	after, afterSet, err := snapshotQIDs(opts.TreeDir)
	if err != nil {
		return res, err
	}
	res.After = &after
	if err := validateStats("after", after); err != nil {
		return res, err
	}
	if err := compareQIDSets(before, beforeSet, after, afterSet); err != nil {
		return res, err
	}
	return res, nil
}

func FindMergeSafeCandidates(treeDir string) ([]MergeSafeCandidate, error) {
	infos, err := WalkAllPaths(treeDir)
	if err != nil {
		return nil, err
	}
	countByPath := make(map[string]int, len(infos))
	for _, info := range infos {
		countByPath[info.Path] = info.Count
	}

	bySource := map[string]MergeSafeCandidate{}
	selfNestedSources := map[string]struct{}{}
	selfNestedTargets := map[string]struct{}{}
	for _, info := range infos {
		target := repeatedSegmentTarget(info.Path)
		if target == "" || target == info.Path {
			continue
		}
		if _, ok := countByPath[target]; !ok && !dirExists(filepath.Join(treeDir, filepath.FromSlash(target))) {
			continue
		}
		bySource[info.Path] = MergeSafeCandidate{
			Kind:        "self_nested",
			SourcePath:  info.Path,
			SourceCount: info.Count,
			TargetPath:  target,
			TargetCount: countByPath[target],
			Reason:      "路径中出现重复目录名，折叠到去重后的路径",
		}
		selfNestedSources[info.Path] = struct{}{}
		selfNestedTargets[target] = struct{}{}
	}

	byLeaf := map[string][]PoolInfo{}
	for _, info := range infos {
		leaf := normalizedName(lastPathPart(info.Path))
		if leaf == "" {
			continue
		}
		byLeaf[leaf] = append(byLeaf[leaf], info)
	}
	for _, group := range byLeaf {
		if len(group) < 2 {
			continue
		}
		for _, source := range group {
			if _, exists := bySource[source.Path]; exists {
				continue
			}
			if _, isSelfTarget := selfNestedTargets[source.Path]; isSelfTarget {
				continue
			}
			target, ok := bestAncestorLeafTarget(source, group)
			if !ok {
				continue
			}
			if _, isSelfSource := selfNestedSources[target.Path]; isSelfSource {
				continue
			}
			bySource[source.Path] = MergeSafeCandidate{
				Kind:        "same_leaf_ancestor",
				SourcePath:  source.Path,
				SourceCount: source.Count,
				TargetPath:  target.Path,
				TargetCount: target.Count,
				Reason:      "同名 leaf 位于祖先/后代主题关系中，且少题路径并入多题路径",
			}
		}
	}

	out := make([]MergeSafeCandidate, 0, len(bySource))
	for _, c := range bySource {
		if c.SourcePath != c.TargetPath {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].SourcePath < out[j].SourcePath
	})
	return out, nil
}

func bestAncestorLeafTarget(source PoolInfo, group []PoolInfo) (PoolInfo, bool) {
	var best PoolInfo
	found := false
	sourceParent := parentPoolPath(source.Path)
	for _, target := range group {
		if target.Path == source.Path || target.Count < source.Count {
			continue
		}
		targetParent := parentPoolPath(target.Path)
		if sourceParent == targetParent {
			continue
		}
		if isPathAncestor(source.Path, target.Path) || isPathAncestor(target.Path, source.Path) {
			continue
		}
		if !isPathAncestor(sourceParent, targetParent) && !isPathAncestor(targetParent, sourceParent) {
			continue
		}
		if !found || target.Count > best.Count || (target.Count == best.Count && strings.Count(target.Path, "/") > strings.Count(best.Path, "/")) {
			best = target
			found = true
		}
	}
	return best, found
}

func mergePool(treeDir, sourcePath, targetPath string) error {
	sourceItems, err := LoadPool(treeDir, sourcePath)
	if err != nil {
		return err
	}
	targetItems, err := LoadPool(treeDir, targetPath)
	if err != nil {
		return err
	}
	merged := make([]PoolItem, 0, len(targetItems)+len(sourceItems))
	seen := map[string]struct{}{}
	for _, item := range targetItems {
		if item.QID != "" {
			seen[item.QID] = struct{}{}
		}
		merged = append(merged, item)
	}
	for _, item := range sourceItems {
		if item.QID != "" {
			if _, exists := seen[item.QID]; exists {
				return fmt.Errorf("merge would duplicate qid %s from %s into %s", item.QID, sourcePath, targetPath)
			}
			seen[item.QID] = struct{}{}
		}
		merged = append(merged, item)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].QID < merged[j].QID
	})
	if err := WritePool(treeDir, targetPath, merged); err != nil {
		return err
	}
	return WritePool(treeDir, sourcePath, nil)
}

func snapshotQIDs(treeDir string) (MergeSafeStats, map[string]struct{}, error) {
	infos, err := WalkAllPaths(treeDir)
	if err != nil {
		return MergeSafeStats{}, nil, err
	}
	stats := MergeSafeStats{PoolCount: len(infos)}
	seen := map[string]struct{}{}
	dupes := map[string]struct{}{}
	empty := map[string]struct{}{}
	for _, info := range infos {
		items, err := LoadPool(treeDir, info.Path)
		if err != nil {
			return stats, nil, err
		}
		stats.TotalQuestions += len(items)
		for _, item := range items {
			qid := strings.TrimSpace(item.QID)
			if qid == "" {
				empty[info.Path] = struct{}{}
				continue
			}
			if _, exists := seen[qid]; exists {
				dupes[qid] = struct{}{}
				continue
			}
			seen[qid] = struct{}{}
		}
	}
	stats.UniqueQIDs = len(seen)
	stats.DuplicateQIDs = sortedKeys(dupes)
	stats.EmptyQIDs = sortedKeys(empty)
	return stats, seen, nil
}

func validateStats(label string, stats MergeSafeStats) error {
	if len(stats.EmptyQIDs) > 0 {
		return fmt.Errorf("%s snapshot has empty qid rows in %v", label, stats.EmptyQIDs)
	}
	if len(stats.DuplicateQIDs) > 0 {
		return fmt.Errorf("%s snapshot has duplicate qids: %v", label, stats.DuplicateQIDs)
	}
	if stats.TotalQuestions != stats.UniqueQIDs {
		return fmt.Errorf("%s snapshot question/qid mismatch: total=%d unique_qids=%d", label, stats.TotalQuestions, stats.UniqueQIDs)
	}
	return nil
}

func compareQIDSets(before MergeSafeStats, beforeSet map[string]struct{}, after MergeSafeStats, afterSet map[string]struct{}) error {
	if before.TotalQuestions != after.TotalQuestions {
		return fmt.Errorf("question count changed: before=%d after=%d", before.TotalQuestions, after.TotalQuestions)
	}
	if before.UniqueQIDs != after.UniqueQIDs {
		return fmt.Errorf("unique qid count changed: before=%d after=%d", before.UniqueQIDs, after.UniqueQIDs)
	}
	var missing []string
	for qid := range beforeSet {
		if _, ok := afterSet[qid]; !ok {
			missing = append(missing, qid)
		}
	}
	var extra []string
	for qid := range afterSet {
		if _, ok := beforeSet[qid]; !ok {
			extra = append(extra, qid)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		return fmt.Errorf("qid set changed: missing=%v extra=%v", missing, extra)
	}
	return nil
}

func repeatedSegmentTarget(path string) string {
	parts := strings.Split(path, "/")
	seen := map[string]int{}
	for i, part := range parts {
		key := normalizedName(part)
		if key == "" {
			continue
		}
		if _, exists := seen[key]; exists {
			out := append([]string{}, parts[:i]...)
			out = append(out, parts[i+1:]...)
			return strings.Join(out, "/")
		}
		seen[key] = i
	}
	return ""
}

func normalizedName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case '與':
			r = '与'
		}
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	out = strings.ReplaceAll(out, "基础知识", "基础")
	out = strings.ReplaceAll(out, "基础使用", "基础")
	out = strings.ReplaceAll(out, "问题", "")
	out = strings.ReplaceAll(out, "原理", "")
	out = strings.ReplaceAll(out, "机制", "")
	return out
}

func lastPathPart(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

func isPathAncestor(parent, child string) bool {
	if parent == "" {
		return child != ""
	}
	return child == parent || strings.HasPrefix(child, parent+"/")
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func FormatMergeSafeResult(res MergeSafeResult) string {
	blob, _ := json.MarshalIndent(res, "", "  ")
	return string(blob)
}
