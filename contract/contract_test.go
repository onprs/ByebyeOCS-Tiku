package contract_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

func TestMediaInputUnmarshalVariants(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantKind string
		wantData string
		wantPath string
	}{
		{"plain_string_data_url", `"data:image/png;base64,AAAA"`, contract.MediaKindDataURL, "data:image/png;base64,AAAA", ""},
		{"object_inferred_data_url", `{"data":"data:audio/wav;base64,UklG"}`, contract.MediaKindDataURL, "data:audio/wav;base64,UklG", ""},
		{"object_inferred_base64", `{"data":"AAAA","mime":"image/png"}`, contract.MediaKindBase64, "AAAA", ""},
		{"object_inferred_file_path", `{"path":"/tmp/q1.png"}`, contract.MediaKindFilePath, "", "/tmp/q1.png"},
		{"explicit_kind", `{"kind":"base64","data":"BBBB"}`, contract.MediaKindBase64, "BBBB", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var m contract.MediaInput
			if err := json.Unmarshal([]byte(tc.raw), &m); err != nil {
				t.Fatalf("反序列化失败: %v", err)
			}
			if m.Kind != tc.wantKind || m.Data != tc.wantData || m.Path != tc.wantPath {
				t.Fatalf("解析结果不符: %+v", m)
			}
		})
	}
}

func TestStructuredErrorAndStoreFactJSONRoundtrip(t *testing.T) {
	cause := errors.New("secret-upstream-detail")
	err := contract.NewError(contract.CodeInvalidImageFormat, "图片无效", 0, false).
		WithDetails(map[string]any{"field": "question.images[0]"}).
		WithCause(cause)
	if err.HTTPStatus != http.StatusUnprocessableEntity || !errors.Is(err, cause) {
		t.Fatalf("错误状态或根因包装异常: %+v", err)
	}
	encoded, marshalErr := json.Marshal(err)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if strings.Contains(string(encoded), "secret-upstream-detail") {
		t.Fatalf("内部 Cause 不得参与 JSON 序列化: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"code":"invalid_image_format"`) || !strings.Contains(string(encoded), `"http_status":422`) {
		t.Fatalf("结构化错误 JSON 缺少关键字段: %s", encoded)
	}

	if got := contract.AsError(errors.New("plain")); got.Code != contract.CodeInternalError || got.HTTPStatus != http.StatusInternalServerError {
		t.Fatalf("普通错误归并异常: %+v", got)
	}
	if got := contract.DefaultHTTPStatus(contract.CodeUnauthorized); got != http.StatusUnauthorized {
		t.Fatalf("unauthorized 状态码应为 401，得到 %d", got)
	}
	if msg := contract.SafeUpstreamMessage(contract.CodeUpstreamRateLimited); msg == "" {
		t.Fatal("SafeUpstreamMessage 返回空文案")
	}

	rec := contract.RequestRecord{
		IdempotencyKey: "idem-1",
		RequestID:      "req-1",
		Fingerprint:    "fp",
		State:          "completed",
		Response:       json.RawMessage(`{"answer":"WHO"}`),
		CreatedAt:      time.Now().UTC(),
	}
	recJSON, err2 := json.Marshal(rec)
	if err2 != nil || !strings.Contains(string(recJSON), `"response":{"answer":"WHO"}`) {
		t.Fatalf("RequestRecord.Response 应序列化为原生 JSON 对象而非 Base64: %s err=%v", recJSON, err2)
	}

	ce := contract.CacheEntry{MaxAgeMS: 60000}
	if ce.EffectiveMaxAge() != time.Minute {
		t.Fatalf("CacheEntry.EffectiveMaxAge 异常: %v", ce.EffectiveMaxAge())
	}
	ae := contract.AudioTranscription{MaxAgeMS: 30000}
	if ae.EffectiveMaxAge() != 30*time.Second {
		t.Fatalf("AudioTranscription.EffectiveMaxAge 异常: %v", ae.EffectiveMaxAge())
	}
}
