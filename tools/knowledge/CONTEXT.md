# Knowledge Pipeline 背景与上手指南

这是一份给接手者（人 / agent）冷启动用的上下文文档。看完能直接接手并发批量 ingest 工作。

## 一句话项目目的

把面经语料（`learn_agent/data/list_data_full.jsonl`，1778 条牛客原始 content）转成一个**自组织的主题题库**：按主题树存储所有面试问题，结构由 LLM 在过程中决定。

不是 RAG（不响应实时查询），是**离线全量**建索引。最终产物会落在 `/Users/xukangcheng/projects/agent/knowledge/`（独立 git 仓，跟 learn_agent 平级）。

当前核心产物就是 `questions.jsonl`：题目本身既是索引，也是后续让 LLM 临时生成复习路径、问答、讲解版本的输入。不要再默认给每个 leaf 生成固定描述/固定答案；那类内容应按用户当次问题动态生成。

## 三阶段数据流

```
ingest:   raw JSONL → LLM 抽取每条 content 里的题 + 决定每题归哪个路径 → 追加写 tree/{path}/questions.jsonl
split:    某 pool questions 数 ≥ 阈值 → LLM 看 qid 列表，分组 + 起 leaf 名 → 代码在原文件夹下建子文件夹移题
reroute:  某个已存在 pool 路由不准 → 给 LLM 重判 target_path → 移到新 pool
```

设计要点：
- LLM **只做语义判断**（哪个题归哪、怎么分组）
- 代码做**所有文件操作**（建目录、移文件、维护 state）
- `questions.jsonl` 是 ground truth，markdown / 学习路径 / 答案讲解都是衍生产物
- tree 只需要给题目提供足够好的领域和相关性边界，不追求无限细分
- 长任务进度走项目级 `process` trace，不在 knowledge 内自建 progress 机制

## 数据布局

knowledge 仓：
```
knowledge/
  _state/processed_ids.json   已 ingest 的 content_id 集合（断点续跑用）
  tree/
    服务端技术/中间件/关系型数据库/B+树与索引结构原理/B+树原理与选择原因/questions.jsonl
    服务端技术/语言/Java/JVM内存结构与GC/类加载机制与双亲委派/questions.jsonl
    面试软技能/项目深挖/项目难点与解决方案/具体技术难点案例/questions.jsonl
    ...
```

每行 `questions.jsonl`：
```json
{"qid":"q-{content_id}-{seq}", "question":"...", "content_id":"...", "title":"..."}
```

- `qid` 跨 split/reroute 不变，split LLM 用它引用题目
- `content_id` 是源面经 ID，回溯用
- `title` 是源面经标题（人 audit 时方便看来源）

## 锁定 Taxonomy

定义在 `tools/knowledge/taxonomy.go`，顶层 + 二级 + 三级（中间件那层）锁死。当前结构：

```
服务端技术/
  语言/                Java   Go   C++   Python
  中间件/              关系型数据库  缓存  消息队列  搜索引擎  对象存储
  计算机基础/          操作系统  网络
  分布式/
  系统设计/
  容器与编排/
  可观测/
  AI/                  LLM  Agent  RAG  编程工具
算法与数据结构/
面试软技能/            自我介绍  项目深挖  HR谈薪  简历
```

- LLM 在 ingest 时**只能从锁定 path 或当前已存在的 path 里选** target_path
- 第四级以下（leaf 名）由 split 时 LLM 自由生成
- 想加新二级（如 `服务端技术/工程实践`）→ 改 `taxonomy.go` 的 `LockedTaxonomy()`，加 `Branch{Name: "工程实践", Hint: "..."}`，go build

## CLI 工具

环境变量：`DEEPSEEK_API_KEY` 必须设置。

```bash
cd /Users/xukangcheng/projects/agent/learn_agent
go build -o /tmp/learn_agent_knowledge ./
```

### knowledge-tree
打印完整 tree + 每节点题数。无 LLM 调用，立即返回。

```bash
/tmp/learn_agent_knowledge knowledge-tree
```

