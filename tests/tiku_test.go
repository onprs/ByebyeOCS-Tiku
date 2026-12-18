package tiku_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	tiku "github.com/onprs/ByebyeOCS-Tiku"
	"github.com/onprs/ByebyeOCS-Tiku/tikutest"
)

func samplePNGDataURL(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func sampleWAVDataURL() string {
	header := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	return "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(header)
}

func TestExactCacheChoiceTextAndIdempotency(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{
			Content:          "<answer>WHO</answer>",
			PromptTokens:     80,
			CompletionTokens: 20,
			TotalTokens:      100,
		}
	})
	store := tiku.NewMemoryStore()
	registry := tiku.NewRegistry([]tiku.Model{{
		ID:              "default-text",
		DisplayName:     "默认文字模型",
		Protocol:        tiku.ProtocolOpenAIChat,
		BaseURL:         upstream.BaseURL,
		Model:           "gpt-4o",
		MaxOutputTokens: 1024,
	}}, map[string]string{"default-text": "secret-key"})
	engine, err := tiku.NewEngine(tiku.Options{
		Registry:       registry,
		Client:         upstream.NewClient(t),
		Store:          store,
		DefaultModelID: "default-text",
	})
	if err != nil {
		t.Fatal(err)
	}

	req := tiku.Request{
		RequestID:       "req-choice-001",
		ModelOfferingID: "default-text",
		Mode:            "cache_first",
		CacheScope:      "user",
		CacheScopeKey:   "user-scope-key-001",
		Question: tiku.QuestionInput{
			Title:   "世界卫生组织的英文缩写是？",
			Options: "A. WHO\nB. WTO",
			Type:    "single",
		},
		Budget:      tiku.Budget{MaxOutputTokens: 256},
		CachePolicy: &tiku.CachePolicy{Allow: true, TTLDays: 7},
	}

	resp1, err := engine.Answer(context.Background(), req, "idem-choice-001")
	if err != nil {
		t.Fatalf("首次作答失败: %v", err)
	}
	if resp1.Answer != "WHO" {
		t.Fatalf("choice-text-v2 应保留完整英文选项 WHO，实际得到 %q", resp1.Answer)
	}
	if resp1.Cache.Hit || !resp1.Usage.Complete || resp1.Usage.TotalTokens == nil || *resp1.Usage.TotalTokens != 100 {
		t.Fatalf("首次作答用量或缓存状态异常: %+v", resp1)
	}

	// 同幂等键重放不再次调用上游。
	replay, err := engine.Answer(context.Background(), req, "idem-choice-001")
	if err != nil {
		t.Fatalf("幂等重放失败: %v", err)
	}
	if replay.Answer != "WHO" || upstream.Calls() != 1 {
		t.Fatalf("幂等重放结果或调用次数异常: calls=%d resp=%+v", upstream.Calls(), replay)
	}

	// 不同幂等键、相同题目命中精确缓存且 token 为 0。
	req2 := req
	req2.RequestID = "req-choice-002"
	resp2, err := engine.Answer(context.Background(), req2, "idem-choice-002")
	if err != nil {
		t.Fatalf("缓存命中作答失败: %v", err)
	}
	if !resp2.Cache.Hit || resp2.Cache.EntryID == nil || resp2.Usage.TotalTokens == nil || *resp2.Usage.TotalTokens != 0 {
		t.Fatalf("期望精确缓存命中且 token=0，得到: %+v", resp2)
	}
	if upstream.Calls() != 1 {
		t.Fatalf("缓存命中不应触发上游调用，calls=%d", upstream.Calls())
	}

	// 失效缓存后再次查询应重新调用模型。
	_, invalidated, err := engine.InvalidateCache(context.Background(), *resp2.Cache.EntryID, "", "answer_wrong", "tester")
	if err != nil || !invalidated {
		t.Fatalf("失效缓存失败: invalidated=%v err=%v", invalidated, err)
	}
	req3 := req
	req3.RequestID = "req-choice-003"
	resp3, err := engine.Answer(context.Background(), req3, "idem-choice-003")
	if err != nil {
		t.Fatalf("失效后重新作答失败: %v", err)
	}
	if resp3.Cache.Hit || upstream.Calls() != 2 {
		t.Fatalf("失效后应重新调用模型: hit=%v calls=%d", resp3.Cache.Hit, upstream.Calls())
	}

	// RequestStatus 可读取已完成请求状态。
	status, err := engine.RequestStatus(context.Background(), "idem-choice-001")
	if err != nil || status.State != "completed" || status.Response == nil || status.Response.Answer != "WHO" {
		t.Fatalf("读取幂等状态异常: status=%+v err=%v", status, err)
	}
}

