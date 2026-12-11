package api

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/web"
)

// nonSPAPrefixes 定义严禁回退到 SPA index.html 的后端保留路径前缀。
var nonSPAPrefixes = []string{
	"/api/",
	"/redirect",
	"/emby",
	"/Videos/",
	"/Items/",
	"/healthz",
}

func (s *Server) registerSPAFallback() {
	distFS, err := web.DistFS()
	if err != nil {
		return
	}
	fileServer := http.FileServerFS(distFS)

	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		for _, pfx := range nonSPAPrefixes {
			if strings.HasPrefix(p, pfx) {
				writeDetailError(w, http.StatusNotFound, "接口路径不存在")
				return
			}
		}

		// 若命中真实静态文件（如 JS/CSS/PWA manifest/图标）直接输出
		clean := strings.TrimPrefix(path.Clean("/"+p), "/")
		if clean != "" && clean != "." {
			if info, err := fs.Stat(distFS, clean); err == nil && !info.IsDir() {
				if strings.HasPrefix(clean, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					// sw.js / registerSW.js / manifest.webmanifest / index.html 严禁浏览器缓存，防止发版后锁死旧版前端
					w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
					w.Header().Set("Pragma", "no-cache")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		// 前端 History 模式路由统一回退到 index.html（永不缓存 HTML 防止发版旧壳）
		indexBytes, err := fs.ReadFile(distFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(indexBytes)
	})
}
