package tiku

import (
	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/answer"
	"github.com/onprs/ByebyeOCS-Tiku/internal/catalog"
	"github.com/onprs/ByebyeOCS-Tiku/internal/media"
	"github.com/onprs/ByebyeOCS-Tiku/internal/modelclient"
	"github.com/onprs/ByebyeOCS-Tiku/internal/models"
	"github.com/onprs/ByebyeOCS-Tiku/internal/netguard"
	"github.com/onprs/ByebyeOCS-Tiku/internal/normalize"
	"github.com/onprs/ByebyeOCS-Tiku/internal/protocol"
	"github.com/onprs/ByebyeOCS-Tiku/solver"
)

// 上游模型协议标识。
const (
	ProtocolOpenAIChat        = contract.ProtocolOpenAIChat
	ProtocolAnthropicMessages = contract.ProtocolAnthropicMessages
	ProtocolGeminiGenerate    = contract.ProtocolGeminiGenerate
	ProtocolOllamaChat        = contract.ProtocolOllamaChat
)

// Protocols 是本核心支持的全部上游协议标识。
var Protocols = contract.Protocols

// 网络边界策略与缓存键规范版本常量。
type (
	NetworkPolicy = contract.NetworkPolicy
	CacheKeyMode  = contract.CacheKeyMode
)

const (
	NetworkPolicyServerStrict    = contract.NetworkPolicyServerStrict
	NetworkPolicyServerLocalTest = contract.NetworkPolicyServerLocalTest
	NetworkPolicyClientSystem    = contract.NetworkPolicyClientSystem
	NetworkPolicyCustom          = contract.NetworkPolicyCustom

	CacheKeyModeV2 = contract.CacheKeyModeV2
	CacheKeyModeV1 = contract.CacheKeyModeV1
)

// 作答引擎的默认限制与版本常量。
const (
	DefaultMaxImages            = answer.DefaultMaxImages
	DefaultMaxImageBytes        = answer.DefaultMaxImageBytes
	DefaultMaxImagePixels       = answer.DefaultMaxImagePixels
	DefaultMaxAudios            = answer.DefaultMaxAudios
	DefaultMaxAudioBytes        = answer.DefaultMaxAudioBytes
	DefaultMaxOutputTokens      = answer.DefaultMaxOutputTokens
	DefaultConcurrency          = answer.DefaultConcurrency
	DefaultTimeout              = answer.DefaultTimeout
	DefaultCacheTTLDays         = answer.DefaultCacheTTLDays
	DefaultMaxCacheTTLDays      = answer.DefaultMaxCacheTTLDays
	DefaultPromptVersion        = answer.DefaultPromptVersion
	DefaultNormalizationVersion = answer.DefaultNormalizationVersion
)

// ModelIDPattern 约束模型与提供商的稳定内部标识格式。
var ModelIDPattern = models.ModelIDPattern

// Model 描述运行时上游模型规格，不包含私密密钥明文。
type Model = models.Model

// ModelProvider 抽象运行时模型目录与快照解析接口。
type ModelProvider = models.Provider

// Registry 保存线程安全且可原子热替换的模型与密钥快照。
type Registry = models.Registry

// NewRegistry 创建运行时模型注册表。
func NewRegistry(items []Model, keys map[string]string) *Registry {
	return models.New(items, keys)
}

// ValidateConnection 校验上游协议、地址与密钥要求。
func ValidateConnection(protocolName, baseURL string, hasKey, allowLoopback bool) error {
	return models.ValidateConnection(protocolName, baseURL, hasKey, allowLoopback)
}

// ValidateConnectionWithPolicy 按指定网络策略校验连接配置。
func ValidateConnectionWithPolicy(protocolName, baseURL string, hasKey bool, policy NetworkPolicy, allowLoopback bool) error {
	return models.ValidateConnectionWithPolicy(protocolName, baseURL, hasKey, policy, allowLoopback)
}

// ValidateBaseURL 校验上游服务地址；默认要求 HTTPS。
func ValidateBaseURL(raw string, allowLoopback bool) error {
	return models.ValidateBaseURL(raw, allowLoopback)
}

