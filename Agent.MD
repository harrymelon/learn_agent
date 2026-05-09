# 本地 Agent

这是一个用于学习 Agent runtime 的本地 Go 项目。当前版本是 `v0.6.0`，支持 CLI REPL、多轮对话、DeepSeek 工具调用、本地工具执行、HTTP API、TraceEvent 记录、Session 持久化、工具结果截断兜底、Skill 加载、异步 Job、面经 workflow 和 DeepSeek SSE 流式适配。

## 开发协作规则

- 代码改动先小步推进，每一步尽量只覆盖一个明确目标。
- 关键代码改动先给 `git diff` 供 review，不直接大段裸贴完整文件。
- 关键逻辑需要中文注释，尤其是 Agent loop、Tool handler、外部 API 调用和 session 生命周期。
- 文档记录在 `Agent.MD`，避免再拆出重复的 `Agents.MD`。

## v0.6.0 目标

v0.6.0 在保留通用 Agent loop 的前提下，增加异步 JobManager，把长文档生成下沉为 workflow tool。

目标：

- 用户询问某类知识、面试准备、真实题目或学习路径时，LLM 可以选择调用该工具。
- LLM 根据用户诉求和工具描述生成 `query` 和 `keywords`，Go 代码不负责生成关键词。
- Tool Adapter 根据配置请求外部 RAG API，拿回 `chunks` 和 `doc_map`。
- Agent 基于真实片段整理学习文档、相关问题、来源链接和知识框架。

边界：

- 本项目不负责拉取面经、切 chunk、建立 BM25 或 embedding 索引。
- RAG 建库和检索排序由外部服务负责。
- 本项目只把 RAG search API 通过通用 HTTP Tool Adapter 暴露给 Agent。
- 第一版不做完整配置文件加载，先在 Go 代码里用结构体声明 HTTP tool 配置。
- API 字段暂时保持宽松，等另一个 RAG 项目稳定后再收紧类型。

设计原则：

- `ToolSpec` 继续给 LLM 看，负责 name、description、parameters。
- `HTTPToolConfig` 给 Go 执行器看，负责 method、url、timeout、headers、结果裁剪。
- 通用 HTTP handler 负责把 LLM 传入的参数透传给外部 API，不为每个 API 手写 request/response 结构体。
- 业务差异主要放在工具描述、参数 schema、URL 和结果格式说明里。
- 如果某个外部 API 后续需要特殊鉴权或特殊结果抽取，再为它增加少量 adapter 选项，而不是复制一套 tool handler。

RAG API 请求暂定：

```json
{
  "query": "Agent 项目怎么面试表达",
  "keywords": ["Agent", "RAG", "ToolRegistry"],
  "top_k": 8
}
```

RAG API 响应暂定：

```json
{
  "chunks": [
    {
      "doc_id": "doc-1",
      "chunk_index": 3,
      "content": "面经片段"
    }
  ],
  "doc_map": {
    "doc-1": {
      "title": "面经标题",
      "link": "https://example.com",
      "published_at": "2025-01-01"
    }
  }
}
```

Tool 侧职责：

- 校验 `query`。
- `keywords` 允许为空，由 LLM 尽量生成。
- `top_k` 默认 8，最大 20。
- 请求外部 RAG API 时设置 timeout。
- 返回给 LLM 的内容要裁剪，避免一次检索撑爆上下文。

当前实现计划：

- `tools/util/httpadapter` 提供构造 HTTP-backed tool 的工具侧 util，本身不是具体工具。
- 具体可注册工具放在 `tools/<domain>/`，由 `agent/init.go` 统一注册。
- 等真实 RAG API 或 mock service 可跑后，走一次 smoke test。

```text
用户问题
  -> LLM 生成 search_interview_notes 参数
  -> 通用 HTTP Tool Adapter 调 RAG API
  -> session JSON 中能看到 tool_call / tool_result
```

## 运行方式

```bash
export DEEPSEEK_API_KEY="你的 key"
go run .
```

