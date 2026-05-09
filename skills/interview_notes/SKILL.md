# Skill: interview_notes

## 何时启用

用户要求整理某主题的面经/面试题集时启用本 Skill。

## 输出形态

最终生成两个 MD 文件：

- 主文档 `data/notes-{ts}.md`：分类好的题目簇
- 其它文档 `data/notes-{ts}-other.md`：未被分类的题，便于人工补漏

## 默认工作流（异步 Job）

用户要求“生成/整理某主题面经、面试题集、长文档”时，优先调 `start_interview_notes_job`：

- `topic`：用户主题
- `query`：完整语义检索串
- `keywords`：3-8 个核心技术词
- `top_k`：默认 20

该工具会立即返回 `job_id`。后台 workflow 会自行完成多轮检索、是否继续搜索判断、批量分类、Markdown 渲染和文件写入。

最终回答只需要告诉用户：

- 任务已启动
- `job_id`
- CLI 会继续打印进度；HTTP 可查 `/jobs/{job_id}` 或 `/jobs/{job_id}/events`

不要在同一轮里继续调用 `fetch_interview_notes` / `assemble_interview_notes`。

用户后续询问任务结果时，调用 `get_job_status`。用户明确要求取消任务时，调用 `cancel_job`。

## 手动工作流（迭代检索 + 一次组装）

仅当异步 job 工具不可用，或用户明确要求手动调试 fetch/assemble 时，才走本流程。每轮 fetch 之后基于真实返回数据决定是否扩词，避免一次性脑补 keywords 漏召回。

### 第一轮 fetch

调 `fetch_interview_notes`：

- topic：用户主题
- query：完整语义检索串
- keywords：3-8 个核心技术词（**不要一次塞太宽**，留空间给迭代扩展）
- top_k：默认 20
- **不传 previous_raw_path**

返回 `mode=first_round`，包含：

- `raw_path`：本轮 raw 文件路径，**记住它，后续轮次要传回**
- `questions`：本轮去重后的全部题目，每题有稳定 id（q1, q2, ...）
- `current_round.candidate_keywords`：从本轮高相关 chunks 抽出的候选扩词（RAG 服务侧统计抽取）
- `next_step_hint`：代码生成的下一步指引

### 评估 candidate_keywords（每一轮都做）

对 candidate_keywords 中的每一个 term，**显式判断**：

> "这个词是否仍在用户原始诉求范围内？"

- 用户问"Java HashMap 与并发"，candidate 出现 `ReentrantLock` / `AQS` / `volatile` / `synchronized` → ✅ 加入
- 同主题但 candidate 出现 `Spring` / `MyBatis` / `Redis` / `算法题` → ❌ 偏题，丢弃
- 不确定的 → 丢弃。**宁缺毋滥**。

把通过判断的 candidate 加入下一轮 keywords。

### 后续轮 fetch（按需，最多到第 3 轮）

调 `fetch_interview_notes`：

- topic / query：保持
- keywords：上一轮 + 本轮通过判断的 candidate（去重）
- top_k：保持 20
- **previous_raw_path：上一轮返回的 raw_path**（关键，用于增量合并到同一份 raw）

返回 `mode=delta_round`，只包含 `new_questions`（增量）+ 当轮 candidate_keywords + all_rounds 历史。完整列表你已经在第一轮的对话历史里见过。

### 收敛条件（满足任一即停）

1. 当轮 candidate_keywords 中没有用户原意范围内的新词
2. 已跑到第 3 轮（代码硬上限，第 4 次 fetch 会被拒绝）
3. 当轮新增题数 < 5（边际产出过低）

收敛后**不要再调 fetch**，进入下一步。

### 分类（看完所有轮次的 questions 后）

逐题分类：

- **不要只看几条样题就拍脑袋分组**——你能看到全部题目（第一轮全量 + 后续轮 delta），就必须逐题判断归属
- 至少 5-8 组，**宁多勿少**，覆盖足够多知识点
- 标题细化到具体知识点（如『HashMap 扩容机制』而非『Java 基础』）
- 不互相覆盖
- 不出现营销词

### 第四步：调 `assemble_interview_notes`

参数：

- `raw_path`：最后一轮 fetch 返回的 raw_path（同一份）
- `intro`：5-10 句开篇引言，工程化语气
- `groupings`：`[{title, question_ids: ["q1","q5",...]}]`
  - 必须逐题分配
  - 不确定归哪组的题不要硬塞，留给"其它"文档
  - 同一 id 不应出现在多组（重复会被忽略）

返回主文档路径 + 其它文档路径 + 分类统计。

### 第五步：给用户最终回答

- 两份文件路径 + 分组数 + 已分类题数 / 未分类题数
- 一句话总览（哪些组题最多，迭代了几轮）
- **不复述题目**

## 反偏题强约束

- 扩展 keyword 必须 substring-overlap 或语义直接相关 user topic
- 不要"扩展到 Java 全栈"
- 每轮 fetch 前在心里默念一次 user 原话
- 当 candidate_keywords 为空（RAG 服务尚未实现该字段时会为空）→ 直接收敛，不要凭空脑补扩词

## 其它约束

- 不调用 list_files / read_go_file 等无关工具。默认闭环只用 start_interview_notes_job；手动调试才用 fetch + assemble
- 不出现 emoji / 鸡汤 / 阶段计划
- 题目原文不改写
- 自检 `n_unknown_ids=0`、`n_other / n_total < 30%`
