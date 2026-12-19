// Package tikumobile 提供面向 gomobile bind（iOS XCFramework / Android AAR）的极薄移动端门面。
//
// 导出签名严格收敛为 gomobile 原生支持的原始类型（int、string、bool、error 与单一句柄结构体），
// 全部业务契约经由 JSON-Envelope 透传给 bridge.Dispatcher，避免跨端绑定层与核心 DTO 漂移。
package tikumobile

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/onprs/ByebyeOCS-Tiku/bridge"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

// ABIVersion 返回统一跨端协议版本号。
func ABIVersion() int {
	return int(contract.ABIVersion)
}

// Runtime 持有单个移动端运行时实例。
type Runtime struct {
	disp *bridge.Dispatcher
}

// NewRuntime 根据 JSON 配置创建移动端运行时；未指定 network_policy 时默认启用 client_system。
func NewRuntime(configJSON string) (*Runtime, error) {
	var cfg contract.RuntimeConfig
	if trimmed := strings.TrimSpace(configJSON); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
			return nil, contract.NewError(contract.CodeInvalidRequest, "移动端配置 JSON 格式无效", http.StatusBadRequest, false)
		}
	}
	if cfg.Client.NetworkPolicy == "" && !cfg.Client.AllowLoopback && !cfg.Client.AllowFakeIP {
		cfg.Client.NetworkPolicy = contract.NetworkPolicyClientSystem
	}
	disp, err := bridge.New(cfg)
	if err != nil {
		return nil, err
	}
	return &Runtime{disp: disp}, nil
}

// Invoke 在调用方后台线程同步执行一次 JSON-Envelope 请求，始终返回合法 JSON 响应信封。
func (r *Runtime) Invoke(requestJSON string) string {
	if r == nil || r.disp == nil {
		raw, _ := json.Marshal(contract.EnvelopeResponse{
			APIVersion: contract.APIVersion,
			OK:         false,
			Error:      contract.NewError(contract.CodeRequestCancelled, "运行时未初始化或已关闭", 499, false),
		})
		return string(raw)
	}
	return string(r.disp.Invoke(context.Background(), []byte(requestJSON)))
}

// Cancel 从任意线程取消指定 callID 对应的在途请求。
func (r *Runtime) Cancel(callID string) bool {
	if r == nil || r.disp == nil {
		return false
	}
	return r.disp.Cancel(callID)
}

// Close 关闭运行时并取消全部在途请求。
func (r *Runtime) Close() {
	if r != nil && r.disp != nil {
		r.disp.Close()
	}
}
