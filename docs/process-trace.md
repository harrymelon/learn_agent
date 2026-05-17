# Process Trace 设计说明

## 名词

- `trace`：一次完整运行的链路，比如一次 Agent turn、一次 HTTP job、一次 Codex CLI 触发的 workflow。
- `span`：trace 里的一个有开始和结束的执行片段，比如一次 workflow、一次 tool call、一次 LLM 调用、一次 split pool。
- `event`：某个时间点发生的记录，没有持续时间，比如跳过一条已处理数据、扫描到 6 个待 split pool。
- `sink`：事件输出目的地。workflow 只发事件；sink 决定写到本地文件、stdout、job progress、session events、SSE、对象存储或数据库。

`sink` 不是业务概念。它只是“把同一种事件写到哪里”的适配层。

## Sync / Async

- `sync`：调用方等 workflow 跑完再拿结果。比如 CLI 直接执行 `knowledge-split`，或 Agent tool 在一次 tool call 里等到 JSON 结果。
- `async`：调用方先拿到 `job_id` / `run_id`，workflow 在后台跑。调用方通过 progress、SSE、轮询 run 文件或事件流看进度。

sync 和 async 不应该有两套业务实现。差异只在 adapter：sync adapter 等待返回；async adapter 把同一个 workflow 放到 job manager / goroutine / queue 里跑。底层 workflow 都拿同一个 `ctx`，发同一种 process 事件。

## 运行模型

本项目的 process 层提供：

```go
ctx, run := process.StartRun(ctx, process.RunConfig{...})
ctx, span := process.StartSpan(ctx, "workflow", "knowledge.ingest", attrs)
process.Emit(ctx, "knowledge.ingest.record_skipped", attrs)
span.End(err, attrs)
run.End(err, attrs)
```

`StartSpan` 会返回新的 `ctx`，里面带当前 `span_id`。子函数继续用这个 `ctx` 时，新 span 会自动挂到父 span 下，不需要业务代码手工传 `parent_span_id`。

## 三种入口

同一个 workflow 可以从三个入口触发：

```text
Agent REPL  -> tool adapter       -> workflow.Run(ctx, input)
HTTP        -> job/handler adapter -> workflow.Run(ctx, input)
CI/Codex    -> CLI adapter         -> workflow.Run(ctx, input)
```

它们共享同一套 process 事件，只是 sink 不同：

- Agent：写本地 `data/process`，后续可加 `Session.Events` sink。
- HTTP：写本地 `data/process`，后续可加 `job.Reporter` / SSE sink。
- CI/Codex：写本地 `data/process`，并用 console sink 打简洁进度。

第一版本地落盘结构：

```text
data/process/
  runs/
    <run_id>.json
  events/
    <run_id>.jsonl
```

`runs/<run_id>.json` 是运行摘要；`events/<run_id>.jsonl` 是 append-only 事件流。

## 框架参考

- OpenClaw：Agent loop 是 intake -> context -> model -> tool -> stream -> persistence，按 session 串行化，并桥接出 lifecycle、assistant、tool 三类 stream。Hook 点在 agent/tool/gateway 生命周期上。参考：https://docs.openclaw.ai/concepts/agent-loop 和 https://docs.openclaw.ai/automation/hooks
- Hermes：有 Gateway hooks、Plugin hooks、Shell hooks。核心事件包括 pre/post tool、pre/post LLM、session start/end、subagent stop。Shell hook 使用统一 JSON stdin/stdout。参考：https://hermes-agent.nousresearch.com/docs/user-guide/features/hooks
- Claude Code：生命周期 hook 独立于 tool，包括 PreToolUse、PostToolUse、UserPromptSubmit、Stop、SubagentStart/Stop、SessionStart。参考：https://code.claude.com/docs/en/hooks-guide
- Codex：hooks 是独立配置层，包括 SessionStart、PreToolUse、PermissionRequest、PostToolUse、UserPromptSubmit、Stop。每个 hook 收统一 JSON，带 session_id、transcript_path、cwd、hook_event_name、model、turn_id。参考：https://developers.openai.com/codex/hooks

共同点：trace/process 是 runtime 能力，不属于某个具体 tool。Tool 和 workflow 只触发结构化事件，外层 runtime 和 sink 决定如何保存、展示、转发。

## 边界原则

- `main.go` 只做入口分发，不承载 workflow 内部逻辑。
- `workflow` 只做业务和发 process 事件，不知道事件写到哪里。
- `sink` 只做输出，不参与业务决策。
- `job/agent/http/cli` 是 adapter，负责创建 run、选择 sink、传入 ctx。
- 新 workflow 应复用 `process` 包，不再自建 progress/log 机制。
