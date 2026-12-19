// Package protocol 使用纯 Go 标准库实现多协议大模型非流式调用、原始响应权威用量解析与错误脱敏。
//
// 支持 openai-chat、anthropic-messages、gemini-generate-content 与 ollama-chat 四种协议，
// 不引入任何第三方重型 SDK，便于服务端、桌面端、移动端（C-ABI/gomobile）与 WASM 轻量编译。
package protocol

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/internal/media"
	"github.com/onprs/ByebyeOCS-Tiku/internal/netguard"
)

// ServiceConfig 描述单次协议调用的上游服务连接信息。
type ServiceConfig struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"api_key"`
	Vendor   string `json:"vendor,omitempty"`
}

// ModelConfig 描述单次协议调用的上游模型标识与推理选项。
type ModelConfig struct {
	Service         string `json:"service"`
	Model           string `json:"model"`
	Vision          string `json:"vision"`
	Audio           string `json:"audio,omitempty"`
	ToolCall        string `json:"tool_call"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// Capability 描述模型能力画像。
type Capability struct {
	Vision    bool   `json:"vision"`
	Audio     bool   `json:"audio"`
	ToolCall  bool   `json:"tool_call"`
	Reasoning bool   `json:"reasoning"`
	Context   int    `json:"context"`
	Matched   bool   `json:"matched"`
	Method    string `json:"method"`
	Entry     string `json:"entry"`
}

// ChatMessage 是一条模型对话消息。
type ChatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// ContentPart 是多模态消息片段。
type ContentPart struct {
	Type       string      `json:"type"`
	Text       string      `json:"text,omitempty"`
	ImageURL   *ImageURL   `json:"image_url,omitempty"`
	InputAudio *InputAudio `json:"input_audio,omitempty"`
}

// ImageURL 是 data URL 形式的内联图片。
type ImageURL struct {
	URL string `json:"url"`
}

// InputAudio 是内联音频片段。
type InputAudio struct {
	Data     string `json:"data"`
	Format   string `json:"format"`
	MIMEType string `json:"mime_type,omitempty"`
}

// TextPart 构造文本片段。
func TextPart(s string) ContentPart { return ContentPart{Type: "text", Text: s} }

// ImagePart 构造内联图片片段。
func ImagePart(data []byte) ContentPart {
	mime := http.DetectContentType(data)
	return ContentPart{Type: "image_url", ImageURL: &ImageURL{URL: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)}}
}

// AudioPart 构造内联音频片段；MIME 或格式为空时按文件头魔数推断。
func AudioPart(data []byte, mime, format string) ContentPart {
	if mime == "" || format == "" {
		if sniffedMIME, sniffedFormat, err := media.SniffAudioFormat(data); err == nil {
			mime, format = sniffedMIME, sniffedFormat
		}
	}
	return ContentPart{
		Type: "input_audio",
		InputAudio: &InputAudio{
			Data:     base64.StdEncoding.EncodeToString(data),
			Format:   format,
			MIMEType: mime,
		},
	}
}

// TokenUsage 是上游返回的原始 token 事实。Present 表示字段存在，Complete 表示数值齐全且自洽。
type TokenUsage struct {
	Present           bool
	Complete          bool
	InputTokens       int64
	OutputTokens      int64
	TotalTokens       int64
	CacheReadTokens   int64
	CacheWriteTokens  int64
	CacheReadPresent  bool
	CacheWritePresent bool
}

// Result 是一次非流式协议调用的正文、推理内容、权威用量与耗时。
type Result struct {
	Content   string
	Reasoning string
	Usage     TokenUsage
	Latency   time.Duration
}

// Client 持有受边界约束的 HTTP 执行器，按协议编码并发起上游模型请求。
type Client struct {
	HTTP netguard.HTTPDoer
}

// NewClient 创建默认超时的协议客户端。
func NewClient() *Client {
	return &Client{HTTP: &http.Client{Timeout: contract.DefaultTimeout}}
}

