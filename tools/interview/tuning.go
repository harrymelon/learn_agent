package interview

// Tuning 集中所有调参。改值只动这里，全文件生效。
//
// 三类参数：
//   - 检索覆盖度：DefaultTopK / MaxRounds / MinNewQuestionsToContinue
//   - 分类成本：BatchSize / LLMQuestionRuneLimit
//   - 渲染结构：MaxQuestionsPerLeaf / FlatGroupThreshold
type Tuning struct {
	// 每轮 RAG 返回 chunk 数。RAG 调用本身很便宜，但单轮 top_k 拉太大相关性后段质量下降。
	DefaultTopK int

	// 迭代检索硬上限。多轮 + exclude_chunk_ids 能换 keyword 视角扩覆盖，
	// 但每多一轮 = 多 1 次 judge LLM 调用 + 后续 classify 题数线性增加。
	MaxRounds int

	// 单轮新增题数低于此值则提前收敛，免得跑无效轮次浪费 classify 时间。
	// 太小 → 鸡肋轮也继续跑；太大 → 提前收敛错过长尾。
	MinNewQuestionsToContinue int

	// classify 每批题数。output token 占主导且与题数线性正比，
	// 改大省 1 次固定开销但单批耗时同比增长。>100 容易撞 8K output 上限。
	BatchSize int

	// 给 LLM 视图层的题目正文 rune 上限。raw 落盘不截。80 足够 LLM 识别主题做分类。
	LLMQuestionRuneLimit int

	// 单细分组超此题数则机械分桶 ### X (1/N)，避免一个 H2 下塞太多。
	MaxQuestionsPerLeaf int

	// 细分组数 ≤ 此值不调 organize LLM，扁平 H2 直接渲染。> 此值才聚父组。
	FlatGroupThreshold int
}

// DefaultTuning 当前生产档位（放量后）。
//
// 调档建议：
//   - 题量不足 → 加 MaxRounds，别加 DefaultTopK
//   - 太慢 → 减 MaxRounds，BatchSize 别超 80
//   - 题目主干已饱和、想覆盖长尾 → 加 MinNewQuestionsToContinue 让稀疏轮次更快淘汰
func DefaultTuning() Tuning {
	return Tuning{
		DefaultTopK:               20,
		MaxRounds:                 6,
		MinNewQuestionsToContinue: 10,
		BatchSize:                 60,
		LLMQuestionRuneLimit:      80,
		MaxQuestionsPerLeaf:       25,
		FlatGroupThreshold:        7,
	}
}
