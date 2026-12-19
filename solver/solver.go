// Package solver 提供 L1 无状态题库执行内核。
//
// 本包零持久化依赖、零全局状态，所有作答、规范化、缓存键计算、目录发现与能力查询均通过
// 单次显式输入驱动，便于非 Go 编程体系（Python、Node.js、Java、C#、Rust 及 iOS/Android/Flutter）
// 在宿主侧自管数据库与密钥的前提下直接复用核心能力。
package solver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/catalog"
	"github.com/onprs/ByebyeOCS-Tiku/internal/media"
	"github.com/onprs/ByebyeOCS-Tiku/internal/modelclient"
	"github.com/onprs/ByebyeOCS-Tiku/internal/netguard"
	"github.com/onprs/ByebyeOCS-Tiku/internal/normalize"
	"github.com/onprs/ByebyeOCS-Tiku/internal/protocol"
)

// Caller 抽象上游多协议调用器，支持注入自定义网络栈、网关或测试替身。
type Caller = modelclient.Caller

// ImageProcessor 抽象图片校验与缩放处理器。
type ImageProcessor = media.ImageProcessor

// PromptBuilder 抽象答题、图片转述与音频转写提示词构造，允许外部业务按需替换。
type PromptBuilder interface {
	BuildAnswerPrompt(questionType, titleText, canonicalOptions string, captions, transcripts []string) (system string, user string)
	BuildCaptionPrompt() (system string, user string)
	BuildTranscribePrompt() (system string, user string)
}

// AnswerExtractor 抽象从模型正文与推理内容中提取答案的策略。
type AnswerExtractor interface {
	Extract(content, reasoning, kind string) string
}

// DefaultPromptBuilder 保持学习通题库默认中文提示词与 <answer> 输出约定。
type DefaultPromptBuilder struct{}

func (DefaultPromptBuilder) BuildAnswerPrompt(questionType, titleText, canonicalOptions string, captions, transcripts []string) (string, string) {
	label := map[string]string{
		"single":      "单选题",
		"multiple":    "多选题",
		"judgement":   "判断题",
		"completion":  "填空题",
		"shortanswer": "简答题",
	}[questionType]
	parts := []string{"题型：" + label, "题目：" + titleText}
	if questionType != "completion" && questionType != "shortanswer" && strings.TrimSpace(canonicalOptions) != "" {
		parts = append(parts, "选项：\n"+canonicalOptions)
	}
	if len(captions) > 0 {
		parts = append(parts, "图片转述：\n"+strings.Join(captions, "\n"))
	}
	if len(transcripts) > 0 {
		parts = append(parts, "音频转写：\n"+strings.Join(transcripts, "\n"))
	}
	parts = append(parts, "请输出 <answer>答案</answer>")
	return "你是学习通题库答题助手。请根据题目给出答案，输出 <answer>答案</answer>。", strings.Join(parts, "\n")
}

func (DefaultPromptBuilder) BuildCaptionPrompt() (string, string) {
	return "你只描述图片中可见的文字和关键信息，不回答题目。", "请转述这张题目图片的文字与关键信息。"
}

func (DefaultPromptBuilder) BuildTranscribePrompt() (string, string) {
	return "你只逐字转写音频中的说话内容、对话角色与关键信息，不回答题目、不补充解释。", "请准确转写这段题目音频的全部内容。"
}

// DefaultAnswerExtractor 保留 choice-text-v2 提交答案提取规则。
type DefaultAnswerExtractor struct{}

func (DefaultAnswerExtractor) Extract(content, reasoning, kind string) string {
	return protocol.ExtractSubmissionAnswer(content, reasoning, kind)
}

// Options 配置无状态执行内核。零值字段自动回退到保守默认值。
type Options struct {
	Caller               Caller
	ClientOptions        modelclient.Options
	Limits               contract.LimitsConfig
	DefaultCacheTTLDays  int
	MaxCacheTTLDays      int
	PromptVersion        string
	NormalizationVersion string
	CacheKeyMode         contract.CacheKeyMode
	AllowLocalFileMedia  bool
	PromptBuilder        PromptBuilder
	AnswerExtractor      AnswerExtractor
	ImageProcessor       ImageProcessor
	Now                  func() time.Time
}

// PreparedInput 封装单次解码并校验后的规范化题目与媒体字节，
// 供上层编排在同一请求内依次计算缓存键与执行求解，避免重复解码与本地文件 TOCTOU。
type PreparedInput struct {
	question normalize.Question
	meta     contract.PreparedQuestion
}

// Meta 返回不含原始二进制字节的公开规范化元数据副本。
func (p *PreparedInput) Meta() contract.PreparedQuestion {
	if p == nil {
		return contract.PreparedQuestion{}
	}
	return p.meta
}

// Solver 是 L1 无状态执行内核实例。
type Solver struct {
	caller               Caller
	networkPolicy        contract.NetworkPolicy
	allowLoopback        bool
	limits               contract.LimitsConfig
	timeout              time.Duration
	defaultTTLDays       int
	maxTTLDays           int
	promptVersion        string
	normalizationVersion string
	cacheKeyMode         contract.CacheKeyMode
	allowLocalFileMedia  bool
	prompts              PromptBuilder
	extractor            AnswerExtractor
	imageProcessor       ImageProcessor
	sem                  chan struct{}
	now                  func() time.Time
}

