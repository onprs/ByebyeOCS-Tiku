// Package netguard 实现分层网络安全边界、受限响应体读取与上游连接校验。
package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

// ErrResponseTooLarge 表示上游响应超过有界读取上限。
var ErrResponseTooLarge = errors.New("模型响应超过大小上限")

// HTTPDoer 抽象最小 HTTP 执行能力，便于注入标准 *http.Client 或移动端/企业网关自定义网络桥接。
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// Options 配置网络边界、TLS 证书与传输行为。
type Options struct {
	NetworkPolicy    contract.NetworkPolicy
	AllowLoopback    bool
	AllowFakeIP      bool
	CAFile           string
	CAPEM            string
	Timeout          time.Duration
	MaxResponseBytes int64
	Transport        http.RoundTripper
	HTTPDoer         HTTPDoer
}

// EffectivePolicy 解析生效的网络边界策略，保持与旧 AllowLoopback 选项的向后兼容。
func EffectivePolicy(opts Options) contract.NetworkPolicy {
	if opts.NetworkPolicy != "" {
		return opts.NetworkPolicy
	}
	if opts.HTTPDoer != nil || opts.Transport != nil {
		return contract.NetworkPolicyCustom
	}
	if opts.AllowLoopback || opts.AllowFakeIP {
		return contract.NetworkPolicyServerLocalTest
	}
	return contract.NetworkPolicyServerStrict
}

// NewHTTPDoer 按网络策略构造受响应体上限保护的 HTTP 执行器。
func NewHTTPDoer(opts Options) (HTTPDoer, error) {
	limit := opts.MaxResponseBytes
	if limit <= 0 {
		limit = contract.DefaultMaxResponseBytes
	}
	policy := EffectivePolicy(opts)
	if opts.HTTPDoer != nil {
		return &boundedDoer{base: opts.HTTPDoer, limit: limit}, nil
	}
	if policy == contract.NetworkPolicyCustom && opts.Transport == nil {
		return nil, contract.NewError(contract.CodeInvalidRequest, "custom_transport 策略必须显式注入 HTTPDoer 或 Transport", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "network_policy", "value": string(policy)})
	}
	if opts.Timeout <= 0 {
		opts.Timeout = contract.DefaultTimeout
	}

	var baseTransport http.RoundTripper
	if opts.Transport != nil {
		baseTransport = opts.Transport
	} else {
		tlsConfig, err := buildTLSConfig(opts.CAFile, opts.CAPEM)
		if err != nil {
			return nil, err
		}
		dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		transport := &http.Transport{
			TLSClientConfig:       tlsConfig,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: opts.Timeout,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       60 * time.Second,
		}
		switch policy {
		case contract.NetworkPolicyServerStrict:
			// 多租户服务端禁用环境代理，防止借代理绕过目标 IP 校验。
			transport.Proxy = nil
			transport.DialContext = GuardedDialWithOptions(net.DefaultResolver.LookupIPAddr, dialer.DialContext, false, false)
		case contract.NetworkPolicyServerLocalTest:
			transport.Proxy = nil
			transport.DialContext = GuardedDialWithOptions(net.DefaultResolver.LookupIPAddr, dialer.DialContext, true, opts.AllowFakeIP)
		case contract.NetworkPolicyClientSystem:
			// 移动端/个人桌面端遵循系统代理与 VPN TUN，放行蜂窝 CGNAT 与局域网模型服务。
			transport.Proxy = http.ProxyFromEnvironment
			transport.DialContext = dialer.DialContext
		default:
			return nil, contract.NewError(contract.CodeInvalidRequest, "不支持的网络边界策略", http.StatusUnprocessableEntity, false).
				WithDetails(map[string]any{"field": "network_policy", "value": string(policy)})
		}
		baseTransport = transport
	}

	return &http.Client{
		Transport: BoundedTransport{Base: baseTransport, Limit: limit},
		Timeout:   opts.Timeout,
		// 上游模型端点不需要重定向，避免重定向绕过目标地址策略。
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("上游重定向已拒绝")
		},
	}, nil
}

