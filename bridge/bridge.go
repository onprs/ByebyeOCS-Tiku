// Package bridge 提供跨语言统一的 JSON-Envelope 命令调度总线与协作式 CallID 取消管理。
//
// C-ABI 原生库、移动端 gomobile Facade、HTTP/Unix Socket/stdio Sidecar 与 WASM 入口
// 均复用本包的 Dispatcher，保证全平台与全编程体系下的请求、响应、错误码与取消语义完全一致。
package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/answer"
	"github.com/onprs/ByebyeOCS-Tiku/internal/modelclient"
	"github.com/onprs/ByebyeOCS-Tiku/internal/models"
	"github.com/onprs/ByebyeOCS-Tiku/solver"
)

// BuildVersion 由发布构建脚本通过 -ldflags 注入，开发态默认为 "dev"。
var BuildVersion = "dev"

// Dispatcher 统一调度 JSON-Envelope 方法并管理在途请求的取消生命周期。
type Dispatcher struct {
	solver        *solver.Solver
	engine        *answer.Service
	registry      *models.Registry
	engineEnabled bool

	rootCtx    context.Context
	rootCancel context.CancelFunc
	closed     atomic.Bool
	callsMu    sync.Mutex
	calls      map[string]context.CancelFunc
}

// New 根据可序列化的 RuntimeConfig 创建调度总线实例。
func New(cfg contract.RuntimeConfig) (*Dispatcher, error) {
	return NewWithDependencies(cfg, nil, nil)
}

// NewWithDependencies 创建调度总线实例并允许注入自定义 Caller 与 Store（便于嵌入与测试）。
func NewWithDependencies(cfg contract.RuntimeConfig, caller modelclient.Caller, store answer.Store) (*Dispatcher, error) {
	clientOpts := modelclient.Options{
		NetworkPolicy:    cfg.Client.NetworkPolicy,
		AllowLoopback:    cfg.Client.AllowLoopback,
		AllowFakeIP:      cfg.Client.AllowFakeIP,
		CAFile:           cfg.Client.CAFile,
		CAPEM:            cfg.Client.CAPEM,
		TimeoutMS:        cfg.Client.TimeoutMS,
		MaxResponseBytes: cfg.Client.MaxResponseBytes,
	}
	slv, err := solver.New(solver.Options{
		Caller:               caller,
		ClientOptions:        clientOpts,
		Limits:               cfg.Limits,
		DefaultCacheTTLDays:  cfg.Cache.TTLDays,
		MaxCacheTTLDays:      cfg.Cache.MaxTTLDays,
		PromptVersion:        cfg.PromptVersion,
		NormalizationVersion: cfg.NormalizationVersion,
		CacheKeyMode:         cfg.CacheKeyMode,
		AllowLocalFileMedia:  cfg.Client.AllowLocalFileMedia,
	})
	if err != nil {
		return nil, err
	}

	rootCtx, rootCancel := context.WithCancel(context.Background())
	d := &Dispatcher{
		solver:        slv,
		engineEnabled: cfg.EnableEngine,
		rootCtx:       rootCtx,
		rootCancel:    rootCancel,
		calls:         make(map[string]context.CancelFunc),
	}

	if cfg.EnableEngine {
		items, keys := splitModelSpecs(cfg.Models)
		reg := models.New(items, keys)
		if cfg.DefaultModelID != "" || cfg.CaptionModelID != "" || cfg.AudioModelID != "" {
			reg.SetDefaultSlots(cfg.DefaultModelID, cfg.CaptionModelID, cfg.AudioModelID)
		}
		eng, err := answer.New(answer.Options{
			Registry: reg,
			Solver:   slv,
			Store:    store,
			Limits: answer.Limits{
				MaxImages:       cfg.Limits.MaxImages,
				MaxImageBytes:   cfg.Limits.MaxImageBytes,
				MaxImagePixels:  cfg.Limits.MaxImagePixels,
				MaxAudios:       cfg.Limits.MaxAudios,
				MaxAudioBytes:   cfg.Limits.MaxAudioBytes,
				MaxOutputTokens: cfg.Limits.MaxOutputTokens,
				Concurrency:     cfg.Limits.Concurrency,
				TimeoutMS:       cfg.Limits.TimeoutMS,
			},
			Cache: answer.CacheOptions{
				TTLDays:       cfg.Cache.TTLDays,
				MaxTTLDays:    cfg.Cache.MaxTTLDays,
				SharedEnabled: cfg.Cache.SharedEnabled,
			},
			PromptVersion:        cfg.PromptVersion,
			NormalizationVersion: cfg.NormalizationVersion,
			CacheKeyMode:         cfg.CacheKeyMode,
			AllowLocalFileMedia:  cfg.Client.AllowLocalFileMedia,
		})
		if err != nil {
			return nil, err
		}
		d.registry = reg
		d.engine = eng
	}
	return d, nil
}