// New 构造无状态执行内核。
func New(opts Options) (*Solver, error) {
	limits := normalizeLimits(opts.Limits)
	timeout := time.Duration(limits.TimeoutMS) * time.Millisecond

	defaultTTL := opts.DefaultCacheTTLDays
	if defaultTTL <= 0 {
		defaultTTL = contract.DefaultCacheTTLDays
	}
	maxTTL := opts.MaxCacheTTLDays
	if maxTTL <= 0 {
		maxTTL = contract.DefaultMaxCacheTTLDays
	}
	if defaultTTL > maxTTL {
		maxTTL = defaultTTL
	}
	promptVersion := strings.TrimSpace(opts.PromptVersion)
	if promptVersion == "" {
		promptVersion = contract.DefaultPromptVersion
	}
	normVersion := strings.TrimSpace(opts.NormalizationVersion)
	if normVersion == "" {
		normVersion = contract.DefaultNormalizationVersion
	}
	keyMode := opts.CacheKeyMode
	if keyMode == "" {
		keyMode = contract.CacheKeyModeV2
	}
	if keyMode != contract.CacheKeyModeV1 && keyMode != contract.CacheKeyModeV2 {
		return nil, contract.NewError(contract.CodeInvalidRequest, "cache_key_mode 无效", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "cache_key_mode", "value": string(keyMode)})
	}

	caller := opts.Caller
	policy := opts.ClientOptions.NetworkPolicy
	allowLoopback := opts.ClientOptions.AllowLoopback
	if caller == nil {
		clientOpts := opts.ClientOptions
		if clientOpts.Timeout <= 0 && clientOpts.TimeoutMS <= 0 {
			clientOpts.Timeout = timeout
		}
		client, err := modelclient.NewWithOptions(clientOpts)
		if err != nil {
			return nil, err
		}
		caller = client
		policy = client.NetworkPolicy()
		allowLoopback = client.AllowLoopback()
	} else if policy == "" {
		if concrete, ok := caller.(*modelclient.Client); ok {
			policy = concrete.NetworkPolicy()
			allowLoopback = concrete.AllowLoopback()
		} else {
			policy = contract.NetworkPolicyCustom
		}
	}

	prompts := opts.PromptBuilder
	if prompts == nil {
		prompts = DefaultPromptBuilder{}
	}
	extractor := opts.AnswerExtractor
	if extractor == nil {
		extractor = DefaultAnswerExtractor{}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	return &Solver{
		caller:               caller,
		networkPolicy:        policy,
		allowLoopback:        allowLoopback,
		limits:               limits,
		timeout:              timeout,
		defaultTTLDays:       defaultTTL,
		maxTTLDays:           maxTTL,
		promptVersion:        promptVersion,
		normalizationVersion: normVersion,
		cacheKeyMode:         keyMode,
		allowLocalFileMedia:  opts.AllowLocalFileMedia,
		prompts:              prompts,
		extractor:            extractor,
		imageProcessor:       opts.ImageProcessor,
		sem:                  make(chan struct{}, limits.Concurrency),
		now:                  now,
	}, nil
}

func normalizeLimits(in contract.LimitsConfig) contract.LimitsConfig {
	out := in
	if out.MaxImages <= 0 {
		out.MaxImages = contract.DefaultMaxImages
	}
	if out.MaxImageBytes <= 0 {
		out.MaxImageBytes = contract.DefaultMaxImageBytes
	}
	if out.MaxImagePixels <= 0 {
		out.MaxImagePixels = contract.DefaultMaxImagePixels
	}
	if out.MaxAudios <= 0 {
		out.MaxAudios = contract.DefaultMaxAudios
	}
	if out.MaxAudioBytes <= 0 {
		out.MaxAudioBytes = contract.DefaultMaxAudioBytes
	}
	if out.MaxOutputTokens <= 0 {
		out.MaxOutputTokens = contract.DefaultMaxOutputTokens
	}
	if out.Concurrency <= 0 {
		out.Concurrency = contract.DefaultConcurrency
	}
	if out.TimeoutMS <= 0 {
		out.TimeoutMS = contract.DefaultTimeoutMS
	}
	return out
}

// PromptVersion 返回生效的提示词版本标识。
func (s *Solver) PromptVersion() string {
	return s.promptVersion
}

// NormalizationVersion 返回基础规范化版本标识。
func (s *Solver) NormalizationVersion() string {
	return s.normalizationVersion
}

// EffectiveNormalizationVersion 返回实际写入精确缓存键的规范化版本。
func (s *Solver) EffectiveNormalizationVersion() string {
	return s.normalizationVersion + contract.ChoiceTextV2Suffix
}

// Limits 返回生效的限制配置副本。
func (s *Solver) Limits() contract.LimitsConfig {
	return s.limits
}

// CacheKeyMode 返回当前生效的缓存键规范版本。
func (s *Solver) CacheKeyMode() contract.CacheKeyMode {
	return s.cacheKeyMode
}

// Caller 返回当前绑定的上游调用器接口。
func (s *Solver) Caller() Caller {
	return s.caller
}

// MetaInfo 返回当前无状态内核的版本、协议、默认限制与内置目录概况。
func (s *Solver) MetaInfo(engineEnabled bool) contract.MetaInfo {
	catInfo := contract.CatalogInfo{Available: catalog.BuiltinAvailable()}
	if catInfo.Available {
		if cat, err := catalog.Builtin(); err == nil {
			vendors, models := cat.Stats()
			catInfo.Generated = cat.Generated()
			catInfo.VendorCount = vendors
			catInfo.ModelCount = models
		}
	}
	protocols := make([]string, len(contract.Protocols))
	copy(protocols, contract.Protocols)
	return contract.MetaInfo{
		APIVersion:           contract.APIVersion,
		ABIVersion:           contract.ABIVersion,
		Protocols:            protocols,
		PromptVersion:        s.promptVersion,
		NormalizationVersion: s.EffectiveNormalizationVersion(),
		CacheKeyMode:         s.cacheKeyMode,
		NetworkPolicy:        string(s.networkPolicy),
		EngineEnabled:        engineEnabled,
		Limits:               s.limits,
		Catalog:              catInfo,
	}
}

