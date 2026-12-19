package tiku_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tiku "github.com/onprs/ByebyeOCS-Tiku"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/media"
	"github.com/onprs/ByebyeOCS-Tiku/internal/normalize"
	"github.com/onprs/ByebyeOCS-Tiku/tikutest"
)

func TestConformanceVectorsV1(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "spec", "v1", "vectors", "conformance_v1.json"))
	if err != nil {
		t.Fatalf("读取黄金测试向量失败: %v", err)
	}
	var vectors struct {
		CanonicalTextCases []struct {
			Input    string `json:"input"`
			Expected string `json:"expected"`
		} `json:"canonical_text_cases"`
		CanonicalOptionsCases []struct {
			Input    string `json:"input"`
			Expected string `json:"expected"`
		} `json:"canonical_options_cases"`
		AnswerExtractCases []struct {
			Content   string `json:"content"`
			Reasoning string `json:"reasoning"`
			Type      string `json:"type"`
			Legacy    bool   `json:"legacy"`
			Expected  string `json:"expected"`
		} `json:"answer_extract_cases"`
		CacheKeyV2Cases []struct {
			Name     string                 `json:"name"`
			Input    contract.CacheKeyInput `json:"input"`
			Expected struct {
				ScopeKeyHash           string                           `json:"scope_key_hash"`
				ImagesDigest           string                           `json:"images_digest"`
				AudiosDigest           string                           `json:"audios_digest"`
				ConfigDigest           string                           `json:"config_digest"`
				BaseCacheKey           string                           `json:"base_cache_key"`
				ExactCacheKey          string                           `json:"exact_cache_key"`
				AudioTranscriptionKeys []contract.AudioTranscriptionKey `json:"audio_transcription_keys"`
			} `json:"expected"`
		} `json:"cache_key_v2_cases"`
		CacheKeyV1CompatCases []struct {
			Name     string                 `json:"name"`
			Input    contract.CacheKeyInput `json:"input"`
			Expected struct {
				ConfigDigest  string `json:"config_digest"`
				BaseCacheKey  string `json:"base_cache_key"`
				ExactCacheKey string `json:"exact_cache_key"`
			} `json:"expected"`
		} `json:"cache_key_v1_compat_cases"`
		RequestFingerprintCases []struct {
			Name           string                `json:"name"`
			Mode           contract.CacheKeyMode `json:"mode"`
			IdempotencyKey string                `json:"idempotency_key"`
			Request        contract.Request      `json:"request"`
			Expected       string                `json:"expected"`
		} `json:"request_fingerprint_cases"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("解析黄金测试向量失败: %v", err)
	}

	s, err := tiku.NewSolver(tiku.SolverOptions{})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range vectors.CanonicalTextCases {
		if got := tiku.CanonicalText(tc.Input); got != tc.Expected {
			t.Errorf("CanonicalText(%q)=%q，期望 %q", tc.Input, got, tc.Expected)
		}
	}
	for _, tc := range vectors.CanonicalOptionsCases {
		if got := tiku.CanonicalOptions(tc.Input); got != tc.Expected {
			t.Errorf("CanonicalOptions(%q)=%q，期望 %q", tc.Input, got, tc.Expected)
		}
	}
	for _, tc := range vectors.AnswerExtractCases {
		if got := s.ExtractAnswer(tc.Content, tc.Reasoning, tc.Type, tc.Legacy); got != tc.Expected {
			t.Errorf("ExtractAnswer(%q,%q,legacy=%v)=%q，期望 %q", tc.Content, tc.Type, tc.Legacy, got, tc.Expected)
		}
	}
	for _, tc := range vectors.CacheKeyV2Cases {
		t.Run(tc.Name, func(t *testing.T) {
			keys, err := s.ComputeKeys(tc.Input)
			if err != nil {
				t.Fatalf("ComputeKeys 失败: %v", err)
			}
			if keys.ScopeKeyHash != tc.Expected.ScopeKeyHash {
				t.Errorf("ScopeKeyHash=%s，期望 %s", keys.ScopeKeyHash, tc.Expected.ScopeKeyHash)
			}
			if keys.Prepared.ImagesDigest != tc.Expected.ImagesDigest {
				t.Errorf("ImagesDigest=%s，期望 %s", keys.Prepared.ImagesDigest, tc.Expected.ImagesDigest)
			}
			if keys.Prepared.AudiosDigest != tc.Expected.AudiosDigest {
				t.Errorf("AudiosDigest=%s，期望 %s", keys.Prepared.AudiosDigest, tc.Expected.AudiosDigest)
			}
			if keys.ConfigDigest != tc.Expected.ConfigDigest {
				t.Errorf("ConfigDigest=%s，期望 %s", keys.ConfigDigest, tc.Expected.ConfigDigest)
			}
			if keys.BaseCacheKey != tc.Expected.BaseCacheKey {
				t.Errorf("BaseCacheKey=%s，期望 %s", keys.BaseCacheKey, tc.Expected.BaseCacheKey)
			}
			if keys.ExactCacheKey != tc.Expected.ExactCacheKey {
				t.Errorf("ExactCacheKey=%s，期望 %s", keys.ExactCacheKey, tc.Expected.ExactCacheKey)
			}
			if len(keys.AudioTranscriptionKeys) != len(tc.Expected.AudioTranscriptionKeys) {
				t.Fatalf("AudioTranscriptionKeys 长度=%d，期望 %d", len(keys.AudioTranscriptionKeys), len(tc.Expected.AudioTranscriptionKeys))
			}
			for i, want := range tc.Expected.AudioTranscriptionKeys {
				got := keys.AudioTranscriptionKeys[i]
				if got != want {
					t.Errorf("AudioTranscriptionKeys[%d]=%+v，期望 %+v", i, got, want)
				}
			}
		})
	}
	for _, tc := range vectors.CacheKeyV1CompatCases {
		t.Run(tc.Name, func(t *testing.T) {
			keys, err := s.ComputeKeys(tc.Input)
			if err != nil {
				t.Fatalf("v1 ComputeKeys 失败: %v", err)
			}
			if keys.ConfigDigest != tc.Expected.ConfigDigest || keys.BaseCacheKey != tc.Expected.BaseCacheKey || keys.ExactCacheKey != tc.Expected.ExactCacheKey {
				t.Fatalf("v1 兼容缓存键不匹配: got=(%s,%s,%s) want=(%s,%s,%s)",
					keys.ConfigDigest, keys.BaseCacheKey, keys.ExactCacheKey,
					tc.Expected.ConfigDigest, tc.Expected.BaseCacheKey, tc.Expected.ExactCacheKey)
			}
		})
	}
	for _, tc := range vectors.RequestFingerprintCases {
		t.Run(tc.Name, func(t *testing.T) {
			got := normalize.RequestFingerprint(tc.Mode, tc.IdempotencyKey, tc.Request)
			if got != tc.Expected {
				t.Fatalf("RequestFingerprint(%s) = %s，期望 %s", tc.Mode, got, tc.Expected)
			}
		})
	}
}

func TestEngineModularSubStoresAndInflightImmediateWakeup(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return tikutest.ChatReply{Content: "<answer>WHO</answer>", PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
	})

	reg := tiku.NewRegistry([]tiku.Model{{
		ID: "primary", DisplayName: "主模型", Protocol: tiku.ProtocolOpenAIChat,
		BaseURL: upstream.BaseURL, Model: "gpt-4o", MaxOutputTokens: 512,
	}}, map[string]string{"primary": "k"})

	// 仅注入 Idempotency + AnswerCache，不注入 ModelToggles 与 FactSink，验证单一事实源与按需组合。
	mem := tiku.NewMemoryStore()
	eng, err := tiku.NewEngine(tiku.Options{
		ModelProvider:  reg,
		Caller:         upstream.NewClient(t),
		Idempotency:    mem,
		AnswerCache:    mem,
		DefaultModelID: "primary",
	})
	if err != nil {
		t.Fatal(err)
	}

	req := tiku.Request{
		RequestID:       "req-inflight-001",
		ModelOfferingID: "primary",
		Mode:            "cache_first",
		CacheScope:      "user",
		CacheScopeKey:   "user-inflight-001",
		Question:        tiku.QuestionInput{Title: "并发幂等即时唤醒", Options: "A. WHO", Type: "single"},
		CachePolicy:     &tiku.CachePolicy{Allow: true, TTLDays: 7},
	}

	var wg sync.WaitGroup
	wg.Add(2)
	var r1, r2 *tiku.Response
	var e1, e2 error
	go func() {
		defer wg.Done()
		r1, e1 = eng.Answer(context.Background(), req, "idem-inflight-001")
	}()
	<-started
	var replayElapsed time.Duration
	go func() {
		defer wg.Done()
		time.Sleep(15 * time.Millisecond)
		close(release)
		waitStart := time.Now()
		r2, e2 = eng.Answer(context.Background(), req, "idem-inflight-001")
		replayElapsed = time.Since(waitStart)
	}()
	wg.Wait()
	if e1 != nil || e2 != nil || r1 == nil || r2 == nil || r1.Answer != "WHO" || r2.Answer != "WHO" {
		t.Fatalf("并发幂等执行失败: r1=%+v e1=%v r2=%+v e2=%v", r1, e1, r2, e2)
	}
	if upstream.Calls() != 1 {
		t.Fatalf("并发幂等不应重复调用上游: calls=%d", upstream.Calls())
	}
	if replayElapsed > 150*time.Millisecond {
		t.Fatalf("进程内 inflight 即时唤醒耗时过长（疑似退化为轮询）: %v", replayElapsed)
	}

	// 未配置 FactSink 时不应写入内存事实列表；未配置 ModelToggles 时 SetModelDisabled 返回结构化错误。
	if len(mem.ModelCalls()) != 0 {
		t.Fatalf("未注入 FactSink 时不应记录调用事实，实际 %d", len(mem.ModelCalls()))
	}
	if err := eng.SetModelDisabled(context.Background(), "primary", true); err == nil || tiku.AsError(err).Code != contract.CodeInvalidRequest {
		t.Fatalf("未注入 ModelToggles 时 SetModelDisabled 应返回 invalid_request，得到 %v", err)
	}
}

func TestCacheKeyV1CompatibilitySwitch(t *testing.T) {
	s, err := tiku.NewSolver(tiku.SolverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	input := contract.CacheKeyInput{
		Question: contract.QuestionInput{Title: "兼容模式测试", Options: "A. 一", Type: "single"},
		Target: contract.ModelSpec{
			ID: "m1", Protocol: contract.ProtocolOpenAIChat, BaseURL: "https://models.example.com/v1",
			APIKey: "k", Model: "gpt-4o", MaxOutputTokens: 512,
		},
		CacheScope:    "user",
		CacheScopeKey: "scope-compat-001",
		CachePolicy:   &contract.CachePolicy{Allow: true, TTLDays: 7},
	}
	input.CacheKeyMode = tiku.CacheKeyModeV2
	k2, err := s.ComputeKeys(input)
	if err != nil {
		t.Fatal(err)
	}
	input.CacheKeyMode = tiku.CacheKeyModeV1
	k1, err := s.ComputeKeys(input)
	if err != nil {
		t.Fatal(err)
	}
	if k1.BaseCacheKey != k2.BaseCacheKey {
		t.Fatal("v1 与 v2 的基础题目缓存键应保持一致")
	}
	if k1.ExactCacheKey == k2.ExactCacheKey || k1.ConfigDigest == k2.ConfigDigest {
		t.Fatal("v1 与 v2 的配置摘要与最终精确键应明确隔离")
	}
}

type countingImageProcessor struct {
	calls atomic.Int32
}

func (c *countingImageProcessor) ProcessImage(raw []byte, limits media.InlineImageLimits) (media.DecodedImage, error) {
	c.calls.Add(1)
	return media.DefaultImageProcessor{}.ProcessImage(raw, limits)
}

func TestEngineDecodesMediaOncePerAnswerAndSyncsInjectedSolverVersion(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{Content: "<answer>WHO</answer>", PromptTokens: 15, CompletionTokens: 5, TotalTokens: 20}
	})
	proc := &countingImageProcessor{}
	customSolver, err := tiku.NewSolver(tiku.SolverOptions{
		Caller:               upstream.NewClient(t),
		PromptVersion:        "custom-p9",
		NormalizationVersion: "custom-n9",
		ImageProcessor:       proc,
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := tiku.NewRegistry([]tiku.Model{{
		ID: "vision-main", DisplayName: "视觉模型", Protocol: tiku.ProtocolOpenAIChat,
		BaseURL: upstream.BaseURL, Model: "gpt-4o", Vision: true, MaxOutputTokens: 512,
	}}, map[string]string{"vision-main": "k"})
	eng, err := tiku.NewEngine(tiku.Options{
		ModelProvider:  reg,
		Solver:         customSolver,
		DefaultModelID: "vision-main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if eng.EffectiveNormalizationVersion() != "custom-n9/choice-text-v2" {
		t.Fatalf("注入自定义 Solver 后版本应同步，得到 %q", eng.EffectiveNormalizationVersion())
	}

	req := tiku.Request{
		RequestID:       "req-once-001",
		ModelOfferingID: "vision-main",
		Mode:            "cache_first",
		CacheScope:      "user",
		CacheScopeKey:   "user-once-0001",
		Question: tiku.QuestionInput{
			Title:   "单次解码验证",
			Options: "A. WHO",
			Type:    "single",
			Images:  []string{samplePNGDataURL(t)},
		},
		CachePolicy: &tiku.CachePolicy{Allow: true, TTLDays: 7},
	}

	// 1. 首次作答（缓存未命中）：整条链路仅解码图片 1 次
	if _, err := eng.Answer(context.Background(), req, "idem-once-001"); err != nil {
		t.Fatal(err)
	}
	if got := proc.calls.Load(); got != 1 {
		t.Fatalf("缓存未命中单次 Answer 应只解码图片 1 次，实际 %d 次", got)
	}

	// 2. 第二次作答（精确缓存命中）：仅解码图片 1 次
	req2 := req
	req2.RequestID = "req-once-002"
	resp2, err := eng.Answer(context.Background(), req2, "idem-once-002")
	if err != nil || !resp2.Cache.Hit {
		t.Fatalf("第二次作答应命中缓存: resp=%+v err=%v", resp2, err)
	}
	if got := proc.calls.Load(); got != 2 {
		t.Fatalf("缓存命中单次 Answer 应只额外解码图片 1 次（累计 2 次），实际 %d 次", got)
	}
}
