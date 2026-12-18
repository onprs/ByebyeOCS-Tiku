# 内置模型能力快照维护

> **适用范围**：开发维护环境。作为 Go 模块导入 `github.com/onprs/ByebyeOCS-Tiku` 时，运行时通过 `go:embed` 直接加载随库内置的模型能力快照，无需联网拉取或手动执行以下工具。

## 1. 数据来源与快照结构

- **上游数据源**：[models.dev](https://models.dev/)（`https://models.dev/catalog.json`，开源仓库 <https://github.com/anomalyco/models.dev>，MIT License）。
- **内置资产路径**：`internal/catalog/data/snapshot.json.gz`（Gzip 压缩的 JSON 快照）。
- **保留字段**：`generated`（UTC 生成时间）、`vendors`（厂商标识与显示名）、`models`（各模型显示名、视觉/音频/推理/工具调用能力标记、上下文窗口上限、`canonical` 规范标识与 `spec` 厂商无关层标记）。
- **许可归档**：第三方数据版权与许可声明随根目录 [NOTICE](../../NOTICE) 与 [licenses/models.dev-MIT.txt](../../licenses/models.dev-MIT.txt) 分发。

## 2. 更新内置快照（维护环境）

从 `models.dev` 在线下载并覆盖内置快照：

```bash
go run ./tools/snapshot
```

若维护环境已预先下载或审核本地 `catalog.json`，可使用离线模式生成：

```bash
go run ./tools/snapshot -source /path/to/catalog.json -output internal/catalog/data/snapshot.json.gz
```

## 3. 更新后校验

更新快照后，在仓库根目录运行静态检查与全量测试，确保内置快照可正常解压并命中常见模型：

```bash
go vet ./...
go test -race ./...
```
