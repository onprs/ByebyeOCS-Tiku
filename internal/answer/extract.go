package answer

import (
	"github.com/onprs/ByebyeOCS-Tiku/internal/protocol"
)

// ExtractAnswer 复用核心提取规则解析答案并按题型收敛。
func ExtractAnswer(content, reasoning, kind string) string {
	return protocol.ExtractAnswer(content, reasoning, kind)
}

// ExtractSubmissionAnswer 保留单选/判断的完整正文，避免 WHO、HTTP、true
// 等答案被旧字母规则截断；最终映射由平台依据真实选项做确定性核对。
func ExtractSubmissionAnswer(content, reasoning, kind string) string {
	return extractSubmissionAnswer(content, reasoning, kind)
}

func extractSubmissionAnswer(content, reasoning, kind string) string {
	return protocol.ExtractSubmissionAnswer(content, reasoning, kind)
}
