# 跨语言与移动端原生构建指南

> **适用范围**：开发与打包环境。使用 Go 模块导入或预构建 `tiku-bridge` 时无需执行以下全部交叉构建步骤。

## 1. 可选裁剪内置模型元数据快照

默认构建内嵌精简后的 `models.dev` 模型能力快照（约 126 KB）。对包体极度敏感的移动端或 WASM 场景，可附加构建标签跳过内置快照：

```bash
go build -tags tiku_no_builtin_catalog ./...
```

## 2. 构建 Sidecar 二进制（`tiku-bridge`）

```bash
go build -ldflags="-s -w" -o dist/tiku-bridge ./cmd/tiku-bridge
```

## 3. 构建 C-ABI 原生库（桌面端 / Android / iOS）

头文件位于 [adapters/cabi/include/tiku.h](../../adapters/cabi/include/tiku.h)。

- **当前桌面平台共享库**（Linux `.so` / macOS `.dylib` / Windows `.dll`）：
  ```bash
  ./scripts/build-mobile.sh desktop
  ```
- **Android NDK 多 ABI 动态库**（需设置 `ANDROID_NDK_HOME`）：
  ```bash
  ANDROID_NDK_HOME=/path/to/ndk ./scripts/build-mobile.sh android
  ```
- **iOS XCFramework**（需在 macOS + Xcode 环境执行）：
  ```bash
  ./scripts/build-mobile.sh ios
  ```
- **gomobile bind（可选 AAR / XCFramework，已在独立子模块 `adapters/mobile` 中隔离 `golang.org/x/mobile`）**：
  ```bash
  (cd adapters/mobile && gomobile bind -target=android -o ../../dist/tikumobile.aar .)
  (cd adapters/mobile && gomobile bind -target=ios -o ../../dist/TikuMobile.xcframework .)
  ```

## 4. 构建 WASM 纯计算产物

```bash
./scripts/build-mobile.sh wasm
```

输出 `dist/wasm/tiku-compute.wasip1.wasm` 与 `dist/wasm/tiku-compute.js.wasm`，仅暴露无网络依赖的规范化、缓存键、答案提取与目录查询能力。

## 5. 跨语言一致性测试向量

语言无关规范与黄金测试向量位于：

- [spec/v1/algorithms.md](../../spec/v1/algorithms.md)
- [spec/v1/schema/](../../spec/v1/schema/)
- [spec/v1/openapi.yaml](../../spec/v1/openapi.yaml)
- [spec/v1/vectors/conformance_v1.json](../../spec/v1/vectors/conformance_v1.json)

外部语言 SDK 在实现本地缓存键或测试联调时，可直接加载 `conformance_v1.json` 逐字段比对。
