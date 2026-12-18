package models

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/onprs/ByebyeOCS-Tiku/internal/engine"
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
	Context         int    `json:"context"`
	Disabled        bool   `json:"disabled"`
	MaxOutputTokens int    `json:"max_output_tokens"`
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
func (m *Model) Profile() engine.Capability {
	return engine.Capability{
		Vision: m.Vision, Audio: m.Audio, ToolCall: m.ToolCall, Reasoning: m.Reasoning, Context: m.Context,
		Matched: true, Method: "config", Entry: m.ID,
	}
}

// ValidateConnection 校验模型或提供商连接的协议、地址与密钥要求。
func ValidateConnection(protocol, baseURL string, hasKey, allowLoopback bool) error {
	valid := false
	for _, candidate := range engine.Protocols {
		if protocol == candidate {
			valid = true
			break
		}
	}
	if !valid {
		return errors.New("protocol 无效")
	}
	if err := ValidateBaseURL(baseURL, allowLoopback); err != nil {
		return err
	}
	if !hasKey && protocol != engine.ProtocolOllamaChat {
		return errors.New("缺少上游模型密钥")
	}
	return nil
}

// ValidateBaseURL 校验上游模型服务地址；生产默认要求 HTTPS 且禁止查询参数与片段。
func ValidateBaseURL(raw string, allowLoopback bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return errors.New("base_url 无效")
	}
	if u.Scheme != "https" {
		if !(allowLoopback && u.Scheme == "http" && IsLoopbackHost(u.Hostname())) {
			return errors.New("base_url 必须使用 https；本地测试可显式开启 allow_loopback_upstreams")
		}
	}
	if u.Fragment != "" || u.RawQuery != "" {
		return errors.New("base_url 不能包含查询参数或片段")
	}
	return nil
}

// IsLoopbackHost 判断主机名是否为 localhost 或回环 IP。
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