REPL 命令：

- `/help`：查看命令。
- `/new`：开启新 session。
- `/exit`：退出程序。

示例 prompt：

```text
帮我查看当前文件夹下有哪些文件。如果有 Go 文件，请读取 Go 文件内容，并总结这个项目现在是什么状态。
```

## 测试

快速自动化测试不请求真实 LLM：

```bash
GOCACHE=/tmp/learn_agent_go_cache go test ./service ./server
```

覆盖范围：

- `AgentService.RunTurn` 自动创建 session。
- 使用同一个 `session_id` 继续多轮。
- `CloseSession` 会从活跃 session 中移除。
- TTL cleanup 会关闭过期 session。
- TTL cleanup 会跳过正在运行的 session。
- HTTP `/health`、`/help`、`/session/new`、`/session/close`、`/chat` 路由。

真实 LLM smoke test：

```bash
GOCACHE=/tmp/learn_agent_go_cache go test ./server -run TestRealHTTPAgentFlow -v
```

要求设置 `DEEPSEEK_API_KEY`。测试会真实请求 DeepSeek，并把 session JSON 写到：

```text
./data/
```

## 当前架构

```text
main.go
  组装依赖并启动 CLI。

cli/repl.go
  负责命令行交互，读取用户输入，处理 /help、/new、/exit 和 Ctrl+C。

agent/
  Agent runtime。
  负责 RunTurn、LLM/tool loop、session、trace、store、tool registry。

tools/
  可注册给 LLM 调用的具体工具，按领域拆分。

tools/util/httpadapter/
  工具构建 util，不直接注册给 LLM。

llm/deepseek.go
  DeepSeek API 适配器。
```

核心分层：

- `Message`：给 LLM 看的上下文。
- `Tool`：本地工具定义和 handler。
- `ToolRegistry`：集中管理工具注册、列表输出和执行。
- `ToolExecution`：保存完整工具结果、回填给 LLM 的结果和截断信息。
- `ToolCall`：LLM 请求调用工具。
- `Session`：保存 messages 和 events。
- `TraceEvent`：给人和系统调试看的事件。
- `LLMClient`：模型适配接口。
- `SessionStore`：session 持久化接口。
- `Tracer`：事件记录和前台展示接口。

## 对标参考

本项目主要对标两个开源 Agent 项目，用于持续校准架构方向：

- OpenClaw Agent Runtime
  - 文档：https://docs.openclaw.ai/concepts/agent
  - 重点参考：workspace、bootstrap files、built-in tools、skills、session、channel delivery、streaming/queue mode。
  - 对当前项目的启发：保持 Agent runtime、工具、session、channel adapter 的分层边界。

- Hermes Agent
  - 文档：https://github.com/NousResearch/hermes-agent/blob/main/AGENTS.md
  - 重点参考：core conversation loop、tool orchestration、tool registry、CLI、gateway/platform adapter、plugins、skills、scheduler、session store。
  - 对当前项目的启发：用小型 Go 实现复刻核心骨架，不追求一次性覆盖完整平台复杂度。

当前项目的定位不是复制完整框架，而是用最小代码学习和验证：

```text
Agent runtime
  -> ToolRegistry
  -> Session / Trace
  -> CLI channel
  -> 后续 HTTP / Feishu / workflow adapter
```

## 决策记录

### 目标边界

本项目优先服务两个目标：

- 面试展示：证明自己真正实现过 Agent runtime，而不是只调用过 LLM API。
- 学习沉淀：用小型代码复刻主流 Agent 框架的核心骨架，降低阅读 OpenClaw、Hermes 等大型项目源码的门槛。

当前 ROI 仍然较高，但边界需要控制。项目不追求短期内做成完整平台，不复制大型框架所有功能。后续每一步都应满足：

```text
能独立运行
能解释清楚
能映射到主流框架中的一个概念
不会显著增加无关复杂度
```

### 当前优先级

