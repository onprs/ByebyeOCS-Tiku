package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

func TestNetworkPoliciesAndURLValidation(t *testing.T) {
	// server_strict 即使传入 allowLoopback=true 也强制拒绝 http://。
	if err := ValidateBaseURLWithPolicy("http://127.0.0.1:11434", contract.NetworkPolicyServerStrict, true); err == nil {
		t.Fatal("server_strict 无论 allowLoopback 取值都必须拒绝 http://")
	}
	if err := ValidateBaseURLWithPolicy("http://192.168.1.10:11434", contract.NetworkPolicyServerStrict, false); err == nil {
		t.Fatal("server_strict 应拒绝私网 http 地址")
	}
	// custom_transport 未注入 HTTPDoer 或 Transport 时必须拒绝构造。
	if _, err := NewHTTPDoer(Options{NetworkPolicy: contract.NetworkPolicyCustom}); err == nil {
		t.Fatal("未注入自定义传输器的 custom_transport 必须报错")
	}
	// client_system 允许移动端/桌面端访问局域网或本机 Ollama，同时拒绝公网明文 HTTP。
	if err := ValidateBaseURLWithPolicy("http://192.168.1.10:11434", contract.NetworkPolicyClientSystem, false); err != nil {
		t.Fatalf("client_system 应允许局域网 Ollama HTTP: %v", err)
	}
	if err := ValidateBaseURLWithPolicy("http://127.0.0.1:11434", contract.NetworkPolicyClientSystem, false); err != nil {
		t.Fatalf("client_system 应允许本机回环 HTTP: %v", err)
	}
	if err := ValidateBaseURLWithPolicy("http://api.openai.com/v1", contract.NetworkPolicyClientSystem, false); err == nil {
		t.Fatal("client_system 仍应拒绝公网明文 HTTP")
	}

	// ValidateConnection 返回结构化错误码。
	err := ValidateConnection("invalid-proto", "https://models.example.com/v1", true, false)
	var structured *contract.Error
	if !errors.As(err, &structured) || structured.Code != contract.CodeUnsupportedProtocol {
		t.Fatalf("期望结构化 unsupported_protocol，得到 %v", err)
	}
	err = ValidateConnection(contract.ProtocolOpenAIChat, "https://models.example.com/v1", false, false)
	if !errors.As(err, &structured) || structured.Code != contract.CodeMissingAPIKey {
		t.Fatalf("期望结构化 missing_api_key，得到 %v", err)
	}
}

func TestClientSystemCanReachLocalServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	clientDoer, err := NewHTTPDoer(Options{
		NetworkPolicy: contract.NetworkPolicyClientSystem,
		Timeout:       3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	resp, err := clientDoer.Do(req)
	if err != nil {
		t.Fatalf("client_system 应能访问本地服务: %v", err)
	}
	resp.Body.Close()

	strictDoer, err := NewHTTPDoer(Options{
		NetworkPolicy: contract.NetworkPolicyServerStrict,
		Timeout:       3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strictDoer.Do(req); err == nil {
		t.Fatal("server_strict 应阻断回环访问")
	}
}

func TestAllowedUpstreamIP(t *testing.T) {
	if AllowedUpstreamIPWithOptions(net.ParseIP("198.18.0.1"), false, false) {
		t.Fatal("默认应禁止 Fake-IP")
	}
	if !AllowedUpstreamIPWithOptions(net.ParseIP("198.18.0.1"), false, true) {
		t.Fatal("显式开启 AllowFakeIP 应允许 198.18.0.0/15")
	}
}
