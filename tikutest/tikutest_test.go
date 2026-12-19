package tikutest_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	tiku "github.com/onprs/ByebyeOCS-Tiku"
	"github.com/onprs/ByebyeOCS-Tiku/tikutest"
)

func TestFakeUpstreamBasicDiscoveryAndChat(t *testing.T) {
	var gotAuth string
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		gotAuth = req.Authorization
		return tikutest.ChatReply{Content: "<answer>WHO</answer>", PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
	})
	upstream.SetModels([]tiku.DiscoveredModel{
		{ID: "gpt-4o", OwnedBy: "openai"},
		{ID: "custom-model", OwnedBy: "fixture"},
	})
	client := upstream.NewClient(t)

	models, err := client.DiscoverModels(context.Background(), tiku.ProtocolOpenAIChat, upstream.BaseURL, "test-key")
	if err != nil {
		t.Fatalf("目录发现失败: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("期望 2 个发现模型，得到 %d", len(models))
	}
	enriched := tiku.EnrichDiscoveredModels(models, "openai")
	foundGPT4o := false
	for _, item := range enriched {
		if item.ID == "gpt-4o" && item.MetadataMatched {
			foundGPT4o = true
		}
	}
	if !foundGPT4o {
		t.Fatalf("期望内置目录匹配 gpt-4o: %+v", enriched)
	}

	result, err := client.Chat(context.Background(), tiku.ClientCall{
		Protocol:        tiku.ProtocolOpenAIChat,
		BaseURL:         upstream.BaseURL,
		APIKey:          "fixture-secret",
		Model:           "gpt-4o",
		Prompt:          "测试",
		MaxOutputTokens: 32,
	})
	if err != nil || result.Content != "<answer>WHO</answer>" || gotAuth != "Bearer fixture-secret" || upstream.Calls() != 1 {
		t.Fatalf("夹具聊天调用异常: result=%+v auth=%q calls=%d err=%v", result, gotAuth, upstream.Calls(), err)
	}
}

func TestFakeUpstreamErrorStatusMapping(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{StatusCode: http.StatusUnauthorized}
	})
	client := upstream.NewClient(t)
	_, err := client.Chat(context.Background(), tiku.ClientCall{
		Protocol:        tiku.ProtocolOpenAIChat,
		BaseURL:         upstream.BaseURL,
		APIKey:          "bad-key",
		Model:           "gpt-4o",
		Prompt:          "测试",
		MaxOutputTokens: 32,
	})
	var clientErr *tiku.ClientError
	if !errors.As(err, &clientErr) || clientErr.Code != "model_auth_failed" {
		t.Fatalf("期望 model_auth_failed，得到 %v", err)
	}
}

func TestStandaloneMultiProtocolFakeUpstream(t *testing.T) {
	upstream, err := tikutest.NewStandaloneFakeUpstream(func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{
			Content:          "<answer>" + req.Protocol + "</answer>",
			PromptTokens:     20,
			CompletionTokens: 5,
			TotalTokens:      25,
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()

	client, err := upstream.NewStandaloneClient()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		proto   string
		baseURL string
		key     string
		model   string
	}{
		{tiku.ProtocolOpenAIChat, upstream.BaseURL, "k1", "gpt-4o"},
		{tiku.ProtocolAnthropicMessages, upstream.ServerURL, "k2", "claude-sonnet-4-5"},
		{tiku.ProtocolGeminiGenerate, upstream.ServerURL, "k3", "gemini-2.5-flash"},
		{tiku.ProtocolOllamaChat, upstream.ServerURL, "", "qwen2.5"},
	}
	for _, tc := range cases {
		res, err := client.Chat(context.Background(), tiku.ClientCall{
			Protocol: tc.proto, BaseURL: tc.baseURL, APIKey: tc.key, Model: tc.model, Prompt: "题", MaxOutputTokens: 32,
		})
		if err != nil || res.Content != "<answer>"+tc.proto+"</answer>" || !res.Usage.Complete {
			t.Fatalf("协议 %s 夹具调用失败: res=%+v err=%v", tc.proto, res, err)
		}
		if err := client.Reachability(context.Background(), tc.proto, tc.baseURL, tc.key); err != nil {
			t.Fatalf("协议 %s 目录探测失败: %v", tc.proto, err)
		}
	}
}
