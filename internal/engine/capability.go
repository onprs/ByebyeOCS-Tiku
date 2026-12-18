package engine

// Capability 是模型能力的最终判定结果。
type Capability struct {
	Vision    bool   `json:"vision"`
	Audio     bool   `json:"audio"`
	ToolCall  bool   `json:"tool_call"`
	Reasoning bool   `json:"reasoning"`
	Context   int    `json:"context"`
	Matched   bool   `json:"matched"` // 是否在模型库中找到条目
	Method    string `json:"method"`  // 匹配方式
	Entry     string `json:"entry"`   // 命中的条目标识
}