// Prepare 校验并规范化题目与多媒体，返回不含原始二进制的确定性元数据结果。
func (s *Solver) Prepare(input contract.QuestionInput) (*contract.PreparedQuestion, error) {
	prepared, err := s.PrepareInput(input)
	if err != nil {
		return nil, err
	}
	meta := prepared.Meta()
	return &meta, nil
}

// PrepareInput 执行一次题目与多媒体解码校验，返回可复用于缓存键计算与作答求解的 PreparedInput。
func (s *Solver) PrepareInput(input contract.QuestionInput) (*PreparedInput, error) {
	q, err := s.prepareNormalized(input)
	if err != nil {
		return nil, err
	}
	return &PreparedInput{question: q, meta: q.ToContractPrepared()}, nil
}

func (s *Solver) prepareNormalized(input contract.QuestionInput) (normalize.Question, error) {
	return normalize.PrepareWithInputs(
		input.Title,
		input.Options,
		input.Type,
		input.Images,
		input.Audios,
		input.ImageInputs,
		input.AudioInputs,
		normalize.Limits{
			MaxImages:      s.limits.MaxImages,
			MaxImageBytes:  s.limits.MaxImageBytes,
			MaxImagePixels: s.limits.MaxImagePixels,
			MaxAudios:      s.limits.MaxAudios,
			MaxAudioBytes:  s.limits.MaxAudioBytes,
		},
		normalize.PrepareOptions{
			AllowLocalFileMedia: s.allowLocalFileMedia,
			ImageProcessor:      s.imageProcessor,
		},
	)
}

// ComputeKeys 计算给定题目、模型槽位配置与缓存策略对应的精确缓存键与音频转写键。
func (s *Solver) ComputeKeys(input contract.CacheKeyInput) (*contract.CacheKeys, error) {
	prepared, err := s.PrepareInput(input.Question)
	if err != nil {
		return nil, err
	}
	return s.ComputeKeysPrepared(prepared, input)
}

// ComputeKeysPrepared 复用已解码的 PreparedInput 计算精确缓存键与音频转写键，避免重复解码媒体。
func (s *Solver) ComputeKeysPrepared(prepared *PreparedInput, input contract.CacheKeyInput) (*contract.CacheKeys, error) {
	if prepared == nil {
		return s.ComputeKeys(input)
	}
	return s.computeKeysForPrepared(prepared.question, input)
}

func (s *Solver) computeKeysForPrepared(q normalize.Question, input contract.CacheKeyInput) (*contract.CacheKeys, error) {
	scope := strings.TrimSpace(input.CacheScope)
	if scope == "" {
		scope = "user"
	}
	if scope != "user" && scope != "shared" {
		return nil, contract.NewError(contract.CodeInvalidScope, "缓存范围无效", http.StatusUnprocessableEntity, false)
	}
	if scope == "user" {
		if len(input.CacheScopeKey) < 8 || len(input.CacheScopeKey) > 256 {
			return nil, contract.NewError(contract.CodeInvalidScopeKey, "用户缓存范围键无效", http.StatusUnprocessableEntity, false)
		}
	}
	if input.Budget.MaxOutputTokens < 0 {
		return nil, contract.NewError(contract.CodeBudgetInvalid, "输出预算无效", http.StatusUnprocessableEntity, false)
	}
	if input.Budget.MaxOutputTokens > s.limits.MaxOutputTokens {
		return nil, contract.NewError(contract.CodeBudgetExceeded, fmt.Sprintf("输出预算不能超过 %d", s.limits.MaxOutputTokens), http.StatusUnprocessableEntity, false)
	}
	ttlDays := s.defaultTTLDays
	var policyTTLDays *int
	if input.CachePolicy != nil {
		if input.CachePolicy.TTLDays < 1 || input.CachePolicy.TTLDays > s.maxTTLDays {
			return nil, contract.NewError(contract.CodeInvalidCachePolicy, "缓存期限超过允许范围", http.StatusUnprocessableEntity, false)
		}
		ttlDays = input.CachePolicy.TTLDays
		ttlCopy := input.CachePolicy.TTLDays
		policyTTLDays = &ttlCopy
	}

	mode := input.CacheKeyMode
	if mode == "" {
		mode = s.cacheKeyMode
	}
	if mode != contract.CacheKeyModeV1 && mode != contract.CacheKeyModeV2 {
		return nil, contract.NewError(contract.CodeInvalidRequest, "cache_key_mode 无效", http.StatusUnprocessableEntity, false)
	}

	promptVersion := strings.TrimSpace(input.PromptVersion)
	if promptVersion == "" {
		promptVersion = s.promptVersion
	}
	normVersion := strings.TrimSpace(input.NormalizationVersion)
	if normVersion == "" {
		normVersion = s.EffectiveNormalizationVersion()
	}

	offeringID := strings.TrimSpace(input.Target.ID)
	if offeringID == "" {
		offeringID = strings.TrimSpace(input.Target.Model)
	}
	effectiveBudget := effectiveMaxOutputTokens(input.Target.MaxOutputTokens, s.limits.MaxOutputTokens, input.Budget.MaxOutputTokens)

	var captionProfile, audioProfile *normalize.ConfigProfile
	if len(q.Images) > 0 && !input.Target.Vision && input.CaptionSlot != nil {
		captionProfile = profileFromSpec(input.CaptionSlot)
	}
	if len(q.Audios) > 0 && !input.Target.Audio && input.AudioSlot != nil {
		audioProfile = profileFromSpec(input.AudioSlot)
	}
	modelProfile := profileFromSpec(&input.Target)

	var configDigest string
	if mode == contract.CacheKeyModeV1 {
		configDigest = normalize.ConfigDigestV1(modelProfile, captionProfile, audioProfile)
	} else {
		configDigest = normalize.ConfigDigestV2(modelProfile, captionProfile, audioProfile)
	}

	scopeHash := normalize.ScopeKeyHash(scope, input.CacheScopeKey)
	baseKey := normalize.CacheKeyWithMedia(
		offeringID, promptVersion, normVersion,
		scope, scopeHash,
		q.Title, q.Options, q.Type, q.Images, q.Audios,
	)
	exactKey := normalize.ExactCacheKey(mode, baseKey, configDigest, effectiveBudget, policyTTLDays)

	audioKeys := make([]contract.AudioTranscriptionKey, 0)
	if audioProfile != nil && len(q.Audios) > 0 {
		for _, aud := range q.Audios {
			audioKeys = append(audioKeys, contract.AudioTranscriptionKey{
				Index:       aud.Index,
				AudioDigest: aud.Digest,
				CacheKey:    normalize.AudioTranscriptionKey(mode, scope, scopeHash, aud.Digest, audioProfile, promptVersion, ttlDays),
			})
		}
	}

	return &contract.CacheKeys{
		NormalizationVersion:    normVersion,
		PromptVersion:           promptVersion,
		CacheKeyMode:            mode,
		Scope:                   scope,
		ScopeKeyHash:            scopeHash,
		EffectiveMaxOutputToken: effectiveBudget,
		ConfigDigest:            configDigest,
		BaseCacheKey:            baseKey,
		ExactCacheKey:           exactKey,
		AudioTranscriptionKeys:  audioKeys,
		Prepared:                q.ToContractPrepared(),
	}, nil
}