func TestImageCaptionAndAudioTranscriptionFallbackSlots(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		switch req.Model {
		case "vision-model":
			return tikutest.ChatReply{Content: "图中写着 2+2=4", PromptTokens: 30, CompletionTokens: 10, TotalTokens: 40}
		case "audio-model":
			return tikutest.ChatReply{Content: "音频中说答案选 B", PromptTokens: 50, CompletionTokens: 15, TotalTokens: 65}
		default:
			if !strings.Contains(string(req.Messages), "图中写着 2+2=4") || !strings.Contains(string(req.Messages), "音频中说答案选 B") {
				return tikutest.ChatReply{Content: "<answer>MISSING_MEDIA</answer>", PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
			}
			return tikutest.ChatReply{Content: "<answer>B</answer>", PromptTokens: 40, CompletionTokens: 5, TotalTokens: 45}
		}
	})
	registry := tiku.NewRegistry([]tiku.Model{
		{ID: "text-only", DisplayName: "纯文本模型", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "text-model", MaxOutputTokens: 1024},
		{ID: "caption-slot", DisplayName: "图片转述模型", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "vision-model", Vision: true, MaxOutputTokens: 1024},
		{ID: "audio-slot", DisplayName: "音频转写模型", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "audio-model", Audio: true, MaxOutputTokens: 2048},
	}, map[string]string{
		"text-only":    "k1",
		"caption-slot": "k2",
		"audio-slot":   "k3",
	})
	engine, err := tiku.NewEngine(tiku.Options{
		Registry:       registry,
		Client:         upstream.NewClient(t),
		DefaultModelID: "text-only",
		CaptionModelID: "caption-slot",
		AudioModelID:   "audio-slot",
	})
	if err != nil {
		t.Fatal(err)
	}

	audioURL := sampleWAVDataURL()
	imgURL := samplePNGDataURL(t)
	resp, err := engine.Answer(context.Background(), tiku.Request{
		RequestID:       "req-media-001",
		ModelOfferingID: "text-only",
		Mode:            "cache_first",
		CacheScope:      "user",
		CacheScopeKey:   "user-scope-media-001",
		Question: tiku.QuestionInput{
			Title:   "请结合图片和音频选择正确答案",
			Options: "A. 一\nB. 二",
			Type:    "single",
			Images:  []string{imgURL},
			Audios:  []string{audioURL},
		},
		Budget:      tiku.Budget{MaxOutputTokens: 256},
		CachePolicy: &tiku.CachePolicy{Allow: true, TTLDays: 7},
	}, "idem-media-001")
	if err != nil {
		t.Fatalf("多模态转述/转写串联作答失败: %v", err)
	}
	if resp.Answer != "B" {
		t.Fatalf("期望答案 B，得到 %q", resp.Answer)
	}
	if len(resp.Usage.Calls) != 3 || resp.Usage.Calls[0].Slot != "caption" || resp.Usage.Calls[1].Slot != "transcribe" || resp.Usage.Calls[2].Slot != "answer" {
		t.Fatalf("期望 caption + transcribe + answer 三次调用，得到 %+v", resp.Usage.Calls)
	}
	if resp.Usage.TotalTokens == nil || *resp.Usage.TotalTokens != 150 {
		t.Fatalf("期望聚合总 token 为 150，得到 %+v", resp.Usage)
	}

	// 同音频的新题目应复用音频转写缓存，仅触发一次 answer 调用。
	resp2, err := engine.Answer(context.Background(), tiku.Request{
		RequestID:       "req-media-002",
		ModelOfferingID: "text-only",
		Mode:            "cache_first",
		CacheScope:      "user",
		CacheScopeKey:   "user-scope-media-001",
		Question: tiku.QuestionInput{
			Title:   "另一道复用同段音频的听力题",
			Options: "A. 一\nB. 二",
			Type:    "single",
			Images:  []string{imgURL},
			Audios:  []string{audioURL},
		},
		Budget:      tiku.Budget{MaxOutputTokens: 256},
		CachePolicy: &tiku.CachePolicy{Allow: true, TTLDays: 7},
	}, "idem-media-002")
	if err != nil {
		t.Fatalf("复用音频转写缓存作答失败: %v", err)
	}
	if len(resp2.Usage.Calls) != 2 || resp2.Usage.Calls[0].Slot != "caption" || resp2.Usage.Calls[1].Slot != "answer" {
		t.Fatalf("期望命中音频转写缓存跳过 transcribe 槽位，得到 %+v", resp2.Usage.Calls)
	}
}