当前已经完成核心 runtime、CLI channel、ToolRegistry、Trace、Session 和 cancellation。下一步更高 ROI 的方向是服务化，而不是直接做飞书、TUI 或浏览器 UI。

优先级排序：

1. AgentService + HTTP API
2. 一个真实业务 tool，例如调用已有 workflow 生成面经
3. SkillRegistry MVP
4. Feishu text adapter
5. TUI / 浏览器 UI / 语音输入

原因：

- HTTP API 是外部系统调用 Agent 的通用入口。
- 飞书、Web、workflow、定时任务都可以复用 HTTP API 或 AgentService。
- 飞书是一个具体 channel，不应该先于 service 层实现。
- 语音会引入媒体下载、ASR、格式处理和权限问题，短期 ROI 较低。

### HTTP API 的定位

HTTP API 不是为了 Postman，而是为了把本地 Agent 变成可被外部系统调用的服务。

目标形态：

```text
CLI
  -> AgentService

HTTP /chat
  -> AgentService

Feishu adapter
  -> AgentService 或 HTTP /chat

Workflow / Cron / Webhook
  -> AgentService 或 HTTP /chat
```

MVP 可先提供：

```http
POST /chat
GET /health
POST /session/new
POST /session/close
GET /jobs/{job_id}
GET /jobs/{job_id}/events
GET /help
```

`POST /chat` 接收 prompt 和可选 session_id，返回 session_id、answer 和 content。

注意：普通 HTTP 请求不是流式连接，不能一边执行一边把状态推给调用方。v0.4.0 的 `POST /chat` 只在整轮执行结束后返回结果。如果需要类似 CLI 的实时短状态，需要后续增加 SSE 或 WebSocket。

### v0.4.0 HTTP API 设计原则

HTTP API 应该和 CLI 体验保持一致，只是输入输出形式不同：

```text
CLI:
  用户输入 prompt
  -> AgentService.RunTurn
  -> 打印 answer

HTTP:
  POST /chat prompt
  -> AgentService.RunTurn
  -> 返回 answer / content
```

设计要求：

- 不让 HTTP handler 直接操作 Agent runtime。
- `AgentService` 统一管理 session 和 `RunTurn`。
- CLI 和 HTTP 都依赖 `AgentService`，避免两套 session 逻辑。
- server 代码采用 router / handler 分层，避免把路由和业务处理混在一起。
- HTTP 返回完整最终回答。
- 普通 HTTP 不承诺实时事件展示；完整过程仍以 session JSON 为准。
- 完整 trace、reasoning、tool result 仍然保存在 session JSON。
- `session_id` 为空时，`POST /chat` 自动创建新 session。
- `session_id` 不为空时，只复用内存中的活跃 session；内存没有就返回 `session_not_found`。
- v0.4.0 起支持进程内多轮对话，不做从磁盘 reload。
- HTTP service 使用 idle cleanup，避免长期不关闭的 session 一直留在内存中。

推荐结构：

```text
service/
  service.go
    AgentService
    RunTurn(ctx, sessionID, prompt)
    NewSession()
    CloseSession(sessionID)
    CleanupIdleSessions()

server/
  server.go
    Server struct
    NewServer(service)

  router.go
    Router()
    注册 /health /help /session/new /session/close /chat

  handler.go
    handleHealth
    handleHelp
    handleChat
    handleNewSession
    handleCloseSession

  response.go
    writeJSON
    writeError
```

推荐 HTTP 接口：

```http
GET /health
GET /help
POST /session/new
POST /session/close
POST /chat
```

响应：

```json
{
  "status": "ok"
}
```

```http
GET /help
```

响应：

```json
{
  "routes": [
    "GET /health",
    "GET /help",
    "POST /session/new",
    "POST /session/close",
    "POST /chat"
  ]
}
```

```http
POST /session/new
```

响应：

```json
{
  "session_id": "20260502-153000-001"
}
```

```http
POST /chat
```

请求：

```json
{
  "session_id": "",
  "prompt": "帮我查看当前项目结构"
}
```

响应：

