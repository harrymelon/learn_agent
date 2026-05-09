package agent

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"learn_agent/model"
	"learn_agent/tools/builtin"
	"learn_agent/tools/interview"
)

const (
	DefaultMaxSteps  = 8
	DefaultSkillsDir = "skills"
)

var sessionIDGenerator = struct {
	sync.Mutex
	second string
	seq    int
}{}

func NewDefaultAgent(llm LLMClient, extraTools ...model.Tool) *Agent {
	messages := initMessages()

	return &Agent{
		Session:  newSession(messages),
		Tools:    initTools(extraTools...),
		LLM:      llm,
		Store:    FileSessionStore{Dir: "data"},
		Tracer:   ConsoleTracer{Mode: ConsoleTraceCompact},
		MaxSteps: DefaultMaxSteps,
	}
}

func newSession(messages []model.Message) *model.Session {
	now := time.Now()

	return &model.Session{
		ID:        newSessionID(now),
		StartedAt: now,
		Messages:  messages,
		Events:    []model.TraceEvent{},
	}
}

func newSessionID(now time.Time) string {
	second := now.Format("20060102-150405")

	sessionIDGenerator.Lock()
	defer sessionIDGenerator.Unlock()

	if sessionIDGenerator.second != second {
		sessionIDGenerator.second = second
		sessionIDGenerator.seq = 0
	}

	sessionIDGenerator.seq++
	return fmt.Sprintf("%s-%03d", second, sessionIDGenerator.seq)
}

func initMessages() []model.Message {
	base := strings.Join([]string{
		"你是一个本地 Agent runtime 的助手，可以通过工具查看当前目录文件、读取 Go 文件、查看当前时间，并在需要时检索本地面经/RAG 知识库。",
		"必须遵守：",
		"- 不能假装看过文件或检索结果；需要事实依据时先调用工具。",
		"- 回答要工程化、克制、可验证，避免使用 emoji、夸张标题和泛泛学习鸡汤。",
		"- 使用检索工具后，必须区分“检索片段直接支持的内容”和“基于片段的整理/推断”。",
		"- 涉及面试准备时，优先输出：知识框架、高频问题、回答要点、来源、下一步复习优先级。",
		"- 如果工具失败或证据不足，要明确说明缺口，并给出可复跑命令或下一步验证方式。",
	}, "\n")

	prompt := composeSystemPrompt(base, loadSkills(DefaultSkillsDir))

	return []model.Message{
		{Role: "system", Content: prompt},
	}
}

func initTools(extraTools ...model.Tool) *ToolRegistry {
	registry := NewToolRegistry(DefaultToolResultMaxBytes)

	registerTools(registry, builtin.Tools())

	// 旧的 search_interview_notes（agent/rag_tool_config.go）暂时不注册。
	// 新流程走 fetch_interview_notes -> assemble_interview_notes 两步，避免 LLM 一次性输出长 MD 超时。
	// 验证完新流程后可删除 agent/rag_tool_config.go 与该工具引用。
	registerTools(registry, interview.Tools())
	registerTools(registry, extraTools)

	return registry
}

func registerTools(registry *ToolRegistry, tools []model.Tool) {
	for _, tool := range tools {
		mustRegisterTool(registry, tool)
	}
}

func mustRegisterTool(registry *ToolRegistry, tool model.Tool) {
	if err := registry.Register(tool); err != nil {
		panic(err)
	}
}
