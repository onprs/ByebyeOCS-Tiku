#!/usr/bin/env bash
set -euo pipefail

# 跨平台与移动端原生产物构建脚本（兼容 macOS 默认 Bash 3.2 与 Linux Bash 4/5）。
# 用法：
#   ./scripts/build-mobile.sh desktop            # 构建当前平台 C-ABI 共享库
#   ./scripts/build-mobile.sh android            # 使用 Android NDK 构建多 ABI Android .so
#   ./scripts/build-mobile.sh ios                # 在 macOS/Xcode 环境构建 iOS XCFramework（含真机与模拟器）
#   ./scripts/build-mobile.sh gomobile-android   # 使用 gomobile 构建 Android AAR
#   ./scripts/build-mobile.sh gomobile-ios       # 使用 gomobile 构建 iOS XCFramework
#   ./scripts/build-mobile.sh wasm               # 构建 wasip1 与 js WASM 纯计算产物
#   ./scripts/build-mobile.sh sidecar            # 构建当前平台 tiku-bridge 二进制

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

DIST_DIR="${DIST_DIR:-$ROOT_DIR/dist}"
TARGET="${1:-}"
GO_TAGS="${GO_TAGS:-}"
VERSION="${VERSION:-dev}"
LDFLAGS="-s -w -X github.com/onprs/ByebyeOCS-Tiku/bridge.BuildVersion=${VERSION}"

tag_args=()
if [[ -n "$GO_TAGS" ]]; then
  tag_args=(-tags "$GO_TAGS")
fi

mkdir -p "$DIST_DIR"

android_goarch_for_abi() {
  case "$1" in
    arm64-v8a) echo "arm64" ;;
    armeabi-v7a) echo "arm" ;;
    x86_64) echo "amd64" ;;
    *) echo "不支持的 Android ABI: $1" >&2; exit 1 ;;
  esac
}

android_cc_for_abi() {
  local bin_dir="$1"
  local api="$2"
  case "$3" in
    arm64-v8a) echo "$bin_dir/aarch64-linux-android${api}-clang" ;;
    armeabi-v7a) echo "$bin_dir/armv7a-linux-androideabi${api}-clang" ;;
    x86_64) echo "$bin_dir/x86_64-linux-android${api}-clang" ;;
    *) echo "不支持的 Android ABI: $3" >&2; exit 1 ;;
  esac
}

build_desktop() {
  local os
  os="$(go env GOOS)"
  local ext=".so"
  case "$os" in
    darwin) ext=".dylib" ;;
    windows) ext=".dll" ;;
  esac
  local out_dir="$DIST_DIR/cabi-$os-$(go env GOARCH)"
  mkdir -p "$out_dir/include"
  cp "$ROOT_DIR/adapters/cabi/include/tiku.h" "$out_dir/include/tiku.h"
  CGO_ENABLED=1 go build ${tag_args[@]+"${tag_args[@]}"} -buildmode=c-shared -ldflags="$LDFLAGS" \
    -o "$out_dir/libtiku$ext" ./adapters/cabi
  rm -f "$out_dir/libtiku.h"
  echo "已输出 C-ABI 产物：$out_dir"
}