func buildTLSConfig(caFile, caPEM string) (*tls.Config, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if strings.TrimSpace(caFile) == "" && strings.TrimSpace(caPEM) == "" {
		return tlsConfig, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if strings.TrimSpace(caFile) != "" {
		data, err := os.ReadFile(caFile)
		if err != nil {
			return nil, contract.NewError(contract.CodeInvalidRequest, "无法读取模型上游 CA 文件", http.StatusUnprocessableEntity, false).WithCause(err)
		}
		if !pool.AppendCertsFromPEM(data) {
			return nil, contract.NewError(contract.CodeInvalidRequest, "模型上游 CA 文件没有有效证书", http.StatusUnprocessableEntity, false)
		}
	}
	if strings.TrimSpace(caPEM) != "" {
		if !pool.AppendCertsFromPEM([]byte(caPEM)) {
			return nil, contract.NewError(contract.CodeInvalidRequest, "模型上游 CA 证书内容无效", http.StatusUnprocessableEntity, false)
		}
	}
	tlsConfig.RootCAs = pool
	return tlsConfig, nil
}

// BoundedTransport 在传输层限制响应体大小，覆盖所有协议读取路径。
type BoundedTransport struct {
	Base  http.RoundTripper
	Limit int64
}

func (t BoundedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.Base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	return wrapBoundedResponse(response, t.Limit)
}

type boundedDoer struct {
	base  HTTPDoer
	limit int64
}

func (d *boundedDoer) Do(request *http.Request) (*http.Response, error) {
	response, err := d.base.Do(request)
	if err != nil {
		return nil, err
	}
	return wrapBoundedResponse(response, d.limit)
}

func wrapBoundedResponse(response *http.Response, limit int64) (*http.Response, error) {
	if response == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = contract.DefaultMaxResponseBytes
	}
	if response.ContentLength > limit {
		if response.Body != nil {
			_ = response.Body.Close()
		}
		return nil, ErrResponseTooLarge
	}
	if response.Body != nil {
		response.Body = &boundedBody{body: response.Body, remaining: limit}
	}
	return response, nil
}

type boundedBody struct {
	body      io.ReadCloser
	remaining int64
	exceeded  bool
}

func (b *boundedBody) Read(buffer []byte) (int, error) {
	if b.exceeded {
		return 0, ErrResponseTooLarge
	}
	if len(buffer) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.body.Read(probe[:])
		if n > 0 {
			b.exceeded = true
			return 0, ErrResponseTooLarge
		}
		return 0, err
	}
	if int64(len(buffer)) > b.remaining {
		buffer = buffer[:b.remaining]
	}
	n, err := b.body.Read(buffer)
	b.remaining -= int64(n)
	return n, err
}

func (b *boundedBody) Close() error { return b.body.Close() }

var blockedUpstreamRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

var fakeIPRange = netip.MustParsePrefix("198.18.0.0/15")

// GuardedDialWithOptions 构造带目标 IP 校验的拨号器。
func GuardedDialWithOptions(
	resolve func(context.Context, string) ([]net.IPAddr, error),
	dial func(context.Context, string, string) (net.Conn, error),
	allowLoopback, allowFakeIP bool,
) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, errors.New("上游地址无效")
		}
		ips, err := resolve(ctx, host)
		if err != nil || len(ips) == 0 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("上游地址无法解析")
		}
		attempted := false
		for _, item := range ips {
			if !AllowedUpstreamIPWithOptions(item.IP, allowLoopback, allowFakeIP) {
				continue
			}
			attempted = true
			conn, err := dial(ctx, network, net.JoinHostPort(item.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		if attempted {
			return nil, errors.New("无法连接上游地址")
		}
		return nil, errors.New("上游地址不可访问")
	}
}

// AllowedUpstreamIPWithOptions 校验目标 IP 是否符合服务端 SSRF 边界。
func AllowedUpstreamIPWithOptions(ip net.IP, allowLoopback, allowFakeIP bool) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return allowLoopback
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	unmapped := addr.Unmap()
	if allowFakeIP && fakeIPRange.Contains(unmapped) {
		return true
	}
	for _, prefix := range blockedUpstreamRanges {
		if prefix.Contains(unmapped) {
			return false
		}
	}
	return true
}

