package bridge_test

import (
	"context"
	"encoding/json"
	"net/http"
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

func TestDispatcherAllMethodRoutesAndPartialFailureAudit(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		if req.Model == "fail-main" {
			return tikutest.ChatReply{StatusCode: http.StatusTooManyRequests}
		}
		if req.Model == "caption-ok" {
			return tikutest.ChatReply{Content: "图上是 A", PromptTokens: 12, CompletionTokens: 3, TotalTokens: 15}
		}
		return tikutest.ChatReply{Content: "OK", PromptTokens: 8, CompletionTokens: 2, TotalTokens: 10}
	})

	disp, err := bridge.New(contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy: contract.NetworkPolicyServerLocalTest,
			AllowLoopback: true,
			CAFile:        upstream.CAFile,
			TimeoutMS:     10000,
		},
		EnableEngine: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()

	invokeOK := func(method string, payload any) map[string]any {
		t.Helper()
		rawReq, _ := json.Marshal(map[string]any{"api_version": "v1", "method": method, "payload": payload})
		rawResp := disp.Invoke(context.Background(), rawReq)
		var out map[string]any
		if err := json.Unmarshal(rawResp, &out); err != nil || out["ok"] != true {
			t.Fatalf("方法 %s 调用失败: %s err=%v", method, rawResp, err)
		}
		return out
	}

	invokeOK("question.prepare", map[string]any{"title": "<p>测试</p>", "options": "A. 1", "type": "single"})
	invokeOK("answer.extract", map[string]any{"content": "<answer>WHO</answer>", "type": "single"})
	invokeOK("upstream.check_reachability", map[string]any{"protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k"})
	invokeOK("upstream.discover_models", map[string]any{"protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k", "enrich_vendor": "openai"})
	invokeOK("upstream.test_endpoint", map[string]any{
		"target": map[string]any{"id": "t1", "protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k", "model": "gpt-4o"},
		"kind":   "functional", "confirm_cost": true,
	})
	invokeOK("catalog.info", nil)
	invokeOK("catalog.vendors", nil)
	invokeOK("catalog.vendor_models", map[string]any{"vendor": "openai"})
	invokeOK("catalog.enrich", map[string]any{"vendor": "openai", "models": []map[string]any{{"id": "gpt-4o"}}})
	invokeOK("engine.replace_registry", map[string]any{
		"models":           []map[string]any{{"id": "m1", "display_name": "M1", "protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k", "model": "gpt-4o"}},
		"default_model_id": "m1",
	})
	invokeOK("engine.list_models", nil)
	invokeOK("engine.set_model_disabled", map[string]any{"model_id": "m1", "disabled": true})
	invokeOK("engine.set_model_disabled", map[string]any{"model_id": "m1", "disabled": false})
	invokeOK("engine.test_model", map[string]any{"model_id": "m1", "kind": "reachability"})
	invokeOK("engine.invalidate_cache", map[string]any{"cache_key": "nonexistent", "reason": "test", "actor": "ci"})

	// 多槽位中途失败时，error.details.partial_calls 必须保留已成功的 caption 用量事实。
	png1x1 := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	partialReq, _ := json.Marshal(map[string]any{
		"method": "solver.solve",
		"payload": map[string]any{
			"question": map[string]any{"title": "看图", "type": "single", "images": []string{png1x1}},
			"target": map[string]any{
				"id": "main", "protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k", "model": "fail-main",
			},
			"caption_slot": map[string]any{
				"id": "cap", "protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k", "model": "caption-ok", "vision": true,
			},
		},
	})
	partialRaw := disp.Invoke(context.Background(), partialReq)
	var partialEnv contract.EnvelopeResponse
	if err := json.Unmarshal(partialRaw, &partialEnv); err != nil || partialEnv.OK || partialEnv.Error == nil || partialEnv.Error.Code != contract.CodeUpstreamRateLimited {
		t.Fatalf("多槽位失败错误分类异常: %s", partialRaw)
	}
	if _, hasPartial := partialEnv.Error.Details["partial_calls"]; !hasPartial {
		t.Fatalf("多槽位中途失败必须返回 partial_calls 供宿主记账核对: %s", partialRaw)
	}

	// 错误信封与未知方法
	badRaw := disp.Invoke(context.Background(), []byte(`{"api_version":"v9","method":"meta.info"}`))
	var badEnv contract.EnvelopeResponse
	if json.Unmarshal(badRaw, &badEnv) != nil || badEnv.Error == nil || badEnv.Error.Code != contract.CodeInvalidEnvelope {
		t.Fatalf("非法 api_version 应返回 invalid_envelope: %s", badRaw)
	}
	unkRaw := disp.Invoke(context.Background(), []byte(`{"method":"no.such.method"}`))
	var unkEnv contract.EnvelopeResponse
	if json.Unmarshal(unkRaw, &unkEnv) != nil || unkEnv.Error == nil || unkEnv.Error.Code != contract.CodeUnknownMethod {
		t.Fatalf("未知方法应返回 unknown_method: %s", unkRaw)
	}
}
