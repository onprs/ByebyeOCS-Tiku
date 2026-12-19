// Package tiku 提供面向网课题目作答的多协议大模型核心库，支持无状态执行（Solver）与
// 有状态编排（Engine）双模运行，包含纯标准库四协议调用、题目与多媒体规范化、确定性缓存键、
// 音频转写缓存、幂等作答、服务端权威 token 用量汇总与内置模型能力元数据目录。
//
// 面向非 Go 编程体系与移动端，仓库配套提供语言无关契约（spec/v1 与 contract）、
// 统一 JSON-Envelope 调度总线（bridge）、C-ABI 原生库（adapters/cabi）、
// 移动端门面（adapters/mobile）、WASM 纯计算入口（adapters/wasm）与轻量 Sidecar（cmd/tiku-bridge）。
package tiku