build_android() {
  local ndk="${ANDROID_NDK_HOME:-${ANDROID_NDK_ROOT:-${ANDROID_NDK_LATEST_HOME:-}}}"
  if [[ -z "$ndk" ]]; then
    echo "缺少 ANDROID_NDK_HOME / ANDROID_NDK_ROOT / ANDROID_NDK_LATEST_HOME 环境变量" >&2
    exit 1
  fi
  local api="${ANDROID_API_LEVEL:-24}"
  local host_tag
  case "$(uname -s)" in
    Linux) host_tag="linux-x86_64" ;;
    Darwin) host_tag="darwin-x86_64" ;;
    *) echo "不支持在当前主机直接调用 NDK Linux/Darwin 预构建路径" >&2; exit 1 ;;
  esac
  local bin_dir="$ndk/toolchains/llvm/prebuilt/$host_tag/bin"
  local out_root="$DIST_DIR/android-jniLibs"
  mkdir -p "$out_root/include"
  cp "$ROOT_DIR/adapters/cabi/include/tiku.h" "$out_root/include/tiku.h"

  local abi arch cc_bin
  for abi in arm64-v8a armeabi-v7a x86_64; do
    mkdir -p "$out_root/$abi"
    arch="$(android_goarch_for_abi "$abi")"
    cc_bin="$(android_cc_for_abi "$bin_dir" "$api" "$abi")"
    if [[ "$abi" == "armeabi-v7a" ]]; then
      GOARM=7 CGO_ENABLED=1 GOOS=android GOARCH="$arch" CC="$cc_bin" \
        go build ${tag_args[@]+"${tag_args[@]}"} -buildmode=c-shared -ldflags="$LDFLAGS" \
        -o "$out_root/$abi/libtiku.so" ./adapters/cabi
    else
      CGO_ENABLED=1 GOOS=android GOARCH="$arch" CC="$cc_bin" \
        go build ${tag_args[@]+"${tag_args[@]}"} -buildmode=c-shared -ldflags="$LDFLAGS" \
        -o "$out_root/$abi/libtiku.so" ./adapters/cabi
    fi
    rm -f "$out_root/$abi/libtiku.h"
  done
  echo "已输出 Android jniLibs：$out_root"
}

build_ios() {
  if [[ "$(uname -s)" != "Darwin" ]]; then
    echo "构建 iOS XCFramework 需要在 macOS + Xcode 环境中执行" >&2
    exit 1
  fi
  local min_ver="${IOS_MIN_VERSION:-14.0}"
  local ios_sdk ios_cc sim_sdk sim_cc
  ios_sdk="$(xcrun --sdk iphoneos --show-sdk-path)"
  ios_cc="$(xcrun --sdk iphoneos --find clang)"
  sim_sdk="$(xcrun --sdk iphonesimulator --show-sdk-path)"
  sim_cc="$(xcrun --sdk iphonesimulator --find clang)"

  local work_dir="$DIST_DIR/ios-work"
  local out_xc="$DIST_DIR/TikuCore.xcframework"
  rm -rf "$work_dir" "$out_xc"
  mkdir -p "$work_dir/ios-arm64/headers" "$work_dir/sim-universal/headers"
  cp "$ROOT_DIR/adapters/cabi/include/tiku.h" "$work_dir/ios-arm64/headers/tiku.h"
  cp "$ROOT_DIR/adapters/cabi/include/tiku.h" "$work_dir/sim-universal/headers/tiku.h"

  cat >"$work_dir/ios-arm64/headers/module.modulemap" <<'EOF'
module TikuCore {
  header "tiku.h"
  export *
}
EOF
  cp "$work_dir/ios-arm64/headers/module.modulemap" "$work_dir/sim-universal/headers/module.modulemap"

  # 显式将目标三元组与 SDK 写入 CGO_CFLAGS/CGO_LDFLAGS，确保 Go 构建缓存严格区分真机 arm64 与模拟器 arm64。
  # 1. iOS 真机 arm64
  CGO_ENABLED=1 GOOS=ios GOARCH=arm64 \
    CC="$ios_cc" \
    CGO_CFLAGS="-O2 -target arm64-apple-ios${min_ver} -isysroot '$ios_sdk'" \
    CGO_LDFLAGS="-target arm64-apple-ios${min_ver} -isysroot '$ios_sdk'" \
    go build ${tag_args[@]+"${tag_args[@]}"} -buildmode=c-archive -ldflags="$LDFLAGS" \
    -o "$work_dir/ios-arm64/libtiku.a" ./adapters/cabi
  rm -f "$work_dir/ios-arm64/libtiku.h"

  # 2. iOS 模拟器 arm64（Apple Silicon）
  CGO_ENABLED=1 GOOS=ios GOARCH=arm64 \
    CC="$sim_cc" \
    CGO_CFLAGS="-O2 -target arm64-apple-ios${min_ver}-simulator -isysroot '$sim_sdk'" \
    CGO_LDFLAGS="-target arm64-apple-ios${min_ver}-simulator -isysroot '$sim_sdk'" \
    go build ${tag_args[@]+"${tag_args[@]}"} -buildmode=c-archive -ldflags="$LDFLAGS" \
    -o "$work_dir/sim-arm64.a" ./adapters/cabi
  rm -f "$work_dir/sim-arm64.h"

  # 3. iOS 模拟器 x86_64（Intel Mac）并合并为通用模拟器静态库
  CGO_ENABLED=1 GOOS=ios GOARCH=amd64 \
    CC="$sim_cc" \
    CGO_CFLAGS="-O2 -target x86_64-apple-ios${min_ver}-simulator -isysroot '$sim_sdk'" \
    CGO_LDFLAGS="-target x86_64-apple-ios${min_ver}-simulator -isysroot '$sim_sdk'" \
    go build ${tag_args[@]+"${tag_args[@]}"} -buildmode=c-archive -ldflags="$LDFLAGS" \
    -o "$work_dir/sim-amd64.a" ./adapters/cabi
  rm -f "$work_dir/sim-amd64.h"

  lipo -create "$work_dir/sim-arm64.a" "$work_dir/sim-amd64.a" -output "$work_dir/sim-universal/libtiku.a"

  xcodebuild -create-xcframework \
    -library "$work_dir/ios-arm64/libtiku.a" -headers "$work_dir/ios-arm64/headers" \
    -library "$work_dir/sim-universal/libtiku.a" -headers "$work_dir/sim-universal/headers" \
    -output "$out_xc"
  rm -rf "$work_dir"
  echo "已输出 iOS XCFramework：$out_xc"
}

