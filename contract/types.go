package contract

import (
	"bytes"
	"encoding/json"
	"time"
)

// 契约与核心版本常量。
const (
	APIVersion                  = "v1"
	ABIVersion                  = uint32(1)
	DefaultMaxImages            = 8
	DefaultMaxImageBytes        = 5 << 20
	DefaultMaxImagePixels       = 16000000
	DefaultMaxAudios            = 4
	DefaultMaxAudioBytes        = 12 << 20
	DefaultMaxOutputTokens      = 32768
	DefaultConcurrency          = 2
	DefaultTimeout              = 90 * time.Second
	DefaultTimeoutMS            = int64(90000)
	DefaultCacheTTLDays         = 7
	DefaultMaxCacheTTLDays      = 30
	DefaultPromptVersion        = "fork-p1"
	DefaultNormalizationVersion = "fork-n1"
	ChoiceTextV2Suffix          = "/choice-text-v2"
	DefaultMaxResponseBytes     = int64(8 << 20)
)

// 上游模型协议标识。
const (
	ProtocolOpenAIChat        = "openai-chat"
	ProtocolAnthropicMessages = "anthropic-messages"
	ProtocolGeminiGenerate    = "gemini-generate-content"
	ProtocolOllamaChat        = "ollama-chat"
)

// Protocols 是本核心支持的全部上游协议标识。
var Protocols = []string{
	ProtocolOpenAIChat,
	ProtocolAnthropicMessages,
	ProtocolGeminiGenerate,
	ProtocolOllamaChat,
}

// NetworkPolicy 定义上游模型请求的网络边界策略。
type NetworkPolicy string

const (
	// NetworkPolicyServerStrict 适用于多租户后端与 Sidecar：强制 HTTPS、拦截私网/回环/CGNAT/Fake-IP、禁用环境代理。
	NetworkPolicyServerStrict NetworkPolicy = "server_strict"
	// NetworkPolicyServerLocalTest 适用于本地开发与自签名模拟上游测试：放行回环与可选 Fake-IP，仍拦截常规私网。
	NetworkPolicyServerLocalTest NetworkPolicy = "server_local_test"
	// NetworkPolicyClientSystem 适用于移动端与个人桌面端：尊重系统代理与 VPN TUN，放行蜂窝 CGNAT 与局域网 Ollama。
	NetworkPolicyClientSystem NetworkPolicy = "client_system"
	// NetworkPolicyCustom 由调用方注入自定义 HTTP 传输实现，核心层保留响应体上限包装。
	NetworkPolicyCustom NetworkPolicy = "custom_transport"
)

// CacheKeyMode 控制配置摘要与请求指纹的规范编码版本。
type CacheKeyMode string

const (
	// CacheKeyModeV2 采用语言无关的显式长度前缀规范编码（默认）。
	CacheKeyModeV2 CacheKeyMode = "v2"
	// CacheKeyModeV1 兼容 v0.1.0 历史基于 Go 结构体 JSON 的缓存配置与指纹算法。
	CacheKeyModeV1 CacheKeyMode = "v1"
)

// MediaKind 标识跨语言媒体输入的承载形式。
const (
	MediaKindDataURL  = "data_url"
	MediaKindBase64   = "base64"
	MediaKindFilePath = "file_path"
)

// MediaInput 描述单份图片或音频输入，支持 data URL、纯 Base64 或受信任本地文件路径。
// 在 JSON 反序列化时兼容纯字符串（自动视为 data_url）与结构化对象两种形态。
type MediaInput struct {
	Kind string `json:"kind"`
	Data string `json:"data,omitempty"`
	MIME string `json:"mime,omitempty"`
	Path string `json:"path,omitempty"`
}