// NewClientWithHTTP 使用调用方提供的 *http.Client 构造协议客户端。
func NewClientWithHTTP(client *http.Client) *Client {
	if client == nil {
		return NewClient()
	}
	return &Client{HTTP: client}
}

// NewClientWithDoer 使用自定义 HTTPDoer 构造协议客户端。
func NewClientWithDoer(doer netguard.HTTPDoer) *Client {
	if doer == nil {
		return NewClient()
	}
	return &Client{HTTP: doer}
}

// SplitDataURL 拆分 data URL 为 MIME 类型与 Base64 正文。
func SplitDataURL(raw string) (string, string, error) {
	rest, ok := strings.CutPrefix(raw, "data:")
	if !ok {
		return "", "", contract.NewError(contract.CodeInvalidImageFormat, "图片数据无效", http.StatusUnprocessableEntity, false)
	}
	mime, data, ok := strings.Cut(rest, ";base64,")
	if !ok {
		return "", "", contract.NewError(contract.CodeInvalidImageFormat, "图片数据无效", http.StatusUnprocessableEntity, false)
	}
	return mime, data, nil
}

// Chat 执行一次非流式多协议模型调用。
func (c *Client) Chat(ctx context.Context, service ServiceConfig, model ModelConfig, messages []ChatMessage, temperature float64, tokens int) (Result, error) {
	start := time.Now()
	protocolName := strings.TrimSpace(service.Protocol)
	if protocolName == "" {
		protocolName = contract.ProtocolOpenAIChat
	}
	if service.APIKey == "" && protocolName != contract.ProtocolOllamaChat {
		return Result{}, contract.NewError(contract.CodeModelAuthFailed, contract.SafeUpstreamMessage(contract.CodeModelAuthFailed), http.StatusServiceUnavailable, true)
	}
	if strings.TrimSpace(service.BaseURL) == "" {
		return Result{}, contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true)
	}
	if err := netguard.ValidateEndpoint(service.BaseURL); err != nil {
		return Result{}, contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true).WithCause(err)
	}
	if strings.TrimSpace(model.Model) == "" {
		return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
	}

	var (
		res Result
		err error
	)
	switch protocolName {
	case contract.ProtocolOpenAIChat:
		res, err = c.chatOpenAI(ctx, service, model, messages, temperature, tokens)
	case contract.ProtocolAnthropicMessages:
		res, err = c.chatAnthropic(ctx, service, model, messages, temperature, tokens)
	case contract.ProtocolGeminiGenerate:
		res, err = c.chatGemini(ctx, service, model, messages, temperature, tokens)
	case contract.ProtocolOllamaChat:
		res, err = c.chatOllama(ctx, service, model, messages, temperature, tokens)
	default:
		return Result{}, contract.NewError(contract.CodeUnsupportedProtocol, contract.SafeUpstreamMessage(contract.CodeUnsupportedProtocol), http.StatusUnprocessableEntity, false)
	}
	if err != nil {
		return Result{}, ModelError(err)
	}
	res.Latency = time.Since(start)
	return res, nil
}

