# learn_agent Architecture

Go 写的本地 Agent runtime，不依赖 LangChain / AutoGen / LangGraph。
当前 v0.6.0：Skill、异步 Job、面经 workflow、迭代检索（max 3 rounds）、两阶段 MD 生成、per-tool 截断阈值、model 独立包、内部 HTTP Tool Adapter、DeepSeek SSE 流式适配。

## 包结构

```
learn_agent/
├── main.go                  入口（CLI repl / serve 子命令）
├── model/model.go           纯类型：Message / Tool / ToolSpec / ToolHandler /
│                            Session / TraceEvent / ToolExecution
├── agent/
│   ├── agent.go             RunTurn / loop
│   ├── tool_registry.go     工具注册 + 执行 + per-tool 截断兜底
│   ├── skill.go             SKILL.md 加载 + system prompt 拼接
│   ├── init.go              NewDefaultAgent + 注册 builtin / interview tools
│   ├── interfaces.go        LLMClient / SessionStore / Tracer
│   ├── store.go             FileSessionStore
│   ├── logger.go            ConsoleTracer
├── tools/
│   ├── builtin/             list_files / read_go_file / current_time
│   ├── interview/           start_interview_notes_job + fetch_interview_notes + assemble_interview_notes
│   └── jobs/                get_job_status / cancel_job
├── job/                     异步 job manager / progress events / checkpoint JSON
├── tools/util/httpadapter/  构造 HTTP-backed tool 的工具侧 util，非直接注册工具
├── skills/interview_notes/SKILL.md   面经题集生成的工作流约束
├── llm/                     DeepSeek 适配 + SSE reader + stream accumulator
├── service/                 AgentService：CLI/HTTP 共用 session 生命周期
├── server/                  HTTP router / handler
├── cli/                     REPL
└── data/                    session-*.json / notes-raw-*.json / notes-*.md
```

## 架构概览

```
                           ┌──────────────┐
                           │  CLI / HTTP  │  入口：repl 或 serve
                           └──────┬───────┘
                                  │ prompt
                                  ▼
                          ┌───────────────┐
                          │ AgentService  │  session 生命周期 / idle cleanup
                          └──────┬────────┘
                                 │ RunTurn(ctx, sessionID, prompt)
                                 ▼
            ┌────────────────────────────────────────────────┐
            │                   Agent                        │
            │  ┌───────────┐    ┌───────────────┐            │
            │  │ Session   │    │ Tracer        │            │
            │  │ Messages  │    │ Console / JSON│            │
            │  │ Events    │    └───────────────┘            │
            │  └───────────┘                                 │
            │  ┌────────────────────┐  ┌─────────────────┐   │
            │  │ Skill loader       │→ │ system prompt   │   │
            │  │ (skills/*/SKILL.md)│  │ base + skills   │   │
            │  └────────────────────┘  └─────────────────┘   │
            │  ┌───────────┐    ┌───────────────┐            │
            │  │ ToolReg   │←───│ ToolExecution │            │
            │  └─────┬─────┘    │ Content/LLM   │            │
            │        │          │ Truncated     │            │
            │        │          └───────────────┘            │
            └────────┼───────────────────────────────────────┘
                     │
       ┌─────────────┼──────────────┬───────────────┬────────────────┐
       ▼             ▼              ▼               ▼                ▼
   list_files   read_go_file   current_time   fetch_interview   assemble_interview
                                                  _notes              _notes
                                                    │                  │
                                                    │ HTTP             │ 读 raw JSON
                                                    ▼                  ▼
                                            external RAG API     写主 / other MD

  ┌───────────────────────────────────────────────────────────────────┐
  │ LLMClient: DeepSeek                                               │
  │   每轮：messages + tools → assistant message                      │
  │   带 tool_calls 时执行工具，截断后回填 LLMContent，再请求一次     │
  └───────────────────────────────────────────────────────────────────┘
```

## Agent Loop

```
append user message
loop step = 1..MaxSteps:
  LLM.Chat(messages, tools)
  if tool_calls:
      ToolRegistry.Execute()
      append 截断后的 tool results
      continue
  else:
      append final answer; return
```

`MaxSteps` 防死循环；`context.Context` 透传到 LLM HTTP 和 tool handler，Ctrl+C 中断当前 turn。

## 分层职责

| 抽象 | 职责 |
|---|---|
| `model.Message` | LLM 对话上下文 |
| `model.Tool` / `ToolHandler` | 一个可执行动作；可选 `LLMResultMaxBytes` 自报截断阈值 |
| `ToolRegistry` | 注册 / 列出（喂 LLM）/ 执行；resultMaxBytes 是 default 兜底，tool 自报值优先 |
| `ToolExecution` | 完整结果 `Content` + 截断后的 `LLMContent` + `Truncated` 标志 |
| `Skill` | `skills/<name>/SKILL.md`，启动时拼到 system prompt 末尾 |
| `model.Session` | messages + events + 持久化文件 |
| `model.TraceEvent` | 结构化事件（thinking / tool_call / tool_result / final_answer / error） |
| `LLMClient` | 模型适配（当前 DeepSeek）|
| `SessionStore` | 持久化（当前 JSON 文件）|
| `AgentService` | session 生命周期；CLI/HTTP 共用入口 |