```json
{
  "session_id": "20260502-153000-001",
  "answer": "最终回答全文",
  "content": "最终回答全文"
}
```

`answer` 和 `content` 第一版可以相同：

- `answer` 面向调用方，语义清楚。
- `content` 对齐 chat/message 习惯，方便未来 adapter 复用。

```http
POST /session/close
```

请求：

```json
{
  "session_id": "20260502-153000-001"
}
```

响应：

```json
{
  "session_id": "20260502-153000-001",
  "closed": true
}
```

### v0.4.0 Session 生命周期

Session ID 采用单机简化版 Snowflake 思路：

```text
时间戳 + 单进程序号
```

例如：

```text
20260502-153000-001
20260502-153000-002
```

原因：

- 当前项目只考虑单机运行，不需要机器 ID。
- 时间戳方便人读和定位 session 文件。
- 同一秒内创建多个 session 时，用递增序号避免冲突。
- 不再用 `uniqueSessionID` 在 map 里循环补后缀。

`AgentService` 里的 session map 不是全部历史 session，而是当前进程的活跃 session 缓存：

```text
session_id -> running Agent
```

生命周期：

```text
POST /session/new
  -> 创建新 Agent
  -> 放入内存 map
  -> 不请求 LLM

POST /chat without session_id
  -> 自动创建新 session
  -> 执行一轮 Agent
  -> 保留在内存中，支持继续对话

POST /chat with session_id
  -> 先找内存 map
  -> 找不到则返回 session_not_found
  -> 找到则继续多轮对话

POST /session/close
  -> Agent.Close()
  -> 写 ended_at
  -> 保存 session JSON
  -> 从内存 map 删除
```

HTTP service 需要 idle cleanup。MVP 可以使用简单 ticker：

```text
每 10 分钟扫描一次内存 session。
如果某个 session 超过 30 分钟没有请求，就自动 CloseSession。
如果 session 正在运行，跳过本轮清理。
```

这个设计对齐 OpenClaw 的思路，但不复制它的完整复杂度：

- OpenClaw 默认每日 reset，也支持 idle reset。
- OpenClaw 有 session maintenance，用于长期存储清理。
- OpenClaw 使用 per-session queue 保证同一个 session 不会并发运行多个 agent turn。
- 当前项目只实现 idle close、进程内多轮和单 session 互斥，不做 reload、queue 和历史 session 列表。

启动方式暂定：

```bash
go run .
go run . serve
```

原因：

- `go run .` 保持当前 CLI 默认体验。
- `go run . serve` 显式启动 HTTP API，避免本地默认暴露端口。
- 这和很多 CLI 工具的 subcommand 模式一致。

后续如需统一美感，可把入口抽象为 command：

```text
learn-agent repl
learn-agent serve
```

但 MVP 不引入第三方 CLI 框架。

### Feishu adapter 的定位

飞书接入暂时不做，等 service 层稳定后再做。MVP 只考虑文字消息，不做语音。

飞书侧需要：

- 创建企业自建应用。
- 添加机器人能力。
- 获取 App ID / App Secret。
- 开通消息接收和发送权限。
- 订阅 `im.message.receive_v1`。
- 选择 HTTP 回调或长连接/WebSocket 接收事件。

代码侧建议：

```text
Feishu event
  -> parse text / user_id / chat_id
  -> AgentService.RunTurn(sessionKey, text)
  -> send message back to Feishu
```

飞书语音输入暂缓，因为它会额外引入：

- 媒体文件下载。
- 音频格式处理。
- ASR。
- 更复杂的权限和错误处理。

### Skill 和 Tool 的关系

`Tool` 是可执行动作，负责让 Agent 做事。

```text
list_files
read_go_file
current_time
call_workflow_api
send_notification
```

`Skill` 是任务策略说明，负责告诉 Agent 如何做一类任务。

```text
如何生成面经
如何做代码审查
如何处理通知订阅
如何分析项目
```

