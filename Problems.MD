# 问题记录

## 当前状态

当前项目是 `v0.3.0` runtime 稳定性版本。

已支持：

- CLI 多轮输入。
- DeepSeek LLM 调用。
- 本地工具调用。
- TraceEvent 记录。
- Session JSON 持久化。
- compact 前台日志。
- ToolRegistry。
- 工具结果截断兜底。
- Ctrl+C 中断当前任务。

项目可以通过以下命令编译：

```bash
go build ./...
```

## 当前问题

1. REPL 仍然是阻塞式

   当前一轮 Agent 执行期间不能输入下一条 prompt。已支持 Ctrl+C 中断当前 turn，但还不支持输入排队。

2. Session 文件可能较大

   当前 session 会保存完整 messages 和 events。可以用 `jq` 查看摘要，后续可增加 inspect 命令。

3. 错误分类仍然偏简单

   当前工具执行失败会作为工具结果回填给 LLM。后续需要进一步区分可恢复错误、可重试错误和应中断错误。

4. 工具仍然是静态默认注册

   当前已有 `ToolRegistry`，但默认工具仍然在代码中静态注册。后续可以支持配置化工具注册、SkillRegistry 或外部 API 工具。
