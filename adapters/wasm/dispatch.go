// Package main 提供纯计算内核的 WASM（wasip1 / js）适配入口。
//
// 仅开放无网络依赖的确定性计算方法（meta.info、question.prepare、question.cache_keys、
// answer.extract 与 catalog.*），供浏览器扩展、前端预处理或边缘沙箱直接复用。
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/onprs/ByebyeOCS-Tiku/bridge"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

var allowedComputeMethods = map[string]bool{
	"meta.info":             true,
	"question.prepare":      true,
	"question.cache_keys":   true,
	"answer.extract":        true,
	"catalog.info":          true,
	"catalog.lookup":        true,
	"catalog.vendors":       true,
	"catalog.vendor_models": true,
	"catalog.enrich":        true,
}

func newComputeDispatcher() (*bridge.Dispatcher, error) {
	return bridge.New(contract.RuntimeConfig{})
}

func invokeCompute(disp *bridge.Dispatcher, reqJSON []byte) []byte {
	var peek struct {
		CallID string `json:"call_id"`
		Method string `json:"method"`
	}
	if err := json.Unmarshal(reqJSON, &peek); err == nil {
		method := strings.TrimSpace(peek.Method)
		if method != "" && !allowedComputeMethods[method] {
			out, _ := json.Marshal(contract.EnvelopeResponse{
				APIVersion: contract.APIVersion,
				CallID:     peek.CallID,
				OK:         false,
				Error: contract.NewError(contract.CodeUnknownMethod, "WASM 纯计算内核不支持该方法", http.StatusNotFound, false).
					WithDetails(map[string]any{"method": method}),
			})
			return out
		}
	}
	return disp.Invoke(context.Background(), reqJSON)
}
