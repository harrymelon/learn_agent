# learn_agent Architecture

一个用 Go 从 0 写的本地 Agent runtime，不依赖 LangChain / AutoGen / LangGraph 等任何 Agent 框架。
当前版本 v0.4.0，跑通 CLI REPL、HTTP API、多轮对话、DeepSeek 工具调用、Session 持久化、TraceEvent、Ctrl+C 取消。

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
              ┌─────────────────────────────────────┐
              │              Agent                  │
              │  ┌───────────┐    ┌───────────────┐ │
              │  │ Session   │    │ Tracer        │ │
              │  │ Messages  │    │ Console / JSON│ │
              │  │ Events    │    └───────────────┘ │
              │  └───────────┘                      │
              │  ┌───────────┐    ┌───────────────┐ │
              │  │ ToolReg   │←───│ ToolExecution │ │
              │  └─────┬─────┘    └───────────────┘ │
              └────────┼────────────────────────────┘
                       │
         ┌─────────────┼──────────────┬───────────────┐
         ▼             ▼              ▼               ▼
     list_files   read_go_file   current_time    http_tool
                                                     │
                                                     ▼
                                              external RAG API

  ┌────────────────────────────────────────────────────┐
  │ LLMClient: DeepSeek                                │
  │   每轮：messages + tools -> assistant message      │
  │   带 tool_calls 时执行工具，结果回填后再请求一次   │
  └────────────────────────────────────────────────────┘
```

## Agent Loop

```
RunTurn(ctx, prompt)
  append user message
  loop step = 1..MaxSteps
    LLM.Chat(messages, tools)
    if tool_calls:
        for each call: ToolRegistry.Execute()
        append tool results (回填 LLM 的内容截到 20KB 兜底)
        continue
    else:
        append final answer
        return answer
  hit MaxSteps -> 报错
