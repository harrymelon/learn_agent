# 本地 Agent 学习与实现记录

## 协作约定

- 本项目用于一步一步实现一个本地 Agent，并在实现过程中理解 Agent 的完整运行流程。
- Go 代码不由助手直接修改；每次需要补代码时，由助手按函数或小模块输出代码片段，用户复制执行。
- 助手可以直接维护本文档 `Agent.MD`，用于记录架构、流程、设计决策和学习笔记。
- 助手可以直接维护 `Problems.MD`，用于记录当前代码问题、风险和下一步待解决事项。
- 沟通、注释说明和文档统一使用中文。

## 当前目标

先把一个最小可运行的本地 Agent 跑通，然后再逐步增强能力。

最小闭环包括：

1. 接收用户输入。
2. 维护一份会话上下文。
3. 准备可调用工具列表。
4. 调用 LLM，让模型决定下一步动作。
5. 如果模型给出最终回答，则输出结果并结束本轮。
6. 如果模型要求调用工具，则执行工具。
7. 将工具执行结果写回上下文。
8. 继续下一轮推理，直到得到最终回答或达到最大步数。

## Agent 核心循环

当前 `main.go` 中已经写出了 Agent 的核心控制流草稿：

```go
for step := 0; step < maxSteps; step++ {
    action := callLLM(context, tools)

    if action.Type == "final" {
        print(action.Content)
        break
    }

    if action.Type == "tool_call" {
        result := executeTool(action.ToolName, action.Args)

        context.Append(ToolResult{
            ToolName: action.ToolName,
            Result: result,
        })

        continue
    }
}
```

这段逻辑表达的是 Agent 最重要的思想：

- Agent 不是一次性问答，而是一个循环。
- LLM 不只是生成文本，也可以决定是否调用工具。
- 工具结果不是直接展示给用户，而是回填给 LLM，让模型继续推理。
- 循环必须有终止条件，例如最终回答或最大步数。

## 建议的实现顺序

为了学习清晰，先不要一次性写完整系统，而是按以下顺序逐步补齐：

1. `Message`：定义上下文消息结构。
2. `Session`：定义会话结构，负责保存消息。
3. `Tool`：定义工具接口和工具注册表。
4. `Action`：定义 LLM 返回的动作类型。
5. `executeTool`：根据工具名执行对应工具。
6. `callLLM`：先用本地假模型模拟，跑通流程。
7. `main`：把输入、循环、输出串起来。
8. 接入真实 LLM API。
9. 增加日志、错误处理和最大步数保护。
10. 增加更多工具，例如时间、文件读取、Shell 命令等。

## 第一阶段：先不用真实 LLM

第一阶段建议先实现一个假的 `callLLM`。

原因是：

- 可以先验证 Agent 循环是否正确。
- 可以避免 API Key、网络、模型返回格式等外部问题干扰学习。
- 可以更清楚地区分 Agent 框架逻辑和 LLM 接入逻辑。

示例行为可以设计为：

- 用户问“时间”时，假 LLM 返回一个 `tool_call`，调用 `time` 工具。
- 看到 `time` 工具结果后，假 LLM 返回 `final`。
- 用户问普通问题时，假 LLM 直接返回 `final`。

## 第二阶段：接入真实 LLM

当本地闭环跑通后，再把 `callLLM` 替换为真实模型调用。

真实 LLM 接入时需要重点解决：

- 如何把 `Session.Messages` 转成模型 API 需要的 messages。
- 如何把工具列表描述给模型。
- 如何要求模型输出稳定的 JSON 动作。
- 如何解析模型返回。
- 如何处理模型输出非法 JSON 的情况。
- 如何限制最大循环步数，避免无限调用工具。

## 当前代码状态

当前代码已经从伪代码草稿升级为一个最小可运行 Agent。

当前采用的分层结构：

```text
main.go
  只负责组装依赖并启动 CLI REPL。

cli/repl.go
  负责命令行交互、读取用户输入、处理 /help、/new、/exit，并调用 Agent.RunTurn(prompt)。

agent/agent.go
  负责 Agent 单轮 turn 的 step 调度、LLM 调用、工具调用、终止判断和 session 保存。

agent/model.go
  定义 Message、ToolCall、Tool、Session、TraceEvent。

agent/interfaces.go
  定义 LLMClient、SessionStore、Tracer。

agent/init.go
  负责初始化固定 prompt、messages、tools、Agent。

llm/deepseek.go
  实现 DeepSeekClient，负责请求 DeepSeek API。

agent/tool.go
  实现工具执行逻辑和具体工具。

agent/logger.go
  实现 ConsoleTracer，负责生成 TraceEvent、写入 Session.Events、终端展示和日志摘要。

agent/store.go
  负责把完整 Session 持久化到 data/session-时间戳.json。
```

这版结构更接近主流 Agent runtime：

