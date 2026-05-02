# 问题记录

## 当前状态

当前项目已经拆分为多个 package，并且可以通过 `go build ./...` 编译。

当前目录已有 `go.mod`，module 名称为 `learn_agent`。

当前目录仍然不是 Git 仓库。

## 已发现问题

1. 异常处理还比较粗糙

   当前流程没有处理：

   - LLM 返回未知动作类型。
   - 达到最大步数仍然没有最终回答。
   - 工具执行失败时是否应该中断。
   - 工具结果过大时是否应该截断后再回填给 LLM。

2. CLI REPL 仍然是阻塞式

   当前已经支持命令行多轮输入，但运行一轮 Agent 时不能同时输入下一条 prompt。

   后续如果要支持运行中中断、输入排队、快捷键，需要引入 `context.Context` 或 TUI 框架。

3. Session 文件可能变大

   当前持久化会保存完整 messages 和 events。如果工具读取大文件，`data/session-*.json` 可能比较大。

4. Tracer 目前只有 ConsoleTracer

   当前事件会写入 `Session.Events`，并通过 `ConsoleTracer` 选择 compact、verbose 或 silent 展示。后续可以增加：

   - `FileTracer`
   - `JSONLTracer`
   - `MultiTracer`

## 下一步待解决

第一步建议不要直接接入真实 LLM，而是先实现最小可运行框架：

1. 定义基础结构体。
2. 定义工具接口。
3. 写一个本地假工具，例如 `time`。
4. 写一个假的 `callLLM`，模拟模型决策。
5. 跑通一次完整的 `用户输入 -> 模型决策 -> 工具调用 -> 工具结果回填 -> 最终回答`。

## 第一版实现风险

1. DeepSeek API Key 不应写死到代码里

   建议使用环境变量：

   ```bash
   export DEEPSEEK_API_KEY="你的 key"
   ```

2. 本地文件读取工具需要限制范围

   第一版建议只允许读取当前目录下的 `.go` 文件，避免 Agent 任意读取系统文件。

3. 工具参数必须做校验

   例如读取文件工具只接受相对路径，并拒绝包含 `..` 的路径。

4. LLM 可能返回未知工具名

   `executeTool` 需要在工具不存在时返回错误文本，而不是让程序崩溃。

5. LLM 可能一直调用工具

   主循环必须设置 `maxSteps`，例如 6 或 8。

6. 第一版可以不写报告文件

   先把最终总结输出到终端。等流程跑通后，再增加 `write_report` 工具。

## 暂缓事项

以下内容建议等最小闭环跑通后再处理：

- 接入真实 LLM API。
- 持久化会话。
- 多工具参数 JSON Schema。
- 长期记忆。
- 并发工具调用。
- Web UI。
