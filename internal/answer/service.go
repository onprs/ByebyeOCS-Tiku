// Package answer 实现 L2 有状态题库作答编排、精确缓存、幂等与服务端用量事实。
//
// 底层题目规范化、多协议模型调用、多媒体槽位串联与权威用量汇总委托给 L1 无状态 solver 包执行。
package answer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/modelclient"
	"github.com/onprs/ByebyeOCS-Tiku/internal/models"
	"github.com/onprs/ByebyeOCS-Tiku/internal/normalize"
	"github.com/onprs/ByebyeOCS-Tiku/solver"
)

const (
	DefaultMaxImages            = contract.DefaultMaxImages
	DefaultMaxImageBytes        = contract.DefaultMaxImageBytes
	DefaultMaxImagePixels       = contract.DefaultMaxImagePixels
	DefaultMaxAudios            = contract.DefaultMaxAudios
	DefaultMaxAudioBytes        = contract.DefaultMaxAudioBytes
	DefaultMaxOutputTokens      = contract.DefaultMaxOutputTokens
	DefaultConcurrency          = contract.DefaultConcurrency
	DefaultTimeout              = contract.DefaultTimeout
	DefaultCacheTTLDays         = contract.DefaultCacheTTLDays
	DefaultMaxCacheTTLDays      = contract.DefaultMaxCacheTTLDays
	DefaultPromptVersion        = contract.DefaultPromptVersion
	DefaultNormalizationVersion = contract.DefaultNormalizationVersion
)

// Limits 约束单次作答的媒体规模、输出预算、并发度与上游超时。
type Limits struct {
	MaxImages       int           `json:"max_images,omitempty"`
	MaxImageBytes   int64         `json:"max_image_bytes,omitempty"`
	MaxImagePixels  int64         `json:"max_image_pixels,omitempty"`
	MaxAudios       int           `json:"max_audios,omitempty"`
	MaxAudioBytes   int64         `json:"max_audio_bytes,omitempty"`
	MaxOutputTokens int           `json:"max_output_tokens,omitempty"`
	Concurrency     int           `json:"concurrency,omitempty"`
	Timeout         time.Duration `json:"-"`
	TimeoutMS       int64         `json:"timeout_ms,omitempty"`
}

// CacheOptions 控制精确答案缓存与共享缓存策略。
type CacheOptions struct {
	TTLDays       int  `json:"ttl_days,omitempty"`
	MaxTTLDays    int  `json:"max_ttl_days,omitempty"`
	SharedEnabled bool `json:"shared_enabled,omitempty"`
}

// Options 配置 L2 有状态作答核心引擎。零值字段自动回退到保守默认值。
type Options struct {
	// 向后兼容具体指针字段；同时提供接口字段 ModelProvider 与 Caller 解除强绑定。
	Registry             *models.Registry
	ModelProvider        models.Provider
	Client               *modelclient.Client
	Caller               modelclient.Caller
	Solver               *solver.Solver
	Store                Store
	Idempotency          IdempotencyStore
	AnswerCache          AnswerCacheStore
	AudioTranscripts     AudioTranscriptStore
	ModelToggles         ModelToggleStore
	Facts                FactSink
	Limits               Limits
	Cache                CacheOptions
	PromptVersion        string
	NormalizationVersion string
	CacheKeyMode         contract.CacheKeyMode
	AllowLocalFileMedia  bool
	PromptBuilder        solver.PromptBuilder
	AnswerExtractor      solver.AnswerExtractor
	ImageProcessor       solver.ImageProcessor
	DefaultModelID       string
	CaptionModelID       string
	AudioModelID         string
	Now                  func() time.Time
}

// 对外请求、响应、视图与错误类型直接复用 contract 统一定义。
type (
	RequestStatus     = contract.RequestStatus
	QuestionInput     = contract.QuestionInput
	Budget            = contract.Budget
	CachePolicy       = contract.CachePolicy
	Request           = contract.Request
	ModelInfo         = contract.ModelInfo
	CapabilityProfile = contract.CapabilityProfile
	CacheInfo         = contract.CacheInfo
	Call              = contract.Call
	Usage             = contract.Usage
	Response          = contract.Response
	ModelView         = contract.ModelView
	TestResult        = contract.TestResult
	Error             = contract.Error
)

func NewError(code, message string, status int, retryable bool) *Error {
	return contract.NewError(code, message, status, retryable)
}

func newError(code, message string, status int, retryable bool) *Error {
	return contract.NewError(code, message, status, retryable)
}

func AsError(err error) *Error {
	return contract.AsError(err)
}

type inflightEntry struct {
	ch     chan struct{}
	refs   int
	closed bool
}

type Service struct {
	limits               Limits
	cache                CacheOptions
	promptVersion        string
	normalizationVersion string
	cacheKeyMode         contract.CacheKeyMode
	idempotency          IdempotencyStore
	answerCache          AnswerCacheStore
	audioTranscripts     AudioTranscriptStore
	modelToggles         ModelToggleStore
	facts                FactSink
	models               models.Provider
	solver               *solver.Solver
	now                  func() time.Time

	inflightMu sync.Mutex
	inflight   map[string]*inflightEntry
}

