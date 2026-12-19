package answer

import (
	"context"
	"slices"
	"sync"
	"time"
)

// MemoryStore 是线程安全的纯内存 Store 实现，便于在无外部数据库条件下独立使用核心库或执行单测。
type MemoryStore struct {
	mu             sync.RWMutex
	now            func() time.Time
	requestsByKey  map[string]*RequestRecord
	requestsByID   map[string]string
	cacheEntries   []*CacheEntry
	transcriptions []*audioTranscriptionItem
	disabled       map[string]bool
	calls          []ModelCall
	queries        []QueryFact
	tests          []ModelTest
}

type audioTranscriptionItem struct {
	AudioTranscription
	InvalidatedAt *time.Time
}

// NewMemoryStore 构造一个空的内存存储实例。
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		now:           time.Now,
		requestsByKey: make(map[string]*RequestRecord),
		requestsByID:  make(map[string]string),
		disabled:      make(map[string]bool),
	}
}

func (m *MemoryStore) BeginRequest(_ context.Context, key, requestID, fingerprint string) (bool, *RequestRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.requestsByKey[key]; ok {
		cp := cloneRequest(existing)
		return false, cp, nil
	}
	if existingKey, ok := m.requestsByID[requestID]; ok {
		if existing, exists := m.requestsByKey[existingKey]; exists {
			cp := cloneRequest(existing)
			return false, cp, nil
		}
	}
	record := &RequestRecord{
		IdempotencyKey: key,
		RequestID:      requestID,
		Fingerprint:    fingerprint,
		State:          "pending",
		Response:       []byte("{}"),
		CreatedAt:      m.now(),
	}
	m.requestsByKey[key] = record
	m.requestsByID[requestID] = key
	return true, cloneRequest(record), nil
}

func (m *MemoryStore) FindRequest(_ context.Context, key, requestID string) (*RequestRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if existing, ok := m.requestsByKey[key]; ok {
		return cloneRequest(existing), nil
	}
	if existingKey, ok := m.requestsByID[requestID]; ok {
		if existing, exists := m.requestsByKey[existingKey]; exists {
			return cloneRequest(existing), nil
		}
	}
	return nil, nil
}

func (m *MemoryStore) CompleteRequest(_ context.Context, key string, response []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if record, ok := m.requestsByKey[key]; ok && record.State == "pending" {
		record.State = "completed"
		record.Response = append([]byte(nil), response...)
	}
	return nil
}

func (m *MemoryStore) FailRequest(_ context.Context, key, code string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if record, ok := m.requestsByKey[key]; ok && record.State == "pending" {
		record.State = "failed"
		record.ErrorCode = code
	}
	return nil
}

func (m *MemoryStore) MarkUnknown(_ context.Context, key, code string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if record, ok := m.requestsByKey[key]; ok && record.State == "pending" {
		record.State = "unknown"
		record.ErrorCode = code
	}
	return nil
}

func (m *MemoryStore) LookupCache(_ context.Context, key string, now time.Time) (*CacheEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, entry := range m.cacheEntries {
		if entry.CacheKey == key && entry.InvalidatedAt == nil && entry.ExpiresAt.After(now) {
			return cloneCacheEntry(entry), nil
		}
	}
	return nil, nil
}

func (m *MemoryStore) PutCache(_ context.Context, entry CacheEntry) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	var cutoff time.Time
	if maxAge := entry.EffectiveMaxAge(); maxAge > 0 {
		cutoff = now.Add(-maxAge)
	}
	for _, item := range m.cacheEntries {
		if item.CacheKey != entry.CacheKey || item.InvalidatedAt != nil {
			continue
		}
		if !item.ExpiresAt.After(now) || (!cutoff.IsZero() && !item.CreatedAt.After(cutoff)) {
			ts := now
			item.InvalidatedAt = &ts
			item.InvalidationReason = "expired"
			item.InvalidatedBy = "system"
			continue
		}
		return item.ID, false, nil
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = now
	}
	cp := cloneCacheEntry(&entry)
	m.cacheEntries = append(m.cacheEntries, cp)
	return cp.ID, true, nil
}

