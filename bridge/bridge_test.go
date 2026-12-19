package bridge_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/bridge"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/tikutest"
)

func TestDispatcherStatelessAndStatefulFlow(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{
			Content:          "<answer>WHO</answer>",
			PromptTokens:     50,
			CompletionTokens: 10,
			TotalTokens:      60,
		}
	})

	disp, err := bridge.New(contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy: contract.NetworkPolicyServerLocalTest,
			AllowLoopback: true,
			CAFile:        upstream.CAFile,
			TimeoutMS:     10000,
		},
		EnableEngine:   true,
		DefaultModelID: "default-text",
		Models: []contract.ModelSpec{{
			ID:              "default-text",
			DisplayName:     "默认模型",
			Protocol:        contract.ProtocolOpenAIChat,
			BaseURL:         upstream.BaseURL,
			APIKey:          "secret-key",
			Model:           "gpt-4o",
			MaxOutputTokens: 1024,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()

	// 1. meta.info
	raw := disp.Invoke(context.Background(), []byte(`{"api_version":"v1","call_id":"c1","method":"meta.info"}`))
	var metaEnv struct {
		OK   bool              `json:"ok"`
		Data contract.MetaInfo `json:"data"`
	}
	if err := json.Unmarshal(raw, &metaEnv); err != nil || !metaEnv.OK || !metaEnv.Data.EngineEnabled || metaEnv.Data.ABIVersion != 1 {
		t.Fatalf("meta.info 异常: %s err=%v", raw, err)
	}

	// 2. solver.solve（无状态）
	solveReq, _ := json.Marshal(map[string]any{
		"api_version": "v1",
		"call_id":     "c2",
		"method":      "solver.solve",
		"payload": map[string]any{
			"request_id":      "req-b-001",
			"cache_scope":     "user",
			"cache_scope_key": "bridge-user-0001",
			"question": map[string]any{
				"title":   "世界卫生组织缩写？",
				"options": "A. WHO\nB. WTO",
				"type":    "single",
			},
			"target": map[string]any{
				"id":                "inline-gpt",
				"protocol":          "openai-chat",
				"base_url":          upstream.BaseURL,
				"api_key":           "secret-key",
				"model":             "gpt-4o",
				"max_output_tokens": 512,
			},
		},
	})
	solveRaw := disp.Invoke(context.Background(), solveReq)
	var solveEnv struct {
		OK   bool                   `json:"ok"`
		Data contract.SolveResponse `json:"data"`
	}
	if err := json.Unmarshal(solveRaw, &solveEnv); err != nil || !solveEnv.OK || solveEnv.Data.Answer != "WHO" || solveEnv.Data.CacheKeys == nil {
		t.Fatalf("solver.solve 异常: %s err=%v", solveRaw, err)
	}

	// 3. engine.answer（有状态精确缓存与幂等）
	engReq, _ := json.Marshal(map[string]any{
		"api_version": "v1",
		"call_id":     "c3",
		"method":      "engine.answer",
		"payload": map[string]any{
			"idempotency_key": "idem-b-001",
			"request": map[string]any{
				"request_id":        "req-e-001",
				"model_offering_id": "default-text",
				"mode":              "cache_first",
				"cache_scope":       "user",
				"cache_scope_key":   "bridge-user-0001",
				"question": map[string]any{
					"title":   "世界卫生组织缩写？",
					"options": "A. WHO\nB. WTO",
					"type":    "single",
				},
			},
		},
	})
	engRaw := disp.Invoke(context.Background(), engReq)
	var engEnv struct {
		OK   bool              `json:"ok"`
		Data contract.Response `json:"data"`
	}
	if err := json.Unmarshal(engRaw, &engEnv); err != nil || !engEnv.OK || engEnv.Data.Answer != "WHO" {
		t.Fatalf("engine.answer 异常: %s err=%v", engRaw, err)
	}

	// 4. catalog.lookup
	catRaw := disp.Invoke(context.Background(), []byte(`{"method":"catalog.lookup","payload":{"vendor":"openai","model":"gpt-4o"}}`))
	var catEnv struct {
		OK   bool                  `json:"ok"`
		Data contract.CatalogMatch `json:"data"`
	}
	if err := json.Unmarshal(catRaw, &catEnv); err != nil || !catEnv.OK || !catEnv.Data.Found {
		t.Fatalf("catalog.lookup 异常: %s err=%v", catRaw, err)
	}
}

func TestDispatcherCooperativeCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		close(started)
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		return tikutest.ChatReply{Content: "<answer>A</answer>", PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12}
	})
	defer close(release)

	disp, err := bridge.New(contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy: contract.NetworkPolicyServerLocalTest,
			AllowLoopback: true,
			CAFile:        upstream.CAFile,
			TimeoutMS:     10000,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()

	reqJSON, _ := json.Marshal(map[string]any{
		"call_id": "slow-call-1",
		"method":  "solver.solve",
		"payload": map[string]any{
			"question": map[string]any{"title": "慢请求", "type": "single"},
			"target": map[string]any{
				"protocol": "openai-chat",
				"base_url": upstream.BaseURL,
				"api_key":  "secret",
				"model":    "gpt-4o",
			},
		},
	})

	done := make(chan []byte, 1)
	go func() {
		done <- disp.Invoke(context.Background(), reqJSON)
	}()

	<-started
	if !disp.Cancel("slow-call-1") {
		t.Fatal("期望成功取消正在执行的 slow-call-1")
	}

	raw := <-done
	var env contract.EnvelopeResponse
	if err := json.Unmarshal(raw, &env); err != nil || env.OK || env.Error == nil || env.Error.Code != contract.CodeRequestCancelled {
		t.Fatalf("取消后应返回 request_cancelled，实际: %s err=%v", raw, err)
	}
}

func TestDispatcherCloseCancelsEmptyCallIDInflight(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		close(started)
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		return tikutest.ChatReply{Content: "<answer>A</answer>", PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12}
	})
	defer close(release)

	disp, err := bridge.New(contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy: contract.NetworkPolicyServerLocalTest,
			AllowLoopback: true,
			CAFile:        upstream.CAFile,
			TimeoutMS:     10000,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	reqJSON, _ := json.Marshal(map[string]any{
		"method": "solver.solve",
		"payload": map[string]any{
			"question": map[string]any{"title": "空 call_id 慢请求", "type": "single"},
			"target": map[string]any{
				"protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k", "model": "gpt-4o",
			},
		},
	})

	done := make(chan []byte, 1)
	go func() {
		done <- disp.Invoke(context.Background(), reqJSON)
	}()

	<-started
	closeStart := time.Now()
	disp.Close()

	select {
	case raw := <-done:
		var env contract.EnvelopeResponse
		if err := json.Unmarshal(raw, &env); err != nil || env.OK || env.Error == nil || env.Error.Code != contract.CodeRequestCancelled {
			t.Fatalf("Close 后空 call_id 请求应立即返回 request_cancelled，实际: %s err=%v", raw, err)
		}
		if time.Since(closeStart) > time.Second {
			t.Fatalf("Close 取消空 call_id 请求耗时过长: %v", time.Since(closeStart))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close 未能及时取消空 call_id 在途请求")
	}
}
