package protocol

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

func tlsFixture(t *testing.T, handler http.HandlerFunc) (*Client, string) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})) {
		t.Fatal("无法加载测试 CA")
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool},
		},
	}
	return NewClientWithHTTP(client), server.URL + "/v1"
}

func TestOpenAIChatRealUsageAndAudioFormat(t *testing.T) {
	mp3Data := append([]byte("ID3\x04\x00\x00\x00\x00\x00\x00"), make([]byte, 16)...)
	m4aData := []byte("\x00\x00\x00\x18ftypM4A \x00\x00\x02\x00M4A mp42")
	var capturedFormats []string
	var capturedTemp *float64
	client, baseURL := tlsFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("OpenAI 请求路径或认证头错误: %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var body struct {
			Temperature *float64 `json:"temperature"`
			Messages    []struct {
				Content []struct {
					Type       string `json:"type"`
					InputAudio *struct {
						Data   string `json:"data"`
						Format string `json:"format"`
					} `json:"input_audio"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("请求体解码失败: %v", err)
		}
		capturedTemp = body.Temperature
		for _, msg := range body.Messages {
			for _, part := range msg.Content {
				if part.Type == "input_audio" && part.InputAudio != nil {
					capturedFormats = append(capturedFormats, part.InputAudio.Format)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": "<answer>B</answer>", "reasoning_content": "先听音频"}}},
			"usage": map[string]any{
				"prompt_tokens": 123, "completion_tokens": 7, "total_tokens": 130,
				"prompt_tokens_details": map[string]int{"cached_tokens": 50, "cache_write_tokens": 5},
			},
		})
	})

	result, err := client.Chat(context.Background(), ServiceConfig{
		Protocol: contract.ProtocolOpenAIChat, BaseURL: baseURL, APIKey: "test-key",
	}, ModelConfig{Model: "audio-model"}, []ChatMessage{{
		Role: "user",
		Content: []ContentPart{
			TextPart("请听音频作答"),
			AudioPart(mp3Data, "", ""),
			AudioPart(m4aData, "", ""),
		},
	}}, 0, 32)
	if err != nil {
		t.Fatal(err)
	}
	if capturedTemp == nil || *capturedTemp != 0 {
		t.Fatalf("零温度应显式发送，得到: %v", capturedTemp)
	}
	if result.Content != "<answer>B</answer>" || result.Reasoning != "先听音频" || len(capturedFormats) != 2 || capturedFormats[0] != "mp3" || capturedFormats[1] != "m4a" {
		t.Fatalf("OpenAI 响应或音频格式异常: res=%+v formats=%v", result, capturedFormats)
	}
	if !result.Usage.Present || !result.Usage.Complete || result.Usage.InputTokens != 123 || result.Usage.OutputTokens != 7 || result.Usage.TotalTokens != 130 ||
		result.Usage.CacheReadTokens != 50 || !result.Usage.CacheReadPresent || result.Usage.CacheWriteTokens != 5 || !result.Usage.CacheWritePresent {
		t.Fatalf("OpenAI usage 解析异常: %+v", result.Usage)
	}
}

func TestOpenAIUsageFieldPresenceAndCacheFields(t *testing.T) {
	cases := []struct {
		name     string
		usage    string
		present  bool
		complete bool
		input    int64
		output   int64
		total    int64
	}{
		{"完整", `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`, true, true, 10, 5, 15},
		{"缺少 completion", `{"prompt_tokens":10,"total_tokens":10}`, false, false, 0, 0, 0},
		{"缺少 prompt", `{"completion_tokens":5,"total_tokens":5}`, false, false, 0, 0, 0},
		{"缺少 total", `{"prompt_tokens":10,"completion_tokens":5}`, false, false, 0, 0, 0},
		{"空对象", `{}`, false, false, 0, 0, 0},
		{"null", `null`, false, false, 0, 0, 0},
		{"字段 null", `{"prompt_tokens":null,"completion_tokens":5,"total_tokens":5}`, false, false, 0, 0, 0},
		{"总量矛盾", `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":1}`, true, false, 10, 5, 1},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			u := parseOpenAIUsage([]byte(`{"choices":[{"message":{"content":"答案"}}],"usage":` + item.usage + `}`))
			if u.Present != item.present || u.Complete != item.complete ||
				u.InputTokens != item.input || u.OutputTokens != item.output || u.TotalTokens != item.total {
				t.Fatalf("usage 判定不符: %+v", u)
			}
		})
	}
	uZero := parseOpenAIUsage([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}`))
	if !uZero.CacheReadPresent || !uZero.CacheWritePresent || uZero.CacheReadTokens != 0 || uZero.CacheWriteTokens != 0 {
		t.Fatalf("显式零缓存分项未保留存在性: %+v", uZero)
	}
	uMissing := parseOpenAIUsage([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	if uMissing.CacheReadPresent || uMissing.CacheWritePresent {
		t.Fatalf("缺失缓存分项不应标记为存在: %+v", uMissing)
	}
}

func TestAnthropicGeminiOllamaProtocols(t *testing.T) {
	t.Run("anthropic", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "ant-key" || r.Header.Get("anthropic-version") != "2023-06-01" {
				t.Errorf("Anthropic 请求不符: %s %v", r.URL.Path, r.Header)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":[{"type":"thinking","thinking":"推导"},{"type":"text","text":"<answer>A</answer>"}],"usage":{"input_tokens":40,"cache_read_input_tokens":10,"cache_creation_input_tokens":5,"output_tokens":15}}`))
		}))
		defer server.Close()
		res, err := NewClient().Chat(context.Background(), ServiceConfig{
			Protocol: contract.ProtocolAnthropicMessages, BaseURL: server.URL, APIKey: "ant-key",
		}, ModelConfig{Model: "claude-sonnet-4-5"}, []ChatMessage{
			{Role: "system", Content: "系统提示"},
			{Role: "user", Content: "题目"},
		}, 0, 128)
		if err != nil {
			t.Fatal(err)
		}
		if res.Content != "<answer>A</answer>" || res.Reasoning != "推导" || !res.Usage.Complete || res.Usage.InputTokens != 55 || res.Usage.OutputTokens != 15 || res.Usage.TotalTokens != 70 {
			t.Fatalf("Anthropic 响应异常: %+v", res)
		}
	})

	t.Run("gemini", func(t *testing.T) {
		wav := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1beta/models/gemini-2.5-flash:generateContent" || r.Header.Get("x-goog-api-key") != "gem-key" {
				t.Errorf("Gemini 请求不符: %s %v", r.URL.Path, r.Header)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"推理","thought":true},{"text":"<answer>C</answer>"}]}}],"usageMetadata":{"promptTokenCount":60,"candidatesTokenCount":10,"thoughtsTokenCount":20,"totalTokenCount":90,"cachedContentTokenCount":12}}`))
		}))
		defer server.Close()
		res, err := NewClient().Chat(context.Background(), ServiceConfig{
			Protocol: contract.ProtocolGeminiGenerate, BaseURL: server.URL, APIKey: "gem-key",
		}, ModelConfig{Model: "gemini-2.5-flash"}, []ChatMessage{
			{Role: "system", Content: "系统提示"},
			{Role: "user", Content: []ContentPart{TextPart("听力题"), AudioPart(wav, "audio/wav", "wav")}},
		}, 0, 128)
		if err != nil {
			t.Fatal(err)
		}
		if res.Content != "<answer>C</answer>" || res.Reasoning != "推理" || !res.Usage.Complete || res.Usage.InputTokens != 60 || res.Usage.OutputTokens != 30 || res.Usage.TotalTokens != 90 || res.Usage.CacheReadTokens != 12 {
			t.Fatalf("Gemini 响应异常: %+v", res)
		}
	})

	t.Run("ollama_zero_temperature", func(t *testing.T) {
		var sawZeroTemp bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/chat" {
				t.Errorf("Ollama 路径错误: %s", r.URL.Path)
			}
			var req struct {
				Stream  bool `json:"stream"`
				Options struct {
					Temperature *float64 `json:"temperature"`
				} `json:"options"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			sawZeroTemp = !req.Stream && req.Options.Temperature != nil && *req.Options.Temperature == 0
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"message":{"content":"<answer>对</answer>","thinking":"想了想"},"prompt_eval_count":30,"eval_count":10}`))
		}))
		defer server.Close()
		res, err := NewClient().Chat(context.Background(), ServiceConfig{
			Protocol: contract.ProtocolOllamaChat, BaseURL: server.URL,
		}, ModelConfig{Model: "qwen2.5"}, []ChatMessage{{Role: "user", Content: "判断题"}}, 0, 64)
		if err != nil {
			t.Fatal(err)
		}
		if !sawZeroTemp || res.Content != "<answer>对</answer>" || !res.Usage.Complete || res.Usage.TotalTokens != 40 {
			t.Fatalf("Ollama 调用异常: zeroTemp=%v res=%+v", sawZeroTemp, res)
		}
	})
}

func TestChatErrorDoesNotLeakUpstreamBody(t *testing.T) {
	secret := "sk-live-secret-123456"
	question := "敏感题干内容"
	client, baseURL := tlsFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"` + secret + ` ` + question + ` https://internal.example/path"}}`))
	})
	_, err := client.Chat(context.Background(), ServiceConfig{
		Protocol: contract.ProtocolOpenAIChat, BaseURL: baseURL, APIKey: "test-key",
	}, ModelConfig{Model: "fixture-model"}, []ChatMessage{{Role: "user", Content: question}}, 0, 32)
	if err == nil {
		t.Fatal("上游 500 应返回错误")
	}
	if err.Error() != "模型服务不可用" || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), question) {
		t.Fatalf("错误文案泄露或不正确: %q", err.Error())
	}
	safe := ModelError(errors.New("POST https://internal.example?api_key=" + secret + "&question=" + question))
	if safe.Error() != "模型服务不可用" || strings.Contains(safe.Error(), secret) {
		t.Fatalf("ModelError 泄露了原始错误: %q", safe.Error())
	}
}

