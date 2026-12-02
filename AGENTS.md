# AGENTS.md

Vultr 开机面板（Go 版）：单进程 Web 服务，编译为单静态二进制（CGO 禁用，前端 embed 内嵌）。

## 命令

- 运行：`go run ./cmd/panel`（等价 `go build -o vultr-panel ./cmd/panel && ./vultr-panel`）。默认只监听 `127.0.0.1:8787`，首次启动在终端打印随机管理员密码。
- 语法/静态检查：`go vet ./...`；格式：`gofmt -l .`
- 端到端测试（自带 mock 模拟器，不开真机、不花钱）：
  ```bash
  go test ./tests/ -v              # 33 项
  go test -race ./tests/            # 带竞态检测（约 90 秒）
  ```
  模拟器约定：token 含 `POOR` = 额度不足、`BAD` = 凭证失效；`203.0.113.x` 一律判定被墙；`/v2/probe` 是可控探测端点。

## 结构

- `cmd/panel`：入口，环境变量解析、启动 HTTP 服务与后台监测、优雅关闭
- `cmd/probe-agent`：独立国内探测机（必须设 `--token` 才工作）
- `internal/store`：全部持久化 —— 单文件 JSON（原子写、0600）+ AES-256-GCM + scrypt；**所有读写必须走 Store 方法（内部加锁），锁外禁止直接摸 state**
- `internal/vultr`：API v2 客户端，cursor 分页、错误归一化、实例归一化
- `internal/task`：异步任务（内存态，最多留 100 个）、requestId 原子幂等去重；Task 自带互斥锁，任务 goroutine 写、HTTP 序列化读
- `internal/monitor`：后台监测（被墙自愈、账号组替换）
- `internal/probe`：TCP 直连 + HTTP 探测，面板与 probe-agent 共用
- `internal/server`：路由（Go 1.22 method pattern）、鉴权中间件、handler、embed 静态资源
- `web/`：原生 JS 单页（hash 路由，无构建）；`web/embed.go` 的 embed 列表要随静态资源更新

## 约定与坑

- Go 1.26+（go.mod 要求）；唯一外部依赖 `golang.org/x/crypto/scrypt`，不要引入其他依赖。
- API Key 是全账户权限：AES-256-GCM 加密存库，前端只显示尾 4 位；缓存、事件日志、响应里绝不落明文。
- Vultr API 事实（改代码前必须知道）：
  - 实例 ID 是 UUID 字符串，不是整数
  - `os_id` 是数字且会变，必须从 `GET /v2/os` 动态拉取，不要硬编码
  - 分页是 cursor（`meta.links.next`），不是 page/pages
  - `balance` 为负数是信用额度不是欠费；可用额度 = `-balance - pending_charges`，用 `balance < 0` 判欠费会天天误触发账号替换
  - halt 不停计费，只有 `DELETE /v2/instances/{id}` 才停
  - Vultr 无串口控制台，开机脚本只能在创建时经 `user_data` 注入，重建自动继承
- 创建实例按 requestId 幂等去重（防连点重复开真机烧钱）；去重必须原子（`Manager.BeginCreate` 单次加锁完成查重+建任务+登记）。
- 操作实例前用户需先「刷新」——`resolveInstance` 只查该用户自己的实例缓存，防越权（IDOR）。
- 自愈重建有每日上限（默认 3）和 15 分钟冷却；探测接口自身报错不计入失败次数。
- 对外暴露必须挂反向代理 + TLS，不要把 `PANEL_BIND` 改成 `0.0.0.0` 裸奔；Vultr 后台需把面板出口 IP 加进 Account → API → Access Control 白名单，否则全部 401。
- `install.sh` 的变量（`PANEL_DIR`、`PANEL_UNIT`、`PANEL_NO_SYSTEMD`）必须写在 `sudo` 之后传递，否则不生效。
- 代码注释与 UI 用中文。

## 参考

`README.md` 有完整端点表、环境变量表、被墙自愈与账号组替换流程；动手前先读它。