func (m *MediaInput) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*m = MediaInput{Kind: MediaKindDataURL, Data: s}
		return nil
	}
	type alias MediaInput
	var parsed alias
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return err
	}
	*m = MediaInput(parsed)
	if m.Kind == "" {
		switch {
		case m.Path != "":
			m.Kind = MediaKindFilePath
		case m.Data != "":
			if bytes.HasPrefix([]byte(m.Data), []byte("data:")) {
				m.Kind = MediaKindDataURL
			} else {
				m.Kind = MediaKindBase64
			}
		}
	}
	return nil
}

// QuestionInput 描述待作答的题目输入。
// Images/Audios 保留对 v0.1.0 data URL 字符串数组的完全兼容；ImageInputs/AudioInputs 支持扩展媒体载体。
type QuestionInput struct {
	Title       string       `json:"title"`
	Options     string       `json:"options"`
	Type        string       `json:"type"`
	Images      []string     `json:"images,omitempty"`
	Audios      []string     `json:"audios,omitempty"`
	ImageInputs []MediaInput `json:"image_inputs,omitempty"`
	AudioInputs []MediaInput `json:"audio_inputs,omitempty"`
}

// Budget 限制单次请求的模型输出 token 上限。
type Budget struct {
	MaxOutputTokens int `json:"max_output_tokens"`
}

// CachePolicy 控制单次请求的精确缓存读写与有效期。
type CachePolicy struct {
	Allow   bool `json:"allow"`
	TTLDays int  `json:"ttl_days"`
}

// LimitsConfig 是面向跨语言序列化与配置驱动的限制参数（时长以毫秒表示）。
type LimitsConfig struct {
	MaxImages       int   `json:"max_images,omitempty"`
	MaxImageBytes   int64 `json:"max_image_bytes,omitempty"`
	MaxImagePixels  int64 `json:"max_image_pixels,omitempty"`
	MaxAudios       int   `json:"max_audios,omitempty"`
	MaxAudioBytes   int64 `json:"max_audio_bytes,omitempty"`
	MaxOutputTokens int   `json:"max_output_tokens,omitempty"`
	Concurrency     int   `json:"concurrency,omitempty"`
	TimeoutMS       int64 `json:"timeout_ms,omitempty"`
}

// CacheConfig 是可序列化的缓存策略配置。
type CacheConfig struct {
	TTLDays       int  `json:"ttl_days,omitempty"`
	MaxTTLDays    int  `json:"max_ttl_days,omitempty"`
	SharedEnabled bool `json:"shared_enabled,omitempty"`
}

// ClientConfig 是可序列化的上游模型客户端配置。
type ClientConfig struct {
	NetworkPolicy       NetworkPolicy `json:"network_policy,omitempty"`
	AllowLoopback       bool          `json:"allow_loopback,omitempty"`
	AllowFakeIP         bool          `json:"allow_fake_ip,omitempty"`
	AllowLocalFileMedia bool          `json:"allow_local_file_media,omitempty"`
	CAFile              string        `json:"ca_file,omitempty"`
	CAPEM               string        `json:"ca_pem,omitempty"`
	TimeoutMS           int64         `json:"timeout_ms,omitempty"`
	MaxResponseBytes    int64         `json:"max_response_bytes,omitempty"`
}

// ModelSpec 描述单次无状态调用或注册表中的模型连接与能力规格。
// 在对外响应或视图结构中不得包含 APIKey。
type ModelSpec struct {
	ID              string `json:"id"`
	DisplayName     string `json:"display_name,omitempty"`
	Protocol        string `json:"protocol,omitempty"`
	Vendor          string `json:"vendor,omitempty"`
	BaseURL         string `json:"base_url,omitempty"`
	APIKey          string `json:"api_key,omitempty"`
	Model           string `json:"model"`
	Vision          bool   `json:"vision,omitempty"`
	Audio           bool   `json:"audio,omitempty"`
	ToolCall        bool   `json:"tool_call,omitempty"`
	Reasoning       bool   `json:"reasoning,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	Context         int    `json:"context,omitempty"`
	Disabled        bool   `json:"disabled,omitempty"`
	MaxOutputTokens int    `json:"max_output_tokens,omitempty"`
}

// EndpointSpec 描述独立上游探测或目录发现连接参数。
type EndpointSpec struct {
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"api_key,omitempty"`
	Vendor   string `json:"vendor,omitempty"`
}