// New 构造题库作答核心引擎。未提供存储时使用纯内存存储，未提供调用器时使用默认安全客户端。
func New(opts Options) (*Service, error) {
	limits := opts.Limits
	if limits.MaxImages <= 0 {
		limits.MaxImages = DefaultMaxImages
	}
	if limits.MaxImageBytes <= 0 {
		limits.MaxImageBytes = DefaultMaxImageBytes
	}
	if limits.MaxImagePixels <= 0 {
		limits.MaxImagePixels = DefaultMaxImagePixels
	}
	if limits.MaxAudios <= 0 {
		limits.MaxAudios = DefaultMaxAudios
	}
	if limits.MaxAudioBytes <= 0 {
		limits.MaxAudioBytes = DefaultMaxAudioBytes
	}
	if limits.MaxOutputTokens <= 0 {
		limits.MaxOutputTokens = DefaultMaxOutputTokens
	}
	if limits.Concurrency <= 0 {
		limits.Concurrency = DefaultConcurrency
	}
	if limits.Timeout <= 0 && limits.TimeoutMS > 0 {
		limits.Timeout = time.Duration(limits.TimeoutMS) * time.Millisecond
	}
	if limits.Timeout <= 0 {
		limits.Timeout = DefaultTimeout
	}
	limits.TimeoutMS = limits.Timeout.Milliseconds()

	cacheOpts := opts.Cache
	if cacheOpts.TTLDays <= 0 {
		cacheOpts.TTLDays = DefaultCacheTTLDays
	}
	if cacheOpts.MaxTTLDays <= 0 {
		cacheOpts.MaxTTLDays = DefaultMaxCacheTTLDays
	}
	if cacheOpts.TTLDays > cacheOpts.MaxTTLDays {
		cacheOpts.MaxTTLDays = cacheOpts.TTLDays
	}
	promptVersion := strings.TrimSpace(opts.PromptVersion)
	if promptVersion == "" {
		promptVersion = DefaultPromptVersion
	}
	normVersion := strings.TrimSpace(opts.NormalizationVersion)
	if normVersion == "" {
		normVersion = DefaultNormalizationVersion
	}
	keyMode := opts.CacheKeyMode
	if keyMode == "" {
		keyMode = contract.CacheKeyModeV2
	}

	provider := opts.ModelProvider
	if provider == nil {
		reg := opts.Registry
		if reg == nil {
			reg = models.New(nil, nil)
		}
		if opts.DefaultModelID != "" || opts.CaptionModelID != "" || opts.AudioModelID != "" {
			reg.SetDefaultSlots(opts.DefaultModelID, opts.CaptionModelID, opts.AudioModelID)
		}
		provider = reg
	} else if reg, ok := provider.(*models.Registry); ok && (opts.DefaultModelID != "" || opts.CaptionModelID != "" || opts.AudioModelID != "") {
		reg.SetDefaultSlots(opts.DefaultModelID, opts.CaptionModelID, opts.AudioModelID)
	}

	// 若未注入任何子存储接口，默认使用纯内存实现；若注入了部分子接口，只对必要幂等存储补默认实现，
	// ModelToggles / Facts 允许为 nil 以支持单一事实源或无审计轻模式。
	defaultStore := opts.Store
	if defaultStore == nil && opts.Idempotency == nil && opts.AnswerCache == nil && opts.AudioTranscripts == nil && opts.ModelToggles == nil && opts.Facts == nil {
		defaultStore = NewMemoryStore()
	}
	idemStore := opts.Idempotency
	if idemStore == nil {
		if defaultStore != nil {
			idemStore = defaultStore
		} else {
			idemStore = NewMemoryStore()
		}
	}
	cacheStore := opts.AnswerCache
	if cacheStore == nil && defaultStore != nil {
		cacheStore = defaultStore
	}
	audioStore := opts.AudioTranscripts
	if audioStore == nil && defaultStore != nil {
		audioStore = defaultStore
	}
	toggleStore := opts.ModelToggles
	if toggleStore == nil && defaultStore != nil {
		toggleStore = defaultStore
	}
	factSink := opts.Facts
	if factSink == nil && defaultStore != nil {
		factSink = defaultStore
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}

	slv := opts.Solver
	if slv == nil {
		caller := opts.Caller
		if caller == nil && opts.Client != nil {
			caller = opts.Client
		}
		var err error
		slv, err = solver.New(solver.Options{
			Caller: caller,
			ClientOptions: modelclient.Options{
				Timeout: limits.Timeout,
			},
			Limits: contract.LimitsConfig{
				MaxImages:       limits.MaxImages,
				MaxImageBytes:   limits.MaxImageBytes,
				MaxImagePixels:  limits.MaxImagePixels,
				MaxAudios:       limits.MaxAudios,
				MaxAudioBytes:   limits.MaxAudioBytes,
				MaxOutputTokens: limits.MaxOutputTokens,
				Concurrency:     limits.Concurrency,
				TimeoutMS:       limits.TimeoutMS,
			},
			DefaultCacheTTLDays:  cacheOpts.TTLDays,
			MaxCacheTTLDays:      cacheOpts.MaxTTLDays,
			PromptVersion:        promptVersion,
			NormalizationVersion: normVersion,
			CacheKeyMode:         keyMode,
			AllowLocalFileMedia:  opts.AllowLocalFileMedia,
			PromptBuilder:        opts.PromptBuilder,
			AnswerExtractor:      opts.AnswerExtractor,
			ImageProcessor:       opts.ImageProcessor,
			Now:                  now,
		})
		if err != nil {
			return nil, err
		}
	}

	return &Service{
		limits:               limits,
		cache:                cacheOpts,
		promptVersion:        slv.PromptVersion(),
		normalizationVersion: slv.NormalizationVersion(),
		cacheKeyMode:         slv.CacheKeyMode(),
		idempotency:          idemStore,
		answerCache:          cacheStore,
		audioTranscripts:     audioStore,
		modelToggles:         toggleStore,
		facts:                factSink,
		models:               provider,
		solver:               slv,
		now:                  now,
		inflight:             make(map[string]*inflightEntry),
	}, nil
}

