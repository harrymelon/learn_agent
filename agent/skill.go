package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Skill 是任务说明书。每个 Skill 对应 skills/<name>/SKILL.md，
// Agent 启动时加载并拼到 system prompt 末尾。
//
// MVP 设计：不引入运行时触发器、不做 SkillRegistry，触发时机写在 SKILL.md 里由 LLM 判断。
// 等内容稳定再考虑按工具 / 按主题做条件注入。
type Skill struct {
	Name    string
	Content string
}

// loadSkills 扫描 dir 下每个子目录里的 SKILL.md。目录缺失或读失败都不阻断启动，只是返回更少 skill。
func loadSkills(dir string) []Skill {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	skills := make([]Skill, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		path := filepath.Join(dir, entry.Name(), "SKILL.md")
		content, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		skills = append(skills, Skill{
			Name:    entry.Name(),
			Content: strings.TrimSpace(string(content)),
		})
	}

	return skills
}

// composeSystemPrompt 把基础指令和 skills 拼成一条 system message。
// 用 `---` 分隔 + skill 名作小标题，方便 LLM 按 skill 定位规则。
func composeSystemPrompt(base string, skills []Skill) string {
	if len(skills) == 0 {
		return base
	}

	parts := []string{base}
	for _, skill := range skills {
		parts = append(parts, fmt.Sprintf("---\n## Skill: %s\n\n%s", skill.Name, skill.Content))
	}
	return strings.Join(parts, "\n\n")
}