// EndpointTestRequest 描述无状态单次模型端点连通性或功能性测试入参。
type EndpointTestRequest struct {
	Target      ModelSpec `json:"target"`
	Kind        string    `json:"kind"`
	ConfirmCost bool      `json:"confirm_cost"`
}

// PreparedImage 描述规范化后的单张图片元数据（不包含原始二进制字节）。
type PreparedImage struct {
	Index        int    `json:"index"`
	MIME         string `json:"mime"`
	Width        int64  `json:"width"`
	Height       int64  `json:"height"`
	Digest       string `json:"digest"`
	OriginalSize int    `json:"original_size"`
}

// PreparedAudio 描述规范化后的单段音频元数据（不包含原始二进制字节）。
type PreparedAudio struct {
	Index        int    `json:"index"`
	MIME         string `json:"mime"`
	Format       string `json:"format"`
	Digest       string `json:"digest"`
	OriginalSize int    `json:"original_size"`
}

// PreparedQuestion 是规范化与媒体魔数校验后的确定性结果。
type PreparedQuestion struct {
	Type             string          `json:"type"`
	TitleText        string          `json:"title_text"`
	CanonicalOptions string          `json:"canonical_options"`
	ImagesDigest     string          `json:"images_digest"`
	AudiosDigest     string          `json:"audios_digest"`
	AudioDigests     []string        `json:"audio_digests"`
	Images           []PreparedImage `json:"images"`
	Audios           []PreparedAudio `json:"audios"`
}

// CacheKeyInput 是无状态缓存键计算入参。
type CacheKeyInput struct {
	Question             QuestionInput `json:"question"`
	Target               ModelSpec     `json:"target"`
	CaptionSlot          *ModelSpec    `json:"caption_slot,omitempty"`
	AudioSlot            *ModelSpec    `json:"audio_slot,omitempty"`
	CacheScope           string        `json:"cache_scope,omitempty"`
	CacheScopeKey        string        `json:"cache_scope_key,omitempty"`
	Budget               Budget        `json:"budget,omitempty"`
	CachePolicy          *CachePolicy  `json:"cache_policy,omitempty"`
	PromptVersion        string        `json:"prompt_version,omitempty"`
	NormalizationVersion string        `json:"normalization_version,omitempty"`
	CacheKeyMode         CacheKeyMode  `json:"cache_key_mode,omitempty"`
}

// AudioTranscriptionKey 描述单段音频对应的转写缓存键与索引信息。
type AudioTranscriptionKey struct {
	Index       int    `json:"index"`
	AudioDigest string `json:"audio_digest"`
	CacheKey    string `json:"cache_key"`
}

// CacheKeys 是确定性缓存键与摘要计算输出。
type CacheKeys struct {
	NormalizationVersion    string                  `json:"normalization_version"`
	PromptVersion           string                  `json:"prompt_version"`
	CacheKeyMode            CacheKeyMode            `json:"cache_key_mode"`
	Scope                   string                  `json:"scope"`
	ScopeKeyHash            string                  `json:"scope_key_hash"`
	EffectiveMaxOutputToken int                     `json:"effective_max_output_tokens"`
	ConfigDigest            string                  `json:"config_digest"`
	BaseCacheKey            string                  `json:"base_cache_key"`
	ExactCacheKey           string                  `json:"exact_cache_key"`
	AudioTranscriptionKeys  []AudioTranscriptionKey `json:"audio_transcription_keys"`
	Prepared                PreparedQuestion        `json:"prepared"`
}

