// Package contract 定义 ByebyeOCS-Tiku 语言无关的公开数据结构、稳定错误码与统一信封契约。
//
// 本包仅依赖 Go 标准库，所有公开类型均带有稳定的 snake_case JSON 标签，
// 用于 Go 核心库、无状态求解器、有状态编排层、C-ABI 原生库与 Sidecar 桥接服务共享。
package contract

import (
	"errors"
	"net/http"
)

// 稳定错误码集合，跨 Go、HTTP、stdio、C-ABI 与移动端保持一致。
const (
	CodeInvalidEnvelope          = "invalid_envelope"
	CodeUnknownMethod            = "unknown_method"
	CodeUnauthorized             = "unauthorized"
	CodeInvalidRequest           = "invalid_request"
	CodeInvalidBaseURL           = "invalid_base_url"
	CodeUnsupportedProtocol      = "unsupported_protocol"
	CodeMissingAPIKey            = "missing_api_key"
	CodeInvalidQuestion          = "invalid_question"
	CodeInvalidQuestionType      = "invalid_question_type"
	CodeEmptyTitle               = "empty_title"
	CodeQuestionTooLarge         = "question_too_large"
	CodeMediaLimitExceeded       = "media_limit_exceeded"
	CodeMediaPlaceholderMissing  = "media_placeholder_missing"
	CodeInvalidImageFormat       = "invalid_image_format"
	CodeInvalidAudioFormat       = "invalid_audio_format"
	CodeLocalFileMediaDisabled   = "local_file_media_disabled"
	CodeInvalidMode              = "invalid_mode"
	CodeInvalidScope             = "invalid_scope"
	CodeInvalidScopeKey          = "invalid_scope_key"
	CodeSharedCacheDisabled      = "shared_cache_disabled"
	CodeInvalidCachePolicy       = "invalid_cache_policy"
	CodeCacheNotAllowed          = "cache_not_allowed"
	CodeBudgetInvalid            = "budget_invalid"
	CodeBudgetExceeded           = "budget_exceeded"
	CodeModelNotConfigured       = "model_not_configured"
	CodeModelDisabled            = "model_disabled"
	CodeModelUnavailable         = "model_unavailable"
	CodeModelAuthFailed          = "model_auth_failed"
	CodeUpstreamRateLimited      = "upstream_rate_limited"
	CodeUpstreamTimeout          = "upstream_timeout"
	CodeRequestCancelled         = "request_cancelled"
	CodeResponseTooLarge         = "response_too_large"
	CodeVisionUnsupported        = "vision_unsupported"
	CodeAudioUnsupported         = "audio_unsupported"
	CodeEmptyAnswer              = "empty_answer"
	CodeUsageIncomplete          = "usage_incomplete"
	CodeIdempotencyRequired      = "idempotency_required"
	CodeIdempotencyInvalid       = "idempotency_invalid"
	CodeIdempotencyConflict      = "idempotency_conflict"
	CodeRequestNotFound          = "request_not_found"
	CodeRequestInProgress        = "request_in_progress"
	CodeRequestUnknown           = "request_unknown"
	CodeInvalidTestKind          = "invalid_test_kind"
	CodeCostConfirmationRequired = "cost_confirmation_required"
	CodeNotFound                 = "not_found"
	CodeCatalogUnavailable       = "catalog_unavailable"
	CodeEngineNotEnabled         = "engine_not_enabled"
	CodeInternalError            = "internal_error"
)