func (m *MemoryStore) InvalidateCache(_ context.Context, entryID, cacheKey, reason, actor string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for _, item := range m.cacheEntries {
		if item.InvalidatedAt != nil {
			continue
		}
		matchID := entryID != "" && item.ID == entryID
		matchKey := cacheKey != "" && item.CacheKey == cacheKey
		if !matchID && !matchKey {
			continue
		}
		ts := now
		item.InvalidatedAt = &ts
		item.InvalidationReason = reason
		item.InvalidatedBy = actor
		if len(item.AudioDigests) > 0 {
			for _, tr := range m.transcriptions {
				if tr.InvalidatedAt == nil && tr.Scope == item.Scope && tr.ScopeKeyHash == item.ScopeKeyHash &&
					slices.Contains(item.AudioDigests, tr.AudioDigest) {
					trTS := now
					tr.InvalidatedAt = &trTS
				}
			}
		}
		return item.ID, true, nil
	}
	return "", false, nil
}

func (m *MemoryStore) LookupAudioTranscription(_ context.Context, key string, now time.Time) (*AudioTranscription, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, item := range m.transcriptions {
		if item.CacheKey == key && item.InvalidatedAt == nil && item.ExpiresAt.After(now) {
			cp := item.AudioTranscription
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *MemoryStore) PutAudioTranscription(_ context.Context, item AudioTranscription) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	var cutoff time.Time
	if maxAge := item.EffectiveMaxAge(); maxAge > 0 {
		cutoff = now.Add(-maxAge)
	}
	for _, existing := range m.transcriptions {
		if existing.CacheKey != item.CacheKey || existing.InvalidatedAt != nil {
			continue
		}
		if !existing.ExpiresAt.After(now) || (!cutoff.IsZero() && !existing.CreatedAt.After(cutoff)) {
			ts := now
			existing.InvalidatedAt = &ts
			continue
		}
		return nil
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	m.transcriptions = append(m.transcriptions, &audioTranscriptionItem{AudioTranscription: item})
	return nil
}

func (m *MemoryStore) ModelDisabled(_ context.Context, modelID string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.disabled[modelID], nil
}

func (m *MemoryStore) SetModelDisabled(_ context.Context, modelID string, disabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disabled[modelID] = disabled
	return nil
}

func (m *MemoryStore) ModelDisabledMap(_ context.Context) (map[string]bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make(map[string]bool, len(m.disabled))
	for k, v := range m.disabled {
		result[k] = v
	}
	return result, nil
}

func (m *MemoryStore) RecordModelCall(_ context.Context, call ModelCall) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, call)
	return nil
}

func (m *MemoryStore) RecordQuery(_ context.Context, fact QueryFact) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.queries {
		if existing.RequestID == fact.RequestID {
			return nil
		}
	}
	m.queries = append(m.queries, fact)
	return nil
}

func (m *MemoryStore) RecordModelTest(_ context.Context, test ModelTest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tests = append(m.tests, test)
	return nil
}

// ModelCalls 返回记录的全部模型调用事实副本，便于观测与测试。
func (m *MemoryStore) ModelCalls() []ModelCall {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]ModelCall(nil), m.calls...)
}

// Queries 返回记录的全部查询汇总事实副本，便于观测与测试。
func (m *MemoryStore) Queries() []QueryFact {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]QueryFact(nil), m.queries...)
}

func cloneRequest(r *RequestRecord) *RequestRecord {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Response = append([]byte(nil), r.Response...)
	return &cp
}

func cloneCacheEntry(e *CacheEntry) *CacheEntry {
	if e == nil {
		return nil
	}
	cp := *e
	cp.AudioDigests = append([]string(nil), e.AudioDigests...)
	if e.InvalidatedAt != nil {
		ts := *e.InvalidatedAt
		cp.InvalidatedAt = &ts
	}
	return &cp
}