// Solve 执行单次无状态多模态作答，不读写任何外部持久化存储。
// 当多槽位流程中途失败但前面已有槽位完成上游调用时，返回的 SolveResponse 仍保留已发生的 Calls 以便宿主记账与核对。
func (s *Solver) Solve(ctx context.Context, req contract.SolveRequest) (*contract.SolveResponse, error) {
	return s.SolvePrepared(ctx, nil, req)
}

// SolvePrepared 复用已准备的 PreparedInput 执行单次无状态多模态作答，避免重复解码媒体或重复打开本地文件。
func (s *Solver) SolvePrepared(ctx context.Context, prepared *PreparedInput, req contract.SolveRequest) (*contract.SolveResponse, error) {
	start := s.now()
	if strings.TrimSpace(req.Target.Model) == "" || strings.TrimSpace(req.Target.BaseURL) == "" {
		return nil, contract.NewError(contract.CodeModelNotConfigured, "模型条目不存在或未配置", http.StatusServiceUnavailable, false)
	}
	if req.Target.Disabled {
		return nil, contract.NewError(contract.CodeModelDisabled, "该模型已下架，请重新选择", http.StatusConflict, false)
	}
	if err := s.validateEndpointURL(req.Target.Protocol, req.Target.BaseURL); err != nil {
		return nil, err
	}
	if req.Budget.MaxOutputTokens < 0 {
		return nil, contract.NewError(contract.CodeBudgetInvalid, "输出预算无效", http.StatusUnprocessableEntity, false)
	}
	if req.Budget.MaxOutputTokens > s.limits.MaxOutputTokens {
		return nil, contract.NewError(contract.CodeBudgetExceeded, fmt.Sprintf("输出预算不能超过 %d", s.limits.MaxOutputTokens), http.StatusUnprocessableEntity, false)
	}

	var q normalize.Question
	if prepared != nil {
		q = prepared.question
	} else {
		var err error
		q, err = s.prepareNormalized(req.Question)
		if err != nil {
			return nil, err
		}
	}

	// 若调用方提供了有效范围键（或 shared 范围），一并返回确定性缓存键，减少一次跨边界往返。
	var cacheKeys *contract.CacheKeys
	if req.CacheScope == "shared" || len(req.CacheScopeKey) >= 8 {
		keys, keyErr := s.computeKeysForPrepared(q, contract.CacheKeyInput{
			Question:      req.Question,
			Target:        req.Target,
			CaptionSlot:   req.CaptionSlot,
			AudioSlot:     req.AudioSlot,
			CacheScope:    req.CacheScope,
			CacheScopeKey: req.CacheScopeKey,
			Budget:        req.Budget,
			CachePolicy:   req.CachePolicy,
			CacheKeyMode:  req.CacheKeyMode,
		})
		if keyErr != nil {
			return nil, keyErr
		}
		cacheKeys = keys
	}

	// 预先校验多模态槽位可用性与上游地址策略，避免进入并发信号量后再失败。
	if len(q.Images) > 0 && !req.Target.Vision {
		if req.CaptionSlot == nil {
			return nil, contract.NewError(contract.CodeVisionUnsupported, "当前模型不支持图片，且未配置图片转述模型", http.StatusUnprocessableEntity, false)
		}
		if req.CaptionSlot.Disabled {
			return nil, contract.NewError(contract.CodeModelDisabled, "图片转述模型已下架", http.StatusConflict, false)
		}
		if err := s.validateEndpointURL(req.CaptionSlot.Protocol, req.CaptionSlot.BaseURL); err != nil {
			return nil, err
		}
	}
	if len(q.Audios) > 0 && !req.Target.Audio {
		if req.AudioSlot == nil {
			return nil, contract.NewError(contract.CodeAudioUnsupported, "当前模型不支持音频，且未配置音频转写模型", http.StatusUnprocessableEntity, false)
		}
		if req.AudioSlot.Disabled {
			return nil, contract.NewError(contract.CodeModelDisabled, "音频转写模型已下架", http.StatusConflict, false)
		}
		if err := s.validateEndpointURL(req.AudioSlot.Protocol, req.AudioSlot.BaseURL); err != nil {
			return nil, err
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-callCtx.Done():
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return nil, contract.NewError(contract.CodeUpstreamTimeout, "模型调用超时，结果未知", http.StatusGatewayTimeout, true)
		}
		return nil, contract.NewError(contract.CodeRequestCancelled, "请求已取消，模型尚未调用", 499, false)
	}

	audioKeyByIndex := make(map[int]string)
	if cacheKeys != nil {
		for _, item := range cacheKeys.AudioTranscriptionKeys {
			audioKeyByIndex[item.Index] = item.CacheKey
		}
	}

	maxTokens := effectiveMaxOutputTokens(req.Target.MaxOutputTokens, s.limits.MaxOutputTokens, req.Budget.MaxOutputTokens)
	calls := make([]contract.Call, 0, 3)
	usage := contract.Usage{Calls: calls, Complete: true}
	newTranscripts := make([]contract.TranscriptResult, 0)

	partialResp := func() *contract.SolveResponse {
		usage.Calls = calls
		return &contract.SolveResponse{
			RequestID:      req.RequestID,
			Status:         "error",
			Question:       q.TitleText,
			Model:          ModelInfoFromSpec(req.Target),
			Usage:          usage,
			Cacheable:      false,
			CacheKeys:      cacheKeys,
			NewTranscripts: newTranscripts,
			LatencyMS:      max(int64(0), s.now().Sub(start).Milliseconds()),
		}
	}

	var captions []string
	if len(q.Images) > 0 && !req.Target.Vision {
		capSystem, capUser := s.prompts.BuildCaptionPrompt()
		capMax := minInt(512, effectiveMaxOutputTokens(req.CaptionSlot.MaxOutputTokens, s.limits.MaxOutputTokens, 0))
		for _, img := range q.Images {
			result, callErr := s.caller.Chat(callCtx, modelclient.Call{
				Protocol:        req.CaptionSlot.Protocol,
				Vendor:          req.CaptionSlot.Vendor,
				BaseURL:         req.CaptionSlot.BaseURL,
				APIKey:          req.CaptionSlot.APIKey,
				Model:           req.CaptionSlot.Model,
				ReasoningEffort: req.CaptionSlot.ReasoningEffort,
				System:          capSystem,
				Prompt:          capUser,
				Images:          []normalize.Image{img},
				MaxOutputTokens: capMax,
				Temperature:     0.1,
			})
			calls = append(calls, CallFromClientResult("caption", modelSpecID(req.CaptionSlot), result, callErr))
			if callErr != nil {
				return partialResp(), MapUpstreamError(callErr)
			}
			usage.Complete = usage.Complete && result.Usage.Complete
			if text := strings.TrimSpace(result.Content); text != "" {
				captions = append(captions, fmt.Sprintf("[图片%d] %s", img.Index, text))
			}
		}
	}

	var transcripts []string
	if len(q.Audios) > 0 && !req.Target.Audio {
		trSystem, trUser := s.prompts.BuildTranscribePrompt()
		trMax := minInt(2048, effectiveMaxOutputTokens(req.AudioSlot.MaxOutputTokens, s.limits.MaxOutputTokens, 0))
		for _, aud := range q.Audios {
			transKey := audioKeyByIndex[aud.Index]
			if pre, ok := lookupPrecomputedTranscript(req.PrecomputedTranscripts, transKey, aud.Digest); ok {
				transcripts = append(transcripts, fmt.Sprintf("[音频%d] %s", aud.Index, pre))
				continue
			}
			result, callErr := s.caller.Chat(callCtx, modelclient.Call{
				Protocol:        req.AudioSlot.Protocol,
				Vendor:          req.AudioSlot.Vendor,
				BaseURL:         req.AudioSlot.BaseURL,
				APIKey:          req.AudioSlot.APIKey,
				Model:           req.AudioSlot.Model,
				ReasoningEffort: req.AudioSlot.ReasoningEffort,
				System:          trSystem,
				Prompt:          trUser,
				Audios:          []normalize.Audio{aud},
				MaxOutputTokens: trMax,
				Temperature:     0,
			})
			calls = append(calls, CallFromClientResult("transcribe", modelSpecID(req.AudioSlot), result, callErr))
			if callErr != nil {
				return partialResp(), MapUpstreamError(callErr)
			}
			usage.Complete = usage.Complete && result.Usage.Complete
			text := strings.TrimSpace(result.Content)
			if text == "" {
				return partialResp(), contract.NewError(contract.CodeEmptyAnswer, "音频转写未返回有效内容", http.StatusBadGateway, true)
			}
			transcripts = append(transcripts, fmt.Sprintf("[音频%d] %s", aud.Index, text))
			newTranscripts = append(newTranscripts, contract.TranscriptResult{
				Index:         aud.Index,
				AudioDigest:   aud.Digest,
				CacheKey:      transKey,
				ModelID:       modelSpecID(req.AudioSlot),
				PromptVersion: s.promptVersion,
				Transcript:    text,
				Cacheable:     result.Usage.Complete,
			})
		}
	}

	ansSystem, ansUser := s.prompts.BuildAnswerPrompt(q.Type, q.TitleText, normalize.CanonicalOptions(q.Options), captions, transcripts)
	result, callErr := s.caller.Chat(callCtx, modelclient.Call{
		Protocol:        req.Target.Protocol,
		Vendor:          req.Target.Vendor,
		BaseURL:         req.Target.BaseURL,
		APIKey:          req.Target.APIKey,
		Model:           req.Target.Model,
		ReasoningEffort: req.Target.ReasoningEffort,
		System:          ansSystem,
		Prompt:          ansUser,
		Images:          pickImages(q.Images, req.Target.Vision),
		Audios:          pickAudios(q.Audios, req.Target.Audio),
		MaxOutputTokens: maxTokens,
		Temperature:     0,
	})
	calls = append(calls, CallFromClientResult("answer", modelSpecID(&req.Target), result, callErr))
	usage.Calls = calls
	if callErr != nil {
		return partialResp(), MapUpstreamError(callErr)
	}
	usage.Complete = usage.Complete && result.Usage.Complete
	if usage.Complete {
		usage.InputTokens, usage.OutputTokens, usage.TotalTokens, usage.CacheReadTokens, usage.CacheWriteTokens = SumUsage(calls)
		usage.Complete = usage.InputTokens != nil && usage.OutputTokens != nil && usage.TotalTokens != nil
	}

	extracted := s.extractor.Extract(result.Content, result.Reasoning, q.Type)
	if strings.TrimSpace(extracted) == "" {
		return partialResp(), contract.NewError(contract.CodeEmptyAnswer, "模型未返回可提交的答案", http.StatusBadGateway, true)
	}

	status := "answered"
	if !usage.Complete {
		status = "usage_incomplete"
	}
	return &contract.SolveResponse{
		RequestID:      req.RequestID,
		Status:         status,
		Question:       q.TitleText,
		Answer:         extracted,
		Model:          ModelInfoFromSpec(req.Target),
		Usage:          usage,
		Cacheable:      usage.Complete && strings.TrimSpace(extracted) != "",
		CacheKeys:      cacheKeys,
		NewTranscripts: newTranscripts,
		LatencyMS:      max(int64(0), s.now().Sub(start).Milliseconds()),
	}, nil
}

