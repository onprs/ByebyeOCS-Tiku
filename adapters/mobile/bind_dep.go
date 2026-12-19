//go:build tools

package tikumobile

// 保留 golang.org/x/mobile/bind 供 gomobile bind 离线/干净目录直接构建，且完全隔离于根模块 go.mod。
import _ "golang.org/x/mobile/bind"