因此优先稳定 `ToolRegistry`。之后再做 `SkillRegistry`，从 `skills/*/SKILL.md` 读取说明并注入 system prompt 或注册配套工具。

### 对大型框架的学习策略

当前项目先复刻最小核心骨架，再回看大型框架源码。这样阅读 OpenClaw 和 Hermes 时，可以带着自己的实现去对照：

- runtime loop 如何组织。
- tool registry 如何发现和执行工具。
- channel/gateway 如何接入外部消息。
- session 和 trace 如何持久化。
- skill/plugin 如何加载。

这比直接阅读上万行源码 ROI 更高。

## Agent Loop

每次用户输入会进入一轮 turn：

```text
append user message
  -> call LLM
  -> if tool_calls: execute tools
  -> append tool results
  -> call LLM again
  -> final answer
```

核心入口：

```go
Agent.RunTurn(ctx, prompt)
```

运行中按 Ctrl+C 会取消当前 turn；空闲时按 Ctrl+C 会退出程序。

## 工具

当前内置工具：

- `list_files`
  - 可选参数：`path`
  - 不传时列出当前目录。
  - 可传 `agent`、`llm` 等相对目录。
- `read_go_file`
  - 必填参数：`path`
  - 只允许读取当前项目内 `.go` 文件。
- `current_time`
  - 无参数。

工具结果策略：

- 完整工具结果保存在 `Session.Events`。
- 回填给 LLM 的工具结果默认最多 20KB。
- 如果超过上限，`ToolExecution.Truncated` 会标记为 `true`，`LLMContent` 会包含截断说明。

## 日志和 Session

前台默认使用 compact trace，只显示短状态：

```text
thinking...
planning: 1 tool call(s)
tool: list_files {"path":"agent"}
done: list_files
```

完整结构化数据保存在：

```text
data/session-*.json
```

常用查看命令：

```bash
jq '.events[] | {time, type, message}' data/session-xxx.json
jq '.events[] | select(.type=="tool_call") | {time, tool: .data.tool_name, args: .data.arguments}' data/session-xxx.json
jq '.events[] | select(.type=="tool_result") | {time, tool: .data.tool_name, bytes: .data.original_bytes, truncated: .data.truncated}' data/session-xxx.json
jq '.events[] | select(.type=="final_answer") | .data.content' data/session-xxx.json
```

Tracer 模式：

- `ConsoleTraceCompact`：默认，只打印短状态。
- `ConsoleTraceVerbose`：打印完整事件 JSON。
- `ConsoleTraceSilent`：不打印前台过程，只写 session。

## Skill 和 Tool

`Tool` 是 Agent 可以调用的动作，例如读文件、列目录、请求 API。

`Skill` 更像任务说明书或能力包，通常是 Markdown，告诉模型如何完成某类任务、何时使用哪些工具、输出格式是什么。

如果后面需要 skill，可以采用类似目录：

```text
skills/code_review/SKILL.md
skills/quant_research/SKILL.md
```

Skill 可以通过修改 system prompt 或注册配套工具来影响 Agent 行为。当前版本还没有实现 SkillRegistry。

## 版本记录

### v0.1.0

固定 prompt 版本。

- 使用固定输入。
- 跑通 DeepSeek tool calling。
- 支持本地文件工具、时间工具、TraceEvent、Session 持久化。

### v0.2.0

REPL 版本。

- 支持 CLI 多轮输入。
- 新增 `Agent.RunTurn(prompt)`。
- 支持 `/help`、`/new`、`/exit`。
- 默认 compact trace。
- Session 每轮保存到 `data/session-*.json`。

### v0.3.0

Runtime 稳定性版本。

- 新增 `ToolRegistry`。
- 新增 `ToolExecution`。
- 工具结果默认最多回填 20KB 给 LLM。
- `Agent.RunTurn` 支持 `context.Context`。
- DeepSeek HTTP 请求支持 context cancellation。
- 工具 handler 支持 context。
- REPL 中运行时 Ctrl+C 中断当前 turn，空闲时 Ctrl+C 退出程序。