// SolveRequest 是 L1 无状态执行内核的单次作答入参。
type SolveRequest struct {
	RequestID              string            `json:"request_id,omitempty"`
	Question               QuestionInput     `json:"question"`
	Target                 ModelSpec         `json:"target"`
	CaptionSlot            *ModelSpec        `json:"caption_slot,omitempty"`
	AudioSlot              *ModelSpec        `json:"audio_slot,omitempty"`
	Budget                 Budget            `json:"budget,omitempty"`
	CacheScope             string            `json:"cache_scope,omitempty"`
	CacheScopeKey          string            `json:"cache_scope_key,omitempty"`
	CachePolicy            *CachePolicy      `json:"cache_policy,omitempty"`
	CacheKeyMode           CacheKeyMode      `json:"cache_key_mode,omitempty"`
	PrecomputedTranscripts map[string]string `json:"precomputed_transcripts,omitempty"`
}

// TranscriptResult 描述本次求解中新产生的音频逐字转写，供宿主按需写入本地转写缓存。
type TranscriptResult struct {
	Index         int    `json:"index"`
	AudioDigest   string `json:"audio_digest"`
	CacheKey      string `json:"cache_key,omitempty"`
	ModelID       string `json:"model_id"`
	PromptVersion string `json:"prompt_version"`
	Transcript    string `json:"transcript"`
	Cacheable     bool   `json:"cacheable"`
}

// SolveResponse 是 L1 无状态执行内核的单次作答输出。
type SolveResponse struct {
	RequestID      string             `json:"request_id,omitempty"`
	Status         string             `json:"status"`
	Question       string             `json:"question"`
	Answer         string             `json:"answer,omitempty"`
	Model          ModelInfo          `json:"model"`
	Usage          Usage              `json:"usage"`
	Cacheable      bool               `json:"cacheable"`
	CacheKeys      *CacheKeys         `json:"cache_keys,omitempty"`
	NewTranscripts []TranscriptResult `json:"new_transcripts"`
	LatencyMS      int64              `json:"latency_ms"`
}

// Request 是 L2 有状态编排引擎的结构化作答请求。
type Request struct {
	RequestID       string        `json:"request_id"`
	ModelOfferingID string        `json:"model_offering_id"`
	Mode            string        `json:"mode"`
	CacheScope      string        `json:"cache_scope"`
	CacheScopeKey   string        `json:"cache_scope_key"`
	Question        QuestionInput `json:"question"`
	Budget          Budget        `json:"budget"`
	CachePolicy     *CachePolicy  `json:"cache_policy,omitempty"`
}

// ModelInfo 描述实际参与作答的模型摘要。
type ModelInfo struct {
	OfferingID   string            `json:"offering_id"`
	DisplayName  string            `json:"display_name"`
	Capabilities []string          `json:"capabilities"`
	Profile      CapabilityProfile `json:"profile"`
}

// CapabilityProfile 描述模型的能力画像快照。
type CapabilityProfile struct {
	Vision    bool `json:"vision"`
	Audio     bool `json:"audio"`
	ToolCall  bool `json:"tool_call"`
	Reasoning bool `json:"reasoning"`
	Context   int  `json:"context"`
}

// CacheInfo 描述本次请求是否命中精确缓存及对应条目信息。
type CacheInfo struct {
	Hit       bool       `json:"hit"`
	EntryID   *string    `json:"entry_id"`
	CreatedAt *time.Time `json:"created_at"`
}

// Call 描述单次上游模型槽位（answer / caption / transcribe）调用的用量事实。
type Call struct {
	Slot             string `json:"slot"`
	ModelID          string `json:"model_id,omitempty"`
	InputTokens      *int64 `json:"input_tokens"`
	OutputTokens     *int64 `json:"output_tokens"`
	TotalTokens      *int64 `json:"total_tokens"`
	CacheReadTokens  *int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
	UsageComplete    bool   `json:"usage_complete"`
	Status           string `json:"status"`
	LatencyMS        int64  `json:"latency_ms"`
	ErrorCode        string `json:"error_code,omitempty"`
}