func (s *Solver) validateEndpointURL(protocolName, baseURL string) error {
	proto := strings.TrimSpace(protocolName)
	if proto == "" {
		proto = contract.ProtocolOpenAIChat
	}
	validProto := false
	for _, candidate := range contract.Protocols {
		if proto == candidate {
			validProto = true
			break
		}
	}
	if !validProto {
		return contract.NewError(contract.CodeUnsupportedProtocol, "protocol 无效", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "protocol", "value": proto})
	}
	return netguard.ValidateBaseURLWithPolicy(baseURL, s.networkPolicy, s.allowLoopback)
}

// CheckReachability 检查提供商模型目录接口的网络与认证可达性（0 token）。
func (s *Solver) CheckReachability(ctx context.Context, spec contract.EndpointSpec) error {
	if err := s.validateEndpointURL(spec.Protocol, spec.BaseURL); err != nil {
		return err
	}
	return s.caller.Reachability(ctx, spec.Protocol, spec.BaseURL, spec.APIKey)
}

// DiscoverModels 从上游只读目录发现可用模型；若 vendor 非空则自动使用内置目录补全元数据。
func (s *Solver) DiscoverModels(ctx context.Context, spec contract.EndpointSpec, enrichVendor string) ([]contract.DiscoveredModel, error) {
	if err := s.validateEndpointURL(spec.Protocol, spec.BaseURL); err != nil {
		return nil, err
	}
	items, err := s.caller.DiscoverModels(ctx, spec.Protocol, spec.BaseURL, spec.APIKey)
	if err != nil {
		return nil, err
	}
	vendor := strings.TrimSpace(enrichVendor)
	if vendor == "" {
		vendor = strings.TrimSpace(spec.Vendor)
	}
	if vendor != "" {
		return EnrichDiscoveredModels(items, vendor), nil
	}
	return items, nil
}

