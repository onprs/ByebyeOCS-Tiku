# 跨语言与移动端原生构建指南

> **适用范围**：开发与打包环境。使用 Go 模块导入或下载 Release 预编译产物时无需执行以下交叉构建步骤。

## 1. 可选裁剪内置模型元数据快照

默认构建内嵌精简后的 `models.dev` 模型能力快照（约 126 KB）。对包体敏感的移动端或 WASM 场景，可附加构建标签跳过内置快照：

```bash
go build -tags tiku_no_builtin_catalog ./...
```

## 2. 构建 Sidecar 二进制（`tiku-bridge`）

- **Linux / macOS**：
  ```bash
  VERSION=v0.2.0 ./scripts/build-mobile.sh sidecar
  ```
- **Windows（PowerShell）**：
  ```powershell
  .\scripts\build-windows.ps1 -Target sidecar -Version v0.2.0
  ```

## 3. 构建 C-ABI 与移动端原生库

头文件位于 [adapters/cabi/include/tiku.h](../../adapters/cabi/include/tiku.h)。

- **当前桌面平台共享库**：
  - Linux / macOS：`./scripts/build-mobile.sh desktop`
  - Windows（PowerShell + MinGW `gcc`）：`.\scripts\build-windows.ps1 -Target desktop`
- **Android NDK 多 ABI 动态库**（自动读取 `ANDROID_NDK_HOME` / `ANDROID_NDK_ROOT` / `ANDROID_NDK_LATEST_HOME`）：
  ```bash
  ./scripts/build-mobile.sh android
  ```
- **iOS XCFramework**（需在 macOS + Xcode 环境执行，通过显式 `CGO_CFLAGS`/`CGO_LDFLAGS` 目标三元组分别编译真机 `arm64` 与模拟器通用静态库）：
  ```bash
  ./scripts/build-mobile.sh ios
  ```
- **gomobile bind**（已在独立子模块 `adapters/mobile` 中隔离 `golang.org/x/mobile`）：
  ```bash
  ./scripts/build-mobile.sh gomobile-android
  ./scripts/build-mobile.sh gomobile-ios
  ```

## 4. 构建 WASM 纯计算产物

- Linux / macOS：`./scripts/build-mobile.sh wasm`
- Windows：`.\scripts\build-windows.ps1 -Target wasm`

输出 `dist/wasm/tiku-compute.wasip1.wasm` 与 `dist/wasm/tiku-compute.js.wasm`。

## 5. 跨语言一致性与 C-ABI 自动化验收

语言无关契约与黄金测试向量位于 [spec/v1/](../../spec/v1/)。可在本地直接运行纯 Python 标准库验收脚本，同时校验算法向量、错误码枚举、`tiku-bridge stdio` 与 `ctypes` 加载的 `libtiku`：

```bash
./scripts/build-mobile.sh sidecar
./scripts/build-mobile.sh desktop
TIKU_BRIDGE_BIN=dist/tiku-bridge \
TIKU_CABI_LIB=dist/cabi-linux-amd64/libtiku.so \
python3 tests/crosslang/test_conformance.py
```

## 6. 自动化发布流水线

[.github/workflows/release.yml](../../.github/workflows/release.yml) 在推送 `v*.*.*` 标签时自动构建并上传多平台 `tiku-bridge`、桌面 C-ABI、Android `jniLibs`、iOS `XCFramework`、WASM、`spec/v1` 契约包与 `SHA256SUMS.txt`；也可通过 `workflow_dispatch` 手动演练全平台构建而不创建 Release。