// Usage 汇总一次作答请求的全部 token 用量与完整性标记。
type Usage struct {
	InputTokens      *int64 `json:"input_tokens"`
	OutputTokens     *int64 `json:"output_tokens"`
	TotalTokens      *int64 `json:"total_tokens"`
	CacheReadTokens  *int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
	Complete         bool   `json:"complete"`
	Calls            []Call `json:"calls"`
}

// Response 是一次作答请求的完整结果。
type Response struct {
	RequestID string    `json:"request_id"`
	Status    string    `json:"status"`
	Question  string    `json:"question"`
	Answer    string    `json:"answer,omitempty"`
	Model     ModelInfo `json:"model"`
	Mode      string    `json:"mode"`
	Cache     CacheInfo `json:"cache"`
	Usage     Usage     `json:"usage"`
	LatencyMS int64     `json:"latency_ms"`
}

// ModelView 描述注册表中模型的对外视图。
type ModelView struct {
	ID           string            `json:"id"`
	DisplayName  string            `json:"display_name"`
	Capabilities []string          `json:"capabilities"`
	Profile      CapabilityProfile `json:"profile"`
	Enabled      bool              `json:"enabled"`
	Health       string            `json:"health"`
}

// TestResult 描述一次模型连通性或功能性测试结果。
type TestResult struct {
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Reachable  bool   `json:"reachable"`
	Functional bool   `json:"functional"`
	LatencyMS  int64  `json:"latency_ms"`
	ErrorCode  string `json:"error_code,omitempty"`
	Usage      *Usage `json:"usage,omitempty"`
}

// RequestStatus 是幂等键对应的当前状态快照。
type RequestStatus struct {
	State     string    `json:"state"`
	ErrorCode string    `json:"error_code"`
	CreatedAt time.Time `json:"created_at"`
	Response  *Response `json:"response,omitempty"`
}

// DiscoveredModel 是上游模型目录中的公开元数据，不包含任何密钥或请求内容。
type DiscoveredModel struct {
	ID                string   `json:"id"`
	DisplayName       string   `json:"display_name"`
	OwnedBy           string   `json:"owned_by,omitempty"`
	Capabilities      []string `json:"capabilities,omitempty"`
	Context           int      `json:"context,omitempty"`
	MetadataMatched   bool     `json:"metadata_matched,omitempty"`
	ConfiguredModelID string   `json:"configured_model_id,omitempty"`
}

// CatalogEntry 是模型能力目录中的单个公开条目。
type CatalogEntry struct {
	ID        string `json:"id"`
	Vendor    string `json:"vendor"`
	Model     string `json:"model"`
	Name      string `json:"name"`
	Vision    bool   `json:"vision"`
	Audio     bool   `json:"audio"`
	ToolCall  bool   `json:"tool_call"`
	Reasoning bool   `json:"reasoning"`
	Context   int    `json:"context"`
	Canonical string `json:"canonical,omitempty"`
	Spec      bool   `json:"spec,omitempty"`
}

// CatalogMatch 是模型能力查询结果。
type CatalogMatch struct {
	Found  bool         `json:"found"`
	Method string       `json:"method,omitempty"`
	Entry  CatalogEntry `json:"entry"`
}

// CatalogInfo 描述内置模型元数据快照概要。
type CatalogInfo struct {
	Available   bool   `json:"available"`
	Generated   string `json:"generated,omitempty"`
	VendorCount int    `json:"vendor_count"`
	ModelCount  int    `json:"model_count"`
}