func (c *Client) postJSON(ctx context.Context, endpoint string, headers map[string]string, payload any) ([]byte, error) {
	if c == nil || c.HTTP == nil {
		return nil, contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true).WithCause(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, mapTransportError(ctx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, mapHTTPStatusError(resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, mapTransportError(ctx, err)
	}
	return raw, nil
}

// --- OpenAI Chat Completions ---

func (c *Client) chatOpenAI(ctx context.Context, service ServiceConfig, model ModelConfig, messages []ChatMessage, temperature float64, tokens int) (Result, error) {
	endpoint, err := appendPath(service.BaseURL, "chat/completions")
	if err != nil {
		return Result{}, err
	}
	encodedMessages := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		switch content := msg.Content.(type) {
		case string:
			encodedMessages = append(encodedMessages, map[string]any{"role": msg.Role, "content": content})
		case []ContentPart:
			parts := make([]map[string]any, 0, len(content))
			for _, part := range content {
				switch part.Type {
				case "text":
					parts = append(parts, map[string]any{"type": "text", "text": part.Text})
				case "image_url":
					if part.ImageURL == nil || strings.TrimSpace(part.ImageURL.URL) == "" {
						continue
					}
					if _, _, err := SplitDataURL(part.ImageURL.URL); err != nil {
						return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(err)
					}
					parts = append(parts, map[string]any{
						"type":      "image_url",
						"image_url": map[string]any{"url": part.ImageURL.URL},
					})
				case "input_audio":
					if part.InputAudio == nil || strings.TrimSpace(part.InputAudio.Data) == "" {
						return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
					}
					format := strings.TrimSpace(part.InputAudio.Format)
					if format == "" {
						raw, decErr := base64.StdEncoding.DecodeString(part.InputAudio.Data)
						if decErr != nil {
							return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(decErr)
						}
						_, sniffedFormat, sniffErr := media.SniffAudioFormat(raw)
						if sniffErr != nil {
							return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(sniffErr)
						}
						format = sniffedFormat
					}
					parts = append(parts, map[string]any{
						"type": "input_audio",
						"input_audio": map[string]any{
							"data":   part.InputAudio.Data,
							"format": format,
						},
					})
				}
			}
			encodedMessages = append(encodedMessages, map[string]any{"role": msg.Role, "content": parts})
		default:
			return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
		}
	}

	payload := map[string]any{
		"model":    model.Model,
		"messages": encodedMessages,
	}
	if strings.EqualFold(strings.TrimSpace(service.Vendor), "deepseek") {
		payload["thinking"] = map[string]string{"type": "enabled"}
		if strings.TrimSpace(model.ReasoningEffort) != "" {
			payload["reasoning_effort"] = strings.TrimSpace(model.ReasoningEffort)
		}
	} else {
		payload["temperature"] = temperature
	}
	if tokens > 0 {
		payload["max_tokens"] = tokens
	}

	raw, err := c.postJSON(ctx, endpoint, map[string]string{
		"Authorization": "Bearer " + service.APIKey,
	}, payload)
	if err != nil {
		return Result{}, err
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return Result{}, contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true).WithCause(err)
	}
	choice := parsed.Choices[0].Message
	content := extractOpenAIContent(choice.Content)
	reasoning := choice.ReasoningContent
	if reasoning == "" {
		reasoning = choice.Reasoning
	}
	return Result{
		Content:   content,
		Reasoning: reasoning,
		Usage:     parseOpenAIUsage(raw),
	}, nil
}

func extractOpenAIContent(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) == nil {
			return text
		}
		return ""
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(trimmed, &parts) == nil {
			var b strings.Builder
			for _, part := range parts {
				if part.Text != "" {
					b.WriteString(part.Text)
				}
			}
			return b.String()
		}
	}
	return ""
}