// Solver 返回底层 L1 无状态求解器。
func (d *Dispatcher) Solver() *solver.Solver {
	return d.solver
}

// Engine 返回可选的 L2 有状态编排引擎（未启用时为 nil）。
func (d *Dispatcher) Engine() *answer.Service {
	return d.engine
}

// Cancel 立即取消指定 call_id 对应的在途调用；若找到并触发取消返回 true。
func (d *Dispatcher) Cancel(callID string) bool {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return false
	}
	d.callsMu.Lock()
	cancel, ok := d.calls[callID]
	d.callsMu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
}

// Close 标记总线关闭并立即取消当前全部在途调用（含未携带 call_id 的请求）。
func (d *Dispatcher) Close() {
	if !d.closed.CompareAndSwap(false, true) {
		return
	}
	if d.rootCancel != nil {
		d.rootCancel()
	}
	d.callsMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(d.calls))
	for _, fn := range d.calls {
		cancels = append(cancels, fn)
	}
	d.calls = make(map[string]context.CancelFunc)
	d.callsMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// Invoke 解析 JSON-Envelope 请求、路由执行并返回始终合法的 JSON-Envelope 响应字节。
func (d *Dispatcher) Invoke(ctx context.Context, reqJSON []byte) []byte {
	start := time.Now()
	resp := d.invokeEnvelope(ctx, reqJSON, start)
	out, err := json.Marshal(resp)
	if err != nil {
		fallback := contract.EnvelopeResponse{
			APIVersion: contract.APIVersion,
			CallID:     resp.CallID,
			OK:         false,
			Error:      contract.NewError(contract.CodeInternalError, "响应序列化失败", http.StatusInternalServerError, false),
			Meta:       contract.EnvelopeMeta{LatencyMS: max(int64(0), time.Since(start).Milliseconds())},
		}
		out, _ = json.Marshal(fallback)
	}
	return out
}

// InvokeEnvelope 解析并执行一次信封请求，返回结构化 EnvelopeResponse（供 HTTP/Go 层直接读取状态码）。
func (d *Dispatcher) InvokeEnvelope(ctx context.Context, reqJSON []byte) contract.EnvelopeResponse {
	return d.invokeEnvelope(ctx, reqJSON, time.Now())
}

// CallMethod 以方法名和原始 JSON 载荷直接调度（供 REST 映射复用统一语义）。
func (d *Dispatcher) CallMethod(ctx context.Context, callID, method string, timeoutMS int64, payload json.RawMessage) contract.EnvelopeResponse {
	start := time.Now()
	return d.dispatch(ctx, contract.EnvelopeRequest{
		APIVersion: contract.APIVersion,
		CallID:     callID,
		Method:     method,
		TimeoutMS:  timeoutMS,
		Payload:    payload,
	}, start)
}

