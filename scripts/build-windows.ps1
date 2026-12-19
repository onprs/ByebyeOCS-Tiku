<#
.SYNOPSIS
Windows 原生构建脚本，支持编译 tiku-bridge.exe、C-ABI libtiku.dll 与 WASM 纯计算产物。

.EXAMPLE
.\scripts\build-windows.ps1 -Target sidecar
.\scripts\build-windows.ps1 -Target desktop -Version v0.2.0
.\scripts\build-windows.ps1 -Target wasm
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet("sidecar", "desktop", "wasm")]
    [string]$Target,

    [string]$Version = "dev",
    [string]$DistDir = "",
    [string]$GoTags = ""
)

$ErrorActionPreference = "Stop"

$RootDir = Split-Path -Parent $PSScriptRoot
Push-Location $RootDir
try {
    if ([string]::IsNullOrWhiteSpace($DistDir)) {
        $DistDir = Join-Path $RootDir "dist"
    }
    New-Item -ItemType Directory -Force -Path $DistDir | Out-Null

    $LdFlags = "-s -w -X github.com/onprs/ByebyeOCS-Tiku/bridge.BuildVersion=$Version"
    $TagArgs = @()
    if (-not [string]::IsNullOrWhiteSpace($GoTags)) {
        $TagArgs = @("-tags", $GoTags)
    }

    switch ($Target) {
        "sidecar" {
            $OutExe = Join-Path $DistDir "tiku-bridge.exe"
            $env:CGO_ENABLED = "0"
            & go build @TagArgs "-ldflags=$LdFlags" -o $OutExe ./cmd/tiku-bridge
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            Write-Host "已输出 Sidecar 二进制：$OutExe"
        }
        "desktop" {
            $Arch = (& go env GOARCH).Trim()
            $OutDir = Join-Path $DistDir "cabi-windows-$Arch"
            $IncDir = Join-Path $OutDir "include"
            New-Item -ItemType Directory -Force -Path $IncDir | Out-Null
            Copy-Item (Join-Path $RootDir "adapters\cabi\include\tiku.h") (Join-Path $IncDir "tiku.h") -Force
            $OutDll = Join-Path $OutDir "libtiku.dll"
            $env:CGO_ENABLED = "1"
            & go build @TagArgs -buildmode=c-shared "-ldflags=$LdFlags" -o $OutDll ./adapters/cabi
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            Remove-Item (Join-Path $OutDir "libtiku.h") -ErrorAction SilentlyContinue
            Write-Host "已输出 C-ABI 产物：$OutDir"
        }
        "wasm" {
            $WasmDir = Join-Path $DistDir "wasm"
            New-Item -ItemType Directory -Force -Path $WasmDir | Out-Null
            $env:GOARCH = "wasm"
            $env:GOOS = "wasip1"
            & go build @TagArgs "-ldflags=$LdFlags" -o (Join-Path $WasmDir "tiku-compute.wasip1.wasm") ./adapters/wasm
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            $env:GOOS = "js"
            & go build @TagArgs "-ldflags=$LdFlags" -o (Join-Path $WasmDir "tiku-compute.js.wasm") ./adapters/wasm
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            Write-Host "已输出 WASM 纯计算产物：$WasmDir"
        }
    }
} finally {
    Pop-Location
}