// Solver 返回底层 L1 无状态执行内核实例。
func (s *Service) Solver() *solver.Solver {
	return s.solver
}

// EffectiveNormalizationVersion 返回实际写入精确缓存键的规范化版本。
func (s *Service) EffectiveNormalizationVersion() string {
	return s.solver.EffectiveNormalizationVersion()
}

// InvalidateCache 失效精确缓存条目并联动清理同范围关联的音频转写缓存。
func (s *Service) InvalidateCache(ctx context.Context, entryID, cacheKey, reason, actor string) (string, bool, error) {
	if s.answerCache == nil {
		return "", false, nil
	}
	return s.answerCache.InvalidateCache(ctx, entryID, cacheKey, reason, actor)
}

// RequestStatus 读取幂等键对应的请求状态，不等待、不触发模型调用。
func (s *Service) RequestStatus(ctx context.Context, idempotencyKey string) (RequestStatus, error) {
	key := strings.TrimSpace(idempotencyKey)
	if key == "" || len(key) > 200 {
		return RequestStatus{}, newError(contract.CodeIdempotencyInvalid, "Idempotency-Key 无效", http.StatusBadRequest, false)
	}
	record, err := s.idempotency.FindRequest(ctx, key, "")
	if err != nil {
		return RequestStatus{}, newError(contract.CodeInternalError, "无法读取请求状态", http.StatusInternalServerError, false)
	}
	if record == nil {
		return RequestStatus{}, newError(contract.CodeRequestNotFound, "没有该请求记录", http.StatusNotFound, false)
	}
	status := RequestStatus{
		State:     record.State,
		ErrorCode: record.ErrorCode,
		CreatedAt: record.CreatedAt.UTC(),
	}
	if record.State == "completed" && len(record.Response) > 0 {
		var stored Response
		if err := json.Unmarshal(record.Response, &stored); err == nil {
			status.Response = &stored
		}
	}
	return status, nil
}

// CheckReachability 检查提供商模型目录接口的网络与认证可达性，不产生回答 token。
func (s *Service) CheckReachability(ctx context.Context, protocolName, baseURL, apiKey string) error {
	return s.solver.CheckReachability(ctx, contract.EndpointSpec{
		Protocol: protocolName, BaseURL: baseURL, APIKey: apiKey,
	})
}

func (s *Service) isModelDisabled(ctx context.Context, model *models.Model) (bool, error) {
	if model == nil {
		return false, nil
	}
	if model.Disabled {
		return true, nil
	}
	if s.modelToggles == nil {
		return false, nil
	}
	return s.modelToggles.ModelDisabled(ctx, model.ID)
}

func (s *Service) acquireInflight(key string) *inflightEntry {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	entry, ok := s.inflight[key]
	if !ok {
		entry = &inflightEntry{ch: make(chan struct{})}
		s.inflight[key] = entry
	}
	entry.refs++
	return entry
}

func (s *Service) releaseInflight(key string, entry *inflightEntry, finishedOwner bool) {
	if entry == nil {
		return
	}
	s.inflightMu.Lock()
	entry.refs--
	shouldClose := false
	if finishedOwner || entry.refs <= 0 {
		if cur, ok := s.inflight[key]; ok && cur == entry {
			delete(s.inflight, key)
		}
		if !entry.closed {
			entry.closed = true
			shouldClose = true
		}
	}
	s.inflightMu.Unlock()
	if shouldClose {
		close(entry.ch)
	}
}

func (s *Service) lookupInflight(key string) chan struct{} {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if entry, ok := s.inflight[key]; ok {
		return entry.ch
	}
	return nil
}