// TestEndpoint 无状态执行单次模型连通性（reachability）或功能性（functional）测试。
func (s *Solver) TestEndpoint(ctx context.Context, req contract.EndpointTestRequest) (*contract.TestResult, error) {
	if strings.TrimSpace(req.Target.BaseURL) == "" {
		return nil, contract.NewError(contract.CodeModelNotConfigured, "模型条目不存在或未配置", http.StatusServiceUnavailable, false)
	}
	if req.Kind != "reachability" && req.Kind != "functional" {
		return nil, contract.NewError(contract.CodeInvalidTestKind, "测试类型必须是 reachability 或 functional", http.StatusUnprocessableEntity, false)
	}
	if req.Kind == "functional" && !req.ConfirmCost {
		return nil, contract.NewError(contract.CodeCostConfirmationRequired, "功能性测试会真实调用模型并产生 token 费用，需要显式确认", http.StatusPreconditionRequired, false)
	}
	if err := s.validateEndpointURL(req.Target.Protocol, req.Target.BaseURL); err != nil {
		return nil, err
	}

	start := s.now()
	res := &contract.TestResult{Kind: req.Kind}
	var testErr error
	if req.Kind == "reachability" {
		testCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		testErr = s.caller.Reachability(testCtx, req.Target.Protocol, req.Target.BaseURL, req.Target.APIKey)
		cancel()
		res.Reachable = testErr == nil
	} else {
		testCtx, cancel := context.WithTimeout(ctx, minDuration(s.timeout, 30*time.Second))
		defer cancel()
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		case <-testCtx.Done():
			testErr = contract.NewError(contract.CodeRequestCancelled, "功能测试已取消", 499, false)
		}
		if testErr == nil {
			reply, err := s.caller.Chat(testCtx, modelclient.Call{
				Protocol:        req.Target.Protocol,
				Vendor:          req.Target.Vendor,
				BaseURL:         req.Target.BaseURL,
				APIKey:          req.Target.APIKey,
				Model:           req.Target.Model,
				ReasoningEffort: req.Target.ReasoningEffort,
				System:          "只回复 OK",
				Prompt:          "请回复 OK",
				MaxOutputTokens: 16,
				Temperature:     0,
			})
			testErr = err
			if err == nil && strings.TrimSpace(reply.Content) == "" {
				testErr = contract.NewError(contract.CodeEmptyAnswer, "模型返回空内容", http.StatusBadGateway, true)
			}
			if testErr == nil {
				res.Functional = true
				res.Reachable = true
				call := CallFromClientResult("answer", modelSpecID(&req.Target), reply, nil)
				u := contract.Usage{Complete: reply.Usage.Complete, Calls: []contract.Call{call}}
				if u.Complete {
					u.InputTokens, u.OutputTokens, u.TotalTokens, u.CacheReadTokens, u.CacheWriteTokens = SumUsage(u.Calls)
				}
				res.Usage = &u
			}
		}
	}

	res.LatencyMS = max(int64(0), s.now().Sub(start).Milliseconds())
	if testErr != nil {
		res.Status = "failed"
		structured := contract.AsError(testErr)
		res.ErrorCode = structured.Code
	} else {
		res.Status = "ok"
		if req.Kind == "reachability" {
			res.Reachable = true
		}
	}
	return res, nil
}