输出形如：
```
服务端技术/ (0)
  语言/ (0)
    Java/ (22)
      JVM内存结构与GC/ (0)
        类加载机制与双亲委派/ (9)
        ...
[summary] 222 节点, 2329 道题
```

括号是该节点**直挂题数**（不含子目录）。父级 (0) 表示题都被 split 到子 leaf 了。

### knowledge-ingest
从 raw JSONL 增量 ingest。已 ingest 过的 content_id 自动跳过。

```bash
DEEPSEEK_API_KEY="sk-..." /tmp/learn_agent_knowledge knowledge-ingest \
  --input data/list_data_full.jsonl \
  --limit 500 \
  --concurrency 4 \
  --split-threshold 30
```

参数：
- `--limit N`：从头取前 N 条 raw record（已处理的会被跳过）。0 = 全量
- `--concurrency N`：并行 LLM 调用数，建议 4（>8 可能撞 API 限速）
- `--split-threshold N`：pool 题数 ≥ N 触发自动 split，默认 30
- `--max-split-depth N`：split 深度上限，默认 6

实际表现：
- 并行 4 时单 record ≈ 5-10s
- 100 条 ≈ 5-10 分钟
- ingest 完会**自动跑 autoSplit**（串行处理所有超阈值 pool）
- CLI 入口会把 process trace 写到 `data/process/events/<run_id>.jsonl`

### knowledge-split
独立 split，扫所有 pool，对超阈值的逐个 split。用于 ingest 漏拆 / 阈值调整后补 split。

```bash
DEEPSEEK_API_KEY="sk-..." /tmp/learn_agent_knowledge knowledge-split \
  --split-threshold 30
```

实际表现：
- 一次 split LLM 调用 30-240s（pool 大小决定）
- 串行执行，可能跑十几分钟
- CLI 入口会把每个 pool split 的 span 写到 `data/process/events/<run_id>.jsonl`

### knowledge-reroute
把指定 pool 重新路由到当前 taxonomy。修路由错。

```bash
DEEPSEEK_API_KEY="sk-..." /tmp/learn_agent_knowledge knowledge-reroute "其他"
# 路径含中文用引号
DEEPSEEK_API_KEY="sk-..." /tmp/learn_agent_knowledge knowledge-reroute "服务端技术/语言/Java/锁机制"
```

reroute 后：
- 源 pool 只剩 LLM 决定 stay 的题
- 如果源 pool 完全空，**手动 `rm -rf` 删空目录**（代码不自动删，避免误删）
- 自动触发 autoSplit（如果 reroute 把某 pool 推过阈值）

## Agent Tools

`go run . repl` 时 LLM 能直接调：
- `knowledge_tree`
- `knowledge_ingest`
- `knowledge_split`
- `knowledge_reroute`

签名见 `tools/knowledge/agent_tools.go`。可以让 agent 自己跑"看 tree → 发现问题 → reroute → 再看"循环。

## 推荐工作流

### 接手新 batch（如再跑 500 条）：

1. **基线**：`knowledge-tree` 看现状，记下节点数、题数
2. **ingest**：
   ```
   DEEPSEEK_API_KEY="sk-..." /tmp/learn_agent_knowledge knowledge-ingest \
     --limit 800 --concurrency 4 --split-threshold 30
   ```
   （`--limit 800` 意思是从头取前 800 条 raw；已处理的会跳过，相当于新跑下一波）
3. **看新状态**：再次 `knowledge-tree`
4. **找问题**（人或 agent 决策）：
   - **重复 leaf**：如 `锁机制 (4)` vs `锁机制：syn... (60+ 含子级)`，reroute 小的进大的
   - **小 leaf**：`knowledge-tree` 的 `[audit]` 会列出题数很少、同级明显更大的 leaf，优先人工判断是否合并
   - **明显错位**：发现某 pool 装错内容，reroute 整个 pool
   - **父 pool 兜底散题**：父 pool 题数还有 5-20，子 leaf 已经建好 → reroute 让 LLM 重新挑子 leaf
   - **跨主题失败**：`其他/` 下的子分组没合适 taxonomy 容纳，可考虑加二级
