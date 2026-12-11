package web

import (
	"embed"
	"io/fs"
)

// distFS 内嵌 web/dist 静态资源（Phase 1 起自带占位 index.html 保编译，Phase 6 由 React 19 构建产物替换）。
//
//go:embed all:dist
var distFS embed.FS

// DistFS 返回去掉 "dist" 前缀后的前端静态文件系统，可直接交由 http.FileServerFS 托管。
func DistFS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}
