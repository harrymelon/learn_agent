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
	for _, p := range pathList {
		depth := strings.Count(p, "/")
		name := p
		if i := strings.LastIndex(p, "/"); i >= 0 {
			name = p[i+1:]
		}
		c := count[p]
		totalQ += c
		if c > 0 {
			totalLeaf++
		}
		fmt.Fprintf(&sb, "%s%s/ (%d)\n", strings.Repeat("  ", depth), name, c)
	}
	fmt.Fprintf(&sb, "\n[summary] %d 节点, %d 道题\n", totalLeaf, totalQ)
	return sb.String(), nil
}