// ExtractAnswer 从模型回复中提取答案（legacy=true 保留旧字母收敛，legacy=false 保留单选/判断完整文本）。
func (s *Solver) ExtractAnswer(content, reasoning, kind string, legacy bool) string {
	if legacy {
		return protocol.ExtractAnswer(content, reasoning, kind)
	}
	return s.extractor.Extract(content, reasoning, kind)
}

// LookupCatalog 查询内置模型能力目录。
func (s *Solver) LookupCatalog(vendor, model string) (contract.CatalogMatch, error) {
	cat, err := catalog.Builtin()
	if err != nil {
		return contract.CatalogMatch{}, err
	}
	m := cat.Lookup(vendor, model)
	return contract.CatalogMatch{
		Found:  m.Found,
		Method: m.Method,
		Entry:  catalogEntryToContract(m.Entry),
	}, nil
}

// CatalogVendors 返回内置目录中的全部厂商。
func (s *Solver) CatalogVendors() (map[string]string, error) {
	cat, err := catalog.Builtin()
	if err != nil {
		return nil, err
	}
	return cat.Vendors(), nil
}

// CatalogVendorModels 返回指定厂商的模型能力列表。
func (s *Solver) CatalogVendorModels(vendor string) ([]contract.CatalogEntry, error) {
	cat, err := catalog.Builtin()
	if err != nil {
		return nil, err
	}
	entries := cat.VendorModels(vendor)
	result := make([]contract.CatalogEntry, 0, len(entries))
	for _, entry := range entries {
		result = append(result, catalogEntryToContract(entry))
	}
	return result, nil
}

// EnrichDiscoveredModels 使用内置模型目录补全上游发现结果的显示名、上下文窗口与能力标记。
func EnrichDiscoveredModels(items []contract.DiscoveredModel, vendor string) []contract.DiscoveredModel {
	metadata, err := catalog.Builtin()
	if err != nil {
		return items
	}
	vendor = strings.ToLower(strings.TrimSpace(vendor))
	out := make([]contract.DiscoveredModel, len(items))
	copy(out, items)
	for index := range out {
		match := metadata.Lookup(vendor, out[index].ID)
		if !match.Found {
			continue
		}
		entry := match.Entry
		out[index].MetadataMatched = true
		if entry.Name != "" {
			out[index].DisplayName = entry.Name
		}
		out[index].Context = entry.Context
		capabilities := []string{"text"}
		if entry.Vision {
			capabilities = append(capabilities, "vision")
		}
		if entry.Audio {
			capabilities = append(capabilities, "audio")
		}
		if entry.ToolCall {
			capabilities = append(capabilities, "tool_call")
		}
		if entry.Reasoning {
			capabilities = append(capabilities, "reasoning")
		}
		out[index].Capabilities = capabilities
	}
	return out
}

func catalogEntryToContract(e catalog.Entry) contract.CatalogEntry {
	return contract.CatalogEntry{
		ID:        e.ID,
		Vendor:    e.Vendor,
		Model:     e.Model,
		Name:      e.Name,
		Vision:    e.Vision,
		Audio:     e.Audio,
		ToolCall:  e.ToolCall,
		Reasoning: e.Reasoning,
		Context:   e.Context,
		Canonical: e.Canonical,
		Spec:      e.Spec,
	}
}

// ModelInfoFromSpec 将模型规格转换为不含密钥的公开 ModelInfo。
func ModelInfoFromSpec(spec contract.ModelSpec) contract.ModelInfo {
	caps := []string{"text"}
	if spec.Vision {
		caps = append(caps, "vision")
	}
	if spec.Audio {
		caps = append(caps, "audio")
	}
	if spec.ToolCall {
		caps = append(caps, "tool_call")
	}
	id := modelSpecID(&spec)
	display := spec.DisplayName
	if display == "" {
		display = id
	}
	return contract.ModelInfo{
		OfferingID:   id,
		DisplayName:  display,
		Capabilities: caps,
		Profile: contract.CapabilityProfile{
			Vision:    spec.Vision,
			Audio:     spec.Audio,
			ToolCall:  spec.ToolCall,
			Reasoning: spec.Reasoning,
			Context:   spec.Context,
		},
	}
}

// CallFromClientResult 将单次模型客户端调用结果转换为可序列化 Call 事实。
func CallFromClientResult(slot, modelID string, result modelclient.Result, err error) contract.Call {
	call := contract.Call{
		Slot:             slot,
		ModelID:          modelID,
		Status:           "ok",
		LatencyMS:        result.Latency.Milliseconds(),
		UsageComplete:    result.Usage.Complete,
		InputTokens:      result.Usage.InputTokens,
		OutputTokens:     result.Usage.OutputTokens,
		TotalTokens:      result.Usage.TotalTokens,
		CacheReadTokens:  result.Usage.CacheReadTokens,
		CacheWriteTokens: result.Usage.CacheWriteTokens,
	}
	if err != nil {
		call.Status = "error"
		call.ErrorCode = contract.AsError(err).Code
		if call.ErrorCode == contract.CodeInternalError {
			call.ErrorCode = contract.CodeModelUnavailable
		}
	}
	return call
}

