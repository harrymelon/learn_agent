# 本地 Agent

这是一个用于学习 Agent runtime 的本地 Go 项目。当前版本是 `v0.3.0`，支持 CLI REPL、多轮对话、DeepSeek 工具调用、本地工具执行、TraceEvent 记录、Session 持久化、工具结果截断兜底和 Ctrl+C 中断当前任务。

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

## 当前架构

```text
main.go
  组装依赖并启动 CLI。

cli/repl.go
  负责命令行交互，读取用户输入，处理 /help、/new、/exit 和 Ctrl+C。

agent/
  Agent runtime。
  负责 RunTurn、LLM/tool loop、session、trace、store、tool registry。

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
