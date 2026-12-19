package solver_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/modelclient"
	"github.com/onprs/ByebyeOCS-Tiku/solver"
)

type fakeCaller struct {
	calls []modelclient.Call
	fn    func(modelclient.Call) (modelclient.Result, error)
}

func (f *fakeCaller) Chat(_ context.Context, call modelclient.Call) (modelclient.Result, error) {
	f.calls = append(f.calls, call)
	return f.fn(call)
}

func (f *fakeCaller) DiscoverModels(_ context.Context, _, _, _ string) ([]contract.DiscoveredModel, error) {
	return []contract.DiscoveredModel{{ID: "gpt-4o", DisplayName: "gpt-4o"}}, nil
}

func (f *fakeCaller) Reachability(_ context.Context, _, _, _ string) error {
	return nil
}

func samplePNG(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func sampleWAV() string {
	header := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	return "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(header)
}

func ptr64(v int64) *int64 { return &v }

func TestStatelessSolveAndPrecomputedTranscriptsFlow(t *testing.T) {
	caller := &fakeCaller{
		fn: func(call modelclient.Call) (modelclient.Result, error) {
			switch call.Model {
			case "vision-model":
				return modelclient.Result{
					Content: "图上是 2+2=4",
					Usage:   modelclient.TokenUsage{InputTokens: ptr64(20), OutputTokens: ptr64(10), TotalTokens: ptr64(30), Complete: true},
				}, nil
			case "audio-model":
				return modelclient.Result{
					Content: "听力原话选 B",
					Usage:   modelclient.TokenUsage{InputTokens: ptr64(40), OutputTokens: ptr64(10), TotalTokens: ptr64(50), Complete: true},
				}, nil
			default:
				if !strings.Contains(call.Prompt, "图上是 2+2=4") || !strings.Contains(call.Prompt, "听力原话选 B") {
					t.Errorf("主模型缺少转述或转写上下文: %s", call.Prompt)
				}
				return modelclient.Result{
					Content: "<answer>WHO</answer>",
					Usage:   modelclient.TokenUsage{InputTokens: ptr64(30), OutputTokens: ptr64(10), TotalTokens: ptr64(40), Complete: true},
				}, nil
			}
		},
	}

	s, err := solver.New(solver.Options{Caller: caller})
	if err != nil {
		t.Fatal(err)
	}

	target := contract.ModelSpec{
		ID: "text-main", DisplayName: "主模型", Protocol: contract.ProtocolOpenAIChat,
		BaseURL: "https://models.example.com/v1", APIKey: "k1", Model: "text-model", MaxOutputTokens: 1024,
	}
	capSlot := &contract.ModelSpec{
		ID: "cap-slot", Protocol: contract.ProtocolOpenAIChat, BaseURL: "https://models.example.com/v1",
		APIKey: "k2", Model: "vision-model", Vision: true, MaxOutputTokens: 512,
	}
	audSlot := &contract.ModelSpec{
		ID: "aud-slot", Protocol: contract.ProtocolOpenAIChat, BaseURL: "https://models.example.com/v1",
		APIKey: "k3", Model: "audio-model", Audio: true, MaxOutputTokens: 1024,
	}

	question := contract.QuestionInput{
		Title:   "请结合图片与听力选择答案",
		Options: "A. WTO\nB. WHO",
		Type:    "single",
		Images:  []string{samplePNG(t)},
		Audios:  []string{sampleWAV()},
	}

	// 1. 宿主先计算确定性缓存键与音频转写键
	keys, err := s.ComputeKeys(contract.CacheKeyInput{
		Question:      question,
		Target:        target,
		CaptionSlot:   capSlot,
		AudioSlot:     audSlot,
		CacheScope:    "user",
		CacheScopeKey: "host-user-0001",
		Budget:        contract.Budget{MaxOutputTokens: 256},
		CachePolicy:   &contract.CachePolicy{Allow: true, TTLDays: 7},
	})
	if err != nil {
		t.Fatal(err)
	}
	if keys.ExactCacheKey == "" || len(keys.AudioTranscriptionKeys) != 1 || keys.CacheKeyMode != contract.CacheKeyModeV2 {
		t.Fatalf("缓存键计算异常: %+v", keys)
	}

	// 2. 首次无状态求解：应执行 caption + transcribe + answer，并返回 new_transcripts 与完整 Call JSON 字段
	resp1, err := s.Solve(context.Background(), contract.SolveRequest{
		RequestID:     "req-s1",
		Question:      question,
		Target:        target,
		CaptionSlot:   capSlot,
		AudioSlot:     audSlot,
		CacheScope:    "user",
		CacheScopeKey: "host-user-0001",
		Budget:        contract.Budget{MaxOutputTokens: 256},
		CachePolicy:   &contract.CachePolicy{Allow: true, TTLDays: 7},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp1.Answer != "WHO" || !resp1.Cacheable || len(resp1.NewTranscripts) != 1 || resp1.Usage.TotalTokens == nil || *resp1.Usage.TotalTokens != 120 {
		t.Fatalf("首次无状态求解异常: %+v", resp1)
	}
	if resp1.CacheKeys == nil || resp1.CacheKeys.ExactCacheKey != keys.ExactCacheKey {
		t.Fatalf("Solve 返回的缓存键应与 ComputeKeys 一致")
	}

	// 核验 Call 的 model_id 与 usage_complete 在 JSON 序列化中完整保留。
	rawJSON, err := json.Marshal(resp1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawJSON), `"model_id":"cap-slot"`) || !strings.Contains(string(rawJSON), `"usage_complete":true`) {
		t.Fatalf("Call 关键字段在 JSON 序列化中缺失: %s", rawJSON)
	}

	// 3. 宿主复传入上次缓存的转写文本：应跳过 transcribe 调用，仅调用 caption + answer
	caller.calls = nil
	resp2, err := s.Solve(context.Background(), contract.SolveRequest{
		RequestID:     "req-s2",
		Question:      question,
		Target:        target,
		CaptionSlot:   capSlot,
		AudioSlot:     audSlot,
		CacheScope:    "user",
		CacheScopeKey: "host-user-0001",
		Budget:        contract.Budget{MaxOutputTokens: 256},
		CachePolicy:   &contract.CachePolicy{Allow: true, TTLDays: 7},
		PrecomputedTranscripts: map[string]string{
			resp1.NewTranscripts[0].CacheKey: resp1.NewTranscripts[0].Transcript,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(caller.calls) != 2 || len(resp2.Usage.Calls) != 2 || len(resp2.NewTranscripts) != 0 {
		t.Fatalf("命中宿主预计算转写后应跳过 transcribe 调用: calls=%d resp=%+v", len(caller.calls), resp2)
	}
}

func TestSolverServerStrictRejectsHTTPOnTargetAndFallbackSlots(t *testing.T) {
	s, err := solver.New(solver.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Solve(context.Background(), contract.SolveRequest{
		Question: contract.QuestionInput{Title: "测试题", Type: "single"},
		Target: contract.ModelSpec{
			ID: "t1", Protocol: contract.ProtocolOpenAIChat, BaseURL: "http://models.example.com/v1", APIKey: "k", Model: "gpt-4o",
		},
	})
	if err == nil || contract.AsError(err).Code != contract.CodeInvalidBaseURL {
		t.Fatalf("server_strict Solver.Solve 应拒绝目标明文 http://，得到 %v", err)
	}

	_, err = s.Solve(context.Background(), contract.SolveRequest{
		Question: contract.QuestionInput{Title: "带图测试", Type: "single", Images: []string{samplePNG(t)}},
		Target: contract.ModelSpec{
			ID: "t1", Protocol: contract.ProtocolOpenAIChat, BaseURL: "https://models.example.com/v1", APIKey: "k", Model: "gpt-4o",
		},
		CaptionSlot: &contract.ModelSpec{
			ID: "c1", Protocol: contract.ProtocolOpenAIChat, BaseURL: "http://models.example.com/v1", APIKey: "k", Model: "gpt-4o-vl", Vision: true,
		},
	})
	if err == nil || contract.AsError(err).Code != contract.CodeInvalidBaseURL {
		t.Fatalf("server_strict Solver.Solve 应拒绝 CaptionSlot 明文 http://，得到 %v", err)
	}
}

func TestSolverEndpointTestDiscoverAndCatalogAPIs(t *testing.T) {
	caller := &fakeCaller{
		fn: func(call modelclient.Call) (modelclient.Result, error) {
			return modelclient.Result{
				Content: "OK",
				Usage:   modelclient.TokenUsage{InputTokens: ptr64(5), OutputTokens: ptr64(1), TotalTokens: ptr64(6), Complete: true},
			}, nil
		},
	}
	s, err := solver.New(solver.Options{Caller: caller})
	if err != nil {
		t.Fatal(err)
	}

	// 未确认费用拒绝功能测试
	if _, err := s.TestEndpoint(context.Background(), contract.EndpointTestRequest{
		Target: contract.ModelSpec{Protocol: contract.ProtocolOpenAIChat, BaseURL: "https://models.example.com/v1", APIKey: "k", Model: "gpt-4o"},
		Kind:   "functional", ConfirmCost: false,
	}); err == nil || contract.AsError(err).Code != contract.CodeCostConfirmationRequired {
		t.Fatalf("未确认费用应返回 cost_confirmation_required，得到 %v", err)
	}
	// 确认费用执行功能测试
	tr, err := s.TestEndpoint(context.Background(), contract.EndpointTestRequest{
		Target: contract.ModelSpec{Protocol: contract.ProtocolOpenAIChat, BaseURL: "https://models.example.com/v1", APIKey: "k", Model: "gpt-4o"},
		Kind:   "functional", ConfirmCost: true,
	})
	if err != nil || !tr.Functional || tr.Usage == nil || !tr.Usage.Complete {
		t.Fatalf("功能测试失败: tr=%+v err=%v", tr, err)
	}
	// 连通性测试与目录补全
	reach, err := s.TestEndpoint(context.Background(), contract.EndpointTestRequest{
		Target: contract.ModelSpec{Protocol: contract.ProtocolOpenAIChat, BaseURL: "https://models.example.com/v1", APIKey: "k", Model: "gpt-4o"},
		Kind:   "reachability",
	})
	if err != nil || !reach.Reachable {
		t.Fatalf("连通测试失败: reach=%+v err=%v", reach, err)
	}
	discovered, err := s.DiscoverModels(context.Background(), contract.EndpointSpec{
		Protocol: contract.ProtocolOpenAIChat, BaseURL: "https://models.example.com/v1", APIKey: "k",
	}, "openai")
	if err != nil || len(discovered) != 1 || !discovered[0].MetadataMatched {
		t.Fatalf("目录发现并补全异常: %+v err=%v", discovered, err)
	}
	vendors, err := s.CatalogVendors()
	if err != nil || len(vendors) == 0 {
		t.Fatalf("CatalogVendors 异常: err=%v", err)
	}
	entries, err := s.CatalogVendorModels("openai")
	if err != nil || len(entries) == 0 {
		t.Fatalf("CatalogVendorModels 异常: err=%v", err)
	}
	match, err := s.LookupCatalog("openai", "gpt-4o")
	if err != nil || !match.Found {
		t.Fatalf("LookupCatalog 异常: %+v err=%v", match, err)
	}
}
