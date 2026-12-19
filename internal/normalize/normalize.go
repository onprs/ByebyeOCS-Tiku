// Package normalize 负责题目规范化、媒体魔数校验与语言无关的精确缓存键计算。
//
// 规范化只做确定性文本处理；不做模糊匹配，也不把相似历史题当作缓存命中。
package normalize

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/media"
)

var (
	tagPattern   = regexp.MustCompile(`<[^>]+>`)
	spacePattern = regexp.MustCompile(`\s+`)
	imagePattern = regexp.MustCompile(`\[图片([1-9][0-9]*)\]`)
	audioPattern = regexp.MustCompile(`\[音频([1-9][0-9]*)\]`)
)

// Limits 约束规范化阶段的图片与音频规模。
type Limits struct {
	MaxImages      int   `json:"max_images"`
	MaxImageBytes  int64 `json:"max_image_bytes"`
	MaxImagePixels int64 `json:"max_image_pixels"`
	MaxAudios      int   `json:"max_audios"`
	MaxAudioBytes  int64 `json:"max_audio_bytes"`
}

// PrepareOptions 控制媒体加载策略与可选自定义图片处理器。
type PrepareOptions struct {
	AllowLocalFileMedia bool
	ImageProcessor      media.ImageProcessor
}

type Question struct {
	Title      string
	Options    string
	Type       string
	Images     []Image
	Audios     []Audio
	TitleText  string
	OptionsRaw string
}

type Image struct {
	Index        int
	Data         []byte
	MIME         string
	Width        int64
	Height       int64
	Digest       string
	OriginalSize int
}

type Audio struct {
	Index        int
	Data         []byte
	MIME         string
	Format       string
	Digest       string
	OriginalSize int
}

var validTypes = map[string]bool{
	"single": true, "multiple": true, "judgement": true, "completion": true, "shortanswer": true,
}

// Prepare 校验题型、图片 data URL、数量和占位符，并保留原题顺序。
func Prepare(title, options, questionType string, rawImages []string, limits Limits) (Question, error) {
	return PrepareWithMedia(title, options, questionType, rawImages, nil, limits)
}

// PrepareWithMedia 校验题型、图片与音频 data URL、数量和占位符，并保留原题顺序。
func PrepareWithMedia(title, options, questionType string, rawImages, rawAudios []string, limits Limits) (Question, error) {
	return PrepareWithInputs(title, options, questionType, rawImages, rawAudios, nil, nil, limits, PrepareOptions{})
}

