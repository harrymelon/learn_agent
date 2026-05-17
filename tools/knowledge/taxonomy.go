package knowledge

// Taxonomy 分两层锁定：顶层 + 二级。三级目录（中间件下的关系型数据库/缓存/消息队列）也锁。
// leaf 名字（更深层）允许 LLM 自由生成。
//
// 设计原则：
//   - 节点名按概念不按品牌（"关系型数据库" 不写 "MySQL"），命名 5 年后还成立
//   - 二级稳定：路由 LLM 必须从这份清单里选；选不出就归入 /其他/
//   - 软技能与算法独立顶层，不混入服务端技术
type Branch struct {
	Name     string   // 节点名，作为目录名
	Children []Branch // 锁定的子节点；空表示从这层开始 leaf 自由生成
	Hint     string   // 给路由 LLM 的说明文字，表明这个 bucket 收什么
}

// LockedTaxonomy 整棵锁定结构。新增/调整顶层只动这里。
func LockedTaxonomy() []Branch {
	return []Branch{
		{
			Name: "服务端技术",
			Hint: "后端工程师面试核心技术题",
			Children: []Branch{
				{
					Name: "语言",
					Hint: "编程语言本身的语法、运行时、生态",
					Children: []Branch{
						{Name: "Java", Hint: "Java 语法、JVM、并发、集合、Spring 等 Java 生态"},
						{Name: "Go", Hint: "Go 语法、goroutine、channel、GC、生态库"},
						{Name: "C++", Hint: "C++ 语法、内存模型、STL、模板、智能指针"},
						{Name: "Python", Hint: "Python 语法、GIL、异步、生态库"},
					},
				},
				{
					Name: "中间件",
					Hint: "服务端常用中间件，按能力分类",
					Children: []Branch{
						{Name: "关系型数据库", Hint: "MySQL/PostgreSQL/Oracle 等关系型数据库的索引、事务、锁、SQL、执行计划、主从复制、分库分表、分片键、分片路由与 ShardingSphere 等"},
						{Name: "缓存", Hint: "Redis/Memcached/本地缓存等内存型存储，数据结构、持久化、过期策略、热 key、缓存穿透/击穿/雪崩、基于 Redis/Redisson 的分布式锁等"},
						{Name: "消息队列", Hint: "Kafka/RocketMQ/RabbitMQ 等 MQ 的消费组、顺序消息、可靠投递、积压处理"},
						{Name: "搜索引擎", Hint: "Elasticsearch/Solr/Lucene 等全文检索引擎，倒排索引、相关性评分、分词、聚合"},
						{Name: "对象存储", Hint: "OSS/S3/MinIO 等对象存储，分片上传、签名、CDN、生命周期"},
					},
				},
				{
					Name: "计算机基础",
					Hint: "操作系统与网络的基础原理",
					Children: []Branch{
						{Name: "操作系统", Hint: "进程线程、内存管理、IO、调度、信号、文件系统"},
						{Name: "网络", Hint: "TCP/IP、HTTP、HTTPS、DNS、Socket、网络模型"},
					},
				},
				{Name: "分布式", Hint: "跨服务/跨节点的通用分布式理论与治理：CAP、一致性算法、分布式事务、服务注册发现、限流熔断、全局 ID、ZooKeeper/etcd/Chubby 类协调系统。注意：MySQL 分库分表归关系型数据库；Redis 分布式锁归缓存"},
				{Name: "系统设计", Hint: "『请完整设计一个 X 系统』类开放题：秒杀、IM、Feed 流、消息推送、订单、推荐系统等，要求覆盖需求、容量、模块拆分、数据模型、接口、存储、中间件、扩展性与权衡。注意：项目经历中的单个模块/技术方案归项目深挖；单点中间件原理或用法归对应中间件目录；分布式通用理论归分布式"},
				{Name: "容器与编排", Hint: "Docker、Kubernetes、容器网络、镜像、调度"},
				{Name: "可观测", Hint: "Metrics/Logging/Tracing、Prometheus、Grafana、OpenTelemetry"},
				{
					Name: "AI",
					Hint: "AI 工程化方向，与服务端结合",
					Children: []Branch{
						{Name: "LLM", Hint: "大模型架构、Transformer、推理优化、量化、vLLM 等大模型本身的题"},
						{Name: "Agent", Hint: "Agent 架构、规划、记忆、工具、Function Calling、MCP"},
						{Name: "RAG", Hint: "检索增强、向量数据库、embedding、重排"},
						{Name: "编程工具", Hint: "Cursor/Copilot/Claude Code/Skills 等 AI 编程工具的使用、最佳实践、生成代码 review"},
					},
				},
			},
		},
		{
			Name: "算法与数据结构",
			Hint: "LeetCode 风格算法题、数据结构原理",
		},
		{
			Name: "面试软技能",
			Hint: "非技术内容：自我介绍话术、项目深挖、HR 沟通、谈薪、简历",
			Children: []Branch{
				{Name: "自我介绍", Hint: "如何讲背景、亮点、动机"},
				{Name: "项目深挖", Hint: "STAR 拆解项目、技术选型说服力、踩坑总结"},
				{Name: "HR谈薪", Hint: "薪资沟通、谈薪策略、offer 比较"},
				{Name: "简历", Hint: "简历写作、内容组织"},
			},
		},
	}
}

// AllLockedPaths 返回所有锁定路径（最深到第三级）的 "/" 分隔列表。
// 路由 LLM 输出必须落在这份清单的某条之上；leaf 文件名是路径之外用 LLM 生成的第四（或第五）级。
func AllLockedPaths() []string {
	var out []string
	var walk func(prefix string, branches []Branch)
	walk = func(prefix string, branches []Branch) {
		for _, b := range branches {
			path := b.Name
			if prefix != "" {
				path = prefix + "/" + b.Name
			}
			out = append(out, path)
			if len(b.Children) > 0 {
				walk(path, b.Children)
			}
		}
	}
	walk("", LockedTaxonomy())
	return out
}

// LeafBuckets 返回所有"可挂题"的路径，即没有锁定子节点的路径。
// LLM 路由的目标只能是这些（不能挂到中间节点如 /服务端技术/）。
func LeafBuckets() []string {
	var out []string
	var walk func(prefix string, branches []Branch)
	walk = func(prefix string, branches []Branch) {
		for _, b := range branches {
			path := b.Name
			if prefix != "" {
				path = prefix + "/" + b.Name
			}
			if len(b.Children) == 0 {
				out = append(out, path)
			} else {
				walk(path, b.Children)
			}
		}
	}
	walk("", LockedTaxonomy())
	return out
}

// HintForPath 用于路由 prompt：给 LLM 看每个 bucket 的说明
func HintForPath(path string) string {
	parts := splitSlash(path)
	branches := LockedTaxonomy()
	for i, name := range parts {
		for _, b := range branches {
			if b.Name == name {
				if i == len(parts)-1 {
					return b.Hint
				}
				branches = b.Children
				break
			}
		}
	}
	return ""
}

func splitSlash(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
