# Architecture

## 心脏：一个 Agent 对话 loop

```
prompt → 拼上下文 → 问 LLM → 有 tool 就执行 → 回填 → 再问 → ... → 答
```

整个项目就这一个不变量。其它一切都在为它服务，或者扩展它。
碰这个 loop 等于动地基。

## 三个扩展方向

围绕 loop，只能在三个方向上加东西：

1. **多一个动词（Tool）** ——让 Agent 能"做"新事。读文件、查 RAG、起 job。每个 tool 给 LLM 加一个可调用的动作。
2. **多一段思路（Skill）** ——让 Agent 在某类场景"怎么想"。一段拼到 system prompt 的约束文本，触发由 LLM 自己判断。
3. **换个脑子（LLM adapter）** ——DeepSeek / 其它厂商 / 本地模型，实现 `agent.LLMClient` 同一个接口。

加新能力先问一句：**这是新动词、新思路、还是换脑子？** 三个之外的不是 Agent 扩展，是基础设施。

## 横切基础设施

不属于 loop 本身、但 loop 跑起来必须有：

- **I/O**：怎么把 prompt 喂进来、答案吐出去。CLI / HTTP / 未来的飞书 / 定时任务。**共享 `service.AgentService`**，session 生命周期只在一处。
- **State & Trace**：session 存哪、事件记到哪、出问题怎么回放。`process/` 抽象事件 + `dal/` 落地 + `agent.Tracer` 实时打印。三者通过接口，由 `main.go` 启动时注入实现。
- **Verification**：LLM 行为没法靠单测，只能跑真实 case + 确定性 scorer。`evals/` 是唯一回归手段。
- **Wiring**：`main.go` 把所有接口绑到具体实现。这是项目里唯一允许 import 所有东西的地方。

## 一个重要的隐含假设：没有 "Workflow" 这个概念

项目里没有 workflow 类、没有 workflow 包、没有 workflow 注册表。**Workflow = 几个 Tool + 一个 Skill 编排出来的东西**。

- 动作 → Tool
- 剧本 → Skill 文本

接受这个映射，新业务流就有位置放了：拆步骤为 tool，把"什么时候调哪个 tool、怎么传参、停止条件"写进 `skills/<name>/SKILL.md`。

如果某天发现这个映射撑不住（比如要做有状态、需要恢复、需要并行的 workflow），那时候才加 workflow 概念。**目前不抽。**

## 整张图

```
       ┌──────────────────────────────┐
       │     I/O (CLI / HTTP / ...)   │
       └──────────────┬───────────────┘
                      │
              ┌───────▼───────┐
              │ AgentService  │   session 生命周期
              └───────┬───────┘
                      │
        ╔═════════════▼══════════════╗
        ║      Agent Loop（心脏）     ║
        ║   prompt + tools + skills  ║
        ║   → LLM → tool → ... → 答  ║
        ╚══╤═══════════╤═══════════╤═╝
           │           │           │
        ┌──▼──┐    ┌───▼──┐    ┌───▼────┐
        │Tool │    │Skill │    │  LLM   │
        │ ×N  │    │ ×N   │    │adapter │
        └─────┘    └──────┘    └────────┘
        新动词      新思路        换脑子

        ── 横切 ──────────────────────
        State & Trace:  process + dal + Tracer
        Verification:   evals
        Wiring:         main.go 启动时注入
```

## 几条不变量

不属于"功能选择"，属于地基：

1. **工具结果分完整 / 截断两份**。完整结果给人/trace 看，截断结果喂 LLM。否则上下文几轮就爆。
2. **SQLite 只在 `dal/`**。换存储只改一处，`architecture_test.go` 强制。
3. **入口不直连 Agent，走 `AgentService`**。session 生命周期不复制。
4. **横切基础设施通过接口解耦，`main.go` 注入**。`process` 不知道落到哪、`agent` 不知道存哪。
5. **Tool 是 Agent 唯一可执行原子**。不在 loop 加分支、不在 handler 嵌完整业务流。