func (s *Service) Answer(ctx context.Context, req Request, idempotencyKey string) (*Response, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		return nil, newError(contract.CodeIdempotencyRequired, "缺少 Idempotency-Key", http.StatusBadRequest, false)
	}
	if len(req.RequestID) < 6 || len(req.RequestID) > 128 {
		return nil, newError(contract.CodeInvalidQuestion, "request_id 无效", http.StatusUnprocessableEntity, false)
	}
	if req.CacheScope == "" {
		req.CacheScope = "user"
	}

	modelID, err := s.validateRequest(req)
	if err != nil {
		return nil, err
	}

	// 单次解码并校验题目与媒体，后续缓存键计算与模型求解全程复用同一 PreparedInput，避免重复解码与 file_path TOCTOU。
	preparedInput, err := s.solver.PrepareInput(req.Question)
	if err != nil {
		return nil, err
	}
	preparedMeta := preparedInput.Meta()

	model, modelKey, caption, captionKey, audioModel, audioKey := s.models.ResolveForMedia(
		modelID,
		len(preparedMeta.Images) > 0,
		len(preparedMeta.Audios) > 0,
	)
	if model == nil {
		return nil, newError(contract.CodeModelNotConfigured, "模型条目不存在或未配置", http.StatusServiceUnavailable, false)
	}

	targetSpec := model.ToSpec(modelKey)
	var captionSpec, audioSpec *contract.ModelSpec
	if caption != nil {
		sp := caption.ToSpec(captionKey)
		captionSpec = &sp
	}
	if audioModel != nil {
		sp := audioModel.ToSpec(audioKey)
		audioSpec = &sp
	}

	keys, err := s.solver.ComputeKeysPrepared(preparedInput, contract.CacheKeyInput{
		Question:      req.Question,
		Target:        targetSpec,
		CaptionSlot:   captionSpec,
		AudioSlot:     audioSpec,
		CacheScope:    req.CacheScope,
		CacheScopeKey: req.CacheScopeKey,
		Budget:        req.Budget,
		CachePolicy:   req.CachePolicy,
		CacheKeyMode:  s.cacheKeyMode,
	})
	if err != nil {
		return nil, err
	}

	fingerprint := normalize.RequestFingerprint(s.cacheKeyMode, idempotencyKey, req)

	// 模型停用判定在写入幂等记录之前：既不调用模型，也不留下终态记录。
	disabled, err := s.isModelDisabled(ctx, model)
	if err != nil {
		return nil, newError(contract.CodeInternalError, "无法读取模型状态", http.StatusInternalServerError, false)
	}
	if disabled {
		return nil, newError(contract.CodeModelDisabled, "该模型已下架，请重新选择", http.StatusConflict, false)
	}

	// 在 BeginRequest 之前对同 key 引用计数占位，完全消除并发重放错过通道注册的窗口。
	entry := s.acquireInflight(idempotencyKey)

	created, record, err := s.idempotency.BeginRequest(ctx, idempotencyKey, req.RequestID, fingerprint)
	if err != nil {
		s.releaseInflight(idempotencyKey, entry, false)
		return nil, newError(contract.CodeInternalError, "无法保存请求幂等记录", http.StatusInternalServerError, false)
	}
	if record == nil {
		s.releaseInflight(idempotencyKey, entry, false)
		return nil, newError(contract.CodeInternalError, "无法读取请求幂等记录", http.StatusInternalServerError, false)
	}
	if !created {
		s.releaseInflight(idempotencyKey, entry, false)
		return s.replay(ctx, record, idempotencyKey, req.RequestID, fingerprint)
	}
	defer s.releaseInflight(idempotencyKey, entry, true)

	resp, err := s.execute(ctx, req, preparedInput, model, targetSpec, caption, captionSpec, audioModel, audioSpec, keys, idempotencyKey)
	if err != nil {
		code := AsError(err).Code
		// 超时/取消可能已产生上游费用：保留 unknown 事实，禁止同键自动重放。
		failCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if code == contract.CodeUpstreamTimeout || code == contract.CodeRequestCancelled || code == contract.CodeRequestUnknown {
			_ = s.idempotency.MarkUnknown(failCtx, idempotencyKey, code)
		} else {
			_ = s.idempotency.FailRequest(failCtx, idempotencyKey, code)
		}
		cancel()
		return nil, err
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return nil, newError(contract.CodeInternalError, "无法保存响应", http.StatusInternalServerError, false)
	}
	persistCtx, cancelPersist := persistContext(ctx)
	defer cancelPersist()
	if err := s.idempotency.CompleteRequest(persistCtx, idempotencyKey, data); err != nil {
		return nil, newError(contract.CodeInternalError, "无法保存幂等响应", http.StatusInternalServerError, false)
	}
	return resp, nil
}

const persistTimeout = 5 * time.Second
const pendingGrace = 30 * time.Second

func persistContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
}

func (s *Service) pendingStale(record *RequestRecord) bool {
	return s.now().Sub(record.CreatedAt) > s.limits.Timeout+pendingGrace
}

