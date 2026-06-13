# learn_agent

本地 Agent runtime。不依赖 LangChain / AutoGen / LangGraph，目的是把每一层机制写明白，并日常用起来。

设计在 [docs/architecture.md](docs/architecture.md)。

## 跑起来

```bash
export DEEPSEEK_API_KEY=...

go run .                 # CLI REPL
go run . serve           # HTTP on :8080
```

HTTP：

```bash
curl :8080/health
curl -X POST :8080/chat -H 'Content-Type: application/json' \
  -d '{"prompt":"列出当前项目结构"}'
```

## 看运行结果

- `data/runtime.sqlite` — session、process event、eval 结果
- `data/session-*.json` — 单次会话的 messages + events
- `data/notes-raw-*.json` / `notes-*.md` — 面经 workflow 产物

```bash
jq '.events[] | {time, type, data}' data/session-*.json
```

## 加功能

看 [docs/architecture.md](docs/architecture.md) 的"模块"和"加功能怎么放"。一句话：能力是叶子动作就加 tool，多步流程就拆 tool + Skill 编排，新厂商 LLM 就实现 `agent.LLMClient`。

## 测试

```bash
go test ./...
```

`architecture_test.go` 锁住 SQLite 边界，越界编译不过。LLM 行为靠 `evals/` 跑真实 case，不写单测 mock。
