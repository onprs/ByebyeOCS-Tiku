// Package modelclient 封装带分层网络安全边界的多协议上游模型调用与目录发现客户端。
//
// 协议编码与权威用量解析由 internal/protocol 提供，网络边界与有界响应读取由 internal/netguard 提供。
package modelclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/netguard"
	"github.com/onprs/ByebyeOCS-Tiku/internal/normalize"
	"github.com/onprs/ByebyeOCS-Tiku/internal/protocol"
)

// Error 是跨边界统一的结构化脱敏错误。
type Error = contract.Error

// Caller 抽象多协议上游模型调用与目录发现能力，便于注入自定义传输、企业网关或移动端宿主网络栈。
type Caller interface {
	Chat(ctx context.Context, call Call) (Result, error)
	DiscoverModels(ctx context.Context, protocolName, baseURL, apiKey string) ([]DiscoveredModel, error)
	Reachability(ctx context.Context, protocolName, baseURL, apiKey string) error
}

type TokenUsage struct {
	InputTokens      *int64 `json:"input_tokens"`
	OutputTokens     *int64 `json:"output_tokens"`
	TotalTokens      *int64 `json:"total_tokens"`
	CacheReadTokens  *int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
	Complete         bool   `json:"complete"`
}

type Result struct {
	Content   string        `json:"content"`
	Reasoning string        `json:"reasoning,omitempty"`
	Usage     TokenUsage    `json:"usage"`
	Latency   time.Duration `json:"-"`
}

type Call struct {
	Protocol        string
	Vendor          string
	BaseURL         string
	APIKey          string
	Model           string
	ReasoningEffort string
	System          string
	Prompt          string
	Images          []normalize.Image
	Audios          []normalize.Audio
	MaxOutputTokens int
	Temperature     float64
}

// Options 配置多协议模型客户端的网络边界、证书、超时与可选自定义传输器。
type Options struct {
	NetworkPolicy contract.NetworkPolicy `json:"network_policy,omitempty"`
	AllowLoopback bool                   `json:"allow_loopback,omitempty"`
	// AllowFakeIP 仅在本地测试模式配合 allow_loopback_upstreams 显式启用，放行 198.18.0.0/15 TUN Fake-IP。
	AllowFakeIP      bool              `json:"allow_fake_ip,omitempty"`
	CAFile           string            `json:"ca_file,omitempty"`
	CAPEM            string            `json:"ca_pem,omitempty"`
	Timeout          time.Duration     `json:"-"`
	TimeoutMS        int64             `json:"timeout_ms,omitempty"`
	MaxResponseBytes int64             `json:"max_response_bytes,omitempty"`
	Transport        http.RoundTripper `json:"-"`
	HTTPDoer         netguard.HTTPDoer `json:"-"`
}

// Client 是受分层网络策略、重定向禁止与响应体上限约束的多协议模型客户端。
type Client struct {
	proto         *protocol.Client
	http          netguard.HTTPDoer
	policy        contract.NetworkPolicy
	allowLoopback bool
}

const maxUpstreamResponseBytes int64 = contract.DefaultMaxResponseBytes

// NewWithOptions 创建受网络策略与响应体上限约束的模型客户端。
func NewWithOptions(opts Options) (*Client, error) {
	timeout := opts.Timeout
	if timeout <= 0 && opts.TimeoutMS > 0 {
		timeout = time.Duration(opts.TimeoutMS) * time.Millisecond
	}
	if timeout <= 0 {
		timeout = contract.DefaultTimeout
	}
	ngOpts := netguard.Options{
		NetworkPolicy:    opts.NetworkPolicy,
		AllowLoopback:    opts.AllowLoopback,
		AllowFakeIP:      opts.AllowFakeIP,
		CAFile:           opts.CAFile,
		CAPEM:            opts.CAPEM,
		Timeout:          timeout,
		MaxResponseBytes: opts.MaxResponseBytes,
		Transport:        opts.Transport,
		HTTPDoer:         opts.HTTPDoer,
	}
	doer, err := netguard.NewHTTPDoer(ngOpts)
	if err != nil {
		return nil, err
	}
	return &Client{
		proto:         protocol.NewClientWithDoer(doer),
		http:          doer,
		policy:        netguard.EffectivePolicy(ngOpts),
		allowLoopback: opts.AllowLoopback,
	}, nil
}

// NetworkPolicy 返回当前客户端实际生效的网络边界策略。
func (c *Client) NetworkPolicy() contract.NetworkPolicy {
	if c == nil || c.policy == "" {
		return contract.NetworkPolicyServerStrict
	}
	return c.policy
}

// AllowLoopback 返回当前客户端是否显式允许回环上游。
func (c *Client) AllowLoopback() bool {
	return c != nil && c.allowLoopback
}