func (s *Service) replay(ctx context.Context, record *RequestRecord, key, requestID, fingerprint string) (*Response, error) {
	if record.IdempotencyKey != key || record.RequestID != requestID || record.Fingerprint != fingerprint {
		return nil, newError(contract.CodeIdempotencyConflict, "相同幂等键或 request_id 对应不同请求", http.StatusConflict, false)
	}
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		switch record.State {
		case "completed":
			var resp Response
			if err := json.Unmarshal(record.Response, &resp); err != nil {
				return nil, newError(contract.CodeInternalError, "已保存的响应无效", http.StatusInternalServerError, false)
			}
			return &resp, nil
		case "failed":
			return nil, solver.ErrorFromCode(record.ErrorCode)
		case "unknown":
			return nil, newError(contract.CodeRequestUnknown, "上游调用结果未知，已保留幂等事实；请人工核对或重新发起新请求", http.StatusConflict, false)
		case "expired":
			return nil, newError(contract.CodeRequestUnknown, "幂等结果已过期，已保留事实；不会再次调用模型", http.StatusConflict, false)
		case "pending":
			if s.pendingStale(record) {
				return nil, newError(contract.CodeRequestUnknown, "上游调用结果未知，已保留幂等事实；请人工核对或重新发起新请求", http.StatusConflict, false)
			}
			// 优先通过进程内 inflight 通道即时唤醒；跨进程共享存储场景下退化为 200ms 有界轮询。
			if ch := s.lookupInflight(key); ch != nil {
				select {
				case <-ctx.Done():
					return nil, newError(contract.CodeRequestInProgress, "相同请求仍在处理中，请稍后重试", http.StatusConflict, true)
				case <-ch:
				}
			} else {
				if ticker == nil {
					ticker = time.NewTicker(200 * time.Millisecond)
				}
				select {
				case <-ctx.Done():
					return nil, newError(contract.CodeRequestInProgress, "相同请求仍在处理中，请稍后重试", http.StatusConflict, true)
				case <-ticker.C:
				}
			}
			next, err := s.idempotency.FindRequest(ctx, key, requestID)
			if err != nil {
				return nil, newError(contract.CodeInternalError, "无法读取请求状态", http.StatusInternalServerError, false)
			}
			if next == nil {
				return nil, newError(contract.CodeInternalError, "请求状态丢失", http.StatusInternalServerError, false)
			}
			record = next
		default:
			return nil, newError(contract.CodeInternalError, "请求状态无效", http.StatusInternalServerError, false)
		}
	}
}

func (s *Service) validateRequest(req Request) (string, error) {
	if req.CachePolicy != nil {
		if req.CachePolicy.TTLDays < 1 || req.CachePolicy.TTLDays > s.cache.MaxTTLDays {
			return "", newError(contract.CodeInvalidCachePolicy, "缓存期限超过允许范围", http.StatusUnprocessableEntity, false)
		}
		if !req.CachePolicy.Allow && req.Mode == "cache_first" {
			return "", newError(contract.CodeCacheNotAllowed, "本次策略未允许答案缓存", http.StatusUnprocessableEntity, false)
		}
	}
	if req.Mode != "cache_first" && req.Mode != "always_llm" {
		return "", newError(contract.CodeInvalidMode, "作答方式无效", http.StatusUnprocessableEntity, false)
	}
	if req.CacheScope != "user" && req.CacheScope != "shared" {
		return "", newError(contract.CodeInvalidScope, "缓存范围无效", http.StatusUnprocessableEntity, false)
	}
	if req.CacheScope == "shared" && !s.cache.SharedEnabled {
		return "", newError(contract.CodeSharedCacheDisabled, "共享缓存尚未启用", http.StatusConflict, false)
	}
	if req.CacheScope == "user" {
		if len(req.CacheScopeKey) < 8 || len(req.CacheScopeKey) > 256 {
			return "", newError(contract.CodeInvalidScopeKey, "用户缓存范围键无效", http.StatusUnprocessableEntity, false)
		}
	}
	modelID := req.ModelOfferingID
	if modelID == "" {
		modelID = s.models.DefaultID()
	}
	if modelID == "" {
		return "", newError(contract.CodeModelUnavailable, "未配置可用的默认模型", http.StatusServiceUnavailable, false)
	}
	if s.models.Model(modelID) == nil {
		return "", newError(contract.CodeModelNotConfigured, "模型条目不存在或未配置", http.StatusServiceUnavailable, false)
	}
	return modelID, nil
}

