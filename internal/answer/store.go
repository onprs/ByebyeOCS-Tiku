package answer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// RequestRecord 保存一次幂等请求的状态与最终响应快照。
type RequestRecord struct {
	IdempotencyKey string
	RequestID      string
	Fingerprint    string
	State          string
	Response       []byte
	ErrorCode      string
	CreatedAt      time.Time
}

// CacheEntry 表示一条精确答案缓存事实。
type CacheEntry struct {
	ID                   string
	CacheKey             string
	OfferingID           string
	PromptVersion        string
	NormalizationVersion string
	Scope                string
	ScopeKeyHash         string
	QuestionTitle        string
	QuestionOptions      string
	QuestionType         string
	ImagesDigest         string
	AudiosDigest         string
	AudioDigests         []string
	Answer               string
	SourceRequestID      string
	ExpiresAt            time.Time
	InvalidatedAt        *time.Time
	InvalidationReason   string
	InvalidatedBy        string
	CreatedAt            time.Time
	MaxAge               time.Duration
}

// AudioTranscription 表示一条按范围隔离的音频逐字转写缓存事实。
type AudioTranscription struct {
	ID              string
	CacheKey        string
	Scope           string
	ScopeKeyHash    string
	AudioDigest     string
	ModelID         string
	PromptVersion   string
	Transcript      string
	SourceRequestID string
	ExpiresAt       time.Time
	CreatedAt       time.Time
	MaxAge          time.Duration
}

// ModelCall 记录一次真实上游模型调用的槽位与用量事实。
type ModelCall struct {
	ID            string
	RequestID     string
	Slot          string
	ModelID       string
	InputTokens   *int64
	OutputTokens  *int64
	TotalTokens   *int64
	UsageComplete bool
	Status        string
	LatencyMS     int64
	ErrorCode     string
}

// QueryFact 记录一次作答请求的最终汇总事实。
type QueryFact struct {
	RequestID      string
	IdempotencyKey string
	OfferingID     string
	Mode           string
	Scope          string
	ScopeKeyHash   string
	Status         string
	Answer         string
	CacheHit       bool
	CacheEntryID   *string
	CacheCreatedAt *time.Time
	Usage          []byte
	LatencyMS      int64
	CreatedAt      time.Time
	CompletedAt    time.Time
}

// ModelTest 记录一次模型连通性或功能性测试结果。
type ModelTest struct {
	ID            string
	ModelID       string
	Kind          string
	Status        string
	ErrorCode     string
	LatencyMS     int64
	CostConfirmed bool
	CreatedAt     time.Time
}

// Store 抽象作答引擎所需的幂等、精确缓存、音频转写缓存、模型开关与事实持久化接口。
// 调用方可接入 PostgreSQL 等持久存储，也可使用内置 NewMemoryStore() 在内存中独立运行。
type Store interface {
	BeginRequest(ctx context.Context, key, requestID, fingerprint string) (created bool, record *RequestRecord, err error)
	FindRequest(ctx context.Context, key, requestID string) (*RequestRecord, error)
	CompleteRequest(ctx context.Context, key string, response []byte) error
	FailRequest(ctx context.Context, key, code string) error
	MarkUnknown(ctx context.Context, key, code string) error

	LookupCache(ctx context.Context, key string, now time.Time) (*CacheEntry, error)
	PutCache(ctx context.Context, entry CacheEntry) (id string, inserted bool, err error)
	InvalidateCache(ctx context.Context, entryID, cacheKey, reason, actor string) (id string, invalidated bool, err error)

	LookupAudioTranscription(ctx context.Context, key string, now time.Time) (*AudioTranscription, error)
	PutAudioTranscription(ctx context.Context, item AudioTranscription) error

	ModelDisabled(ctx context.Context, modelID string) (bool, error)
	SetModelDisabled(ctx context.Context, modelID string, disabled bool) error
	ModelDisabledMap(ctx context.Context) (map[string]bool, error)

	RecordModelCall(ctx context.Context, call ModelCall) error
	RecordQuery(ctx context.Context, fact QueryFact) error
	RecordModelTest(ctx context.Context, test ModelTest) error
}

// NewUUID 生成 RFC 4122 v4 随机 UUID。
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("无法生成随机标识")
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Hash 返回输入字符串的十六进制 SHA-256 摘要。
func Hash(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])
}

// MarshalUsage 序列化查询用量事实并施加体积上限。
func MarshalUsage(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(data) > 1<<20 {
		return nil, errors.New("用量事实过大")
	}
	return data, nil
}