func guardedDialWith(resolve func(context.Context, string) ([]net.IPAddr, error), dial func(context.Context, string, string) (net.Conn, error), allowLoopback bool) func(context.Context, string, string) (net.Conn, error) {
	return netguard.GuardedDialWithOptions(resolve, dial, allowLoopback, false)
}

func allowedUpstreamIP(ip net.IP, allowLoopback bool) bool {
	return netguard.AllowedUpstreamIPWithOptions(ip, allowLoopback, false)
}

func allowedUpstreamIPWithOptions(ip net.IP, allowLoopback, allowFakeIP bool) bool {
	return netguard.AllowedUpstreamIPWithOptions(ip, allowLoopback, allowFakeIP)
}

// Chat 执行一次非流式模型调用。调用方负责超时；本函数不自动重试。
func (c *Client) Chat(ctx context.Context, call Call) (Result, error) {
	protocolName := call.Protocol
	if protocolName == "" {
		protocolName = contract.ProtocolOpenAIChat
	}
	if err := netguard.ValidateBaseURLWithPolicy(call.BaseURL, c.NetworkPolicy(), c.allowLoopback); err != nil {
		return Result{}, err
	}
	service := protocol.ServiceConfig{
		Protocol: protocolName, BaseURL: call.BaseURL, APIKey: call.APIKey, Vendor: call.Vendor,
	}
	model := protocol.ModelConfig{Model: call.Model, ReasoningEffort: call.ReasoningEffort}
	text := call.Prompt
	var content any = text
	if len(call.Images) > 0 || len(call.Audios) > 0 {
		parts := make([]protocol.ContentPart, 0, len(call.Images)+len(call.Audios)+1)
		parts = append(parts, protocol.TextPart(text))
		for _, img := range call.Images {
			parts = append(parts, protocol.ImagePart(img.Data))
		}
		for _, aud := range call.Audios {
			parts = append(parts, protocol.AudioPart(aud.Data, aud.MIME, aud.Format))
		}
		content = parts
	}
	messages := make([]protocol.ChatMessage, 0, 2)
	if call.System != "" {
		messages = append(messages, protocol.ChatMessage{Role: "system", Content: call.System})
	}
	messages = append(messages, protocol.ChatMessage{Role: "user", Content: content})
	result, err := c.proto.Chat(ctx, service, model, messages, call.Temperature, call.MaxOutputTokens)
	if err != nil {
		return Result{}, mapError(err)
	}
	return Result{
		Content: result.Content, Reasoning: result.Reasoning,
		Usage: usageFromProtocol(result.Usage), Latency: result.Latency,
	}, nil
}

func usageFromProtocol(usage protocol.TokenUsage) TokenUsage {
	if !usage.Present {
		return TokenUsage{}
	}
	input, output, total := usage.InputTokens, usage.OutputTokens, usage.TotalTokens
	cacheRead, cacheWrite := usage.CacheReadTokens, usage.CacheWriteTokens
	result := TokenUsage{Complete: usage.Complete && input >= 0 && output >= 0 && total >= 0 && cacheRead >= 0 && cacheWrite >= 0}
	if input >= 0 {
		result.InputTokens = &input
	}
	if output >= 0 {
		result.OutputTokens = &output
	}
	if total >= 0 {
		result.TotalTokens = &total
	}
	if usage.CacheReadPresent && cacheRead >= 0 {
		result.CacheReadTokens = &cacheRead
	}
	if usage.CacheWritePresent && cacheWrite >= 0 {
		result.CacheWriteTokens = &cacheWrite
	}
	return result
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, netguard.ErrResponseTooLarge) {
		return newSafeError(contract.CodeResponseTooLarge)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return newSafeError(contract.CodeUpstreamTimeout)
	}
	if errors.Is(err, context.Canceled) {
		return newSafeError(contract.CodeRequestCancelled)
	}
	var structured *contract.Error
	if errors.As(err, &structured) && structured != nil && structured.Code != "" {
		return newSafeError(structured.Code)
	}
	return newSafeError(contract.CodeModelUnavailable)
}

func newSafeError(code string) *Error {
	retryable := code == contract.CodeModelUnavailable || code == contract.CodeModelAuthFailed ||
		code == contract.CodeUpstreamRateLimited || code == contract.CodeUpstreamTimeout
	return contract.NewError(code, safeMessage(code), contract.DefaultHTTPStatus(code), retryable)
}

// safeMessage 只返回固定安全文案，不回显原始错误、URL、密钥或题干。
func safeMessage(code string) string {
	return contract.SafeUpstreamMessage(code)
}

// Reachability 检查提供商模型目录接口的网络与认证可达性，不产生回答 token。
// 目录接口按协议选择，OpenAI、Anthropic、Gemini 和 Ollama 均支持。
func (c *Client) Reachability(ctx context.Context, protocolName, baseURL, apiKey string) error {
	_, err := c.DiscoverModels(ctx, protocolName, baseURL, apiKey)
	return err
}