func (s *Service) execute(
	ctx context.Context,
	req Request,
	preparedInput *solver.PreparedInput,
	model *models.Model,
	targetSpec contract.ModelSpec,
	caption *models.Model,
	captionSpec *contract.ModelSpec,
	audioModel *models.Model,
	audioSpec *contract.ModelSpec,
	keys *contract.CacheKeys,
	idemKey string,
) (*Response, error) {
	start := s.now()
	allowCache, ttlDays := true, s.cache.TTLDays
	if req.CachePolicy != nil {
		allowCache, ttlDays = req.CachePolicy.Allow, req.CachePolicy.TTLDays
	}

	if req.Mode == "cache_first" && allowCache && s.answerCache != nil {
		entry, err := s.answerCache.LookupCache(ctx, keys.ExactCacheKey, start)
		if err != nil {
			return nil, newError(contract.CodeInternalError, "无法读取精确缓存", http.StatusInternalServerError, false)
		}
		if entry != nil && entry.CreatedAt.Add(time.Duration(ttlDays)*24*time.Hour).After(start) {
			zero := int64(0)
			entryCreated := entry.CreatedAt.UTC()
			resp := &Response{
				RequestID: req.RequestID,
				Status:    "cache_hit",
				Question:  keys.Prepared.TitleText,
				Answer:    entry.Answer,
				Model:     solver.ModelInfoFromSpec(targetSpec),
				Mode:      req.Mode,
				Cache:     CacheInfo{Hit: true, EntryID: &entry.ID, CreatedAt: &entryCreated},
				Usage:     Usage{InputTokens: &zero, OutputTokens: &zero, TotalTokens: &zero, Complete: true, Calls: []Call{}},
				LatencyMS: max(int64(0), s.now().Sub(start).Milliseconds()),
			}
			persistCtx, cancelPersist := persistContext(ctx)
			s.recordQuery(persistCtx, req, model.ID, keys.ScopeKeyHash, idemKey, resp, entry.ID, entry.CreatedAt)
			cancelPersist()
			return resp, nil
		}
	}

	// 将存储层的模型停用覆盖同步到转述/转写槽位规格中，保持与单次无状态内核语义一致。
	if caption != nil && captionSpec != nil {
		disabled, err := s.isModelDisabled(ctx, caption)
		if err != nil {
			return nil, newError(contract.CodeInternalError, "无法读取图片转述模型状态", http.StatusInternalServerError, false)
		}
		captionSpec.Disabled = disabled
	}
	if audioModel != nil && audioSpec != nil {
		disabled, err := s.isModelDisabled(ctx, audioModel)
		if err != nil {
			return nil, newError(contract.CodeInternalError, "无法读取音频转写模型状态", http.StatusInternalServerError, false)
		}
		audioSpec.Disabled = disabled
	}

	// 在 cache_first 且允许缓存时，预查本地已命中的音频逐字转写并传入 L1 无状态求解器。
	precomputed := make(map[string]string)
	ttlDuration := time.Duration(ttlDays) * 24 * time.Hour
	if req.Mode == "cache_first" && allowCache && s.audioTranscripts != nil && len(keys.AudioTranscriptionKeys) > 0 {
		now := s.now()
		for _, item := range keys.AudioTranscriptionKeys {
			cached, lookupErr := s.audioTranscripts.LookupAudioTranscription(ctx, item.CacheKey, now)
			if lookupErr == nil && cached != nil && cached.CreatedAt.Add(ttlDuration).After(now) {
				precomputed[item.CacheKey] = cached.Transcript
			}
		}
	}

	solveResp, solveErr := s.solver.SolvePrepared(ctx, preparedInput, contract.SolveRequest{
		RequestID:              req.RequestID,
		Question:               req.Question,
		Target:                 targetSpec,
		CaptionSlot:            captionSpec,
		AudioSlot:              audioSpec,
		Budget:                 req.Budget,
		CacheScope:             req.CacheScope,
		CacheScopeKey:          req.CacheScopeKey,
		CachePolicy:            req.CachePolicy,
		CacheKeyMode:           s.cacheKeyMode,
		PrecomputedTranscripts: precomputed,
	})

	var usage Usage
	if solveResp != nil {
		usage = solveResp.Usage
	}
	latency := max(int64(0), s.now().Sub(start).Milliseconds())

	// 即使后续调用失败，也持久化已经发生的音频转写缓存与模型调用事实。
	if allowCache && s.audioTranscripts != nil && solveResp != nil && len(solveResp.NewTranscripts) > 0 {
		persistCtx, cancelPersist := persistContext(ctx)
		for _, tr := range solveResp.NewTranscripts {
			if !tr.Cacheable || tr.CacheKey == "" {
				continue
			}
			_ = s.audioTranscripts.PutAudioTranscription(persistCtx, AudioTranscription{
				ID:              NewUUID(),
				CacheKey:        tr.CacheKey,
				Scope:           req.CacheScope,
				ScopeKeyHash:    keys.ScopeKeyHash,
				AudioDigest:     tr.AudioDigest,
				ModelID:         tr.ModelID,
				PromptVersion:   tr.PromptVersion,
				Transcript:      tr.Transcript,
				SourceRequestID: req.RequestID,
				ExpiresAt:       s.now().Add(ttlDuration),
				MaxAge:          ttlDuration,
				MaxAgeMS:        ttlDuration.Milliseconds(),
			})
		}
		cancelPersist()
	}

	if len(usage.Calls) > 0 {
		callsCtx, cancelCalls := persistContext(ctx)
		callsErr := s.recordCalls(callsCtx, req.RequestID, usage.Calls)
		cancelCalls()
		if callsErr != nil {
			s.recordUnknownQuery(ctx, req, model.ID, keys.ScopeKeyHash, idemKey, usage, latency)
			return nil, newError(contract.CodeRequestUnknown, "模型调用事实未能完整保存，请核对用量", http.StatusConflict, false)
		}
	}

	if solveErr != nil {
		code := AsError(solveErr).Code
		if code == contract.CodeUpstreamTimeout || code == contract.CodeRequestCancelled {
			s.recordUnknownQuery(ctx, req, model.ID, keys.ScopeKeyHash, idemKey, usage, latency)
			return nil, solveErr
		}
		if code == contract.CodeModelUnavailable || code == contract.CodeResponseTooLarge || code == contract.CodeEmptyAnswer {
			s.recordUnknownQuery(ctx, req, model.ID, keys.ScopeKeyHash, idemKey, usage, latency)
			return nil, newError(contract.CodeRequestUnknown, "模型调用可能已产生用量，请核对结果", http.StatusConflict, false)
		}
		for _, call := range usage.Calls {
			if call.Status == "ok" {
				s.recordUnknownQuery(ctx, req, model.ID, keys.ScopeKeyHash, idemKey, usage, latency)
				return nil, newError(contract.CodeRequestUnknown, "部分模型调用已产生用量，请核对结果", http.StatusConflict, false)
			}
		}
		return nil, solveErr
	}

	resp := &Response{
		RequestID: req.RequestID,
		Status:    solveResp.Status,
		Question:  solveResp.Question,
		Answer:    solveResp.Answer,
		Model:     solveResp.Model,
		Mode:      req.Mode,
		Cache:     CacheInfo{Hit: false},
		Usage:     solveResp.Usage,
		LatencyMS: latency,
	}

	persistCtx, cancelPersist := persistContext(ctx)
	defer cancelPersist()
	if allowCache && solveResp.Cacheable && s.answerCache != nil {
		expires := s.now().Add(ttlDuration)
		_, _, _ = s.answerCache.PutCache(persistCtx, CacheEntry{
			ID:                   NewUUID(),
			CacheKey:             keys.ExactCacheKey,
			OfferingID:           model.ID,
			PromptVersion:        s.promptVersion,
			NormalizationVersion: s.EffectiveNormalizationVersion(),
			Scope:                req.CacheScope,
			ScopeKeyHash:         keys.ScopeKeyHash,
			QuestionTitle:        keys.Prepared.TitleText,
			QuestionOptions:      keys.Prepared.CanonicalOptions,
			QuestionType:         keys.Prepared.Type,
			ImagesDigest:         keys.Prepared.ImagesDigest,
			AudiosDigest:         keys.Prepared.AudiosDigest,
			AudioDigests:         keys.Prepared.AudioDigests,
			Answer:               solveResp.Answer,
			SourceRequestID:      req.RequestID,
			ExpiresAt:            expires,
			MaxAge:               ttlDuration,
			MaxAgeMS:             ttlDuration.Milliseconds(),
		})
	}
	s.recordQuery(persistCtx, req, model.ID, keys.ScopeKeyHash, idemKey, resp, "", time.Time{})
	return resp, nil
}

