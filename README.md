# ByebyeOCS-Tiku

面向网课题目作答的多协议大模型题库核心库与跨语言桥接套件，支持 Go 直接集成，同时提供面向 Python、Node.js/TypeScript、Java、C#、Rust 及移动端（iOS/Android/Flutter/React Native）的标准接入契约与轻量适配层。

## 功能概览

- **纯标准库多协议模型调用**：支持 `openai-chat`、`anthropic-messages`、`gemini-generate-content` 与 `ollama-chat` 四种上游协议，提供 0-token 连通性检查（`CheckReachability`）与上游模型目录发现（`DiscoverModels`）。
- **无状态与有状态双模能力**：
  - **L1 无状态执行内核（`solver`）**：单次调用直接传入模型与多媒体槽位配置，输出规范化结果、精确缓存键、音频转写键、答案与完整槽位用量，外部语言可完全在宿主自有数据库中管理缓存与幂等。
  - **L2 有状态编排引擎（`Engine`）**：提供开箱即用的幂等重放、精确缓存、音频转写缓存联动失效与调用事实记录，持久化通过可组合接口注入（内置线程安全 `NewMemoryStore`）。
- **多模态与多载体支持**：支持图片（PNG/JPEG/GIF/WebP）与音频（WAV/MP3/OGG/FLAC/M4A/WebM/AAC）魔数校验、等比缩图与转述/转写槽位回退；支持 `data_url`、纯 `base64`、HTTP `multipart/form-data` 及受控本地沙箱 `file_path`。
- **分层网络策略与权威用量**：区分 `server_strict`（多租户服务端严格 SSRF 与代理拦截）、`server_local_test`、`client_system`（移动端/个人桌面端遵循系统代理与局域网模型服务）与 `custom_transport`；原始响应逐字段校验 token 统计并在缺失或矛盾时标记 `usage_incomplete`。
- **多端跨语言接入**：提供统一 JSON-Envelope 调度总线（`bridge`）、极简 C-ABI 原生库（`adapters/cabi`，支持 iOS `XCFramework` / Android `.so` / 桌面共享库）、移动端 `gomobile` 门面（`adapters/mobile`）、WASM 纯计算入口（`adapters/wasm`）与零 UI Sidecar（`cmd/tiku-bridge`，支持 HTTP / Unix Socket / stdio NDJSON）。
- **语言无关契约与内置模型目录**：随库提供 [spec/v1](spec/v1/)（JSON Schema、OpenAPI 3.1、算法规范与黄金测试向量）以及内置 `models.dev` 精简模型能力快照（支持 `-tags tiku_no_builtin_catalog` 按需裁剪）。

## 系统要求

- Go `1.25+`
- 构建 C-ABI 原生库时需要对应平台的 C 编译器（如 `gcc`、`clang`、Android NDK 或 Xcode）

## 安装与使用

### 1. Go 直接接入（无状态 `Solver`）

```bash
go get github.com/onprs/ByebyeOCS-Tiku
```

```go
package main

import (
	"context"
	"fmt"

	tiku "github.com/onprs/ByebyeOCS-Tiku"
)

func solveOnce(ctx context.Context) error {
	s, err := tiku.NewSolver(tiku.SolverOptions{})
	if err != nil {
		return err
	}
	resp, err := s.Solve(ctx, tiku.SolveRequest{
		RequestID:     "req-000001",
		CacheScope:    "user",
		CacheScopeKey: "user-scope-000001",
		Question: tiku.QuestionInput{
			Title:   "世界卫生组织的英文缩写是？",
			Options: "A. WHO\nB. WTO",
			Type:    "single",
		},
		Target: tiku.ModelSpec{
			ID:              "default-text",
			Protocol:        tiku.ProtocolOpenAIChat,
			BaseURL:         "https://models.example.com/v1",
			APIKey:          "<API_KEY>",
			Model:           "<上游模型标识>",
			MaxOutputTokens: 2048,
		},
		Budget:      tiku.Budget{MaxOutputTokens: 512},
		CachePolicy: &tiku.CachePolicy{Allow: true, TTLDays: 7},
	})
	if err != nil {
		return err
	}
	fmt.Println(resp.Answer, resp.Cacheable, resp.Usage.Complete)
	return nil
}
```

