package main

import (
	"encoding/json"
	"testing"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

func TestWASMComputeDispatch(t *testing.T) {
	disp, err := newComputeDispatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()

	// 允许纯计算方法
	okRaw := invokeCompute(disp, []byte(`{"call_id":"w1","method":"question.prepare","payload":{"title":"<p>你好</p>","options":"A. 1\r\nB. 2","type":"single"}}`))
	var okResp struct {
		OK   bool                      `json:"ok"`
		Data contract.PreparedQuestion `json:"data"`
	}
	if err := json.Unmarshal(okRaw, &okResp); err != nil || !okResp.OK || okResp.Data.TitleText != "你好" {
		t.Fatalf("WASM 纯计算方法失败: %s err=%v", okRaw, err)
	}

	// 拒绝网络方法
	denyRaw := invokeCompute(disp, []byte(`{"call_id":"w2","method":"solver.solve","payload":{}}`))
	var denyResp contract.EnvelopeResponse
	if err := json.Unmarshal(denyRaw, &denyResp); err != nil || denyResp.OK || denyResp.Error == nil || denyResp.Error.Code != contract.CodeUnknownMethod {
		t.Fatalf("WASM 应拒绝网络方法: %s err=%v", denyRaw, err)
	}
}
