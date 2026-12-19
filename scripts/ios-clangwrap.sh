#!/usr/bin/env bash
set -euo pipefail

# iOS c-archive 编译专用 clang 包装脚本，确保真机与模拟器目标三元组准确传入 cgo 与链接器。
if [[ -z "${IOS_SDK:-}" || -z "${IOS_TARGET:-}" ]]; then
  echo "缺少 IOS_SDK 或 IOS_TARGET 环境变量" >&2
  exit 1
fi

SDK_PATH="$(xcrun --sdk "$IOS_SDK" --show-sdk-path)"
CLANG_BIN="$(xcrun --sdk "$IOS_SDK" --find clang)"

exec "$CLANG_BIN" -target "$IOS_TARGET" -isysroot "$SDK_PATH" "$@"