func (s *Service) recordUnknownQuery(ctx context.Context, req Request, modelID, scopeHash, idemKey string, usage Usage, latency int64) {
	known := make([]Call, 0, len(usage.Calls))
	for _, call := range usage.Calls {
		if call.Status == "ok" && call.UsageComplete {
			known = append(known, call)
		}
	}
	partial := Usage{Complete: false, Calls: usage.Calls}
	if len(known) > 0 {
		partial.InputTokens, partial.OutputTokens, partial.TotalTokens, partial.CacheReadTokens, partial.CacheWriteTokens = solver.SumUsage(known)
	}
	persistCtx, cancel := persistContext(ctx)
	defer cancel()
	s.recordQuery(persistCtx, req, modelID, scopeHash, idemKey, &Response{
		RequestID: req.RequestID, Status: "unknown", Usage: partial, LatencyMS: latency,
	}, "", time.Time{})
}

func (s *Service) recordQuery(ctx context.Context, req Request, modelID, scopeHash, idemKey string, resp *Response, cacheEntryID string, cacheCreated time.Time) {
	if s.facts == nil {
		return
	}
	usage, err := MarshalUsage(resp.Usage)
	if err != nil {
		return
	}
	q := QueryFact{
		RequestID: resp.RequestID, IdempotencyKey: idemKey, OfferingID: modelID, Mode: req.Mode,
		Scope: req.CacheScope, ScopeKeyHash: scopeHash, Status: resp.Status, Answer: resp.Answer,
		CacheHit: resp.Cache.Hit, Usage: usage, LatencyMS: resp.LatencyMS,
		CreatedAt: s.now(), CompletedAt: s.now(),
	}
	if cacheEntryID != "" {
		q.CacheEntryID = &cacheEntryID
		q.CacheCreatedAt = &cacheCreated
	}
	_ = s.facts.RecordQuery(ctx, q)
}

func (s *Service) recordCalls(ctx context.Context, requestID string, calls []Call) error {
	if s.facts == nil {
		return nil
	}
	for _, call := range calls {
		if err := s.facts.RecordModelCall(ctx, ModelCall{
			ID: NewUUID(), RequestID: requestID, Slot: call.Slot, ModelID: call.ModelID,
			InputTokens: call.InputTokens, OutputTokens: call.OutputTokens, TotalTokens: call.TotalTokens,
			UsageComplete: call.UsageComplete, Status: call.Status, LatencyMS: call.LatencyMS, ErrorCode: call.ErrorCode,
		}); err != nil {
			return err
		}
	}
	return nil
}

