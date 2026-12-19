// Package tikutest 提供隔离集成测试用的本地 TLS 多协议上游模型夹具与客户端构造辅助。
//
// 同时提供依赖 *testing.T 的测试快捷入口（NewFakeUpstream）与无测试框架依赖的独立夹具
// （NewStandaloneFakeUpstream），便于 Go 单测及跨语言集成联调复用。
package tikutest

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tiku "github.com/onprs/ByebyeOCS-Tiku"
)

// ChatRequest 是夹具收到的多协议聊天请求摘要。
type ChatRequest struct {
	Protocol      string          `json:"protocol,omitempty"`
	Model         string          `json:"model"`
	Messages      json.RawMessage `json:"messages"`
	MaxTokens     int             `json:"max_tokens,omitempty"`
	Authorization string          `json:"-"`
}

// ChatReply 是测试回调返回给夹具的响应控制项。
type ChatReply struct {
	StatusCode       int
	Content          string
	Reasoning        string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	OmitUsage        bool
}

// FakeUpstream 是基于本地自签名 TLS 服务器的受控多协议上游夹具，不访问真实外部网络。
// 同时支持 OpenAI、Anthropic、Gemini 与 Ollama 协议端点。
type FakeUpstream struct {
	Server    *httptest.Server
	ServerURL string
	BaseURL   string
	CAFile    string

	tempDir string
	calls   atomic.Int64
	mu      sync.Mutex
	models  []tiku.DiscoveredModel
	handler func(ChatRequest) ChatReply
}

// NewFakeUpstream 启动本地 TLS 多协议模拟上游服务端，并在测试结束时自动关闭清理。
func NewFakeUpstream(t *testing.T, handler func(ChatRequest) ChatReply) *FakeUpstream {
	t.Helper()
	f, err := newFakeUpstreamWithDir(t.TempDir(), handler)
	if err != nil {
		t.Fatalf("启动模拟上游失败: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// NewStandaloneFakeUpstream 启动不依赖 *testing.T 的独立 TLS 多协议模拟上游服务端。
// 调用方结束使用后必须调用 Close() 关闭服务器并清理临时 CA 证书目录。
func NewStandaloneFakeUpstream(handler func(ChatRequest) ChatReply) (*FakeUpstream, error) {
	dir, err := os.MkdirTemp("", "tikutest-ca-*")
	if err != nil {
		return nil, fmt.Errorf("无法创建临时证书目录: %w", err)
	}
	f, err := newFakeUpstreamWithDir(dir, handler)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	f.tempDir = dir
	return f, nil
}

func newFakeUpstreamWithDir(caDir string, handler func(ChatRequest) ChatReply) (*FakeUpstream, error) {
	f := &FakeUpstream{
		models: []tiku.DiscoveredModel{
			{ID: "gpt-4o", OwnedBy: "fixture"},
			{ID: "text-only", OwnedBy: "fixture"},
		},
		handler: handler,
	}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serveHTTP))
	f.ServerURL = f.Server.URL
	f.BaseURL = f.Server.URL + "/v1"

	caPath := filepath.Join(caDir, "upstream-ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Server.Certificate().Raw})
	if err := os.WriteFile(caPath, certPEM, 0600); err != nil {
		f.Server.Close()
		return nil, fmt.Errorf("无法写入夹具 CA 证书: %w", err)
	}
	f.CAFile = caPath
	return f, nil
}

// Close 关闭模拟服务端并清理独立夹具创建的临时证书目录。
func (f *FakeUpstream) Close() error {
	if f == nil {
		return nil
	}
	if f.Server != nil {
		f.Server.Close()
	}
	if f.tempDir != "" {
		return os.RemoveAll(f.tempDir)
	}
	return nil
}

// SetModels 覆盖目录接口返回的模型列表。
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
	client, err := f.NewStandaloneClient()
	if err != nil {
		t.Fatalf("构造测试客户端失败: %v", err)
	}
	return client
}

// NewStandaloneClient 构造不依赖 *testing.T 的本地测试 tiku.Client。
func (f *FakeUpstream) NewStandaloneClient() (*tiku.Client, error) {
	return tiku.NewClient(tiku.ClientOptions{
		NetworkPolicy: tiku.NetworkPolicyServerLocalTest,
		AllowLoopback: true,
		CAFile:        f.CAFile,
		Timeout:       10 * time.Second,
	})
}

func (f *FakeUpstream) snapshotModels() []tiku.DiscoveredModel {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]tiku.DiscoveredModel(nil), f.models...)
}

func (f *FakeUpstream) invokeHandler(req ChatRequest) ChatReply {
	f.calls.Add(1)
	if f.handler != nil {
		return f.handler(req)
	}
	return ChatReply{Content: "<answer>A</answer>", PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}
}