// PrepareWithInputs 支持字符串 data URL 与结构化 MediaInput 混合输入，并返回结构化 *contract.Error。
func PrepareWithInputs(
	title, options, questionType string,
	rawImages, rawAudios []string,
	imageInputs, audioInputs []contract.MediaInput,
	limits Limits,
	opts PrepareOptions,
) (Question, error) {
	questionType = strings.ToLower(strings.TrimSpace(questionType))
	if questionType == "" {
		questionType = "single"
	}
	if !validTypes[questionType] {
		return Question{}, contract.NewError(contract.CodeInvalidQuestionType, "题目类型无效", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "question.type", "value": questionType})
	}
	if strings.TrimSpace(title) == "" {
		return Question{}, contract.NewError(contract.CodeEmptyTitle, "题目标题不能为空", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "question.title"})
	}
	if len(title)+len(options) > 1<<20 {
		return Question{}, contract.NewError(contract.CodeQuestionTooLarge, "题目文本过大", http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"limit_bytes": 1 << 20})
	}

	allImages := make([]contract.MediaInput, 0, len(rawImages)+len(imageInputs))
	for _, raw := range rawImages {
		allImages = append(allImages, contract.MediaInput{Kind: contract.MediaKindDataURL, Data: raw})
	}
	allImages = append(allImages, imageInputs...)

	allAudios := make([]contract.MediaInput, 0, len(rawAudios)+len(audioInputs))
	for _, raw := range rawAudios {
		allAudios = append(allAudios, contract.MediaInput{Kind: contract.MediaKindDataURL, Data: raw})
	}
	allAudios = append(allAudios, audioInputs...)

	maxImages := limits.MaxImages
	if maxImages <= 0 {
		maxImages = contract.DefaultMaxImages
	}
	if len(allImages) > maxImages {
		return Question{}, contract.NewError(contract.CodeMediaLimitExceeded, fmt.Sprintf("图片数量超过上限 %d", maxImages), http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "question.images", "limit": maxImages, "actual": len(allImages)})
	}
	maxAudios := limits.MaxAudios
	if maxAudios <= 0 {
		maxAudios = contract.DefaultMaxAudios
	}
	if len(allAudios) > maxAudios {
		return Question{}, contract.NewError(contract.CodeMediaLimitExceeded, fmt.Sprintf("音频数量超过上限 %d", maxAudios), http.StatusUnprocessableEntity, false).
			WithDetails(map[string]any{"field": "question.audios", "limit": maxAudios, "actual": len(allAudios)})
	}

	combinedText := title + "\n" + options
	for _, match := range imagePattern.FindAllStringSubmatch(combinedText, -1) {
		index, _ := strconv.Atoi(match[1])
		if index < 1 || index > len(allImages) {
			return Question{}, contract.NewError(contract.CodeMediaPlaceholderMissing, fmt.Sprintf("%s 缺少对应的图片数据", match[0]), http.StatusUnprocessableEntity, false).
				WithDetails(map[string]any{"placeholder": match[0], "available": len(allImages)})
		}
	}
	for _, match := range audioPattern.FindAllStringSubmatch(combinedText, -1) {
		index, _ := strconv.Atoi(match[1])
		if index < 1 || index > len(allAudios) {
			return Question{}, contract.NewError(contract.CodeMediaPlaceholderMissing, fmt.Sprintf("%s 缺少对应的音频数据", match[0]), http.StatusUnprocessableEntity, false).
				WithDetails(map[string]any{"placeholder": match[0], "available": len(allAudios)})
		}
	}

	// [图片N]/[音频N] 只做定位校验；自动做题的题干来自平台 HTML，媒体按 DOM 顺序附加，
	// 不强制要求文本包含显式占位标记。
	images := make([]Image, 0, len(allImages))
	for i, input := range allImages {
		item, err := decodeImageInput(input, limits, opts)
		if err != nil {
			structured := contract.AsError(err)
			return Question{}, contract.NewError(structured.Code, fmt.Sprintf("第 %d 张图片无效: %s", i+1, structured.Message), http.StatusUnprocessableEntity, false).
				WithDetails(map[string]any{"field": fmt.Sprintf("question.images[%d]", i)}).
				WithCause(err)
		}
		item.Index = i + 1
		images = append(images, item)
	}
	audios := make([]Audio, 0, len(allAudios))
	for i, input := range allAudios {
		item, err := decodeAudioInput(input, limits, opts)
		if err != nil {
			structured := contract.AsError(err)
			return Question{}, contract.NewError(structured.Code, fmt.Sprintf("第 %d 段音频无效: %s", i+1, structured.Message), http.StatusUnprocessableEntity, false).
				WithDetails(map[string]any{"field": fmt.Sprintf("question.audios[%d]", i)}).
				WithCause(err)
		}
		item.Index = i + 1
		audios = append(audios, item)
	}
	return Question{
		Title:      title,
		Options:    options,
		Type:       questionType,
		Images:     images,
		Audios:     audios,
		TitleText:  CanonicalText(title),
		OptionsRaw: options,
	}, nil
}

func decodeImageInput(input contract.MediaInput, limits Limits, opts PrepareOptions) (Image, error) {
	maxBytes := limits.MaxImageBytes
	if maxBytes <= 0 {
		maxBytes = contract.DefaultMaxImageBytes
	}
	maxPixels := limits.MaxImagePixels
	if maxPixels <= 0 {
		maxPixels = contract.DefaultMaxImagePixels
	}
	decoded, err := media.DecodeMediaImage(input, media.InlineImageLimits{
		MaxEncodedBytes: int64(base64.StdEncoding.EncodedLen(20 << 20)),
		MaxBytes:        maxBytes,
		MaxPixels:       maxPixels,
		ShrinkBytes:     maxBytes,
	}, opts.AllowLocalFileMedia, opts.ImageProcessor)
	if err != nil {
		return Image{}, err
	}
	sum := sha256.Sum256(decoded.Data)
	return Image{
		Data:         decoded.Data,
		MIME:         decoded.MIME,
		Width:        decoded.Width,
		Height:       decoded.Height,
		Digest:       hex.EncodeToString(sum[:]),
		OriginalSize: len(decoded.Data),
	}, nil
}