func TestUsageIncompleteAndCachePolicyDisallowed(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{Content: "<answer>A</answer>", OmitUsage: true}
	})
	registry := tiku.NewRegistry([]tiku.Model{{
		ID: "default-text", DisplayName: "模型", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "gpt-4o", MaxOutputTokens: 512,
	}}, map[string]string{"default-text": "k"})
	engine, err := tiku.NewEngine(tiku.Options{
		Registry:       registry,
		Client:         upstream.NewClient(t),
		DefaultModelID: "default-text",
	})
	if err != nil {
		t.Fatal(err)
	}

	// cache_policy.allow=false 时禁止 cache_first。
	_, err = engine.Answer(context.Background(), tiku.Request{
		RequestID:       "req-policy-001",
		ModelOfferingID: "default-text",
		Mode:            "cache_first",
		CacheScope:      "user",
		CacheScopeKey:   "user-scope-policy-001",
		Question:        tiku.QuestionInput{Title: "测试题", Type: "single"},
		CachePolicy:     &tiku.CachePolicy{Allow: false, TTLDays: 7},
	}, "idem-policy-001")
	if err == nil || tiku.AsError(err).Code != "cache_not_allowed" {
		t.Fatalf("期望 cache_not_allowed 错误，得到 %v", err)
	}

	// 上游缺失 usage 时必须标记 usage_incomplete 且不写入精确缓存。
	resp, err := engine.Answer(context.Background(), tiku.Request{
		RequestID:       "req-incomplete-001",
		ModelOfferingID: "default-text",
		Mode:            "always_llm",
		CacheScope:      "user",
		CacheScopeKey:   "user-scope-policy-001",
		Question:        tiku.QuestionInput{Title: "缺失用量的测试题", Type: "single"},
		CachePolicy:     &tiku.CachePolicy{Allow: true, TTLDays: 7},
	}, "idem-incomplete-001")
	if err != nil {
		t.Fatalf("缺失用量不应直接失败: %v", err)
	}
	if resp.Status != "usage_incomplete" || resp.Usage.Complete {
		t.Fatalf("期望 status=usage_incomplete 且 usage.complete=false，得到 %+v", resp)
	}
}