// ValidateBaseURLWithPolicy 按指定网络策略校验上游服务地址。
func ValidateBaseURLWithPolicy(raw string, policy NetworkPolicy, allowLoopback bool) error {
	return models.ValidateBaseURLWithPolicy(raw, policy, allowLoopback)
}

// IsLoopbackHost 判断主机名是否为 localhost 或回环 IP。
func IsLoopbackHost(host string) bool {
	return models.IsLoopbackHost(host)
}

// Capability 描述模型的能力画像。
type Capability = protocol.Capability

// HTTPDoer 抽象最小 HTTP 执行接口，便于注入移动端原生网络栈或企业网关传输层。
type HTTPDoer = netguard.HTTPDoer

// Caller 抽象多协议上游模型调用与目录发现接口。
type Caller = modelclient.Caller

// ClientOptions 配置带分层网络边界与可选私有 CA 的模型客户端。
type ClientOptions = modelclient.Options

// Client 是受分层网络边界约束的多协议上游模型客户端。
type Client = modelclient.Client

// ClientCall 是单次非流式模型调用入参。
type ClientCall = modelclient.Call

// ClientResult 是单次模型调用返回的文本、推理内容、用量与耗时。
type ClientResult = modelclient.Result

// ClientTokenUsage 描述单次模型调用的 token 统计与完整性。
type ClientTokenUsage = modelclient.TokenUsage

// ClientError 是脱敏后的统一结构化上游调用错误。
type ClientError = modelclient.Error

// DiscoveredModel 是从上游目录读取到的模型公开元数据。
type DiscoveredModel = modelclient.DiscoveredModel

// NewClient 构造受分层网络边界、重定向禁止与响应体上限保护的模型客户端。
func NewClient(opts ClientOptions) (*Client, error) {
	return modelclient.NewWithOptions(opts)
}

// Catalog 是内置模型能力元数据索引。
type Catalog = catalog.Catalog

// CatalogEntry 是索引中的单个模型能力条目。
type CatalogEntry = catalog.Entry

// CatalogMatch 是元数据索引的查询结果。
type CatalogMatch = catalog.Match

// BuiltinCatalog 返回随核心库内置的 models.dev 模型能力索引。
func BuiltinCatalog() (*Catalog, error) {
	return catalog.Builtin()
}

// EnrichDiscoveredModels 按内置模型元数据目录补全上游发现结果的显示名、上下文与能力标记。
func EnrichDiscoveredModels(items []DiscoveredModel, vendor string) []DiscoveredModel {
	return solver.EnrichDiscoveredModels(items, vendor)
}

// NormalizeLimits 约束规范化阶段的图片与音频规模。
type NormalizeLimits = normalize.Limits

// NormalizedQuestion 是经过确定性清洗和媒体解码后的题目表示。
type NormalizedQuestion = normalize.Question

// NormalizedImage 是已校验并摘要化的题目图片。
type NormalizedImage = normalize.Image

// NormalizedAudio 是已嗅探格式并摘要化的题目音频。
type NormalizedAudio = normalize.Audio

// PrepareQuestion 校验并规范化纯文本或含图片题目。
func PrepareQuestion(title, options, questionType string, rawImages []string, limits NormalizeLimits) (NormalizedQuestion, error) {
	return normalize.Prepare(title, options, questionType, rawImages, limits)
}

// PrepareQuestionWithMedia 校验并规范化包含图片与音频的题目。
func PrepareQuestionWithMedia(title, options, questionType string, rawImages, rawAudios []string, limits NormalizeLimits) (NormalizedQuestion, error) {
	return normalize.PrepareWithMedia(title, options, questionType, rawImages, rawAudios, limits)
}

// CanonicalText 去除 HTML 标签、反转义并折叠空白。
func CanonicalText(value string) string {
	return normalize.CanonicalText(value)
}

// CanonicalOptions 统一换行并去除行尾空白，保持选项原始顺序。
func CanonicalOptions(value string) string {
	return normalize.CanonicalOptions(value)
}

// ImagesDigest 计算图片列表的顺序敏感 SHA-256 摘要。
func ImagesDigest(images []NormalizedImage) string {
	return normalize.ImagesDigest(images)
}

