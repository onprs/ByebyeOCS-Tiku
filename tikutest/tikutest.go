// Package tikutest 提供隔离集成测试用的本地 TLS 上游模型夹具与客户端构造辅助。
package tikutest

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tiku "github.com/onprs/ByebyeOCS-Tiku"
)

// ChatRequest 是夹具收到的 OpenAI 兼容聊天请求摘要。
type ChatRequest struct {
	Model         string          `json:"model"`
	Messages      json.RawMessage `json:"messages"`
	MaxTokens     int             `json:"max_tokens,omitempty"`
	Authorization string          `json:"-"`
}

// ChatReply 是测试回调返回给夹具的响应控制项。
type ChatReply struct {
	StatusCode       int
	Content          string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	OmitUsage        bool
}

// FakeUpstream 是基于本地自签名 TLS 服务器的受控上游模型夹具，不访问真实外部网络。
type FakeUpstream struct {
	Server  *httptest.Server
	BaseURL string
	CAFile  string

	calls   atomic.Int64
	mu      sync.Mutex
	models  []tiku.DiscoveredModel
	handler func(ChatRequest) ChatReply
}

// NewFakeUpstream 启动本地 TLS 模拟 OpenAI 兼容模型服务端，并在测试结束时自动关闭。
func NewFakeUpstream(t *testing.T, handler func(ChatRequest) ChatReply) *FakeUpstream {
	t.Helper()
	f := &FakeUpstream{
		models: []tiku.DiscoveredModel{
			{ID: "gpt-4o", OwnedBy: "fixture"},
			{ID: "text-only", OwnedBy: "fixture"},
		},
		handler: handler,
	}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(f.Server.Close)
	f.BaseURL = f.Server.URL + "/v1"

	caPath := filepath.Join(t.TempDir(), "upstream-ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Server.Certificate().Raw})
	if err := os.WriteFile(caPath, certPEM, 0600); err != nil {
		t.Fatalf("无法写入夹具 CA 证书: %v", err)
	}
	f.CAFile = caPath
	return f
}

// SetModels 覆盖 /v1/models 返回的模型目录。
func (f *FakeUpstream) SetModels(items []tiku.DiscoveredModel) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.models = append([]tiku.DiscoveredModel(nil), items...)
}

// Calls 返回累计收到的聊天调用次数。
func (f *FakeUpstream) Calls() int64 {
	return f.calls.Load()
}

// NewClient 构造信任当前夹具证书且允许回环访问的 tiku.Client。
func (f *FakeUpstream) NewClient(t *testing.T) *tiku.Client {
	t.Helper()
	client, err := tiku.NewClient(tiku.ClientOptions{
		AllowLoopback: true,
		CAFile:        f.CAFile,
		Timeout:       10 * time.Second,
	})
	if err != nil {
		t.Fatalf("构造测试客户端失败: %v", err)
	}
	return client
}

func (f *FakeUpstream) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
		f.mu.Lock()
		items := append([]tiku.DiscoveredModel(nil), f.models...)
		f.mu.Unlock()
		data := make([]map[string]string, 0, len(items))
		for _, item := range items {
			data = append(data, map[string]string{"id": item.ID, "owned_by": item.OwnedBy})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	var req ChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	req.Authorization = r.Header.Get("Authorization")
	f.calls.Add(1)

	reply := ChatReply{Content: "<answer>A</answer>", PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}
	if f.handler != nil {
		reply = f.handler(req)
	}
	if reply.StatusCode != 0 && reply.StatusCode != http.StatusOK {
		w.WriteHeader(reply.StatusCode)
		return
	}
	body := map[string]any{
		"choices": []any{map[string]any{
			"message": map[string]any{"content": reply.Content},
		}},
	}
	if !reply.OmitUsage {
		total := reply.TotalTokens
		if total == 0 {
			total = reply.PromptTokens + reply.CompletionTokens
		}
		body["usage"] = map[string]int{
			"prompt_tokens":     reply.PromptTokens,
			"completion_tokens": reply.CompletionTokens,
			"total_tokens":      total,
		}
	}
	_ = json.NewEncoder(w).Encode(body)
}