- `Message` 是给 LLM 看的上下文。
- `TraceEvent` 是给人看的执行日志。
- `Session` 同时保存 `Messages` 和 `Events`。
- `Agent` 负责编排 LLM、工具、上下文和持久化。
- `LLMClient` 隔离模型供应商，当前实现是 `DeepSeekClient`。
- `SessionStore` 隔离持久化方式，当前实现是本地 JSON 文件。
- `Tracer` 隔离执行日志，当前实现是 `ConsoleTracer`。

当前 `main.go` 只做组装：

```go
err := cli.Run(func() *agent.Agent {
    return agent.NewDefaultAgent(llm.NewDeepSeekClient())
})
```

这使得后续替换模型供应商、替换日志输出、替换持久化方式时，不需要修改 Agent 主循环。

## 版本记录

### v0.1.0

第一个固定输入版本：

- 使用固定 prompt 启动。
- Agent 自动查看本地文件并总结项目状态。
- 支持 DeepSeek LLM、工具调用、TraceEvent、Session 持久化。

### v0.2.0

第一个 REPL 交互版本：

- 新增 CLI REPL。
- 新增 `Agent.RunTurn(prompt)`。
- 用户输入不再写死在程序里。
- 支持 `/help`、`/new`、`/exit`。
- 同一个 session 内可以连续多轮提问。
- 每轮结束会保存 session 快照到 `data/session-*.json`。

## REPL 模式

运行：

```bash
go run .
```

交互命令：

- `/help`：查看命令。
- `/new`：开启新 session。
- `/exit`：退出程序。

普通输入会作为一轮 user prompt 传给：

```go
Agent.RunTurn(prompt)
```

一轮 turn 内部仍然是完整 Agent loop：

```text
append user message
  -> LLM
  -> tool call
  -> tool result
  -> LLM
  -> final answer
```

示例 prompt，可直接复制到 REPL：

```text
帮我查看当前文件夹下有哪些文件。如果有 Go 文件，请读取 Go 文件内容，并总结这个项目现在是什么状态。
```

## 第一版具体需求

第一版 Agent 固定做一个本地文件查看任务：

用户输入类似：

```text
帮我查看当前文件夹下有哪些文件。如果有 Go 文件，请读取 Go 文件内容，并总结这个项目现在是什么状态。
```

Agent 需要具备：

1. 一个固定用户 prompt，先不做复杂交互。
2. 一个 DeepSeek LLM 调用函数，后续通过环境变量填入 API Key。
3. 一个工具注册表，在启动时注册所有工具。
4. 一个查看目录文件列表的工具。
5. 一个读取本地 Go 文件内容的工具。
6. 一个当前时间工具。
7. LLM 可以根据工具描述选择调用哪个工具。
8. 工具执行结果回填给 LLM。
9. 最终结果第一版直接 `print` 输出即可，暂时不强制写报告文件。

DeepSeek 官方接口使用：

- Base URL: `https://api.deepseek.com`
- Chat endpoint: `/chat/completions`
- 当前模型：`deepseek-v4-flash`
- API Key 环境变量：`DEEPSEEK_API_KEY`

第一版先使用 DeepSeek 的 function calling 形态。模型返回 `tool_calls` 时，本地程序执行对应工具；模型返回普通文本时，视为最终回答。

当前工具参数约定：

- `list_files`
  - 可选参数：`path`
  - 不传或传空字符串时列出当前目录。
  - 传 `agent`、`llm` 这类相对路径时列出对应子目录。
  - 不允许绝对路径或包含 `..` 的路径。
- `read_go_file`
  - 必填参数：`path`
  - 只允许读取当前项目内的 `.go` 文件。
- `current_time`
  - 无参数。

当前日志策略：

- `Session.Events` 保存完整结构化事件，用于回看和调试。
- 前台默认使用 `ConsoleTraceCompact`，只打印短状态，例如 `thinking...`、`tool: list_files {"path":"agent"}`、`done: list_files`。
- `ConsoleTraceVerbose` 会打印完整事件 JSON。
- `ConsoleTraceSilent` 不打印前台过程，但仍然写入 `Session.Events`。
- `llm_request` 默认不打印完整 `messages`，避免每轮重复输出全部历史上下文。
- `llm_request` 默认保存 `message_summary`，包含每条 message 的 role、content 长度、reasoning_content 长度、tool_call 数量等。
- `llm_response` 默认保存 `reasoning_content`，方便观察 DeepSeek thinking mode 是否返回了推理内容。
- 如需排查完整上下文，可在 `agent/logger.go` 中把 `logLLMRequestMessages` 临时改为 `true`，或把 tracer 模式改成 `ConsoleTraceVerbose`。

常用 session 查看命令：

```bash
jq '.events[] | {time, type, message}' data/session-xxx.json
jq '.events[] | select(.type=="tool_call") | {time, tool: .data.tool_name, args: .data.arguments}' data/session-xxx.json
jq '.events[] | select(.type=="final_answer") | .data.content' data/session-xxx.json
```