// SumUsage 汇总各槽位 token 用量并执行溢出与非负校验。
func SumUsage(calls []contract.Call) (*int64, *int64, *int64, *int64, *int64) {
	var input, output, total, cacheRead, cacheWrite int64
	cacheReadKnown, cacheWriteKnown := true, true
	for _, call := range calls {
		if call.InputTokens == nil || call.OutputTokens == nil || call.TotalTokens == nil ||
			*call.InputTokens < 0 || *call.OutputTokens < 0 || *call.TotalTokens < 0 ||
			*call.InputTokens > math.MaxInt64-input || *call.OutputTokens > math.MaxInt64-output ||
			*call.TotalTokens > math.MaxInt64-total {
			return nil, nil, nil, nil, nil
		}
		input += *call.InputTokens
		output += *call.OutputTokens
		total += *call.TotalTokens
		if call.CacheReadTokens == nil || *call.CacheReadTokens < 0 || *call.CacheReadTokens > math.MaxInt64-cacheRead {
			cacheReadKnown = false
		} else if cacheReadKnown {
			cacheRead += *call.CacheReadTokens
		}
		if call.CacheWriteTokens == nil || *call.CacheWriteTokens < 0 || *call.CacheWriteTokens > math.MaxInt64-cacheWrite {
			cacheWriteKnown = false
		} else if cacheWriteKnown {
			cacheWrite += *call.CacheWriteTokens
		}
	}
	var readResult, writeResult *int64
	if cacheReadKnown {
		readResult = &cacheRead
	}
	if cacheWriteKnown {
		writeResult = &cacheWrite
	}
	return &input, &output, &total, readResult, writeResult
}

// MapUpstreamError 将上游客户端错误归并为统一结构化业务错误。
func MapUpstreamError(err error) *contract.Error {
	if err == nil {
		return nil
	}
	var structured *contract.Error
	if errors.As(err, &structured) && structured != nil && structured.Code != "" {
		return ErrorFromCode(structured.Code)
	}
	return contract.NewError(contract.CodeModelUnavailable, "模型服务不可用", http.StatusServiceUnavailable, true)
}

// ErrorFromCode 按稳定错误码还原统一错误定义。
func ErrorFromCode(code string) *contract.Error {
	switch code {
	case contract.CodeModelDisabled:
		return contract.NewError(code, "该模型已下架，请重新选择", http.StatusConflict, false)
	case contract.CodeModelUnavailable, contract.CodeModelAuthFailed:
		return contract.NewError(code, "模型服务不可用", http.StatusServiceUnavailable, true)
	case contract.CodeVisionUnsupported:
		return contract.NewError(code, "当前模型不支持图片，且未配置图片转述模型", http.StatusUnprocessableEntity, false)
	case contract.CodeAudioUnsupported:
		return contract.NewError(code, "当前模型不支持音频，且未配置音频转写模型", http.StatusUnprocessableEntity, false)
	case contract.CodeBudgetExceeded:
		return contract.NewError(code, "请求预算超过服务上限", http.StatusUnprocessableEntity, false)
	case contract.CodeUpstreamTimeout:
		return contract.NewError(code, "模型调用超时，结果未知", http.StatusGatewayTimeout, true)
	case contract.CodeUpstreamRateLimited:
		return contract.NewError(code, "模型服务限流，请稍后人工重试", http.StatusTooManyRequests, true)
	case contract.CodeRequestCancelled:
		return contract.NewError(code, "请求已取消，模型结果未知", 499, false)
	case contract.CodeEmptyAnswer:
		return contract.NewError(code, "模型未返回可提交的答案", http.StatusBadGateway, true)
	case contract.CodeResponseTooLarge:
		return contract.NewError(code, "模型响应超过大小上限", http.StatusBadGateway, false)
	case contract.CodeUsageIncomplete:
		return contract.NewError(code, "模型用量不完整，结果待复核", http.StatusBadGateway, false)
	default:
		return contract.NewError(code, "模型调用失败", http.StatusBadGateway, false)
	}
}

func lookupPrecomputedTranscript(table map[string]string, transKey, audioDigest string) (string, bool) {
	if len(table) == 0 {
		return "", false
	}
	if transKey != "" {
		if text := strings.TrimSpace(table[transKey]); text != "" {
			return text, true
		}
	}
	if audioDigest != "" {
		if text := strings.TrimSpace(table[audioDigest]); text != "" {
			return text, true
		}
	}
	return "", false
}

func profileFromSpec(spec *contract.ModelSpec) *normalize.ConfigProfile {
	if spec == nil {
		return nil
	}
	return &normalize.ConfigProfile{
		Protocol:        spec.Protocol,
		Vendor:          spec.Vendor,
		BaseURL:         spec.BaseURL,
		Model:           spec.Model,
		KeyHash:         normalize.HashString(spec.APIKey),
		Vision:          spec.Vision,
		Audio:           spec.Audio,
		MaxOutputTokens: spec.MaxOutputTokens,
	}
}

func modelSpecID(spec *contract.ModelSpec) string {
	if spec == nil {
		return ""
	}
	if strings.TrimSpace(spec.ID) != "" {
		return spec.ID
	}
	return spec.Model
}

func effectiveMaxOutputTokens(modelCap, serverCap, budget int) int {
	effective := serverCap
	if modelCap > 0 && modelCap < effective {
		effective = modelCap
	}
	if budget > 0 && budget < effective {
		effective = budget
	}
	return effective
}

func pickImages(images []normalize.Image, vision bool) []normalize.Image {
	if !vision {
		return nil
	}
	return images
}

func pickAudios(audios []normalize.Audio, audio bool) []normalize.Audio {
	if !audio {
		return nil
	}
	return audios
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
