// Package models 保存运行时可替换的模型目录与密钥快照。
//
// 配置文件与私密密钥文件仍是持久化来源；面板保存后通过 Registry 热替换，
// 已开始的查询继续使用调用时读取的模型快照。
package models

import (
	"errors"
	"sync"

	"github.com/onprs/OCS-Tiku/internal/platform/config"
)

type Registry struct {
	mu        sync.RWMutex
	models    []config.Model
	keys      map[string]string
	defaultID string
	captionID string
	audioID   string
}

func New(items []config.Model, keys map[string]string) *Registry {
	copied := make([]config.Model, len(items))
	copy(copied, items)
	keyCopy := make(map[string]string, len(keys))
	for key, value := range keys {
		keyCopy[key] = value
	}
	return &Registry{models: copied, keys: keyCopy}
}

func (r *Registry) Models() []config.Model {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]config.Model, len(r.models))
	copy(result, r.models)
	return result
}

func (r *Registry) Model(id string) *config.Model {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for i := range r.models {
		if r.models[i].ID == id {
			item := r.models[i]
			return &item
		}
	}
	return nil
}

// Resolve 在同一快照中读取模型与密钥，避免热更新时混用不同版本。
func (r *Registry) Resolve(id string) (*config.Model, string) {
	model, key, _, _ := r.ResolveForAnswer(id, false)
	return model, key
}

// ResolveForAnswer 一次读取回答模型及需要的图片转述模型，保持缓存与调用使用同一快照。
func (r *Registry) ResolveForAnswer(id string, withImages bool) (*config.Model, string, *config.Model, string) {
	model, key, caption, captionKey, _, _ := r.ResolveForMedia(id, withImages, false)
	return model, key, caption, captionKey
}

// ResolveForMedia 一次读取回答模型及需要的图片转述、音频转写模型，保持缓存与调用使用同一快照。
func (r *Registry) ResolveForMedia(id string, withImages, withAudios bool) (*config.Model, string, *config.Model, string, *config.Model, string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var model, caption, audio *config.Model
	for i := range r.models {
		if r.models[i].ID == id {
			item := r.models[i]
			model = &item
			break
		}
	}
	if model == nil {
		return nil, "", nil, "", nil, ""
	}
	if withImages && !model.Vision && r.captionID != "" {
		for i := range r.models {
			if r.models[i].ID == r.captionID {
				item := r.models[i]
				caption = &item
				break
			}
		}
	}
	if withAudios && !model.Audio && r.audioID != "" {
		for i := range r.models {
			if r.models[i].ID == r.audioID {
				item := r.models[i]
				audio = &item
				break
			}
		}
	}
	captionKey := ""
	if caption != nil {
		captionKey = r.keys[caption.ID]
	}
	audioKey := ""
	if audio != nil {
		audioKey = r.keys[audio.ID]
	}
	return model, r.keys[id], caption, captionKey, audio, audioKey
}

func (r *Registry) Key(id string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.keys[id]
}

func (r *Registry) SetDefaults(defaultID, captionID string) {
	r.SetDefaultSlots(defaultID, captionID, "")
}

func (r *Registry) SetDefaultSlots(defaultID, captionID, audioID string) {
	r.mu.Lock()
	r.defaultID, r.captionID, r.audioID = defaultID, captionID, audioID
	r.mu.Unlock()
}

func (r *Registry) DefaultID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.defaultID
}

func (r *Registry) CaptionID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.captionID
}

func (r *Registry) AudioID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.audioID
}

// Replace 校验非空标识唯一后原子替换模型与密钥快照。
func (r *Registry) Replace(items []config.Model, keys map[string]string) error {
	return r.replace(items, keys, nil, nil, nil)
}

func (r *Registry) ReplaceWithDefaults(items []config.Model, keys map[string]string, defaultID, captionID string) error {
	return r.replace(items, keys, &defaultID, &captionID, nil)
}

func (r *Registry) ReplaceWithDefaultSlots(items []config.Model, keys map[string]string, defaultID, captionID, audioID string) error {
	return r.replace(items, keys, &defaultID, &captionID, &audioID)
}

func (r *Registry) replace(items []config.Model, keys map[string]string, defaultID, captionID, audioID *string) error {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if item.ID == "" || seen[item.ID] {
			return errors.New("模型标识为空或重复")
		}
		seen[item.ID] = true
	}
	copied := make([]config.Model, len(items))
	copy(copied, items)
	keyCopy := make(map[string]string, len(keys))
	for key, value := range keys {
		keyCopy[key] = value
	}
	r.mu.Lock()
	r.models, r.keys = copied, keyCopy
	if defaultID != nil && captionID != nil {
		r.defaultID, r.captionID = *defaultID, *captionID
	}
	if audioID != nil {
		r.audioID = *audioID
	}
	r.mu.Unlock()
	return nil
}