// MetaInfo 描述当前运行时核心的版本、协议与默认约束。
type MetaInfo struct {
	APIVersion           string       `json:"api_version"`
	ABIVersion           uint32       `json:"abi_version"`
	CoreVersion          string       `json:"core_version,omitempty"`
	Protocols            []string     `json:"protocols"`
	PromptVersion        string       `json:"prompt_version"`
	NormalizationVersion string       `json:"normalization_version"`
	CacheKeyMode         CacheKeyMode `json:"cache_key_mode"`
	NetworkPolicy        string       `json:"network_policy"`
	EngineEnabled        bool         `json:"engine_enabled"`
	Limits               LimitsConfig `json:"limits"`
	Catalog              CatalogInfo  `json:"catalog"`
}

// RuntimeConfig 用于跨语言创建 bridge / C-ABI / Sidecar 运行时实例。
type RuntimeConfig struct {
	Client               ClientConfig `json:"client,omitempty"`
	Limits               LimitsConfig `json:"limits,omitempty"`
	Cache                CacheConfig  `json:"cache,omitempty"`
	PromptVersion        string       `json:"prompt_version,omitempty"`
	NormalizationVersion string       `json:"normalization_version,omitempty"`
	CacheKeyMode         CacheKeyMode `json:"cache_key_mode,omitempty"`
	EnableEngine         bool         `json:"enable_engine,omitempty"`
	Models               []ModelSpec  `json:"models,omitempty"`
	DefaultModelID       string       `json:"default_model_id,omitempty"`
	CaptionModelID       string       `json:"caption_model_id,omitempty"`
	AudioModelID         string       `json:"audio_model_id,omitempty"`
}

// EnvelopeRequest 是跨语言统一调度总线的请求信封。
type EnvelopeRequest struct {
	APIVersion string          `json:"api_version,omitempty"`
	CallID     string          `json:"call_id,omitempty"`
	Method     string          `json:"method"`
	TimeoutMS  int64           `json:"timeout_ms,omitempty"`
	Payload    json.RawMessage `json:"payload,omitempty"`
}

// EnvelopeMeta 携带单次总线调用的附加观测信息。
type EnvelopeMeta struct {
	LatencyMS int64 `json:"latency_ms"`
}

// EnvelopeResponse 是跨语言统一调度总线的响应信封。
type EnvelopeResponse struct {
	APIVersion string       `json:"api_version"`
	CallID     string       `json:"call_id,omitempty"`
	OK         bool         `json:"ok"`
	Data       any          `json:"data,omitempty"`
	Error      *Error       `json:"error,omitempty"`
	Meta       EnvelopeMeta `json:"meta"`
}

