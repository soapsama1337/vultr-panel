package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"regexp"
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

// assetHash 对需要长期缓存的 JS/CSS 文件做内容哈希。
// 文件内容变了 → 哈希变了 → URL 变了 → 浏览器自动拉新，无需 Ctrl+Shift+R。
var assetHash = map[string]string{} // "app.js" → "app.016a0223.js"

// hashedIndex 是替换了哈希文件名后的 index.html 内容。
var hashedIndex []byte

// indexETag 是 hashedIndex 的内容摘要，用作 ETag 让浏览器做 304 节省带宽。
var indexETag [sha256.Size]byte

func init() {
	// 需要内容哈希的文件（HTML 本身不哈希，因为它是入口）
	hashed := []string{"app.js", "style.css", "icons.js"}
	for _, name := range hashed {
		data, err := fs.ReadFile(web.FS, name)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		short := hex.EncodeToString(sum[:])[:8]
		dot := strings.LastIndexByte(name, '.')
		hashedName := name[:dot] + "." + short + name[dot:]
		assetHash[name] = hashedName
	}

	// 重写 index.html 中的引用
	html, err := fs.ReadFile(web.FS, "index.html")
	if err == nil {
		for orig, hashed := range assetHash {
			html = regexp.MustCompile(regexp.QuoteMeta(orig)).ReplaceAll(html, []byte(hashed))
		}
		hashedIndex = html
		indexETag = sha256.Sum256(hashedIndex)
	}
}

// staticHandler 处理 SPA 静态资源：
//   - embed.FS 天然隔离目录穿越，只额外防 ".."
//   - 带哈希的静态资源 → immutable 长缓存
//   - index.html → no-cache + ETag（入口始终最新，浏览器可 304 节省带宽）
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

	// index.html / 根路径 → 返回哈希重写后的版本
	// （关键修复：之前直接返回原始 index.html，引用的是无哈希 URL，哈希机制等于没生效）
	if rel == "index.html" && hashedIndex != nil {
		writeIndex(w, r)
		return
	}

	// 带哈希的文件：immutable 长缓存
	if hashed, ok := lookupHashed(rel); ok {
		writeStatic(w, rel, hashed, "public, max-age=31536000, immutable")
		return
	}

	// 原始文件名（如 /app.js）：也允许访问，但只给 no-cache（兼容旧书签等）
	if data, err := fs.ReadFile(web.FS, rel); err == nil {
		w.Header().Set("Content-Type", staticMIME[strings.ToLower(extOf(rel))])
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(200)
		w.Write(data)
		return
	}

	// 未命中 → 回退 index.html
	if hashedIndex != nil {
		writeIndex(w, r)
		return
	}
	fail(w, 404, "页面不存在")
}

// writeIndex 输出哈希重写后的 index.html，支持 ETag / 304。
func writeIndex(w http.ResponseWriter, r *http.Request) {
	etag := `"hp-` + hex.EncodeToString(indexETag[:]) + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	w.WriteHeader(200)
	w.Write(hashedIndex)
}

// lookupHashed 检查请求路径是否命中某个哈希文件。
// 入参 rel 形如 "app.a1b2c3.js"，出参返回 embed.FS 里的原始文件名 "app.js"。
func lookupHashed(rel string) (string, bool) {
	for orig, hashed := range assetHash {
		if hashed == rel {
			return orig, true
		}
	}
	return "", false
}

func writeStatic(w http.ResponseWriter, rel, fsName, cache string) {
	data, err := fs.ReadFile(web.FS, fsName)
	if err != nil {
		fail(w, 404, "页面不存在")
		return
	}
	w.Header().Set("Content-Type", staticMIME[strings.ToLower(extOf(rel))])
	w.Header().Set("Cache-Control", cache)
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