func (d *Dispatcher) invokeEnvelope(ctx context.Context, reqJSON []byte, start time.Time) (resp contract.EnvelopeResponse) {
	defer func() {
		if recovered := recover(); recovered != nil {
			resp = errorEnvelope(resp.CallID, contract.NewError(contract.CodeInternalError, "调度执行发生内部异常", http.StatusInternalServerError, false), start)
		}
	}()

	trimmed := bytes.TrimSpace(reqJSON)
	if len(trimmed) == 0 {
		return errorEnvelope("", contract.NewError(contract.CodeInvalidEnvelope, "请求信封不能为空", http.StatusBadRequest, false), start)
	}
	var env contract.EnvelopeRequest
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return errorEnvelope("", contract.NewError(contract.CodeInvalidEnvelope, "请求信封 JSON 格式无效", http.StatusBadRequest, false), start)
	}
	return d.dispatch(ctx, env, start)
}

func (d *Dispatcher) dispatch(ctx context.Context, env contract.EnvelopeRequest, start time.Time) (resp contract.EnvelopeResponse) {
	callID := strings.TrimSpace(env.CallID)
	defer func() {
		if recovered := recover(); recovered != nil {
			resp = errorEnvelope(callID, contract.NewError(contract.CodeInternalError, "调度执行发生内部异常", http.StatusInternalServerError, false), start)
		}
	}()

	version := strings.TrimSpace(env.APIVersion)
	if version != "" && version != contract.APIVersion {
		return errorEnvelope(callID, contract.NewError(contract.CodeInvalidEnvelope, "不支持的 api_version", http.StatusBadRequest, false).
			WithDetails(map[string]any{"api_version": version, "supported": contract.APIVersion}), start)
	}
	method := strings.TrimSpace(env.Method)
	if method == "" {
		return errorEnvelope(callID, contract.NewError(contract.CodeInvalidEnvelope, "缺少 method 字段", http.StatusBadRequest, false), start)
	}

	if method == "bridge.cancel" {
		var p struct {
			CallID string `json:"call_id"`
		}
		if err := decodePayload(env.Payload, &p); err != nil || strings.TrimSpace(p.CallID) == "" {
			return errorEnvelope(callID, contract.NewError(contract.CodeInvalidRequest, "缺少待取消的 call_id", http.StatusBadRequest, false), start)
		}
		canceled := d.Cancel(p.CallID)
		return okEnvelope(callID, map[string]any{"call_id": p.CallID, "canceled": canceled}, start)
	}

	if d.closed.Load() {
		return errorEnvelope(callID, contract.NewError(contract.CodeRequestCancelled, "运行时已关闭", 499, false), start)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	var (
		callCtx context.Context
		cancel  context.CancelFunc
	)
	if env.TimeoutMS > 0 {
		callCtx, cancel = context.WithTimeout(ctx, time.Duration(env.TimeoutMS)*time.Millisecond)
	} else {
		callCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	if d.rootCtx != nil {
		stopLink := context.AfterFunc(d.rootCtx, cancel)
		defer stopLink()
	}

	if callID != "" {
		if err := d.registerCall(callID, cancel); err != nil {
			return errorEnvelope(callID, err, start)
		}
		defer d.unregisterCall(callID)
	}

	data, err := d.route(callCtx, method, env.Payload)
	if err != nil {
		return errorEnvelope(callID, contract.AsError(err), start)
	}
	return okEnvelope(callID, data, start)
}

func (d *Dispatcher) registerCall(callID string, cancel context.CancelFunc) *contract.Error {
	d.callsMu.Lock()
	defer d.callsMu.Unlock()
	if d.closed.Load() {
		return contract.NewError(contract.CodeRequestCancelled, "运行时已关闭", 499, false)
	}
	if _, exists := d.calls[callID]; exists {
		return contract.NewError(contract.CodeInvalidEnvelope, "重复的在途 call_id", http.StatusBadRequest, false).
			WithDetails(map[string]any{"call_id": callID})
	}
	d.calls[callID] = cancel
	return nil
}

func (d *Dispatcher) unregisterCall(callID string) {
	d.callsMu.Lock()
	delete(d.calls, callID)
	d.callsMu.Unlock()
}

func (d *Dispatcher) route(ctx context.Context, method string, payload json.RawMessage) (any, error) {
	switch method {
	case "meta.info":
		info := d.solver.MetaInfo(d.engineEnabled)
		info.CoreVersion = BuildVersion
		return info, nil

	case "question.prepare":
		var req contract.QuestionInput
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return d.solver.Prepare(req)

	case "question.cache_keys":
		var req contract.CacheKeyInput
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return d.solver.ComputeKeys(req)

	case "answer.extract":
		var req struct {
			Content   string `json:"content"`
			Reasoning string `json:"reasoning,omitempty"`
			Type      string `json:"type"`
			Legacy    bool   `json:"legacy,omitempty"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return map[string]string{
			"answer": d.solver.ExtractAnswer(req.Content, req.Reasoning, req.Type, req.Legacy),
		}, nil

	case "solver.solve":
		var req contract.SolveRequest
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		res, err := d.solver.Solve(ctx, req)
		if err != nil {
			structured := contract.AsError(err)
			if res != nil && (len(res.Usage.Calls) > 0 || len(res.NewTranscripts) > 0) {
				details := map[string]any{}
				for k, v := range structured.Details {
					details[k] = v
				}
				if len(res.Usage.Calls) > 0 {
					details["partial_calls"] = res.Usage.Calls
				}
				if len(res.NewTranscripts) > 0 {
					details["new_transcripts"] = res.NewTranscripts
				}
				structured = structured.WithDetails(details)
			}
			return nil, structured
		}
		return res, nil

	case "upstream.check_reachability":
		var req contract.EndpointSpec
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		if err := d.solver.CheckReachability(ctx, req); err != nil {
			return nil, err
		}
		return map[string]any{"reachable": true}, nil

	case "upstream.discover_models":
		var req struct {
			Protocol     string `json:"protocol"`
			BaseURL      string `json:"base_url"`
			APIKey       string `json:"api_key,omitempty"`
			Vendor       string `json:"vendor,omitempty"`
			EnrichVendor string `json:"enrich_vendor,omitempty"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		items, err := d.solver.DiscoverModels(ctx, contract.EndpointSpec{
			Protocol: req.Protocol, BaseURL: req.BaseURL, APIKey: req.APIKey, Vendor: req.Vendor,
		}, req.EnrichVendor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"models": items}, nil

	case "upstream.test_endpoint":
		var req contract.EndpointTestRequest
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return d.solver.TestEndpoint(ctx, req)

	case "catalog.info":
		return d.solver.MetaInfo(d.engineEnabled).Catalog, nil

	case "catalog.lookup":
		var req struct {
			Vendor string `json:"vendor,omitempty"`
			Model  string `json:"model"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return d.solver.LookupCatalog(req.Vendor, req.Model)

	case "catalog.vendors":
		vendors, err := d.solver.CatalogVendors()
		if err != nil {
			return nil, err
		}
		return map[string]any{"vendors": vendors}, nil

	case "catalog.vendor_models":
		var req struct {
			Vendor string `json:"vendor"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		items, err := d.solver.CatalogVendorModels(req.Vendor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"models": items}, nil

	case "catalog.enrich":
		var req struct {
			Vendor string                     `json:"vendor,omitempty"`
			Models []contract.DiscoveredModel `json:"models"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return map[string]any{"models": solver.EnrichDiscoveredModels(req.Models, req.Vendor)}, nil

	case "engine.answer":
		if err := d.requireEngine(); err != nil {
			return nil, err
		}
		var req struct {
			IdempotencyKey string           `json:"idempotency_key"`
			Request        contract.Request `json:"request"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return d.engine.Answer(ctx, req.Request, req.IdempotencyKey)

	case "engine.request_status":
		if err := d.requireEngine(); err != nil {
			return nil, err
		}
		var req struct {
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return d.engine.RequestStatus(ctx, req.IdempotencyKey)

	case "engine.invalidate_cache":
		if err := d.requireEngine(); err != nil {
			return nil, err
		}
		var req struct {
			EntryID  string `json:"entry_id,omitempty"`
			CacheKey string `json:"cache_key,omitempty"`
			Reason   string `json:"reason,omitempty"`
			Actor    string `json:"actor,omitempty"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		id, ok, err := d.engine.InvalidateCache(ctx, req.EntryID, req.CacheKey, req.Reason, req.Actor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"entry_id": id, "invalidated": ok}, nil

	case "engine.replace_registry":
		if err := d.requireEngine(); err != nil {
			return nil, err
		}
		var req struct {
			Models         []contract.ModelSpec `json:"models"`
			DefaultModelID string               `json:"default_model_id,omitempty"`
			CaptionModelID string               `json:"caption_model_id,omitempty"`
			AudioModelID   string               `json:"audio_model_id,omitempty"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		items, keys := splitModelSpecs(req.Models)
		if err := d.registry.ReplaceWithDefaultSlots(items, keys, req.DefaultModelID, req.CaptionModelID, req.AudioModelID); err != nil {
			return nil, contract.NewError(contract.CodeInvalidRequest, err.Error(), http.StatusUnprocessableEntity, false)
		}
		return map[string]any{"updated": true, "model_count": len(items)}, nil

	case "engine.list_models":
		if err := d.requireEngine(); err != nil {
			return nil, err
		}
		views, err := d.engine.Models(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"models": views}, nil

	case "engine.set_model_disabled":
		if err := d.requireEngine(); err != nil {
			return nil, err
		}
		var req struct {
			ModelID  string `json:"model_id"`
			Disabled bool   `json:"disabled"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		if err := d.engine.SetModelDisabled(ctx, req.ModelID, req.Disabled); err != nil {
			return nil, err
		}
		return map[string]any{"updated": true}, nil

	case "engine.test_model":
		if err := d.requireEngine(); err != nil {
			return nil, err
		}
		var req struct {
			ModelID     string `json:"model_id"`
			Kind        string `json:"kind"`
			ConfirmCost bool   `json:"confirm_cost"`
		}
		if err := decodePayload(payload, &req); err != nil {
			return nil, err
		}
		return d.engine.TestModel(ctx, req.ModelID, req.Kind, req.ConfirmCost)

	default:
		return nil, contract.NewError(contract.CodeUnknownMethod, fmt.Sprintf("未知调度方法: %s", method), http.StatusNotFound, false).
			WithDetails(map[string]any{"method": method})
	}
}

func (d *Dispatcher) requireEngine() error {
	if !d.engineEnabled || d.engine == nil {
		return contract.NewError(contract.CodeEngineNotEnabled, "当前运行时未启用有状态 Engine 模式", http.StatusServiceUnavailable, false)
	}
	return nil
}

func splitModelSpecs(specs []contract.ModelSpec) ([]models.Model, map[string]string) {
	items := make([]models.Model, 0, len(specs))
	keys := make(map[string]string, len(specs))
	for _, spec := range specs {
		m, key := models.FromSpec(spec)
		items = append(items, m)
		if key != "" {
			keys[m.ID] = key
		}
	}
	return items, keys
}

func decodePayload(raw json.RawMessage, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return contract.NewError(contract.CodeInvalidRequest, "缺少请求载荷 payload", http.StatusBadRequest, false)
	}
	if err := json.Unmarshal(trimmed, target); err != nil {
		return contract.NewError(contract.CodeInvalidRequest, "请求载荷 JSON 格式无效", http.StatusBadRequest, false).WithCause(err)
	}
	return nil
}

func okEnvelope(callID string, data any, start time.Time) contract.EnvelopeResponse {
	return contract.EnvelopeResponse{
		APIVersion: contract.APIVersion,
		CallID:     callID,
		OK:         true,
		Data:       data,
		Meta:       contract.EnvelopeMeta{LatencyMS: max(int64(0), time.Since(start).Milliseconds())},
	}
}

func errorEnvelope(callID string, err *contract.Error, start time.Time) contract.EnvelopeResponse {
	if err == nil {
		err = contract.NewError(contract.CodeInternalError, "题库服务内部错误", http.StatusInternalServerError, false)
	}
	return contract.EnvelopeResponse{
		APIVersion: contract.APIVersion,
		CallID:     callID,
		OK:         false,
		Error:      err,
		Meta:       contract.EnvelopeMeta{LatencyMS: max(int64(0), time.Since(start).Milliseconds())},
	}
}
