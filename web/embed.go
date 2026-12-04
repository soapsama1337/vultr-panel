// Package web 内嵌前端静态资源，编译进单二进制。
// 新增静态资源时记得加进下面的 embed 列表。
package web

import "embed"

//go:embed index.html app.js style.css icons.js fonts/geist.woff2
var FS embed.FS