func TestModelTestsAndSSRFBlockedByDefault(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{Content: "OK", PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}
	})
	registry := tiku.NewRegistry([]tiku.Model{{
		ID: "primary", DisplayName: "主模型", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "gpt-4o", MaxOutputTokens: 512,
	}}, map[string]string{"primary": "key"})
	engine, err := tiku.NewEngine(tiku.Options{
		Registry:       registry,
		Client:         upstream.NewClient(t),
		DefaultModelID: "primary",
	})
	if err != nil {
		t.Fatal(err)
	}

	reach, err := engine.TestModel(context.Background(), "primary", "reachability", false)
	if err != nil || !reach.Reachable || reach.Status != "ok" {
		t.Fatalf("连通性测试失败: res=%+v err=%v", reach, err)
	}
	if _, err := engine.TestModel(context.Background(), "primary", "functional", false); err == nil || tiku.AsError(err).Code != "cost_confirmation_required" {
		t.Fatalf("未确认费用的功能测试应被拒绝: %v", err)
	}
	funcRes, err := engine.TestModel(context.Background(), "primary", "functional", true)
	if err != nil || !funcRes.Functional || funcRes.Usage == nil || !funcRes.Usage.Complete {
		t.Fatalf("功能性测试失败: res=%+v err=%v", funcRes, err)
	}

	// 默认安全客户端拒绝回环地址。
	strictClient, err := tiku.NewClient(tiku.ClientOptions{Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := strictClient.Reachability(context.Background(), tiku.ProtocolOpenAIChat, upstream.BaseURL, "key"); err == nil {
		t.Fatal("默认客户端不应允许访问回环地址")
	} else {
		var clientErr *tiku.ClientError
		if !errors.As(err, &clientErr) {
			t.Fatalf("期望脱敏的 *tiku.ClientError，得到 %T: %v", err, err)
		}
	}
}

func TestRegistryHotReloadCacheIsolationAndDisplayNameStability(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		if req.Model == "model-v2" {
			return tikutest.ChatReply{Content: "<answer>B</answer>", PromptTokens: 20, CompletionTokens: 5, TotalTokens: 25}
		}
		return tikutest.ChatReply{Content: "<answer>A</answer>", PromptTokens: 20, CompletionTokens: 5, TotalTokens: 25}
	})
	registry := tiku.NewRegistry([]tiku.Model{{
		ID: "default-text", DisplayName: "旧名称", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "model-v1", MaxOutputTokens: 512,
	}}, map[string]string{"default-text": "key-v1"})
	engine, err := tiku.NewEngine(tiku.Options{
		Registry:       registry,
		Client:         upstream.NewClient(t),
		DefaultModelID: "default-text",
	})
	if err != nil {
		t.Fatal(err)
	}

	makeReq := func(id string) tiku.Request {
		return tiku.Request{
			RequestID:       id,
			ModelOfferingID: "default-text",
			Mode:            "cache_first",
			CacheScope:      "user",
			CacheScopeKey:   "user-scope-reload-001",
			Question:        tiku.QuestionInput{Title: "热替换测试题", Options: "A. 一\nB. 二", Type: "single"},
			Budget:          tiku.Budget{MaxOutputTokens: 256},
			CachePolicy:     &tiku.CachePolicy{Allow: true, TTLDays: 7},
		}
	}

	resp1, err := engine.Answer(context.Background(), makeReq("req-reload-001"), "idem-reload-001")
	if err != nil || resp1.Answer != "A" || upstream.Calls() != 1 {
		t.Fatalf("首次作答异常: resp=%+v calls=%d err=%v", resp1, upstream.Calls(), err)
	}

	// 仅更改显示名不应使既有精确缓存失效。
	if err := registry.ReplaceWithDefaultSlots([]tiku.Model{{
		ID: "default-text", DisplayName: "新展示名称", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "model-v1", MaxOutputTokens: 512,
	}}, map[string]string{"default-text": "key-v1"}, "default-text", "", ""); err != nil {
		t.Fatal(err)
	}
	resp2, err := engine.Answer(context.Background(), makeReq("req-reload-002"), "idem-reload-002")
	if err != nil || !resp2.Cache.Hit || resp2.Model.DisplayName != "新展示名称" || upstream.Calls() != 1 {
		t.Fatalf("仅改显示名不应失效精确缓存: resp=%+v calls=%d err=%v", resp2, upstream.Calls(), err)
	}

	// 切换底层上游模型后必须隔离缓存并重新调用上游。
	if err := registry.ReplaceWithDefaultSlots([]tiku.Model{{
		ID: "default-text", DisplayName: "新展示名称", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "model-v2", MaxOutputTokens: 512,
	}}, map[string]string{"default-text": "key-v1"}, "default-text", "", ""); err != nil {
		t.Fatal(err)
	}
	resp3, err := engine.Answer(context.Background(), makeReq("req-reload-003"), "idem-reload-003")
	if err != nil || resp3.Cache.Hit || resp3.Answer != "B" || upstream.Calls() != 2 {
		t.Fatalf("更换上游模型后应重新调用: resp=%+v calls=%d err=%v", resp3, upstream.Calls(), err)
	}
}