// AudiosDigest 计算音频列表的顺序敏感 SHA-256 摘要。
func AudiosDigest(audios []NormalizedAudio) string {
	return normalize.AudiosDigest(audios)
}

// AudioDigestList 提取去重后的单段音频 SHA-256 摘要列表。
func AudioDigestList(audios []NormalizedAudio) []string {
	return normalize.AudioDigestList(audios)
}

// CacheKey 生成精确答案缓存键（无音频版本）。
func CacheKey(offeringID, promptVersion, normalizationVersion, scope, scopeKeyHash, title, options, questionType string, images []NormalizedImage) string {
	return normalize.CacheKey(offeringID, promptVersion, normalizationVersion, scope, scopeKeyHash, title, options, questionType, images)
}

// CacheKeyWithMedia 生成包含音频顺序摘要的精确答案缓存键。
func CacheKeyWithMedia(offeringID, promptVersion, normalizationVersion, scope, scopeKeyHash, title, options, questionType string, images []NormalizedImage, audios []NormalizedAudio) string {
	return normalize.CacheKeyWithMedia(offeringID, promptVersion, normalizationVersion, scope, scopeKeyHash, title, options, questionType, images, audios)
}

// ScopeKeyHash 计算缓存范围键的单向摘要。
func ScopeKeyHash(scope, key string) string {
	return normalize.ScopeKeyHash(scope, key)
}

// ImageProcessor 抽象图片校验与缩放处理器。
type ImageProcessor = media.ImageProcessor

// InlineImageLimits 约束 Base64 内联图片解码限制。
type InlineImageLimits = media.InlineImageLimits

// DecodeInlineImage 校验并解码 Base64 图片 data URL。
func DecodeInlineImage(raw string, limits InlineImageLimits) ([]byte, error) {
	return media.DecodeInlineImage(raw, limits)
}

// InlineAudioLimits 约束 Base64 内联音频解码限制。
type InlineAudioLimits = media.InlineAudioLimits

// DecodeInlineAudio 校验并解码 Base64 音频 data URL，返回原始字节、真实 MIME 与短格式名。
func DecodeInlineAudio(raw string, limits InlineAudioLimits) ([]byte, string, string, error) {
	return media.DecodeInlineAudio(raw, limits)
}

// SniffAudioFormat 按文件头魔数识别受支持的音频容器格式。
func SniffAudioFormat(data []byte) (mime string, format string, err error) {
	return media.SniffAudioFormat(data)
}

// ExtractAnswer 从模型输出提取 <answer> 标签并按题型收敛（兼容字母格式）。
func ExtractAnswer(content, reasoning, kind string) string {
	return protocol.ExtractAnswer(content, reasoning, kind)
}

// ExtractAnswerText 只提取 <answer> 标签正文，不进行字母收敛。
func ExtractAnswerText(content, reasoning string) string {
	return protocol.ExtractAnswerText(content, reasoning)
}

// ExtractSubmissionAnswer 保留单选与判断的完整选项文本，避免英文选项被截断为首字母。
func ExtractSubmissionAnswer(content, reasoning, kind string) string {
	return answer.ExtractSubmissionAnswer(content, reasoning, kind)
}

// L1 无状态执行内核导出。
type (
	Solver              = solver.Solver
	SolverOptions       = solver.Options
	PromptBuilder       = solver.PromptBuilder
	AnswerExtractor     = solver.AnswerExtractor
	MediaInput          = contract.MediaInput
	ModelSpec           = contract.ModelSpec
	EndpointSpec        = contract.EndpointSpec
	EndpointTestRequest = contract.EndpointTestRequest
	PreparedQuestion    = contract.PreparedQuestion
	CacheKeyInput       = contract.CacheKeyInput
	CacheKeys           = contract.CacheKeys
	SolveRequest        = contract.SolveRequest
	SolveResponse       = contract.SolveResponse
	TranscriptResult    = contract.TranscriptResult
	LimitsConfig        = contract.LimitsConfig
	ClientConfig        = contract.ClientConfig
	MetaInfo            = contract.MetaInfo
)