func TestExtractAnswers(t *testing.T) {
	if got := ExtractAnswer("<answer>A 和 B</answer>", "", "single"); got != "A" {
		t.Fatalf("ExtractAnswer single 异常: %q", got)
	}
	if got := ExtractSubmissionAnswer("<answer>WHO</answer>", "", "single"); got != "WHO" {
		t.Fatalf("ExtractSubmissionAnswer single 异常: %q", got)
	}
	if got := ExtractAnswer("<answer>a,c</answer>", "", "multiple"); got != "A#C" {
		t.Fatalf("ExtractAnswer multiple 异常: %q", got)
	}
}

func TestNegativeUsageAndGeminiURLSingleEscape(t *testing.T) {
	// OpenAI 负数缓存字段不能被静默归零为 Complete=true。
	negOpenAI := parseOpenAIUsage([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":-1,"cache_write_tokens":0}}}`))
	if negOpenAI.Complete || negOpenAI.CacheReadPresent {
		t.Fatalf("OpenAI 负数 cached_tokens 不应标为完整: %+v", negOpenAI)
	}

	// Gemini 负数 thoughtsTokenCount 或 cachedContentTokenCount 不能标为 Complete=true。
	negGeminiThoughts := parseGeminiUsage(map[string]json.RawMessage{
		"promptTokenCount":     json.RawMessage("10"),
		"candidatesTokenCount": json.RawMessage("5"),
		"thoughtsTokenCount":   json.RawMessage("-2"),
		"totalTokenCount":      json.RawMessage("15"),
	})
	if negGeminiThoughts.Complete {
		t.Fatalf("Gemini 负数 thoughtsTokenCount 不应标为完整: %+v", negGeminiThoughts)
	}
	negGeminiCache := parseGeminiUsage(map[string]json.RawMessage{
		"promptTokenCount":        json.RawMessage("10"),
		"candidatesTokenCount":    json.RawMessage("5"),
		"totalTokenCount":         json.RawMessage("15"),
		"cachedContentTokenCount": json.RawMessage("-1"),
	})
	if negGeminiCache.Complete || negGeminiCache.CacheReadPresent {
		t.Fatalf("Gemini 负数 cachedContentTokenCount 不应标为完整: %+v", negGeminiCache)
	}

	// Gemini 模型名含特殊字符不得出现 %25 二次转义。
	endpoint, err := geminiGenerateEndpoint("https://generativelanguage.googleapis.com", "org/my+model v1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(endpoint, "%25") || !strings.Contains(endpoint, "org%2Fmy+model%20v1:generateContent") {
		t.Fatalf("Gemini URL 存在二次转义或路径异常: %s", endpoint)
	}
}
