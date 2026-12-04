package web

import "embed"

// 构建产物由 Vite 输出到 web/dist（见 web/package.json 的 build 脚本）。
// 编译 Go 二进制前需先执行：cd web && npm install && npm run build
//
//go:embed all:dist
var FS embed.FS