// NewSolver 构造 L1 无状态执行内核。
func NewSolver(opts SolverOptions) (*Solver, error) {
	return solver.New(opts)
}

// Engine 是 L2 有状态作答、精确缓存、幂等与用量汇总核心引擎。
type Engine = answer.Service

// Options 配置核心作答引擎。
type Options = answer.Options

// Limits 约束单次作答请求的媒体、输出预算、并发与超时。
type Limits = answer.Limits

// CacheOptions 配置精确缓存与共享缓存策略。
type CacheOptions = answer.CacheOptions

// NewEngine 构造 L2 有状态作答引擎。
func NewEngine(opts Options) (*Engine, error) {
	return answer.New(opts)
}

// QuestionInput 描述待作答的题目输入。
type QuestionInput = answer.QuestionInput

// Budget 限制单次请求的模型输出 token 上限。
type Budget = answer.Budget

// CachePolicy 控制单次请求的精确缓存读写与有效期。
type CachePolicy = answer.CachePolicy

// Request 是一次结构化作答请求。
type Request = answer.Request

// ModelInfo 描述实际参与作答的模型摘要。
type ModelInfo = answer.ModelInfo

// CapabilityProfile 描述模型的能力画像快照。
type CapabilityProfile = answer.CapabilityProfile

// CacheInfo 描述本次请求是否命中精确缓存及对应条目信息。
type CacheInfo = answer.CacheInfo

// Call 描述单次上游模型槽位（answer / caption / transcribe）调用的用量事实。
type Call = answer.Call

// Usage 汇总一次作答请求的全部 token 用量与完整性标记。
type Usage = answer.Usage

// Response 是一次作答请求的完整结果。
type Response = answer.Response

// ModelView 描述注册表中模型的对外视图。
type ModelView = answer.ModelView

// TestResult 描述一次模型连通性或功能性测试结果。
type TestResult = answer.TestResult

// RequestStatus 描述幂等键当前对应的请求状态快照。
type RequestStatus = answer.RequestStatus

// Error 是带有稳定错误码、建议 HTTP 状态码与可重试标记的结构化错误。
type Error = answer.Error

// NewError 构造结构化题库错误。
func NewError(code, message string, status int, retryable bool) *Error {
	return answer.NewError(code, message, status, retryable)
}

// AsError 将任意错误归并为结构化的 *Error。
func AsError(err error) *Error {
	return answer.AsError(err)
}

// 可组合存储子接口与完整 Store 契约。
type (
	IdempotencyStore     = answer.IdempotencyStore
	AnswerCacheStore     = answer.AnswerCacheStore
	AudioTranscriptStore = answer.AudioTranscriptStore
	ModelToggleStore     = answer.ModelToggleStore
	FactSink             = answer.FactSink
	Store                = answer.Store
)

// RequestRecord 保存一次幂等请求的状态与最终响应载荷。
type RequestRecord = answer.RequestRecord

// CacheEntry 表示一条精确答案缓存事实。
type CacheEntry = answer.CacheEntry

// AudioTranscription 表示一条按范围隔离的音频逐字转写缓存事实。
type AudioTranscription = answer.AudioTranscription

// ModelCall 记录一次真实模型调用事实。
type ModelCall = answer.ModelCall

// QueryFact 记录一次作答请求的最终事实。
type QueryFact = answer.QueryFact

// ModelTest 记录一次模型测试事实。
type ModelTest = answer.ModelTest

// MemoryStore 是内置的线程安全纯内存 Store 实现。
type MemoryStore = answer.MemoryStore

// NewMemoryStore 创建一个纯内存 Store。
func NewMemoryStore() *MemoryStore {
	return answer.NewMemoryStore()
}

// NewUUID 生成随机 v4 UUID 字符串。
func NewUUID() string {
	return answer.NewUUID()
}

// Hash 计算字符串的十六进制 SHA-256 摘要。
func Hash(input string) string {
	return answer.Hash(input)
}

// MarshalUsage 将用量结构序列化为受体积上限约束的 JSON。
func MarshalUsage(value any) ([]byte, error) {
	return answer.MarshalUsage(value)
}