func parseOpenAIUsage(rawBody []byte) TokenUsage {
	var payload struct {
		Usage map[string]json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil || payload.Usage == nil {
		return TokenUsage{}
	}
	prompt, promptOK := readJSONInt64(payload.Usage, "prompt_tokens")
	completion, completionOK := readJSONInt64(payload.Usage, "completion_tokens")
	total, totalOK := readJSONInt64(payload.Usage, "total_tokens")
	if !promptOK || !completionOK || !totalOK || total <= 0 {
		return TokenUsage{}
	}
	cacheRead, cacheReadPresent, cacheReadValid, cacheWrite, cacheWritePresent, cacheWriteValid := parseOpenAICacheFields(payload.Usage)
	complete := prompt >= 0 && completion >= 0 && total == prompt+completion &&
		cacheReadValid && cacheWriteValid &&
		cacheRead >= 0 && cacheWrite >= 0 && cacheRead <= prompt && cacheWrite <= prompt-cacheRead
	return TokenUsage{
		Present:           true,
		Complete:          complete,
		InputTokens:       prompt,
		OutputTokens:      completion,
		TotalTokens:       total,
		CacheReadTokens:   cacheRead,
		CacheWriteTokens:  cacheWrite,
		CacheReadPresent:  cacheReadPresent && cacheReadValid,
		CacheWritePresent: cacheWritePresent && cacheWriteValid,
	}
}

func parseOpenAICacheFields(usage map[string]json.RawMessage) (int64, bool, bool, int64, bool, bool) {
	var details map[string]json.RawMessage
	for _, key := range []string{"prompt_tokens_details", "input_tokens_details", "promptTokenDetails"} {
		if value := bytes.TrimSpace(usage[key]); len(value) > 0 && !bytes.Equal(value, []byte("null")) {
			if json.Unmarshal(value, &details) == nil && details != nil {
				break
			}
		}
	}
	read, readPresent, readValid := readUsageValue(details, "cached_tokens", "cache_read_tokens", "cachedTokens")
	write, writePresent, writeValid := readUsageValue(details, "cache_write_tokens", "cache_creation_tokens", "cache_creation_input_tokens", "cacheWriteTokens")
	return read, readPresent, readValid, write, writePresent, writeValid
}

// --- Anthropic Messages ---

func (c *Client) chatAnthropic(ctx context.Context, service ServiceConfig, model ModelConfig, messages []ChatMessage, temperature float64, tokens int) (Result, error) {
	endpoint, err := appendVersionedPath(service.BaseURL, "v1", "messages")
	if err != nil {
		return Result{}, err
	}
	var systemParts []string
	encodedMessages := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		if strings.EqualFold(msg.Role, "system") {
			if text, ok := msg.Content.(string); ok && text != "" {
				systemParts = append(systemParts, text)
			}
			continue
		}
		role := msg.Role
		if role == "" {
			role = "user"
		}
		switch content := msg.Content.(type) {
		case string:
			encodedMessages = append(encodedMessages, map[string]any{"role": role, "content": content})
		case []ContentPart:
			blocks := make([]map[string]any, 0, len(content))
			for _, part := range content {
				switch part.Type {
				case "text":
					blocks = append(blocks, map[string]any{"type": "text", "text": part.Text})
				case "image_url":
					if part.ImageURL == nil {
						continue
					}
					mime, data, splitErr := SplitDataURL(part.ImageURL.URL)
					if splitErr != nil {
						return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(splitErr)
					}
					blocks = append(blocks, map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": mime,
							"data":       data,
						},
					})
				case "input_audio":
					return Result{}, contract.NewError(contract.CodeInvalidRequest, "当前模型协议不支持原生音频输入", http.StatusBadRequest, false)
				}
			}
			encodedMessages = append(encodedMessages, map[string]any{"role": role, "content": blocks})
		default:
			return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
		}
	}

	maxTokens := tokens
	if maxTokens <= 0 {
		maxTokens = 2048
	}
	payload := map[string]any{
		"model":       model.Model,
		"max_tokens":  maxTokens,
		"temperature": temperature,
		"messages":    encodedMessages,
	}
	if len(systemParts) > 0 {
		payload["system"] = strings.Join(systemParts, "\n")
	}

	raw, err := c.postJSON(ctx, endpoint, map[string]string{
		"x-api-key":         service.APIKey,
		"anthropic-version": "2023-06-01",
	}, payload)
	if err != nil {
		return Result{}, err
	}

	var parsed struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"content"`
		Usage map[string]json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Result{}, contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true).WithCause(err)
	}
	var contentBuf, reasoningBuf strings.Builder
	for _, block := range parsed.Content {
		switch block.Type {
		case "text":
			contentBuf.WriteString(block.Text)
		case "thinking":
			reasoningBuf.WriteString(block.Thinking)
		}
	}
	return Result{
		Content:   contentBuf.String(),
		Reasoning: reasoningBuf.String(),
		Usage:     parseAnthropicUsage(parsed.Usage),
	}, nil
}

func parseAnthropicUsage(usage map[string]json.RawMessage) TokenUsage {
	if usage == nil {
		return TokenUsage{}
	}
	baseInput, inputOK := readJSONInt64(usage, "input_tokens")
	output, outputOK := readJSONInt64(usage, "output_tokens")
	if !inputOK || !outputOK {
		return TokenUsage{}
	}
	cacheRead, _, cacheReadValid := readUsageValue(usage, "cache_read_input_tokens")
	cacheWrite, _, cacheWriteValid := readUsageValue(usage, "cache_creation_input_tokens")
	if !cacheReadValid || !cacheWriteValid {
		return TokenUsage{Present: true, Complete: false, InputTokens: baseInput, OutputTokens: output, TotalTokens: baseInput + output}
	}
	prompt := baseInput + cacheRead + cacheWrite
	total := prompt + output
	if total <= 0 {
		return TokenUsage{}
	}
	complete := baseInput >= 0 && output >= 0 && prompt >= 0 && cacheRead >= 0 && cacheWrite >= 0 && cacheRead <= prompt && cacheWrite <= prompt-cacheRead
	return TokenUsage{
		Present:           true,
		Complete:          complete,
		InputTokens:       prompt,
		OutputTokens:      output,
		TotalTokens:       total,
		CacheReadTokens:   cacheRead,
		CacheWriteTokens:  cacheWrite,
		CacheReadPresent:  true,
		CacheWritePresent: true,
	}
}

// --- Gemini GenerateContent ---

func (c *Client) chatGemini(ctx context.Context, service ServiceConfig, model ModelConfig, messages []ChatMessage, temperature float64, tokens int) (Result, error) {
	endpoint, err := geminiGenerateEndpoint(service.BaseURL, model.Model)
	if err != nil {
		return Result{}, err
	}
	var systemParts []map[string]any
	contents := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		if strings.EqualFold(msg.Role, "system") {
			if text, ok := msg.Content.(string); ok && text != "" {
				systemParts = append(systemParts, map[string]any{"text": text})
			}
			continue
		}
		role := "user"
		if strings.EqualFold(msg.Role, "assistant") || strings.EqualFold(msg.Role, "model") {
			role = "model"
		}
		switch content := msg.Content.(type) {
		case string:
			contents = append(contents, map[string]any{
				"role":  role,
				"parts": []map[string]any{{"text": content}},
			})
		case []ContentPart:
			parts := make([]map[string]any, 0, len(content))
			for _, part := range content {
				switch part.Type {
				case "text":
					parts = append(parts, map[string]any{"text": part.Text})
				case "image_url":
					if part.ImageURL == nil {
						continue
					}
					mime, data, splitErr := SplitDataURL(part.ImageURL.URL)
					if splitErr != nil {
						return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(splitErr)
					}
					parts = append(parts, map[string]any{
						"inlineData": map[string]any{"mimeType": mime, "data": data},
					})
				case "input_audio":
					if part.InputAudio == nil || strings.TrimSpace(part.InputAudio.Data) == "" {
						return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
					}
					mime := strings.TrimSpace(part.InputAudio.MIMEType)
					if mime == "" {
						raw, decErr := base64.StdEncoding.DecodeString(part.InputAudio.Data)
						if decErr != nil {
							return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(decErr)
						}
						sniffedMIME, _, sniffErr := media.SniffAudioFormat(raw)
						if sniffErr != nil {
							return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(sniffErr)
						}
						mime = sniffedMIME
					}
					parts = append(parts, map[string]any{
						"inlineData": map[string]any{"mimeType": mime, "data": part.InputAudio.Data},
					})
				}
			}
			contents = append(contents, map[string]any{"role": role, "parts": parts})
		default:
			return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
		}
	}

	genCfg := map[string]any{"temperature": temperature}
	if tokens > 0 {
		genCfg["maxOutputTokens"] = tokens
	}
	payload := map[string]any{
		"contents":         contents,
		"generationConfig": genCfg,
	}
	if len(systemParts) > 0 {
		payload["systemInstruction"] = map[string]any{"parts": systemParts}
	}

	raw, err := c.postJSON(ctx, endpoint, map[string]string{
		"x-goog-api-key": service.APIKey,
	}, payload)
	if err != nil {
		return Result{}, err
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata map[string]json.RawMessage `json:"usageMetadata"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Candidates) == 0 {
		return Result{}, contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true).WithCause(err)
	}
	var contentBuf, reasoningBuf strings.Builder
	for _, part := range parsed.Candidates[0].Content.Parts {
		if part.Thought {
			reasoningBuf.WriteString(part.Text)
		} else {
			contentBuf.WriteString(part.Text)
		}
	}
	return Result{
		Content:   contentBuf.String(),
		Reasoning: reasoningBuf.String(),
		Usage:     parseGeminiUsage(parsed.UsageMetadata),
	}, nil
}

