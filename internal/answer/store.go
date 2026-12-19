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

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

// 事实与存储记录结构体复用统一契约定义，全部带有 snake_case JSON 标签。
type (
	RequestRecord      = contract.RequestRecord
	CacheEntry         = contract.CacheEntry
	AudioTranscription = contract.AudioTranscription
	ModelCall          = contract.ModelCall
	QueryFact          = contract.QueryFact
	ModelTest          = contract.ModelTest
)

// IdempotencyStore 抽象请求幂等状态机持久化。
type IdempotencyStore interface {
	BeginRequest(ctx context.Context, key, requestID, fingerprint string) (created bool, record *RequestRecord, err error)
	FindRequest(ctx context.Context, key, requestID string) (*RequestRecord, error)
	CompleteRequest(ctx context.Context, key string, response []byte) error
	FailRequest(ctx context.Context, key, code string) error
	MarkUnknown(ctx context.Context, key, code string) error
}

// AnswerCacheStore 抽象精确答案缓存读写与失效联动。
type AnswerCacheStore interface {
	LookupCache(ctx context.Context, key string, now time.Time) (*CacheEntry, error)
	PutCache(ctx context.Context, entry CacheEntry) (id string, inserted bool, err error)
	InvalidateCache(ctx context.Context, entryID, cacheKey, reason, actor string) (id string, invalidated bool, err error)
}

// AudioTranscriptStore 抽象按范围隔离的音频逐字转写缓存。
type AudioTranscriptStore interface {
	LookupAudioTranscription(ctx context.Context, key string, now time.Time) (*AudioTranscription, error)
	PutAudioTranscription(ctx context.Context, item AudioTranscription) error
}

// ModelToggleStore 抽象运行时模型停用状态覆盖（可选；为空时以 ModelProvider 为单一事实源）。
type ModelToggleStore interface {
	ModelDisabled(ctx context.Context, modelID string) (bool, error)
	SetModelDisabled(ctx context.Context, modelID string, disabled bool) error
	ModelDisabledMap(ctx context.Context) (map[string]bool, error)
}

// FactSink 抽象模型调用、查询汇总与测试事实的只写审计汇聚接口（可选）。
type FactSink interface {
	RecordModelCall(ctx context.Context, call ModelCall) error
	RecordQuery(ctx context.Context, fact QueryFact) error
	RecordModelTest(ctx context.Context, test ModelTest) error
}

// Store 组合全部持久化子接口，保持对 v0.1.0 完整实现的完全向后兼容。
// 调用方可按需仅实现部分子接口并通过 Options 分别注入，也可使用内置 NewMemoryStore()。
type Store interface {
	IdempotencyStore
	AnswerCacheStore
	AudioTranscriptStore
	ModelToggleStore
	FactSink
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
