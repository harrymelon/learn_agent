package knowledge

import (
	"fmt"
	"sort"
	"strings"
)

// RenderTree 把当前 tree 渲染成缩进文本：
//
//	服务端技术/
//	  AI/
//	    Agent/                                  5
//	    LLM/                                   13
//	  中间件/
//	    关系型数据库/                          17
//	    缓存/                                   0
//	      LRU缓存淘汰策略/                      3
//	      ...
//
// 每个节点附自身 questions.jsonl 行数（不含子目录）。子目录在父行下面缩进展示。
func RenderTree(treeDir string) (string, error) {
	infos, err := WalkAllPaths(treeDir)
	if err != nil {
		return "", err
	}

	// path -> count（包括 count=0 的中间节点）
	count := map[string]int{}
	allPaths := map[string]struct{}{}
	for _, info := range infos {
		count[info.Path] = info.Count
		// 把所有父路径也注册进去（即便父没有 questions.jsonl 也展示）
		parts := strings.Split(info.Path, "/")
		for i := 1; i <= len(parts); i++ {
			allPaths[strings.Join(parts[:i], "/")] = struct{}{}
		}
	}

	pathList := make([]string, 0, len(allPaths))
	for p := range allPaths {
		pathList = append(pathList, p)
	}
	sort.Strings(pathList)

	var sb strings.Builder
	totalQ := 0
	totalLeaf := 0
	children := map[string][]string{}
	for _, p := range pathList {
		depth := strings.Count(p, "/")
		name := p
		if i := strings.LastIndex(p, "/"); i >= 0 {
			name = p[i+1:]
			parent := p[:i]
			children[parent] = append(children[parent], p)
		} else {
			children[""] = append(children[""], p)
		}
		c := count[p]
		totalQ += c
		if c > 0 {
			totalLeaf++
		}
		fmt.Fprintf(&sb, "%s%s/ (%d)\n", strings.Repeat("  ", depth), name, c)
	}
	fmt.Fprintf(&sb, "\n[summary] %d 节点, %d 道题\n", totalLeaf, totalQ)
	if audit := smallLeafAudit(count, children); len(audit) > 0 {
		sb.WriteString("[audit] 可能可合并的小 leaf（题数小且同级明显更大，建议人工看一眼）:\n")
		for _, line := range audit {
			sb.WriteString("- ")
			sb.WriteString(line)
			sb.WriteString("\n")
		}
	}
	return sb.String(), nil
}

func smallLeafAudit(count map[string]int, children map[string][]string) []string {
	type candidate struct {
		path        string
		count       int
		parentTotal int
		maxSibling  int
	}
	var candidates []candidate
	for parent, siblings := range children {
		if parent == "" || len(siblings) < 2 {
			continue
		}
		parentTotal := 0
		maxSibling := 0
		for _, sib := range siblings {
			c := count[sib]
			parentTotal += c
			if c > maxSibling {
				maxSibling = c
			}
		}
		for _, p := range siblings {
			if len(children[p]) > 0 {
				continue
			}
			c := count[p]
			if c <= 0 || c > 8 {
				continue
			}
			if parentTotal < 40 && maxSibling < 20 {
				continue
			}
			candidates = append(candidates, candidate{
				path:        p,
				count:       c,
				parentTotal: parentTotal,
				maxSibling:  maxSibling,
			})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		di := candidates[i].maxSibling - candidates[i].count
		dj := candidates[j].maxSibling - candidates[j].count
		if di != dj {
			return di > dj
		}
		return candidates[i].path < candidates[j].path
	})
	limit := min(len(candidates), 20)
	out := make([]string, 0, limit)
	for _, c := range candidates[:limit] {
		out = append(out, fmt.Sprintf("%s (%d题，同级最大%d题，父级直挂合计%d题)", c.path, c.count, c.maxSibling, c.parentTotal))
	}
	return out
}