func decodeAudioInput(input contract.MediaInput, limits Limits, opts PrepareOptions) (Audio, error) {
	maxBytes := limits.MaxAudioBytes
	if maxBytes <= 0 {
		maxBytes = contract.DefaultMaxAudioBytes
	}
	decoded, err := media.DecodeMediaAudio(input, media.InlineAudioLimits{
		MaxEncodedBytes: int64(base64.StdEncoding.EncodedLen(int(maxBytes))) + 64,
		MaxBytes:        maxBytes,
	}, opts.AllowLocalFileMedia)
	if err != nil {
		return Audio{}, err
	}
	sum := sha256.Sum256(decoded.Data)
	return Audio{
		Data:         decoded.Data,
		MIME:         decoded.MIME,
		Format:       decoded.Format,
		Digest:       hex.EncodeToString(sum[:]),
		OriginalSize: len(decoded.Data),
	}, nil
}

// ToContractPrepared 将规范化题目转换为不含原始二进制字节的跨语言元数据视图。
func (q Question) ToContractPrepared() contract.PreparedQuestion {
	images := make([]contract.PreparedImage, 0, len(q.Images))
	for _, img := range q.Images {
		images = append(images, contract.PreparedImage{
			Index:        img.Index,
			MIME:         img.MIME,
			Width:        img.Width,
			Height:       img.Height,
			Digest:       img.Digest,
			OriginalSize: img.OriginalSize,
		})
	}
	audios := make([]contract.PreparedAudio, 0, len(q.Audios))
	for _, aud := range q.Audios {
		audios = append(audios, contract.PreparedAudio{
			Index:        aud.Index,
			MIME:         aud.MIME,
			Format:       aud.Format,
			Digest:       aud.Digest,
			OriginalSize: aud.OriginalSize,
		})
	}
	return contract.PreparedQuestion{
		Type:             q.Type,
		TitleText:        q.TitleText,
		CanonicalOptions: CanonicalOptions(q.Options),
		ImagesDigest:     ImagesDigest(q.Images),
		AudiosDigest:     AudiosDigest(q.Audios),
		AudioDigests:     AudioDigestList(q.Audios),
		Images:           images,
		Audios:           audios,
	}
}

// CanonicalText 去除 HTML 标签、反转义并折叠空白；不改变文字内容顺序。
func CanonicalText(value string) string {
	value = html.UnescapeString(tagPattern.ReplaceAllString(value, " "))
	value = strings.ReplaceAll(value, "\u00a0", " ")
	return strings.TrimSpace(spacePattern.ReplaceAllString(value, " "))
}

