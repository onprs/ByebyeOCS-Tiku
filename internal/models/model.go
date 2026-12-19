package models

import (
	"regexp"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/netguard"
	"github.com/onprs/ByebyeOCS-Tiku/internal/protocol"
)

// ModelIDPattern 约束模型与提供商的稳定内部标识格式。
var ModelIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,63}$`)

// Model 描述一个运行时上游模型条目的协议、端点与能力规格，不包含私密密钥文件或密钥明文。
type Model struct {
	ID              string `json:"id"`
	DisplayName     string `json:"display_name"`
	Protocol        string `json:"protocol,omitempty"`
	Vendor          string `json:"vendor,omitempty"`
	BaseURL         string `json:"base_url,omitempty"`
	Model           string `json:"model"`
	Vision          bool   `json:"vision"`
	Audio           bool   `json:"audio"`
	ToolCall        bool   `json:"tool_call"`
	Reasoning       bool   `json:"reasoning"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	Context         int    `json:"context"`
	Disabled        bool   `json:"disabled"`
	MaxOutputTokens int    `json:"max_output_tokens"`
}

// ToSpec 将注册表条目与密钥组合为单次无状态调用所需的 ModelSpec。
func (m *Model) ToSpec(apiKey string) contract.ModelSpec {
	if m == nil {
		return contract.ModelSpec{}
	}
	return contract.ModelSpec{
		ID:              m.ID,
		DisplayName:     m.DisplayName,
		Protocol:        m.Protocol,
		Vendor:          m.Vendor,
		BaseURL:         m.BaseURL,
		APIKey:          apiKey,
		Model:           m.Model,
		Vision:          m.Vision,
		Audio:           m.Audio,
		ToolCall:        m.ToolCall,
		Reasoning:       m.Reasoning,
		ReasoningEffort: m.ReasoningEffort,
		Context:         m.Context,
		Disabled:        m.Disabled,
		MaxOutputTokens: m.MaxOutputTokens,
	}
}

// FromSpec 从 contract.ModelSpec 提取不含密钥的 Model 元数据与密钥明文。
func FromSpec(spec contract.ModelSpec) (Model, string) {
	return Model{
		ID:              spec.ID,
		DisplayName:     spec.DisplayName,
		Protocol:        spec.Protocol,
		Vendor:          spec.Vendor,
		BaseURL:         spec.BaseURL,
		Model:           spec.Model,
		Vision:          spec.Vision,
		Audio:           spec.Audio,
		ToolCall:        spec.ToolCall,
		Reasoning:       spec.Reasoning,
		ReasoningEffort: spec.ReasoningEffort,
		Context:         spec.Context,
		Disabled:        spec.Disabled,
		MaxOutputTokens: spec.MaxOutputTokens,
	}, spec.APIKey
}

// EffectiveMaxOutputTokens 返回模型配置与服务端硬上限中的有效较小值。
func (m *Model) EffectiveMaxOutputTokens(serverCap int) int {
	if m.MaxOutputTokens > 0 && m.MaxOutputTokens < serverCap {
		return m.MaxOutputTokens
	}
	return serverCap
}

// Capabilities 返回对外公开的能力名称列表。
func (m *Model) Capabilities() []string {
	result := []string{"text"}
	if m.Vision {
		result = append(result, "vision")
	}
	if m.Audio {
		result = append(result, "audio")
	}
	if m.ToolCall {
		result = append(result, "tool_call")
	}
	return result
}

// Profile 返回共享核心使用的模型能力画像。
func (m *Model) Profile() protocol.Capability {
	return protocol.Capability{
		Vision: m.Vision, Audio: m.Audio, ToolCall: m.ToolCall, Reasoning: m.Reasoning, Context: m.Context,
		Matched: true, Method: "config", Entry: m.ID,
	}
}

// ValidateConnection 校验模型或提供商连接的协议、地址与密钥要求。
func ValidateConnection(protocolName, baseURL string, hasKey, allowLoopback bool) error {
	return netguard.ValidateConnection(protocolName, baseURL, hasKey, allowLoopback)
}

// ValidateConnectionWithPolicy 按指定网络策略校验连接配置。
func ValidateConnectionWithPolicy(protocolName, baseURL string, hasKey bool, policy contract.NetworkPolicy, allowLoopback bool) error {
	return netguard.ValidateConnectionWithPolicy(protocolName, baseURL, hasKey, policy, allowLoopback)
}

// ValidateBaseURL 校验上游模型服务地址；生产默认要求 HTTPS 且禁止查询参数与片段。
func ValidateBaseURL(raw string, allowLoopback bool) error {
	return netguard.ValidateBaseURL(raw, allowLoopback)
}

// ValidateBaseURLWithPolicy 按指定网络策略校验上游模型服务地址。
func ValidateBaseURLWithPolicy(raw string, policy contract.NetworkPolicy, allowLoopback bool) error {
	return netguard.ValidateBaseURLWithPolicy(raw, policy, allowLoopback)
}

// IsLoopbackHost 判断主机名是否为 localhost 或回环 IP。
func IsLoopbackHost(host string) bool {
	return netguard.IsLoopbackHost(host)
}