5. **commit**：knowledge 仓必 commit，learn_agent 仓改代码时 commit
6. **下一轮**

### 单次大批 vs 多次小批

- **小批好处**：每批后能 review + reroute，质量可控
- **大批好处**：省总时间（split 也有 batch 收益）
- **现实推荐**：每次 200-500 条，跑完看一次

### 失败重跑

- ingest 失败的 content_id 在 result 的 `failed_ids` 里，**不会被标记为 processed**，下次跑会自动重试
- split 失败的 pool 留在原样，下次跑 `knowledge-split` 会再试

## 已知坑（避坑指南）

1. **content_preview cap 1500 字符**：源数据被截断，长面经只有摘要。可接受，没办法。
2. **leaf 名带标点**：早期 split 生成的 leaf 有 `锁机制：synchronized、ReentrantLock、CAS` 这种带 `：、` 的，文件系统能放但读着乱。**新一波 split 已经少了**。如果想根除，在 `split.go` 的 `buildSplitSystem` prompt 里加 "leaf_name 不用标点"。
3. **大 pool split timeout**：>100 题的 pool 单次 LLM 可能 200s+。已经把 split timeout 提到 240s（见 `split.go callSplitLLM`）。再大可以提到 360s。
4. **并行 ingest 时 catalog 滞后**：concurrency > 1 时所有 worker 共享 batch 开始时的 catalog 快照。新 leaf 同 batch 内其他 worker 看不见。结果是同名 leaf 可能略漂，但锁定 taxonomy 兜底，不致命。串行 (`concurrency=1`) 不会有此问题但慢 4 倍。
5. **DeepSeek 偶发返回非 JSON**：已有 3 次 retry + 容错解析（剥 markdown 围栏、找 [] 范围）。如果连续多次失败可能是 prompt 触发了模型的某种"解释欲"。重启即可。
6. **reroute 后空目录**：reroute 把题全搬走后，源 questions.jsonl 变空，但目录还在。代码不自动删，需要 `rm -rf` 手动清理。
7. **trace 只是观测层**：`process` 记录 run/span/event，不参与 split/reroute 业务决策。不要在 knowledge 里直接写专用日志。

## 当前状态（写本文档时）

- **已 ingest**：300 条 raw（1778 总，剩 1478 条）
- **当前 tree**：222 节点 / 2329 题
- **数据快照**：knowledge 仓 git log 看历史
- **下批建议**：放 500 条（处理 301-800），concurrency=4，预计 25-40 分钟

## 关键文件索引

```
tools/knowledge/
  CONTEXT.md           本文件
  taxonomy.go          锁定顶层/二级/三级 + Hint
  normalize.go         content_preview 清洗 + 候选行切分
  pool.go              questions.jsonl I/O + tree walk
  ingest.go            extract + route，单条 content 一次 LLM
  split.go             大 pool 分组拆分，单 pool 一次 LLM，深层 split 偏保守
  reroute.go           重路由单 pool，一次 LLM
  state.go             processed_ids 持久化
  render.go            knowledge-tree 渲染
  cli.go               knowledge CLI adapter，创建 process run + sink
  agent_tools.go       agent tool wrapper（4 个 tool）
```

通用 trace 设计见 `docs/process-trace.md`。knowledge 只发 `knowledge.ingest.*` / `knowledge.split.*` / `knowledge.reroute.*` 事件，事件落盘和展示由外层 sink 决定。

main.go 里注册了 4 个 CLI 子命令（`knowledge-ingest` / `knowledge-tree` / `knowledge-split` / `knowledge-reroute`）和 `repl` 用的 agent。

## 联系上下文

如果接手时发现问题：
- 看 `knowledge` 仓 git log，每个 commit message 都写了那批做了什么
- 看 `_state/processed_ids.json` 知道哪些 content_id 已处理
- raw 数据：`/Users/xukangcheng/projects/agent/learn_agent/data/list_data_full.jsonl`
