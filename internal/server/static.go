package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strings"

	"vultr-panel/web"
)

var staticMIME = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".json":  "application/json",
	".map":   "application/json",
}

// staticFS 把内嵌的 dist/ 子树当作根，使请求路径与产物路径一致。
var staticFS, _ = fs.Sub(web.FS, "dist")

// indexETag 是 index.html 的内容摘要，用作 ETag 让浏览器做 304 节省带宽。
var indexETag [sha256.Size]byte

func init() {
	html, err := fs.ReadFile(staticFS, "index.html")
	if err == nil {
		indexETag = sha256.Sum256(html)
	}
}

// staticHandler 处理 SPA 静态资源：
//   - embed.FS 天然隔离目录穿越，只额外防 ".."
//   - Vite 产物自带内容哈希（index-<hash>.js/css）→ immutable 长缓存
//   - index.html → no-cache + ETag（入口始终最新，浏览器可 304 节省带宽）
//   - 未命中的路径回退 index.html（前端路由）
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

	// index.html / 根路径 → 直接返回（Vite 已把引用重写为哈希文件名）
	if rel == "index.html" || rel == "" {
		writeIndex(w, r)
		return
	}

	// 命中真实文件：带扩展名的产物（哈希文件名）→ immutable 长缓存
	data, err := fs.ReadFile(staticFS, rel)
	if err == nil && extOf(rel) != "" {
		w.Header().Set("Content-Type", staticMIME[strings.ToLower(extOf(rel))])
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.WriteHeader(200)
		w.Write(data)
		return
	}
	// 无扩展名的其他文件（如 favicon 路径）→ no-cache
	if err == nil {
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(200)
		w.Write(data)
		return
	}

	// 未命中 → 回退 index.html（SPA 路由）
	writeIndex(w, r)
}

// writeIndex 输出 index.html，支持 ETag / 304。
func writeIndex(w http.ResponseWriter, r *http.Request) {
	etag := `"hp-` + hex.EncodeToString(indexETag[:]) + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	data, err := fs.ReadFile(staticFS, "index.html")
	if err != nil {
		fail(w, 404, "页面不存在")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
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
