package main

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/onprs/ByebyeOCS-Tiku/bridge"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

type httpHandlerOptions struct {
	BearerToken  string
	MaxBodyBytes int64
}

func newHTTPHandler(disp *bridge.Dispatcher, opts httpHandlerOptions) http.Handler {
	maxBody := opts.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = defaultMaxBodyBytes
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":      "ok",
			"api_version": contract.APIVersion,
		})
	})

	authed := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if opts.BearerToken != "" {
				auth := strings.TrimSpace(r.Header.Get("Authorization"))
				token, ok := strings.CutPrefix(auth, "Bearer ")
				if !ok || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(token)), []byte(opts.BearerToken)) != 1 {
					writeEnvelope(w, contract.EnvelopeResponse{
						APIVersion: contract.APIVersion,
						OK:         false,
						Error:      contract.NewError(contract.CodeUnauthorized, "未授权或服务令牌无效", http.StatusUnauthorized, false),
					}, http.StatusUnauthorized)
					return
				}
			}
			next(w, r)
		}
	}

	dispatchBody := func(method string) http.HandlerFunc {
		return authed(func(w http.ResponseWriter, r *http.Request) {
			body, err := readBoundedBody(w, r, maxBody)
			if err != nil {
				writeEnvelope(w, contract.EnvelopeResponse{
					APIVersion: contract.APIVersion,
					OK:         false,
					Error:      contract.AsError(err),
				}, 0)
				return
			}
			callID := strings.TrimSpace(r.Header.Get("X-Call-ID"))
			timeoutMS := parseTimeoutHeader(r.Header.Get("X-Timeout-MS"))
			resp := disp.CallMethod(r.Context(), callID, method, timeoutMS, body)
			writeEnvelope(w, resp, 0)
		})
	}

	// 统一 JSON-Envelope RPC 入口
	mux.HandleFunc("POST /v1/rpc", authed(func(w http.ResponseWriter, r *http.Request) {
		body, err := readBoundedBody(w, r, maxBody)
		if err != nil {
			writeEnvelope(w, contract.EnvelopeResponse{
				APIVersion: contract.APIVersion,
				OK:         false,
				Error:      contract.AsError(err),
			}, 0)
			return
		}
		resp := disp.InvokeEnvelope(r.Context(), body)
		writeEnvelope(w, resp, 0)
	}))

	mux.HandleFunc("POST /v1/calls/{call_id}/cancel", authed(func(w http.ResponseWriter, r *http.Request) {
		targetID := strings.TrimSpace(r.PathValue("call_id"))
		payload, _ := json.Marshal(map[string]string{"call_id": targetID})
		resp := disp.CallMethod(r.Context(), "", "bridge.cancel", 0, payload)
		writeEnvelope(w, resp, 0)
	}))

	// L1 无状态与公共能力 REST 入口
	mux.HandleFunc("GET /v1/meta", authed(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "meta.info", 0, nil), 0)
	}))
	mux.HandleFunc("POST /v1/questions/prepare", dispatchBody("question.prepare"))
	mux.HandleFunc("POST /v1/questions/cache-keys", dispatchBody("question.cache_keys"))
	mux.HandleFunc("POST /v1/answer/extract", dispatchBody("answer.extract"))

	// POST /v1/solve 同时支持 application/json 与 multipart/form-data（减少移动端/后端 Base64 膨胀）
	mux.HandleFunc("POST /v1/solve", authed(func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		callID := strings.TrimSpace(r.Header.Get("X-Call-ID"))
		timeoutMS := parseTimeoutHeader(r.Header.Get("X-Timeout-MS"))
		if mediaType == "multipart/form-data" {
			payload, err := parseMultipartSolveRequest(w, r, maxBody)
			if err != nil {
				writeEnvelope(w, contract.EnvelopeResponse{
					APIVersion: contract.APIVersion,
					CallID:     callID,
					OK:         false,
					Error:      contract.AsError(err),
				}, 0)
				return
			}
			writeEnvelope(w, disp.CallMethod(r.Context(), callID, "solver.solve", timeoutMS, payload), 0)
			return
		}
		body, err := readBoundedBody(w, r, maxBody)
		if err != nil {
			writeEnvelope(w, contract.EnvelopeResponse{
				APIVersion: contract.APIVersion,
				CallID:     callID,
				OK:         false,
				Error:      contract.AsError(err),
			}, 0)
			return
		}
		writeEnvelope(w, disp.CallMethod(r.Context(), callID, "solver.solve", timeoutMS, body), 0)
	}))

	mux.HandleFunc("POST /v1/upstreams/reachability", dispatchBody("upstream.check_reachability"))
	mux.HandleFunc("POST /v1/upstreams/discover", dispatchBody("upstream.discover_models"))
	mux.HandleFunc("POST /v1/upstreams/test", dispatchBody("upstream.test_endpoint"))

	// 内置模型能力目录 REST 入口
	mux.HandleFunc("GET /v1/catalog/info", authed(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "catalog.info", 0, nil), 0)
	}))
	mux.HandleFunc("GET /v1/catalog/vendors", authed(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "catalog.vendors", 0, nil), 0)
	}))
	mux.HandleFunc("GET /v1/catalog/vendors/{vendor}/models", authed(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := json.Marshal(map[string]string{"vendor": r.PathValue("vendor")})
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "catalog.vendor_models", 0, payload), 0)
	}))
	mux.HandleFunc("GET /v1/catalog/lookup", authed(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := json.Marshal(map[string]string{
			"vendor": r.URL.Query().Get("vendor"),
			"model":  r.URL.Query().Get("model"),
		})
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "catalog.lookup", 0, payload), 0)
	}))
	mux.HandleFunc("POST /v1/catalog/enrich", dispatchBody("catalog.enrich"))

	// 可选 L2 有状态 Engine REST 入口
	mux.HandleFunc("POST /v1/engine/answer", authed(func(w http.ResponseWriter, r *http.Request) {
		body, err := readBoundedBody(w, r, maxBody)
		if err != nil {
			writeEnvelope(w, contract.EnvelopeResponse{APIVersion: contract.APIVersion, OK: false, Error: contract.AsError(err)}, 0)
			return
		}
		idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if idemKey != "" {
			var probe map[string]json.RawMessage
			if json.Unmarshal(body, &probe) == nil {
				if _, hasReq := probe["request"]; !hasReq {
					wrapped, _ := json.Marshal(map[string]any{
						"idempotency_key": idemKey,
						"request":         json.RawMessage(body),
					})
					body = wrapped
				}
			}
		}
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "engine.answer", parseTimeoutHeader(r.Header.Get("X-Timeout-MS")), body), 0)
	}))
	mux.HandleFunc("GET /v1/engine/requests/{idempotency_key}", authed(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := json.Marshal(map[string]string{"idempotency_key": r.PathValue("idempotency_key")})
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "engine.request_status", 0, payload), 0)
	}))
	mux.HandleFunc("POST /v1/engine/cache/invalidate", dispatchBody("engine.invalidate_cache"))
	mux.HandleFunc("PUT /v1/engine/registry", dispatchBody("engine.replace_registry"))
	mux.HandleFunc("GET /v1/engine/models", authed(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "engine.list_models", 0, nil), 0)
	}))
	mux.HandleFunc("PUT /v1/engine/models/{model_id}/disabled", authed(func(w http.ResponseWriter, r *http.Request) {
		body, err := readBoundedBody(w, r, maxBody)
		if err != nil {
			writeEnvelope(w, contract.EnvelopeResponse{APIVersion: contract.APIVersion, OK: false, Error: contract.AsError(err)}, 0)
			return
		}
		var input struct {
			Disabled bool `json:"disabled"`
		}
		if err := json.Unmarshal(body, &input); err != nil {
			writeEnvelope(w, contract.EnvelopeResponse{
				APIVersion: contract.APIVersion,
				OK:         false,
				Error:      contract.NewError(contract.CodeInvalidRequest, "请求体 JSON 无效", http.StatusBadRequest, false),
			}, 0)
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"model_id": r.PathValue("model_id"),
			"disabled": input.Disabled,
		})
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "engine.set_model_disabled", 0, payload), 0)
	}))
	mux.HandleFunc("POST /v1/engine/models/{model_id}/test", authed(func(w http.ResponseWriter, r *http.Request) {
		body, err := readBoundedBody(w, r, maxBody)
		if err != nil {
			writeEnvelope(w, contract.EnvelopeResponse{APIVersion: contract.APIVersion, OK: false, Error: contract.AsError(err)}, 0)
			return
		}
		var input struct {
			Kind        string `json:"kind"`
			ConfirmCost bool   `json:"confirm_cost"`
		}
		if err := json.Unmarshal(body, &input); err != nil {
			writeEnvelope(w, contract.EnvelopeResponse{
				APIVersion: contract.APIVersion,
				OK:         false,
				Error:      contract.NewError(contract.CodeInvalidRequest, "请求体 JSON 无效", http.StatusBadRequest, false),
			}, 0)
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"model_id":     r.PathValue("model_id"),
			"kind":         input.Kind,
			"confirm_cost": input.ConfirmCost,
		})
		writeEnvelope(w, disp.CallMethod(r.Context(), r.Header.Get("X-Call-ID"), "engine.test_model", parseTimeoutHeader(r.Header.Get("X-Timeout-MS")), payload), 0)
	}))

	return mux
}