// ValidateEndpoint 校验基本 HTTP(S) 服务地址形态，拒绝凭据、查询串与片段。
func ValidateEndpoint(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	target, err := url.Parse(raw)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" ||
		target.User != nil || target.RawQuery != "" || target.Fragment != "" || target.Opaque != "" {
		return contract.NewError(contract.CodeInvalidBaseURL, "服务地址无效", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "base_url"})
	}
	return nil
}

// ValidateBaseURL 校验上游服务地址；默认要求 HTTPS。
func ValidateBaseURL(raw string, allowLoopback bool) error {
	policy := contract.NetworkPolicyServerStrict
	if allowLoopback {
		policy = contract.NetworkPolicyServerLocalTest
	}
	return ValidateBaseURLWithPolicy(raw, policy, allowLoopback)
}

// ValidateBaseURLWithPolicy 按网络策略校验上游服务地址。
func ValidateBaseURLWithPolicy(raw string, policy contract.NetworkPolicy, allowLoopback bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return contract.NewError(contract.CodeInvalidBaseURL, "base_url 无效", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "base_url"})
	}
	if u.Fragment != "" || u.RawQuery != "" {
		return contract.NewError(contract.CodeInvalidBaseURL, "base_url 不能包含查询参数或片段", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "base_url"})
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		switch policy {
		case contract.NetworkPolicyServerStrict:
			// 服务端严格模式始终强制 HTTPS，忽略 allowLoopback 参数。
		case contract.NetworkPolicyClientSystem:
			if IsLoopbackHost(host) || isPrivateHost(host) {
				return nil
			}
		case contract.NetworkPolicyServerLocalTest:
			if IsLoopbackHost(host) {
				return nil
			}
		case contract.NetworkPolicyCustom:
			return nil
		default:
			if allowLoopback && IsLoopbackHost(host) {
				return nil
			}
		}
	}
	return contract.NewError(contract.CodeInvalidBaseURL, "base_url 必须使用 https；本地测试可显式开启 allow_loopback_upstreams", http.StatusUnprocessableEntity, false).
		WithDetails(map[string]any{"field": "base_url"})
}

// ValidateConnection 校验上游协议、地址与密钥要求。
func ValidateConnection(protocol, baseURL string, hasKey, allowLoopback bool) error {
	policy := contract.NetworkPolicyServerStrict
	if allowLoopback {
		policy = contract.NetworkPolicyServerLocalTest
	}
	return ValidateConnectionWithPolicy(protocol, baseURL, hasKey, policy, allowLoopback)
}

// ValidateConnectionWithPolicy 按指定网络策略校验协议、地址与密钥要求。
func ValidateConnectionWithPolicy(protocol, baseURL string, hasKey bool, policy contract.NetworkPolicy, allowLoopback bool) error {
	valid := false
	for _, candidate := range contract.Protocols {
		if protocol == candidate {
			valid = true
			break
		}
	}
	if !valid {
		return contract.NewError(contract.CodeUnsupportedProtocol, "protocol 无效", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "protocol", "value": protocol})
	}
	if err := ValidateBaseURLWithPolicy(baseURL, policy, allowLoopback); err != nil {
		return err
	}
	if !hasKey && protocol != contract.ProtocolOllamaChat {
		return contract.NewError(contract.CodeMissingAPIKey, "缺少上游模型密钥", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "api_key"})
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

func isPrivateHost(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	if addr, ok := netip.AddrFromSlice(ip); ok {
		return fakeIPRange.Contains(addr.Unmap())
	}
	return false
}
