package server

import (
	"io/fs"
	"net/http"
	"strings"

	"vultr-panel/web"
)

var staticMIME = map[string]string{
	".html": "text/html; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".svg":  "image/svg+xml",
	".ico":  "image/x-icon",
}

// staticHandler 处理 SPA 静态资源：
//   - embed.FS 天然隔离目录穿越，只额外防 ".."
//   - 未命中的路径回退 index.html（hash 路由前端）
func staticHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		fail(w, 405, "方法不允许")
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/")
	if rel == "" {
		rel = "index.html"
	}
	if strings.Contains(rel, "..") {
		fail(w, 403, "禁止访问")
		return
	}
	data, err := fs.ReadFile(web.FS, rel)
	if err != nil {
		data, err = fs.ReadFile(web.FS, "index.html")
		if err != nil {
			fail(w, 404, "页面不存在")
			return
		}
		rel = "index.html"
	}
	w.Header().Set("Content-Type", staticMIME[strings.ToLower(extOf(rel))])
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	w.Write(data)
}

func extOf(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return ""
	}
	return name[i:]
}