func (f *FakeUpstream) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		items := f.snapshotModels()
		data := make([]map[string]string, 0, len(items))
		for _, item := range items {
			data = append(data, map[string]string{"id": item.ID, "display_name": item.DisplayName, "owned_by": item.OwnedBy})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "has_more": false})
	case r.Method == http.MethodGet && r.URL.Path == "/v1beta/models":
		items := f.snapshotModels()
		models := make([]map[string]any, 0, len(items))
		for _, item := range items {
			models = append(models, map[string]any{
				"name":                       "models/" + item.ID,
				"displayName":                item.DisplayName,
				"supportedGenerationMethods": []string{"generateContent"},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"models": models})
	case r.Method == http.MethodGet && r.URL.Path == "/api/tags":
		items := f.snapshotModels()
		models := make([]map[string]string, 0, len(items))
		for _, item := range items {
			models = append(models, map[string]string{"name": item.ID})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"models": models})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		f.serveOpenAIChat(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
		f.serveAnthropicMessages(w, r)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1beta/models/") && strings.HasSuffix(r.URL.Path, ":generateContent"):
		f.serveGeminiGenerate(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/chat":
		f.serveOllamaChat(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *FakeUpstream) serveOpenAIChat(w http.ResponseWriter, r *http.Request) {
	var req ChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	req.Protocol = tiku.ProtocolOpenAIChat
	req.Authorization = r.Header.Get("Authorization")
	reply := f.invokeHandler(req)
	if reply.StatusCode != 0 && reply.StatusCode != http.StatusOK {
		w.WriteHeader(reply.StatusCode)
		return
	}
	msg := map[string]any{"content": reply.Content}
	if reply.Reasoning != "" {
		msg["reasoning_content"] = reply.Reasoning
	}
	body := map[string]any{"choices": []any{map[string]any{"message": msg}}}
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

func (f *FakeUpstream) serveAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	var req ChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	req.Protocol = tiku.ProtocolAnthropicMessages
	req.Authorization = r.Header.Get("x-api-key")
	reply := f.invokeHandler(req)
	if reply.StatusCode != 0 && reply.StatusCode != http.StatusOK {
		w.WriteHeader(reply.StatusCode)
		return
	}
	blocks := make([]map[string]any, 0, 2)
	if reply.Reasoning != "" {
		blocks = append(blocks, map[string]any{"type": "thinking", "thinking": reply.Reasoning})
	}
	blocks = append(blocks, map[string]any{"type": "text", "text": reply.Content})
	body := map[string]any{"content": blocks}
	if !reply.OmitUsage {
		body["usage"] = map[string]int{
			"input_tokens":  reply.PromptTokens,
			"output_tokens": reply.CompletionTokens,
		}
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (f *FakeUpstream) serveGeminiGenerate(w http.ResponseWriter, r *http.Request) {
	modelPart := strings.TrimPrefix(r.URL.Path, "/v1beta/models/")
	modelPart = strings.TrimSuffix(modelPart, ":generateContent")
	var raw struct {
		Contents json.RawMessage `json:"contents"`
	}
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	reply := f.invokeHandler(ChatRequest{
		Protocol:      tiku.ProtocolGeminiGenerate,
		Model:         modelPart,
		Messages:      raw.Contents,
		Authorization: r.Header.Get("x-goog-api-key"),
	})
	if reply.StatusCode != 0 && reply.StatusCode != http.StatusOK {
		w.WriteHeader(reply.StatusCode)
		return
	}
	parts := make([]map[string]any, 0, 2)
	if reply.Reasoning != "" {
		parts = append(parts, map[string]any{"text": reply.Reasoning, "thought": true})
	}
	parts = append(parts, map[string]any{"text": reply.Content})
	body := map[string]any{
		"candidates": []any{map[string]any{"content": map[string]any{"parts": parts}}},
	}
	if !reply.OmitUsage {
		total := reply.TotalTokens
		if total == 0 {
			total = reply.PromptTokens + reply.CompletionTokens
		}
		body["usageMetadata"] = map[string]int{
			"promptTokenCount":     reply.PromptTokens,
			"candidatesTokenCount": reply.CompletionTokens,
			"totalTokenCount":      total,
		}
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (f *FakeUpstream) serveOllamaChat(w http.ResponseWriter, r *http.Request) {
	var req ChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	req.Protocol = tiku.ProtocolOllamaChat
	req.Authorization = r.Header.Get("Authorization")
	reply := f.invokeHandler(req)
	if reply.StatusCode != 0 && reply.StatusCode != http.StatusOK {
		w.WriteHeader(reply.StatusCode)
		return
	}
	msg := map[string]any{"content": reply.Content}
	if reply.Reasoning != "" {
		msg["thinking"] = reply.Reasoning
	}
	body := map[string]any{"message": msg}
	if !reply.OmitUsage {
		body["prompt_eval_count"] = reply.PromptTokens
		body["eval_count"] = reply.CompletionTokens
	}
	_ = json.NewEncoder(w).Encode(body)
}