// Legacy 保留 v1 兼容作答入口：固定默认模型、每次都调用模型、只返回字符串字段。
func (s *Service) Legacy(ctx context.Context, title, options, questionType string, images []string) (string, string, error) {
	model, modelKey, caption, captionKey := s.models.ResolveForAnswer(s.models.DefaultID(), len(images) > 0)
	if model == nil {
		return "", "", newError(contract.CodeModelUnavailable, "未配置可用的默认模型", http.StatusServiceUnavailable, false)
	}
	disabled, err := s.isModelDisabled(ctx, model)
	if err != nil {
		return "", "", newError(contract.CodeInternalError, "无法读取模型状态", http.StatusInternalServerError, false)
	}
	if disabled {
		return "", "", newError(contract.CodeModelDisabled, "该模型已下架，请重新选择", http.StatusConflict, false)
	}

	targetSpec := model.ToSpec(modelKey)
	var captionSpec *contract.ModelSpec
	if caption != nil {
		capDisabled, capErr := s.isModelDisabled(ctx, caption)
		if capErr != nil {
			return "", "", newError(contract.CodeInternalError, "无法读取图片转述模型状态", http.StatusInternalServerError, false)
		}
		sp := caption.ToSpec(captionKey)
		sp.Disabled = capDisabled
		captionSpec = &sp
	}

	solveResp, err := s.solver.Solve(ctx, contract.SolveRequest{
		Question: contract.QuestionInput{
			Title:   title,
			Options: options,
			Type:    questionType,
			Images:  images,
		},
		Target:      targetSpec,
		CaptionSlot: captionSpec,
	})
	if err != nil {
		return "", "", err
	}

	requestID := "legacy_" + NewUUID()
	persistCtx, cancelPersist := persistContext(ctx)
	defer cancelPersist()
	_ = s.recordCalls(persistCtx, requestID, solveResp.Usage.Calls)
	if s.facts != nil {
		_ = s.facts.RecordQuery(persistCtx, QueryFact{
			RequestID: requestID, OfferingID: model.ID, Mode: "always_llm",
			Scope: "user", ScopeKeyHash: "legacy", Status: "answered", Answer: solveResp.Answer,
			Usage: mustUsage(solveResp.Usage), LatencyMS: solveResp.LatencyMS, CreatedAt: s.now(), CompletedAt: s.now(),
		})
	}
	return title, solveResp.Answer, nil
}

func mustUsage(usage Usage) []byte {
	data, err := MarshalUsage(usage)
	if err != nil {
		return []byte(`{}`)
	}
	return data
}

func (s *Service) Models(ctx context.Context) ([]ModelView, error) {
	overrides := map[string]bool{}
	if s.modelToggles != nil {
		var err error
		overrides, err = s.modelToggles.ModelDisabledMap(ctx)
		if err != nil {
			return nil, newError(contract.CodeInternalError, "无法读取模型状态", http.StatusInternalServerError, false)
		}
	}
	items := s.models.Models()
	result := make([]ModelView, 0, len(items))
	for i := range items {
		model := &items[i]
		disabled := model.Disabled || overrides[model.ID]
		health := "configured"
		if disabled {
			health = "disabled"
		}
		result = append(result, ModelView{
			ID:           model.ID,
			DisplayName:  model.DisplayName,
			Capabilities: model.Capabilities(),
			Enabled:      !disabled,
			Health:       health,
			Profile: CapabilityProfile{
				Vision: model.Vision, Audio: model.Audio, ToolCall: model.ToolCall, Reasoning: model.Reasoning, Context: model.Context,
			},
		})
	}
	return result, nil
}

func (s *Service) SetModelDisabled(ctx context.Context, modelID string, disabled bool) error {
	if s.models.Model(modelID) == nil {
		return newError(contract.CodeNotFound, "模型条目不存在", http.StatusNotFound, false)
	}
	if s.modelToggles == nil {
		return newError(contract.CodeInvalidRequest, "当前引擎未配置运行时模型状态覆盖存储", http.StatusUnprocessableEntity, false)
	}
	if err := s.modelToggles.SetModelDisabled(ctx, modelID, disabled); err != nil {
		return newError(contract.CodeInternalError, "无法保存模型状态", http.StatusInternalServerError, false)
	}
	return nil
}

// DiscoverModels 从已保存的提供商连接读取上游模型目录；密钥只在服务端内存中使用。
func (s *Service) DiscoverModels(ctx context.Context, protocolName, baseURL, apiKey string) ([]modelclient.DiscoveredModel, error) {
	return s.solver.DiscoverModels(ctx, contract.EndpointSpec{
		Protocol: protocolName, BaseURL: baseURL, APIKey: apiKey,
	}, "")
}

func (s *Service) TestModel(ctx context.Context, modelID, kind string, confirmCost bool) (TestResult, error) {
	model, modelKey := s.models.Resolve(modelID)
	if model == nil {
		return TestResult{}, newError(contract.CodeNotFound, "模型条目不存在", http.StatusNotFound, false)
	}
	res, err := s.solver.TestEndpoint(ctx, contract.EndpointTestRequest{
		Target:      model.ToSpec(modelKey),
		Kind:        kind,
		ConfirmCost: confirmCost,
	})
	if err != nil {
		return TestResult{}, err
	}
	_ = s.recordModelTest(ctx, ModelTest{
		ID: NewUUID(), ModelID: modelID, Kind: kind, Status: res.Status,
		ErrorCode: res.ErrorCode, LatencyMS: res.LatencyMS, CostConfirmed: confirmCost, CreatedAt: s.now(),
	})
	return *res, nil
}

func (s *Service) recordModelTest(ctx context.Context, test ModelTest) error {
	if s.facts == nil {
		return nil
	}
	persistCtx, cancel := persistContext(ctx)
	defer cancel()
	return s.facts.RecordModelTest(persistCtx, test)
}

var _ = errors.New // 保留标准库 errors 语义引用检查