defer saveSession()  // 写 data/session-*.json
```

一轮 turn 内可能多次 LLM 请求 + 工具执行，直到 LLM 不再要求工具调用。
`MaxSteps` 防止死循环。`context.Context` 一路透传到 LLM HTTP 请求和 tool handler，运行中按 Ctrl+C 中断当前 turn。

## 分层职责

| 抽象 | 职责 | 主流框架对应位置 |
| --- | --- | --- |
| `Message` | 给 LLM 看的对话上下文 | OpenAI chat messages |
| `Tool` / `ToolHandler` | 一个可执行动作 | LangChain Tool / OpenAI function |
| `ToolRegistry` | 工具注册、列出（喂 LLM）、执行 | LangChain Toolkit / Hermes ToolRegistry |
| `ToolExecution` | 完整结果 + 回填给 LLM 的截断版 + truncated 标志 | 框架里通常隐式处理 |
| `Session` | messages + events + 持久化文件 | LangGraph state / OpenClaw session |
| `TraceEvent` | 结构化事件（thinking / tool_call / tool_result / final_answer） | LangSmith trace / OpenTelemetry span |
| `LLMClient` | 模型适配接口（当前 DeepSeek） | LangChain ChatModel |
| `SessionStore` | session 持久化接口（当前 JSON 文件） | LangGraph checkpointer |
| `AgentService` | session 生命周期、CLI / HTTP 共用入口 | runner / executor |

## 设计 tradeoff

### 1. 把"完整工具结果"和"回填给 LLM 的工具结果"分开存

`ToolExecution` 同时持有：
- 完整结果（写进 `Session.Events`，给人和系统调试看）
- 截断后的 `LLMContent`（写进 `Session.Messages`，下一轮喂给 LLM）
- `Truncated` 标志

为什么分开：一次 `read_go_file` 或 `list_files` 就可能塞十几 KB，连续几次工具调用很快把 8K/32K 上下文撑爆。20KB 上限是实际跑过几轮被迫加的兜底，不是预设。

代价：内存里短期会有两份内容；但 session 写盘后只保留完整版，对长 session 没有持续负担。

### 2. AgentService 居中，CLI 和 HTTP 都依赖它

不让 HTTP handler 直接持有 `*Agent`：
- session 生命周期（创建、复用、idle close）只在一处实现，CLI 和 HTTP 不会写两套
- 后续加 Feishu adapter / workflow trigger / 定时任务时，复用 `AgentService.RunTurn` 即可
- HTTP server 自己只做 router / handler / response 三层，不接触 Agent runtime 内部状态

### 3. session 用内存 map + idle cleanup，不做磁盘 reload

`AgentService` 的 session map 维护的是**当前进程的活跃 session**：
- `POST /chat` 不带 session_id：创建新 session，进入 map
- 带 session_id：内存有就续；没有就 `session_not_found`，不去磁盘 reload
- 每 10 分钟扫一次，超过 30 分钟没请求且不在运行的 session 自动 close

为什么不 reload：
- v0.4.0 的目标是验证多轮 + idle cleanup，不做完整 session 维护
- reload 涉及"哪些 session 该重新激活、内存上限、并发互斥"，应在确实需要时再做，不预先抽象

### 4. session ID 用"时间戳 + 进程内自增序号"，不上 Snowflake

```
20260502-153000-001
20260502-153000-002
```

- 单机运行，不需要机器 ID
- 时间戳人读 + 文件系统排序方便
- 同一秒内多个 session 用进程内自增序号避免冲突

### 5. 同步 tool / 异步 tool 的扩展点

当前所有工具都是同步阻塞返回。未来要支持长任务（视频生成、爬虫、外部模型 API）：
- tool 同步返回 `{job_id, status: running, expected_event}`，不等结果
- 后台 worker 真正执行，完成后写 `job_completed` 事件
- runtime 消费事件，作为新 message append 到 session，重新进入 reasoning

这条路径在 `ToolExecution` 这层就能切：把"完整结果"换成"事件指针"即可，不需要改 Agent loop 主干。

## 版本演进

| 版本 | 范围 |
| --- | --- |
| v0.1.0 | 固定 prompt，跑通 DeepSeek tool calling，本地文件工具，TraceEvent，Session 持久化 |
| v0.2.0 | CLI REPL，多轮 `Agent.RunTurn(prompt)`，`/help` `/new` `/exit`，compact trace |
| v0.3.0 | `ToolRegistry`、`ToolExecution`、20KB 回填上限、`context.Context` 透传、Ctrl+C 中断当前 turn |
| v0.4.0 | `AgentService` + HTTP API（`/health` `/help` `/chat` `/session/*`）、idle cleanup |
| v0.5.0 | 通用 HTTP Tool Adapter、外部 RAG 工具 `search_interview_notes`（对接独立的 question_search 项目） |

每个版本只增加一个明确目标，可独立运行，可解释，可对照主流框架的一个概念。

## 运行

```bash
export DEEPSEEK_API_KEY=...
go run .                                  # CLI REPL
go run . serve                            # HTTP on :8080

curl :8080/health
curl -X POST :8080/chat \
  -H 'Content-Type: application/json' \
  -d '{"prompt":"列出当前项目结构并总结这是个什么项目"}'

# 完整 trace
jq '.events[] | {time, type, data}' data/session-*.json
```

## 边界

- 学习项目，不接生产流量
- 单机运行，不做分布式 / 多 worker / 多机房
- 不做 streaming SSE / WebSocket（普通 HTTP 整轮结束后才返回）
- 不做 Skill / 多 Agent / Memory 子系统
- 工具集只够演示：`list_files` / `read_go_file` / `current_time` / 通用 HTTP tool
- LLM 只接 DeepSeek

## 对标参考

- OpenClaw Agent Runtime — workspace、bootstrap files、session、channel delivery
- Hermes Agent — core conversation loop、tool registry、CLI、gateway adapter

不是为了替代它们，是为了在读源码时带着自己的实现去对照。