build_gomobile_android() {
  local api="${ANDROID_API_LEVEL:-24}"
  local out_aar="$DIST_DIR/tikumobile.aar"
  (
    cd "$ROOT_DIR/adapters/mobile"
    gomobile bind -target=android -androidapi="$api" ${tag_args[@]+"${tag_args[@]}"} -ldflags="$LDFLAGS" -o "$out_aar" .
  )
  echo "已输出 gomobile Android AAR：$out_aar"
}

build_gomobile_ios() {
  if [[ "$(uname -s)" != "Darwin" ]]; then
    echo "构建 gomobile iOS XCFramework 需要在 macOS + Xcode 环境中执行" >&2
    exit 1
  fi
  local out_xc="$DIST_DIR/TikuMobile.xcframework"
  (
    cd "$ROOT_DIR/adapters/mobile"
    gomobile bind -target=ios ${tag_args[@]+"${tag_args[@]}"} -ldflags="$LDFLAGS" -o "$out_xc" .
  )
  echo "已输出 gomobile iOS XCFramework：$out_xc"
}

build_wasm() {
  local out_dir="$DIST_DIR/wasm"
  mkdir -p "$out_dir"
  GOOS=wasip1 GOARCH=wasm go build ${tag_args[@]+"${tag_args[@]}"} -ldflags="$LDFLAGS" \
    -o "$out_dir/tiku-compute.wasip1.wasm" ./adapters/wasm
  GOOS=js GOARCH=wasm go build ${tag_args[@]+"${tag_args[@]}"} -ldflags="$LDFLAGS" \
    -o "$out_dir/tiku-compute.js.wasm" ./adapters/wasm
  echo "已输出 WASM 纯计算产物：$out_dir"
}

build_sidecar() {
  local ext=""
  if [[ "$(go env GOOS)" == "windows" ]]; then
    ext=".exe"
  fi
  go build ${tag_args[@]+"${tag_args[@]}"} -ldflags="$LDFLAGS" \
    -o "$DIST_DIR/tiku-bridge$ext" ./cmd/tiku-bridge
  echo "已输出 Sidecar 二进制：$DIST_DIR/tiku-bridge$ext"
}

case "$TARGET" in
  desktop) build_desktop ;;
  android) build_android ;;
  ios) build_ios ;;
  gomobile-android) build_gomobile_android ;;
  gomobile-ios) build_gomobile_ios ;;
  wasm) build_wasm ;;
  sidecar) build_sidecar ;;
  *)
    echo "用法: $0 <desktop|android|ios|gomobile-android|gomobile-ios|wasm|sidecar>" >&2
    exit 1
    ;;
esac