func parseMultipartSolveRequest(w http.ResponseWriter, r *http.Request, maxBody int64) (json.RawMessage, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, contract.NewError(contract.CodeMediaLimitExceeded, "multipart 请求超过体积上限", http.StatusRequestEntityTooLarge, false).WithCause(err)
		}
		return nil, contract.NewError(contract.CodeInvalidRequest, "multipart 请求解析失败", http.StatusBadRequest, false).WithCause(err)
	}
	rawPayload := strings.TrimSpace(r.FormValue("payload"))
	if rawPayload == "" {
		return nil, contract.NewError(contract.CodeInvalidRequest, "multipart 请求缺少 payload 字段", http.StatusBadRequest, false)
	}
	var req contract.SolveRequest
	if err := json.Unmarshal([]byte(rawPayload), &req); err != nil {
		return nil, contract.NewError(contract.CodeInvalidRequest, "multipart payload JSON 无效", http.StatusBadRequest, false).WithCause(err)
	}

	readMediaParts := func(fieldNames ...string) ([]contract.MediaInput, error) {
		var result []contract.MediaInput
		if r.MultipartForm == nil {
			return nil, nil
		}
		for _, field := range fieldNames {
			for _, fh := range r.MultipartForm.File[field] {
				f, err := fh.Open()
				if err != nil {
					return nil, contract.NewError(contract.CodeInvalidRequest, "无法读取上传的媒体文件", http.StatusBadRequest, false).WithCause(err)
				}
				data, readErr := io.ReadAll(io.LimitReader(f, maxBody+1))
				_ = f.Close()
				if readErr != nil || int64(len(data)) > maxBody {
					return nil, contract.NewError(contract.CodeMediaLimitExceeded, "上传的媒体文件超过体积上限", http.StatusRequestEntityTooLarge, false)
				}
				result = append(result, contract.MediaInput{
					Kind: contract.MediaKindBase64,
					Data: base64.StdEncoding.EncodeToString(data),
					MIME: fh.Header.Get("Content-Type"),
				})
			}
		}
		return result, nil
	}

	imgParts, err := readMediaParts("images", "image")
	if err != nil {
		return nil, err
	}
	audParts, err := readMediaParts("audios", "audio")
	if err != nil {
		return nil, err
	}
	req.Question.ImageInputs = append(req.Question.ImageInputs, imgParts...)
	req.Question.AudioInputs = append(req.Question.AudioInputs, audParts...)
	encoded, err := json.Marshal(req)
	if err != nil {
		return nil, contract.NewError(contract.CodeInternalError, "序列化请求失败", http.StatusInternalServerError, false)
	}
	return encoded, nil
}

func readBoundedBody(w http.ResponseWriter, r *http.Request, maxBody int64) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, contract.NewError(contract.CodeMediaLimitExceeded, "请求体超过大小上限", http.StatusRequestEntityTooLarge, false)
		}
		return nil, contract.NewError(contract.CodeInvalidRequest, "读取请求体失败", http.StatusBadRequest, false).WithCause(err)
	}
	return data, nil
}

func parseTimeoutHeader(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func writeEnvelope(w http.ResponseWriter, resp contract.EnvelopeResponse, overrideStatus int) {
	status := http.StatusOK
	if overrideStatus > 0 {
		status = overrideStatus
	} else if !resp.OK && resp.Error != nil {
		status = resp.Error.HTTPStatus
		if status <= 0 {
			status = contract.DefaultHTTPStatus(resp.Error.Code)
		}
		if status == 499 {
			status = http.StatusConflict
		}
	}
	writeJSON(w, status, resp)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