有状态场景可继续使用 `tiku.NewRegistry`、`tiku.NewClient` 与 `tiku.NewEngine`（支持传入完整 `Store` 或按需传入 `Idempotency` / `AnswerCache` / `AudioTranscripts` / `ModelToggles` / `Facts` 子接口）。

### 2. 非 Go 服务端与桌面端接入（`tiku-bridge`）

构建轻量无 UI 桥接程序：

```bash
go build -o tiku-bridge ./cmd/tiku-bridge
```

- **HTTP / Unix Socket Sidecar 模式**（接口定义见 [spec/v1/openapi.yaml](spec/v1/openapi.yaml)）：
  ```bash
  TIKU_TOKEN="<服务令牌>" ./tiku-bridge serve --listen 127.0.0.1:18093 --token-env TIKU_TOKEN
  ```
  支持通过 `--config <runtime.json>` 预载运行时与初始模型配置，也支持监听本地套接字或查看版本：
  ```bash
  ./tiku-bridge serve --listen unix:///tmp/tiku-bridge.sock
  ./tiku-bridge version
  ```
- **stdio NDJSON 子进程模式**（适合 Python / Node.js / Electron / Tauri 拉起）：
  ```bash
  ./tiku-bridge stdio --network-policy client_system
  ```
  向标准输入逐行发送 JSON-Envelope（如 `{"api_version":"v1","call_id":"c1","method":"meta.info"}`），从标准输出逐行读取响应；耗时调用可随时发送 `{"method":"bridge.cancel","payload":{"call_id":"c1"}}` 取消。

### 3. 移动端与进程内 FFI 接入

- **C-ABI 原生库**（适用 iOS Swift、Android Kotlin/JNI、Flutter `dart:ffi`、React Native、Python `ctypes`、Node.js `koffi`、Rust、C#）：头文件位于 [adapters/cabi/include/tiku.h](adapters/cabi/include/tiku.h)，仅导出 `tiku_abi_version`、`tiku_runtime_new`、`tiku_runtime_free`、`tiku_invoke`、`tiku_cancel`、`tiku_bytes_free` 六个函数。
- **移动端 `gomobile` 门面**：包路径 `github.com/onprs/ByebyeOCS-Tiku/adapters/mobile`，默认启用 `client_system` 网络策略，提供 `NewRuntime`、`Invoke`、`Cancel` 与 `Close`。
- **WASM 纯计算入口**：包路径 `github.com/onprs/ByebyeOCS-Tiku/adapters/wasm`，暴露无网络依赖的题目规范化、缓存键计算、答案提取与目录查询能力。

跨平台原生构建与打包命令请参阅 [docs/development/cross-language-build.md](docs/development/cross-language-build.md)。

### 4. 语言无关契约与测试向量

- [spec/v1/algorithms.md](spec/v1/algorithms.md)：规范化、媒体摘要、精确缓存键、答案提取与调度信封规范
- [spec/v1/schema/](spec/v1/schema/)：错误、信封与无状态求解 JSON Schema
- [spec/v1/openapi.yaml](spec/v1/openapi.yaml)：HTTP Sidecar OpenAPI 3.1 契约
- [spec/v1/vectors/conformance_v1.json](spec/v1/vectors/conformance_v1.json)：跨语言一致性黄金测试向量

## 维护工具（仅限仓库维护环境）

更新随库内置的 `models.dev` 模型能力元数据快照时，请参阅 [docs/development/catalog-snapshot.md](docs/development/catalog-snapshot.md)。

## 许可证

本项目代码采用 [MIT License](LICENSE)。内置模型能力元数据快照的第三方许可声明见 [NOTICE](NOTICE) 与 `licenses/` 目录。