// Error 是跨边界统一的结构化错误，携带稳定错误码、建议 HTTP 状态码、可重试标记与可选明细。
// 内部原始错误仅存于 Err 字段供进程内排查，不参与 JSON 序列化，避免泄漏上游报文、密钥或题干。
type Error struct {
	Code       string         `json:"code"`
	Message    string         `json:"message"`
	HTTPStatus int            `json:"http_status"`
	Retryable  bool           `json:"retryable"`
	Details    map[string]any `json:"details,omitempty"`
	Err        error          `json:"-"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// NewError 构造结构化错误。
func NewError(code, message string, status int, retryable bool) *Error {
	if status <= 0 {
		status = DefaultHTTPStatus(code)
	}
	return &Error{
		Code:       code,
		Message:    message,
		HTTPStatus: status,
		Retryable:  retryable,
	}
}

// WithDetails 返回附加结构化明细字段的错误副本。
func (e *Error) WithDetails(details map[string]any) *Error {
	if e == nil {
		return nil
	}
	cp := *e
	if len(details) > 0 {
		cp.Details = make(map[string]any, len(details))
		for k, v := range details {
			cp.Details[k] = v
		}
	}
	return &cp
}

// WithCause 返回保留内部根因错误的副本（不参与 JSON 序列化）。
func (e *Error) WithCause(err error) *Error {
	if e == nil {
		return nil
	}
	cp := *e
	cp.Err = err
	return &cp
}

// AsError 将任意错误归并为结构化 *Error。
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var target *Error
	if errors.As(err, &target) && target != nil {
		cp := *target
		if cp.HTTPStatus <= 0 {
			cp.HTTPStatus = DefaultHTTPStatus(cp.Code)
		}
		return &cp
	}
	return NewError(CodeInternalError, "题库服务内部错误", http.StatusInternalServerError, false)
}

// DefaultHTTPStatus 返回错误码对应的默认建议 HTTP 状态码。
func DefaultHTTPStatus(code string) int {
	switch code {
	case CodeUnauthorized:
		return http.StatusUnauthorized
	case CodeInvalidEnvelope, CodeIdempotencyRequired, CodeIdempotencyInvalid, CodeInvalidRequest:
		return http.StatusBadRequest
	case CodeUnknownMethod, CodeRequestNotFound, CodeNotFound:
		return http.StatusNotFound
	case CodeModelDisabled, CodeSharedCacheDisabled, CodeIdempotencyConflict, CodeRequestInProgress, CodeRequestUnknown:
		return http.StatusConflict
	case CodeInvalidBaseURL, CodeUnsupportedProtocol, CodeMissingAPIKey, CodeInvalidQuestion,
		CodeInvalidQuestionType, CodeEmptyTitle, CodeQuestionTooLarge, CodeMediaLimitExceeded,
		CodeMediaPlaceholderMissing, CodeInvalidImageFormat, CodeInvalidAudioFormat, CodeLocalFileMediaDisabled,
		CodeInvalidMode, CodeInvalidScope, CodeInvalidScopeKey, CodeInvalidCachePolicy,
		CodeCacheNotAllowed, CodeBudgetInvalid, CodeBudgetExceeded, CodeVisionUnsupported,
		CodeAudioUnsupported, CodeInvalidTestKind:
		return http.StatusUnprocessableEntity
	case CodeCostConfirmationRequired:
		return http.StatusPreconditionRequired
	case CodeUpstreamRateLimited:
		return http.StatusTooManyRequests
	case CodeRequestCancelled:
		return 499
	case CodeEmptyAnswer, CodeResponseTooLarge, CodeUsageIncomplete:
		return http.StatusBadGateway
	case CodeModelNotConfigured, CodeModelUnavailable, CodeModelAuthFailed, CodeCatalogUnavailable, CodeEngineNotEnabled:
		return http.StatusServiceUnavailable
	case CodeUpstreamTimeout:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

// SafeUpstreamMessage 只返回固定安全文案，不回显上游响应、URL、密钥或题干。
func SafeUpstreamMessage(code string) string {
	switch code {
	case CodeModelAuthFailed:
		return "模型服务认证失败"
	case CodeUpstreamRateLimited:
		return "模型服务限流，请稍后人工重试"
	case CodeUpstreamTimeout:
		return "模型调用超时，结果未知"
	case CodeRequestCancelled:
		return "请求已取消，模型结果未知"
	case CodeResponseTooLarge:
		return "模型响应超过大小上限"
	case CodeInvalidRequest:
		return "模型请求参数无效"
	case CodeUnsupportedProtocol:
		return "该协议不支持无用量连通测试"
	case CodeModelUnavailable:
		return "模型服务不可用"
	default:
		return "模型调用失败"
	}
}