func parseGeminiUsage(usage map[string]json.RawMessage) TokenUsage {
	if usage == nil {
		return TokenUsage{}
	}
	prompt, promptOK := readJSONInt64(usage, "promptTokenCount")
	candidates, candOK := readJSONInt64(usage, "candidatesTokenCount")
	total, totalOK := readJSONInt64(usage, "totalTokenCount")
	if !promptOK || !candOK || !totalOK || total <= 0 {
		return TokenUsage{}
	}
	thoughts, _, thoughtsValid := readUsageValue(usage, "thoughtsTokenCount")
	output := candidates + thoughts
	cacheRead, cacheReadPresent, cacheReadValid := readUsageValue(usage, "cachedContentTokenCount")
	complete := thoughtsValid && cacheReadValid &&
		prompt >= 0 && candidates >= 0 && thoughts >= 0 && output >= 0 &&
		total == prompt+output && cacheRead >= 0 && cacheRead <= prompt
	return TokenUsage{
		Present:          true,
		Complete:         complete,
		InputTokens:      prompt,
		OutputTokens:     output,
		TotalTokens:      total,
		CacheReadTokens:  cacheRead,
		CacheReadPresent: cacheReadPresent && cacheReadValid,
	}
}

// --- Ollama Chat ---

func (c *Client) chatOllama(ctx context.Context, service ServiceConfig, model ModelConfig, messages []ChatMessage, temperature float64, tokens int) (Result, error) {
	endpoint, err := ollamaChatEndpoint(service.BaseURL)
	if err != nil {
		return Result{}, err
	}
	encodedMessages := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		switch content := msg.Content.(type) {
		case string:
			encodedMessages = append(encodedMessages, map[string]any{"role": msg.Role, "content": content})
		case []ContentPart:
			var textParts []string
			var images []string
			for _, part := range content {
				switch part.Type {
				case "text":
					textParts = append(textParts, part.Text)
				case "image_url":
					if part.ImageURL == nil {
						continue
					}
					_, data, splitErr := SplitDataURL(part.ImageURL.URL)
					if splitErr != nil {
						return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false).WithCause(splitErr)
					}
					images = append(images, data)
				case "input_audio":
					return Result{}, contract.NewError(contract.CodeInvalidRequest, "当前模型协议不支持原生音频输入", http.StatusBadRequest, false)
				}
			}
			entry := map[string]any{
				"role":    msg.Role,
				"content": strings.Join(textParts, "\n"),
			}
			if len(images) > 0 {
				entry["images"] = images
			}
			encodedMessages = append(encodedMessages, entry)
		default:
			return Result{}, contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
		}
	}

	options := map[string]any{"temperature": temperature}
	if tokens > 0 {
		options["num_predict"] = tokens
	}
	payload := map[string]any{
		"model":    model.Model,
		"stream":   false,
		"messages": encodedMessages,
		"options":  options,
	}
	headers := map[string]string{}
	if strings.TrimSpace(service.APIKey) != "" {
		headers["Authorization"] = "Bearer " + service.APIKey
	}

	raw, err := c.postJSON(ctx, endpoint, headers, payload)
	if err != nil {
		return Result{}, err
	}

	var parsed struct {
		Message struct {
			Content  string `json:"content"`
			Thinking string `json:"thinking"`
		} `json:"message"`
		PromptEvalCount *int64 `json:"prompt_eval_count"`
		EvalCount       *int64 `json:"eval_count"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Result{}, contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true).WithCause(err)
	}
	var usage TokenUsage
	if parsed.PromptEvalCount != nil && parsed.EvalCount != nil {
		prompt := *parsed.PromptEvalCount
		completion := *parsed.EvalCount
		total := prompt + completion
		if total > 0 {
			usage = TokenUsage{
				Present:      true,
				Complete:     prompt >= 0 && completion >= 0,
				InputTokens:  prompt,
				OutputTokens: completion,
				TotalTokens:  total,
			}
		}
	}
	return Result{
		Content:   parsed.Message.Content,
		Reasoning: parsed.Message.Thinking,
		Usage:     usage,
	}, nil
}

// --- URL & JSON 辅助 ---

func appendPath(raw, suffix string) (string, error) {
	if err := netguard.ValidateEndpoint(raw); err != nil || strings.TrimSpace(raw) == "" {
		return "", contract.NewError(contract.CodeInvalidBaseURL, "服务地址无效", http.StatusUnprocessableEntity, false)
	}
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/" + strings.TrimLeft(suffix, "/")
	parsed.RawPath = ""
	return parsed.String(), nil
}

func appendVersionedPath(raw, version, suffix string) (string, error) {
	if err := netguard.ValidateEndpoint(raw); err != nil || strings.TrimSpace(raw) == "" {
		return "", contract.NewError(contract.CodeInvalidBaseURL, "服务地址无效", http.StatusUnprocessableEntity, false)
	}
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	path := strings.TrimRight(parsed.Path, "/")
	versionPath := "/" + strings.Trim(version, "/")
	if !strings.HasSuffix(path, versionPath) {
		path += versionPath
	}
	parsed.Path = path + "/" + strings.TrimLeft(suffix, "/")
	parsed.RawPath = ""
	return parsed.String(), nil
}

func geminiGenerateEndpoint(raw, modelID string) (string, error) {
	if err := netguard.ValidateEndpoint(raw); err != nil || strings.TrimSpace(raw) == "" {
		return "", contract.NewError(contract.CodeInvalidBaseURL, "服务地址无效", http.StatusUnprocessableEntity, false)
	}
	cleanModel := strings.TrimPrefix(strings.TrimSpace(modelID), "models/")
	if cleanModel == "" {
		return "", contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
	}
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	basePath := strings.TrimRight(parsed.Path, "/")
	if !strings.HasSuffix(basePath, "/v1beta") {
		basePath += "/v1beta"
	}
	escapedModel := url.PathEscape(cleanModel)
	parsed.Path = basePath + "/models/" + cleanModel + ":generateContent"
	if escapedModel != cleanModel {
		parsed.RawPath = basePath + "/models/" + escapedModel + ":generateContent"
	} else {
		parsed.RawPath = ""
	}
	return parsed.String(), nil
}

func ollamaChatEndpoint(raw string) (string, error) {
	if err := netguard.ValidateEndpoint(raw); err != nil || strings.TrimSpace(raw) == "" {
		return "", contract.NewError(contract.CodeInvalidBaseURL, "服务地址无效", http.StatusUnprocessableEntity, false)
	}
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	path := strings.TrimRight(parsed.Path, "/")
	if strings.HasSuffix(path, "/api") {
		parsed.Path = path + "/chat"
	} else {
		parsed.Path = path + "/api/chat"
	}
	parsed.RawPath = ""
	return parsed.String(), nil
}

func readJSONInt64(fields map[string]json.RawMessage, key string) (int64, bool) {
	raw, ok := fields[key]
	if !ok {
		return 0, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var value int64
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return 0, false
	}
	return value, true
}

// readUsageValue 区分字段缺失/null（present=false, valid=true）、合法非负整数（present=true, valid=true）
// 与负数或非法类型（present=true, valid=false）。
func readUsageValue(details map[string]json.RawMessage, keys ...string) (int64, bool, bool) {
	if details == nil {
		return 0, false, true
	}
	for _, key := range keys {
		value, ok := details[key]
		if !ok {
			continue
		}
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		var count int64
		if json.Unmarshal(trimmed, &count) == nil && count >= 0 {
			return count, true, true
		}
		return 0, true, false
	}
	return 0, false, true
}

// --- 错误分类与脱敏 ---

func mapTransportError(ctx context.Context, err error) error {
	if errors.Is(err, netguard.ErrResponseTooLarge) {
		return contract.NewError(contract.CodeResponseTooLarge, contract.SafeUpstreamMessage(contract.CodeResponseTooLarge), http.StatusBadGateway, false).WithCause(err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return contract.NewError(contract.CodeUpstreamTimeout, contract.SafeUpstreamMessage(contract.CodeUpstreamTimeout), http.StatusGatewayTimeout, true).WithCause(err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return contract.NewError(contract.CodeRequestCancelled, contract.SafeUpstreamMessage(contract.CodeRequestCancelled), 499, false).WithCause(err)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return contract.NewError(contract.CodeUpstreamTimeout, contract.SafeUpstreamMessage(contract.CodeUpstreamTimeout), http.StatusGatewayTimeout, true).WithCause(err)
	}
	return contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true).WithCause(err)
}

func mapHTTPStatusError(status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return contract.NewError(contract.CodeModelAuthFailed, contract.SafeUpstreamMessage(contract.CodeModelAuthFailed), http.StatusServiceUnavailable, true)
	case http.StatusTooManyRequests:
		return contract.NewError(contract.CodeUpstreamRateLimited, contract.SafeUpstreamMessage(contract.CodeUpstreamRateLimited), http.StatusTooManyRequests, true)
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return contract.NewError(contract.CodeInvalidRequest, contract.SafeUpstreamMessage(contract.CodeInvalidRequest), http.StatusBadRequest, false)
	default:
		return contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true)
	}
}

// ModelError 把任意上游或传输错误脱敏为统一安全分类错误，不泄露原始响应、密钥或题干。
func ModelError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, netguard.ErrResponseTooLarge) {
		return contract.NewError(contract.CodeResponseTooLarge, contract.SafeUpstreamMessage(contract.CodeResponseTooLarge), http.StatusBadGateway, false).WithCause(err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return contract.NewError(contract.CodeUpstreamTimeout, contract.SafeUpstreamMessage(contract.CodeUpstreamTimeout), http.StatusGatewayTimeout, true).WithCause(err)
	}
	if errors.Is(err, context.Canceled) {
		return contract.NewError(contract.CodeRequestCancelled, contract.SafeUpstreamMessage(contract.CodeRequestCancelled), 499, false).WithCause(err)
	}
	var structured *contract.Error
	if errors.As(err, &structured) && structured != nil {
		code := structured.Code
		if code == "" {
			code = contract.CodeModelUnavailable
		}
		return contract.NewError(code, contract.SafeUpstreamMessage(code), structured.HTTPStatus, structured.Retryable).WithCause(err)
	}
	return contract.NewError(contract.CodeModelUnavailable, contract.SafeUpstreamMessage(contract.CodeModelUnavailable), http.StatusServiceUnavailable, true).WithCause(err)
}