func TestModelsDisableLegacyIdempotencyConflictAndValidationHelpers(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{Content: "<answer>WHO</answer>", PromptTokens: 15, CompletionTokens: 5, TotalTokens: 20}
	})
	store := tiku.NewMemoryStore()
	registry := tiku.NewRegistry([]tiku.Model{{
		ID: "primary", DisplayName: "主模型", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "gpt-4o", MaxOutputTokens: 512,
	}}, map[string]string{"primary": "key"})
	engine, err := tiku.NewEngine(tiku.Options{
		Registry:       registry,
		Client:         upstream.NewClient(t),
		Store:          store,
		DefaultModelID: "primary",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 停用模型后拒绝作答，恢复后允许作答。
	if err := engine.SetModelDisabled(context.Background(), "primary", true); err != nil {
		t.Fatalf("停用模型失败: %v", err)
	}
	views, err := engine.Models(context.Background())
	if err != nil || len(views) != 1 || views[0].Enabled || views[0].Health != "disabled" {
		t.Fatalf("停用后模型视图异常: views=%+v err=%v", views, err)
	}
	req := tiku.Request{
		RequestID:       "req-disable-001",
		ModelOfferingID: "primary",
		Mode:            "always_llm",
		CacheScope:      "user",
		CacheScopeKey:   "user-scope-disable-001",
		Question:        tiku.QuestionInput{Title: "测试题干", Options: "A. WHO", Type: "single"},
	}
	if _, err := engine.Answer(context.Background(), req, "idem-disable-001"); err == nil || tiku.AsError(err).Code != "model_disabled" {
		t.Fatalf("停用模型应返回 model_disabled，得到 %v", err)
	}
	if err := engine.SetModelDisabled(context.Background(), "primary", false); err != nil {
		t.Fatalf("恢复模型失败: %v", err)
	}
	if _, err := engine.Answer(context.Background(), req, "idem-disable-001"); err != nil {
		t.Fatalf("恢复启用后同一幂等键应可执行: %v", err)
	}

	// 同幂等键配不同请求内容必须返回 idempotency_conflict。
	conflictReq := req
	conflictReq.Question.Title = "被篡改的题干"
	if _, err := engine.Answer(context.Background(), conflictReq, "idem-disable-001"); err == nil || tiku.AsError(err).Code != "idempotency_conflict" {
		t.Fatalf("冲突幂等请求应返回 idempotency_conflict，得到 %v", err)
	}

	// Legacy 入口正常作答并记录调用事实。
	title, ans, err := engine.Legacy(context.Background(), "旧版接口题目", "A. WHO\nB. WTO", "single", nil)
	if err != nil || title != "旧版接口题目" || ans != "WHO" {
		t.Fatalf("Legacy 作答异常: title=%q ans=%q err=%v", title, ans, err)
	}
	if len(store.ModelCalls()) != 2 || len(store.Queries()) != 2 {
		t.Fatalf("内存存储记录数异常: calls=%d queries=%d", len(store.ModelCalls()), len(store.Queries()))
	}

	// 校验连接、目录与规范化等公开辅助函数。
	if !tiku.IsLoopbackHost("localhost") || !tiku.IsLoopbackHost("127.0.0.1") || tiku.IsLoopbackHost("models.example.com") {
		t.Fatal("IsLoopbackHost 判定异常")
	}
	if err := tiku.ValidateBaseURL("http://127.0.0.1:8080/v1", false); err == nil {
		t.Fatal("未允许回环时应拒绝 http 回环地址")
	}
	if err := tiku.ValidateConnection(tiku.ProtocolOllamaChat, "http://localhost:11434", false, true); err != nil {
		t.Fatalf("允许回环时 Ollama 本地连接应有效: %v", err)
	}
	cat, err := tiku.BuiltinCatalog()
	if err != nil || !cat.Lookup("openai", "gpt-4o").Found {
		t.Fatalf("内置模型目录查询失败: err=%v", err)
	}
	prepared, err := tiku.PrepareQuestionWithMedia("<p>听力题</p>", "A. WHO", "single", nil, []string{sampleWAVDataURL()}, tiku.NormalizeLimits{
		MaxImages: tiku.DefaultMaxImages, MaxImageBytes: tiku.DefaultMaxImageBytes, MaxImagePixels: tiku.DefaultMaxImagePixels,
		MaxAudios: tiku.DefaultMaxAudios, MaxAudioBytes: tiku.DefaultMaxAudioBytes,
	})
	if err != nil || prepared.TitleText != "听力题" || len(prepared.Audios) != 1 {
		t.Fatalf("PrepareQuestionWithMedia 异常: prepared=%+v err=%v", prepared, err)
	}
	if got := tiku.ExtractSubmissionAnswer("<answer>WHO</answer>", "", "single"); got != "WHO" {
		t.Fatalf("ExtractSubmissionAnswer 异常: %q", got)
	}
	if key := tiku.CacheKeyWithMedia("primary", tiku.DefaultPromptVersion, tiku.DefaultNormalizationVersion, "user", tiku.ScopeKeyHash("user", "scope-1"), prepared.Title, prepared.Options, prepared.Type, prepared.Images, prepared.Audios); key == "" {
		t.Fatal("CacheKeyWithMedia 返回空键")
	}
}

func TestInvalidateCacheAlsoClearsLinkedAudioTranscription(t *testing.T) {
	transcribeCalls := 0
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		if req.Model == "audio-model" {
			transcribeCalls++
			return tikutest.ChatReply{Content: "音频转写文本", PromptTokens: 30, CompletionTokens: 10, TotalTokens: 40}
		}
		return tikutest.ChatReply{Content: "<answer>A</answer>", PromptTokens: 20, CompletionTokens: 5, TotalTokens: 25}
	})
	registry := tiku.NewRegistry([]tiku.Model{
		{ID: "text-only", DisplayName: "文本模型", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "text-model", MaxOutputTokens: 512},
		{ID: "audio-slot", DisplayName: "音频转写", Protocol: tiku.ProtocolOpenAIChat, BaseURL: upstream.BaseURL, Model: "audio-model", Audio: true, MaxOutputTokens: 1024},
	}, map[string]string{"text-only": "k1", "audio-slot": "k2"})
	engine, err := tiku.NewEngine(tiku.Options{
		Registry:       registry,
		Client:         upstream.NewClient(t),
		DefaultModelID: "text-only",
		AudioModelID:   "audio-slot",
	})
	if err != nil {
		t.Fatal(err)
	}

	audioURL := sampleWAVDataURL()
	req := tiku.Request{
		RequestID:       "req-inv-audio-001",
		ModelOfferingID: "text-only",
		Mode:            "cache_first",
		CacheScope:      "user",
		CacheScopeKey:   "user-scope-inv-audio-001",
		Question:        tiku.QuestionInput{Title: "听力失效测试", Options: "A. 一\nB. 二", Type: "single", Audios: []string{audioURL}},
		CachePolicy:     &tiku.CachePolicy{Allow: true, TTLDays: 7},
	}
	if _, err := engine.Answer(context.Background(), req, "idem-inv-audio-001"); err != nil {
		t.Fatal(err)
	}
	req2 := req
	req2.RequestID = "req-inv-audio-002"
	hitResp, err := engine.Answer(context.Background(), req2, "idem-inv-audio-002")
	if err != nil || !hitResp.Cache.Hit || hitResp.Cache.EntryID == nil {
		t.Fatalf("期望命中精确缓存: resp=%+v err=%v", hitResp, err)
	}
	if _, ok, err := engine.InvalidateCache(context.Background(), *hitResp.Cache.EntryID, "", "wrong_transcript", "tester"); err != nil || !ok {
		t.Fatalf("失效缓存失败: ok=%v err=%v", ok, err)
	}

	// 失效后再次查询应联动重新转写音频，不再复用已失效的转写缓存。
	req3 := req
	req3.RequestID = "req-inv-audio-003"
	if _, err := engine.Answer(context.Background(), req3, "idem-inv-audio-003"); err != nil {
		t.Fatal(err)
	}
	if transcribeCalls != 2 {
		t.Fatalf("缓存失效后应联动重跑音频转写，实际转写次数=%d", transcribeCalls)
	}
}