// CanonicalOptions 统一换行、去除行尾空白并保留选项顺序。
func CanonicalOptions(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	lines := strings.Split(value, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(strings.TrimSpace(lines[i]), " ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// ImagesDigest 对图片字节按顺序做长度前缀摘要；顺序不同则是不同题。
func ImagesDigest(images []Image) string {
	h := sha256.New()
	for _, img := range images {
		fmt.Fprintf(h, "image:%d:%d:", img.Index, len(img.Data))
		h.Write(img.Data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AudiosDigest 对音频字节按顺序做长度前缀摘要；无音频时返回空串。
func AudiosDigest(audios []Audio) string {
	if len(audios) == 0 {
		return ""
	}
	h := sha256.New()
	for _, aud := range audios {
		fmt.Fprintf(h, "audio:%d:%d:", aud.Index, len(aud.Data))
		h.Write(aud.Data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AudioDigestList 提取去重后的单段音频 SHA-256 摘要，供缓存失效时联动清理转写缓存。
func AudioDigestList(audios []Audio) []string {
	if len(audios) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(audios))
	result := make([]string, 0, len(audios))
	for _, aud := range audios {
		if aud.Digest == "" || seen[aud.Digest] {
			continue
		}
		seen[aud.Digest] = true
		result = append(result, aud.Digest)
	}
	return result
}

// CacheKey 生成精确缓存键（无音频版本）。
func CacheKey(offeringID, promptVersion, normalizationVersion, scope, scopeKeyHash, title, options, questionType string, images []Image) string {
	return CacheKeyWithMedia(offeringID, promptVersion, normalizationVersion, scope, scopeKeyHash, title, options, questionType, images, nil)
}

// CacheKeyWithMedia 在包含音频时纳入音频顺序摘要；无音频时与原 CacheKey 完全一致，保持历史缓存兼容。
func CacheKeyWithMedia(offeringID, promptVersion, normalizationVersion, scope, scopeKeyHash, title, options, questionType string, images []Image, audios []Audio) string {
	fields := []string{
		"tiku-exact-cache-v1", offeringID, promptVersion, normalizationVersion,
		scope, scopeKeyHash, questionType, CanonicalText(title), CanonicalOptions(options), ImagesDigest(images),
	}
	if len(audios) > 0 {
		fields = append(fields, "audios:"+AudiosDigest(audios))
	}
	return CanonicalHash(fields...)
}

// ScopeKeyHash 只保存范围键摘要，不在数据库中存放主平台传入的不可逆键原文。
func ScopeKeyHash(scope, key string) string {
	if scope == "shared" {
		return "shared"
	}
	return HashString(key)
}

// HashString 返回字符串的十六进制 SHA-256 摘要。
func HashString(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])
}

// CanonicalHash 按显式长度前缀 `<len>:<field>\n` 序列计算 SHA-256，完全独立于具体编程语言的 JSON 序列化细节。
func CanonicalHash(fields ...string) string {
	h := sha256.New()
	for _, field := range fields {
		fmt.Fprintf(h, "%d:%s\n", len(field), field)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ConfigProfile 描述参与缓存隔离的单个模型槽位配置摘要（密钥以单向摘要形式出现）。
type ConfigProfile struct {
	Protocol        string
	Vendor          string
	BaseURL         string
	Model           string
	KeyHash         string
	Vision          bool
	Audio           bool
	MaxOutputTokens int
}

// ConfigDigestV2 使用语言无关的长度前缀规范编码计算三槽位配置摘要。
func ConfigDigestV2(model, caption, audio *ConfigProfile) string {
	fields := make([]string, 0, 28)
	fields = append(fields, "tiku-config-v2")
	fields = appendProfileFields(fields, "model", model)
	fields = appendProfileFields(fields, "caption", caption)
	fields = appendProfileFields(fields, "audio", audio)
	return CanonicalHash(fields...)
}

func appendProfileFields(fields []string, slot string, profile *ConfigProfile) []string {
	if profile == nil {
		return append(fields, slot+":absent")
	}
	return append(fields,
		slot+":present",
		profile.Protocol,
		profile.Vendor,
		profile.BaseURL,
		profile.Model,
		profile.KeyHash,
		strconv.FormatBool(profile.Vision),
		strconv.FormatBool(profile.Audio),
		strconv.Itoa(profile.MaxOutputTokens),
	)
}

// ConfigDigestV1 保留 v0.1.0 兼容的配置摘要算法（基于固定 Go 结构体 JSON 序列化）。
func ConfigDigestV1(model, caption, audio *ConfigProfile) string {
	type v1Profile struct {
		Protocol, Vendor, BaseURL, Model, Key string
		Vision                                bool
		Audio                                 bool `json:"Audio,omitempty"`
		MaxOutputTokens                       int
	}
	toV1 := func(p *ConfigProfile) *v1Profile {
		if p == nil {
			return nil
		}
		return &v1Profile{
			Protocol: p.Protocol, Vendor: p.Vendor, BaseURL: p.BaseURL,
			Model: p.Model, Key: p.KeyHash, Vision: p.Vision, Audio: p.Audio, MaxOutputTokens: p.MaxOutputTokens,
		}
	}
	data, _ := json.Marshal(struct {
		Model   *v1Profile `json:"model"`
		Caption *v1Profile `json:"caption"`
		Audio   *v1Profile `json:"audio,omitempty"`
	}{toV1(model), toV1(caption), toV1(audio)})
	return HashString(string(data))
}

// ExactCacheKey 根据缓存键模式组合基础缓存键、TTL 策略、配置摘要与有效输出预算。
func ExactCacheKey(mode contract.CacheKeyMode, baseKey, configDigest string, effectiveBudget int, policyTTLDays *int) string {
	if mode == contract.CacheKeyModeV1 {
		key := baseKey
		if policyTTLDays != nil {
			key = HashString(fmt.Sprintf("%s:ttl:%d", key, *policyTTLDays))
		}
		return HashString(fmt.Sprintf("%s:config:%s:budget:%d", key, configDigest, effectiveBudget))
	}
	ttlField := "default"
	if policyTTLDays != nil {
		ttlField = strconv.Itoa(*policyTTLDays)
	}
	return CanonicalHash("tiku-exact-key-v2", baseKey, configDigest, strconv.Itoa(effectiveBudget), ttlField)
}

// AudioTranscriptionKey 根据模式计算按范围与模型配置隔离的音频逐字转写缓存键。
func AudioTranscriptionKey(mode contract.CacheKeyMode, scope, scopeHash, audioDigest string, audio *ConfigProfile, promptVersion string, ttlDays int) string {
	if audio == nil {
		return ""
	}
	if mode == contract.CacheKeyModeV1 {
		modelFingerprint := HashString(fmt.Sprintf("%s|%s|%s|%s|%s|%d",
			audio.Protocol, audio.Vendor, audio.BaseURL, audio.Model, audio.KeyHash, audio.MaxOutputTokens))
		return HashString(fmt.Sprintf("tiku-audio-transcribe-v1:%s:%s:%s:%s:%s:%d",
			scope, scopeHash, audioDigest, modelFingerprint, promptVersion, ttlDays))
	}
	return CanonicalHash(
		"tiku-audio-transcribe-v2",
		scope,
		scopeHash,
		audioDigest,
		audio.Protocol,
		audio.Vendor,
		audio.BaseURL,
		audio.Model,
		audio.KeyHash,
		strconv.Itoa(audio.MaxOutputTokens),
		promptVersion,
		strconv.Itoa(ttlDays),
	)
}

// RequestFingerprint 根据模式计算幂等请求摘要。
func RequestFingerprint(mode contract.CacheKeyMode, idempotencyKey string, req contract.Request) string {
	if mode == contract.CacheKeyModeV1 {
		// 严格保留 v0.1.0 JSON 标签（Images 不带 omitempty，且不包含 v2 新增字段）。
		type v1QuestionInput struct {
			Title   string   `json:"title"`
			Options string   `json:"options"`
			Type    string   `json:"type"`
			Images  []string `json:"images"`
			Audios  []string `json:"audios,omitempty"`
		}
		type v1Request struct {
			RequestID       string                `json:"request_id"`
			ModelOfferingID string                `json:"model_offering_id"`
			Mode            string                `json:"mode"`
			CacheScope      string                `json:"cache_scope"`
			CacheScopeKey   string                `json:"cache_scope_key"`
			Question        v1QuestionInput       `json:"question"`
			Budget          contract.Budget       `json:"budget"`
			CachePolicy     *contract.CachePolicy `json:"cache_policy,omitempty"`
		}
		v1Req := v1Request{
			RequestID:       req.RequestID,
			ModelOfferingID: req.ModelOfferingID,
			Mode:            req.Mode,
			CacheScope:      req.CacheScope,
			CacheScopeKey:   req.CacheScopeKey,
			Question: v1QuestionInput{
				Title:   req.Question.Title,
				Options: req.Question.Options,
				Type:    req.Question.Type,
				Images:  req.Question.Images,
				Audios:  req.Question.Audios,
			},
			Budget:      req.Budget,
			CachePolicy: req.CachePolicy,
		}
		data, _ := json.Marshal(struct {
			Key     string    `json:"key"`
			Request v1Request `json:"request"`
		}{Key: idempotencyKey, Request: v1Req})
		return HashString(string(data))
	}
	policyFlag := "absent"
	policyAllow := "false"
	policyTTL := "0"
	if req.CachePolicy != nil {
		policyFlag = "present"
		policyAllow = strconv.FormatBool(req.CachePolicy.Allow)
		policyTTL = strconv.Itoa(req.CachePolicy.TTLDays)
	}
	fields := []string{
		"tiku-fingerprint-v2",
		idempotencyKey,
		req.RequestID,
		req.ModelOfferingID,
		req.Mode,
		req.CacheScope,
		req.CacheScopeKey,
		req.Question.Title,
		req.Question.Options,
		req.Question.Type,
		strconv.Itoa(req.Budget.MaxOutputTokens),
		policyFlag,
		policyAllow,
		policyTTL,
		"images:" + strconv.Itoa(len(req.Question.Images)),
	}
	fields = append(fields, req.Question.Images...)
	fields = append(fields, "audios:"+strconv.Itoa(len(req.Question.Audios)))
	fields = append(fields, req.Question.Audios...)
	fields = append(fields, "image_inputs:"+strconv.Itoa(len(req.Question.ImageInputs)))
	for _, item := range req.Question.ImageInputs {
		fields = append(fields, item.Kind, item.MIME, item.Path, item.Data)
	}
	fields = append(fields, "audio_inputs:"+strconv.Itoa(len(req.Question.AudioInputs)))
	for _, item := range req.Question.AudioInputs {
		fields = append(fields, item.Kind, item.MIME, item.Path, item.Data)
	}
	return CanonicalHash(fields...)
}
