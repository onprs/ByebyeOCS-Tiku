# ByebyeOCS-Tiku

纯 Go 实现的多协议大模型答题核心库，提供题目规范化、精确答案缓存、多媒体转述/转写槽位、幂等作答编排与服务端权威 token 用量汇总。

## 功能概览

- **多协议模型调用**：支持 `openai-chat`、`anthropic-messages`、`gemini-generate-content` 与 `ollama-chat` 四种上游协议，内置无 token 连通性探测（`CheckReachability`）与上游模型目录发现（`DiscoverModels`）。
- **题目规范化与精确缓存**：对题干、选项顺序、图片与音频字节做确定性清洗与 SHA-256 摘要，严格区分 `cache_first` 与 `always_llm`，支持请求级 `CachePolicy`（`Allow`、`TTLDays`）与缓存失效联动。精确缓存命中时 token 消耗为 0，绝不将模糊历史检索充当缓存命中。
- **多模态与槽位回退**：支持图片（PNG/JPEG/GIF/WebP）与音频（WAV/MP3/OGG/FLAC/M4A/WebM/AAC）魔数校验与解码；当答题模型不支持原生视觉或音频时，自动串联配置的图片转述（`caption`）或音频逐字转写（`transcribe`，含独立转写缓存）槽位并汇总各槽位 token。
- **权威用量与安全边界**：通过原始响应校验解析 token 统计，上游缺失或数值矛盾时自动标记 `usage_incomplete`；内置私网/回环拦截、重定向禁止、响应体上限与固定安全错误码脱敏。
- **可插拔存储与热更新**：持久化完全通过 `Store` 接口注入（内置线程安全纯内存实现 `NewMemoryStore`，无数据库驱动依赖）；模型与密钥快照通过 `Registry` 支持运行时原子热替换。
- **内置模型元数据目录**：随库内置 `models.dev` 精简模型能力快照（`BuiltinCatalog`、`EnrichDiscoveredModels`），用于自动补全上下文窗口与视觉/音频/推理能力标记。

## 系统要求

- Go `1.26+`

## 安装

```bash
go get github.com/onprs/ByebyeOCS-Tiku
```

## 基本用法

```go
package main

import (
	"context"
	"fmt"
	"time"

	tiku "github.com/onprs/ByebyeOCS-Tiku"
)

func example(ctx context.Context) error {
	client, err := tiku.NewClient(tiku.ClientOptions{
		Timeout: 90 * time.Second,
	})
	if err != nil {
		return err
	}

	registry := tiku.NewRegistry([]tiku.Model{
		{
			ID:              "default-text",
			DisplayName:     "默认文字模型",
			Protocol:        tiku.ProtocolOpenAIChat,
			BaseURL:         "https://models.example.com/v1",
			Model:           "<上游模型标识>",
			MaxOutputTokens: 2048,
		},
	}, map[string]string{
		"default-text": "<API_KEY>",
	})

	engine, err := tiku.NewEngine(tiku.Options{
		Registry:       registry,
		Client:         client,
		Store:          tiku.NewMemoryStore(),
		DefaultModelID: "default-text",
	})
	if err != nil {
		return err
	}

	resp, err := engine.Answer(ctx, tiku.Request{
		RequestID:       "req-000001",
		ModelOfferingID: "default-text",
		Mode:            "cache_first",
		CacheScope:      "user",
		CacheScopeKey:   "user-scope-000001",
		Question: tiku.QuestionInput{
			Title:   "世界卫生组织的英文缩写是？",
			Options: "A. WHO\nB. WTO",
			Type:    "single",
		},
		Budget:      tiku.Budget{MaxOutputTokens: 512},
		CachePolicy: &tiku.CachePolicy{Allow: true, TTLDays: 7},
	}, "idem-000001")
	if err != nil {
		return err
	}

	fmt.Println(resp.Answer, resp.Cache.Hit, resp.Usage.Complete)
	return nil
}
```

### 核心入口

- `NewEngine`：构造核心作答引擎，提供 `Answer`、`Legacy`、`TestModel`、`DiscoverModels`、`CheckReachability`、`InvalidateCache`、`RequestStatus`、`Models` 与 `SetModelDisabled`。
- `NewClient`：构造受安全边界约束的多协议上游模型客户端。
- `NewRegistry`：管理运行时模型列表、密钥与默认/图片/音频槽位映射，支持原子 `ReplaceWithDefaultSlots`。
- `Store` / `NewMemoryStore`：定义幂等、精确缓存、音频转写缓存与调用事实持久化契约，并提供内置纯内存实现。
- `PrepareQuestionWithMedia` / `CacheKeyWithMedia` / `ExtractSubmissionAnswer`：提供题目与媒体规范化、精确缓存键与答案提取函数。
- `BuiltinCatalog` / `EnrichDiscoveredModels`：查询内置模型能力元数据目录。
- `github.com/onprs/ByebyeOCS-Tiku/tikutest`：提供本地自签名 TLS 模拟上游夹具，便于隔离集成测试。

## 维护工具（仅限仓库维护环境）

常规作为 Go 模块导入时无需运行以下工具。需要更新随库内置的 `models.dev` 模型能力元数据快照时，请参阅 [docs/development/catalog-snapshot.md](docs/development/catalog-snapshot.md)。

## 许可证

本项目代码采用 [MIT License](LICENSE)。内置模型能力元数据快照的第三方许可声明见 [NOTICE](NOTICE) 与 `licenses/` 目录。