// RequestRecord 保存一次幂等请求的状态与最终响应快照。
type RequestRecord struct {
	IdempotencyKey string          `json:"idempotency_key"`
	RequestID      string          `json:"request_id"`
	Fingerprint    string          `json:"fingerprint"`
	State          string          `json:"state"`
	Response       json.RawMessage `json:"response,omitempty"`
	ErrorCode      string          `json:"error_code,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
}

// CacheEntry 表示一条精确答案缓存事实。
type CacheEntry struct {
	ID                   string        `json:"id"`
	CacheKey             string        `json:"cache_key"`
	OfferingID           string        `json:"offering_id"`
	PromptVersion        string        `json:"prompt_version"`
	NormalizationVersion string        `json:"normalization_version"`
	Scope                string        `json:"scope"`
	ScopeKeyHash         string        `json:"scope_key_hash"`
	QuestionTitle        string        `json:"question_title"`
	QuestionOptions      string        `json:"question_options"`
	QuestionType         string        `json:"question_type"`
	ImagesDigest         string        `json:"images_digest"`
	AudiosDigest         string        `json:"audios_digest"`
	AudioDigests         []string      `json:"audio_digests"`
	Answer               string        `json:"answer"`
	SourceRequestID      string        `json:"source_request_id"`
	ExpiresAt            time.Time     `json:"expires_at"`
	InvalidatedAt        *time.Time    `json:"invalidated_at,omitempty"`
	InvalidationReason   string        `json:"invalidation_reason,omitempty"`
	InvalidatedBy        string        `json:"invalidated_by,omitempty"`
	CreatedAt            time.Time     `json:"created_at"`
	MaxAgeMS             int64         `json:"max_age_ms,omitempty"`
	MaxAge               time.Duration `json:"-"`
}

// EffectiveMaxAge 返回有效的最大存活时长（优先取 MaxAge，其次取 MaxAgeMS）。
func (c CacheEntry) EffectiveMaxAge() time.Duration {
	if c.MaxAge > 0 {
		return c.MaxAge
	}
	if c.MaxAgeMS > 0 {
		return time.Duration(c.MaxAgeMS) * time.Millisecond
	}
	return 0
}

// AudioTranscription 表示一条按范围隔离的音频逐字转写缓存事实。
type AudioTranscription struct {
	ID              string        `json:"id"`
	CacheKey        string        `json:"cache_key"`
	Scope           string        `json:"scope"`
	ScopeKeyHash    string        `json:"scope_key_hash"`
	AudioDigest     string        `json:"audio_digest"`
	ModelID         string        `json:"model_id"`
	PromptVersion   string        `json:"prompt_version"`
	Transcript      string        `json:"transcript"`
	SourceRequestID string        `json:"source_request_id"`
	ExpiresAt       time.Time     `json:"expires_at"`
	CreatedAt       time.Time     `json:"created_at"`
	MaxAgeMS        int64         `json:"max_age_ms,omitempty"`
	MaxAge          time.Duration `json:"-"`
}

// EffectiveMaxAge 返回有效的最大存活时长（优先取 MaxAge，其次取 MaxAgeMS）。
func (a AudioTranscription) EffectiveMaxAge() time.Duration {
	if a.MaxAge > 0 {
		return a.MaxAge
	}
	if a.MaxAgeMS > 0 {
		return time.Duration(a.MaxAgeMS) * time.Millisecond
	}
	return 0
}

// ModelCall 记录一次真实上游模型调用的槽位与用量事实。
type ModelCall struct {
	ID            string `json:"id"`
	RequestID     string `json:"request_id"`
	Slot          string `json:"slot"`
	ModelID       string `json:"model_id"`
	InputTokens   *int64 `json:"input_tokens"`
	OutputTokens  *int64 `json:"output_tokens"`
	TotalTokens   *int64 `json:"total_tokens"`
	UsageComplete bool   `json:"usage_complete"`
	Status        string `json:"status"`
	LatencyMS     int64  `json:"latency_ms"`
	ErrorCode     string `json:"error_code,omitempty"`
}

// QueryFact 记录一次作答请求的最终汇总事实。
type QueryFact struct {
	RequestID      string          `json:"request_id"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	OfferingID     string          `json:"offering_id"`
	Mode           string          `json:"mode"`
	Scope          string          `json:"scope"`
	ScopeKeyHash   string          `json:"scope_key_hash"`
	Status         string          `json:"status"`
	Answer         string          `json:"answer,omitempty"`
	CacheHit       bool            `json:"cache_hit"`
	CacheEntryID   *string         `json:"cache_entry_id,omitempty"`
	CacheCreatedAt *time.Time      `json:"cache_created_at,omitempty"`
	Usage          json.RawMessage `json:"usage,omitempty"`
	LatencyMS      int64           `json:"latency_ms"`
	CreatedAt      time.Time       `json:"created_at"`
	CompletedAt    time.Time       `json:"completed_at"`
}

// ModelTest 记录一次模型连通性或功能性测试结果。
type ModelTest struct {
	ID            string    `json:"id"`
	ModelID       string    `json:"model_id"`
	Kind          string    `json:"kind"`
	Status        string    `json:"status"`
	ErrorCode     string    `json:"error_code,omitempty"`
	LatencyMS     int64     `json:"latency_ms"`
	CostConfirmed bool      `json:"cost_confirmed"`
	CreatedAt     time.Time `json:"created_at"`
}