## 工具清单

- `list_files`：列目录文件
- `read_go_file`：读 Go 源文件（相对路径限定）
- `current_time`：本地时间
- `fetch_interview_notes`：迭代检索面经知识库，max 3 rounds，写 `notes-raw-*.json`
- `assemble_interview_notes`：按 LLM 给的 groupings 逐题分类，写主 / other 两份 MD

## 关键设计

### 1. 完整结果 vs 喂 LLM 的结果分开

`ToolExecution` 同时存完整 `Content`（写 events，给人调试）和截断 `LLMContent`（写 messages，喂下一轮）。
默认 20KB 是兜底；具体工具自报上限优先（如 fetch_interview_notes 自报 64KB）。理由：一次工具结果就可能塞十几 KB，连续几次撑爆上下文。

### 2. AgentService 居中

CLI / HTTP 都依赖它。session 生命周期只一处，HTTP handler 不接触 Agent runtime 内部状态。
后续加飞书 / workflow / 定时任务时复用 RunTurn。

### 3. 迭代检索 + 两阶段 MD 生成

LLM 长输出在非 streaming 模式下会撞 DeepSeek 服务端 240s 上限。拆成两阶段缓解：

- **fetch_interview_notes** 支持 `previous_raw_path` 累积合并，3 轮硬上限。每轮 LLM 基于真实返回的 `candidate_keywords` 判断是否扩词，避免一次性脑补漏召回。
- **assemble_interview_notes** LLM 逐题输出 `question_ids` 分类；代码做模板渲染。未引用的题进 `notes-...-other.md`，便于人工补漏。

对应 Self-RAG / FLARE / OpenAI Deep Research 的 plan-and-write 模式。
已知问题：assemble 阶段 LLM 仍要一次性输出全部 question_ids，长输出仍会撞服务端上限，详见 `Problems.MD`。

### 4. Skill 通过 system prompt 注入

启动时一次性把 `skills/*/SKILL.md` 拼到 system prompt 末尾。触发条件由 LLM 在 Skill 文本里自行判断。
不做 SkillRegistry / 运行时条件触发，等多 Skill 场景出现再说。

### 5. session ID = 时间戳 + 进程内自增序号

```
20260502-153000-001
20260502-153000-002
```

单机运行，不需要机器 ID；时间戳人读 + 文件系统排序方便。

## 版本演进

| 版本 | 范围 |
|---|---|
| v0.1.0 | 固定 prompt，DeepSeek tool calling，本地工具，TraceEvent，Session 持久化 |
| v0.2.0 | CLI REPL，多轮 RunTurn，compact trace |
| v0.3.0 | ToolRegistry / ToolExecution / 20KB 兜底 / context.Context / Ctrl+C |
| v0.4.0 | AgentService + HTTP API + idle cleanup |
| v0.5.0 | 通用 HTTP Tool Adapter、外部 RAG 工具、Skill 加载、迭代检索（3 轮收敛）、两阶段 MD 生成（fetch + assemble）、per-tool LLMResultMaxBytes、model 独立包 |
| v0.5.1 | 工具实现移出 agent 包、HTTP adapter 下沉为工具侧 util、DeepSeek SSE 流式读取与 EOF 兼容 |
| v0.6.0 | 异步 JobManager、面经 workflow tool、CLI job progress、HTTP job status/SSE events、LLM stream parser 拆分 |

## 边界

- 学习项目，不接生产流量
- 单机运行，不做分布式 / 多 worker
- Chat API 暂不做 streaming；Job 进度支持 HTTP SSE events
- 不做多 Agent / Memory 子系统
- LLM 只接 DeepSeek

## 运行

```bash
export DEEPSEEK_API_KEY=...
go run .                 # CLI REPL
go run . serve           # HTTP on :8080

curl :8080/health
curl -X POST :8080/chat -H 'Content-Type: application/json' \
  -d '{"prompt":"列出当前项目结构"}'

jq '.events[] | {time, type, data}' data/session-*.json
```

## 对标参考

- OpenClaw Agent Runtime — workspace / session / channel delivery
- Hermes Agent — conversation loop / tool registry / CLI / gateway adapter
- Self-RAG / FLARE / OpenAI Deep Research — 迭代检索 + plan-and-write 模式

不是替代它们，是读源码时带着自己的实现去对照。
