# Vultr 开机面板

[![GitHub release](https://img.shields.io/github/v/release/soapsama1337/vultr-panel?logo=github)](https://github.com/soapsama1337/vultr-panel/releases)
[![Stars](https://img.shields.io/github/stars/soapsama1337/vultr-panel?style=social)](https://github.com/soapsama1337/vultr-panel/stargazers)

Vultr 多账号实例管理面板，单进程 Web 服务，编译为单静态二进制（唯一构建期依赖 golang.org/x/crypto/scrypt）。支持开机、删机重建、被墙自动换 IP、账号异常自动替换。

项目地址：[https://github.com/soapsama1337/vultr-panel](https://github.com/soapsama1337/vultr-panel)

如果觉得这个项目对你有帮助，欢迎 Star。

## 重要提醒

> [!CAUTION]
>
> API Key 是 Vultr 全账户权限，不能按产品收窄。面板只把 Key 加密存在本机，前端只显示尾 4 位。
>
> 不要把面板裸奔到公网。默认只监听 `127.0.0.1`，对外访问请自行加反向代理和 TLS。
>
> Vultr 后台必须把运行面板的机器出口 IP 加进 **Account → API → Access Control** 白名单，否则所有请求返回 401。

## 功能

- [x] 多用户、权限组（view / power / create / script / admin）
- [x] 多 Vultr API Key 聚合，按账号分组展示实例
- [x] 开机 / 关机 / 重启 / 删除 / 删机重建
- [x] 创建实例，异步任务轮询到就绪并探测 SSH 端口
- [x] 地区、套餐、系统镜像从官方 API 动态拉取，中文地区按大洲分组
- [x] 实例搜索、状态筛选、预估月费用
- [x] 账号可用性检测：凭证有效性、可用额度、开机权限（acls）
- [x] 被墙自愈：TCP/HTTP 探测（自带 probe-agent 或第三方 API），连续失败自动删机重建换 IP，带每日上限
- [x] 国内探测机（probe-agent.js），从大陆视角判定是否被墙
- [x] 账号组替换：凭证失效或额度不足时自动换健康账号重建
- [x] 开机脚本：创建时注入 cloud-init，重建自动继承
- [x] 初始 root 密码加密保存，按需解密查看
- [x] 事件日志，双主题（深色 / 白天）
- [ ] 双机轮换、远程 Agent、Telegram 通知

## 运行要求

- Go 1.26 或更高版本（go.mod 要求；唯一外部依赖 golang.org/x/crypto/scrypt）
- 一个 Vultr API Key
- 编译产物为单静态二进制（CGO 禁用），部署不需要任何运行时依赖

## 快速启动

```bash
git clone https://github.com/soapsama1337/vultr-panel.git
cd vultr-panel
go run ./cmd/panel
```

也可以先编译再运行：

```bash
go build -o vultr-panel ./cmd/panel
./vultr-panel
```

也可以从 [Releases](https://github.com/soapsama1337/vultr-panel/releases) 下载编译好的二进制：

```bash
tar -xzf vultr-panel-*.tar.gz
cd vultr-panel
./vultr-panel
```

浏览器打开 `http://127.0.0.1:8787`。

首次启动会在终端打印随机管理员密码：

```
初始管理员账号：admin / 密码：xxxxxxxx（请尽快登录修改）
```

登录后到「账号」页添加 Vultr API Key，再回「实例」页点「刷新」。

## 部署

项目编译为单静态二进制（CGO 禁用，前端内嵌），目标机器不需要 Go 运行时以外的任何依赖。Releases 里有编译好的二进制；也可以 clone 后自行 `go build`。

### 一键安装（Linux + systemd）

```bash
curl -fsSL https://raw.githubusercontent.com/soapsama1337/vultr-panel/main/install.sh | sudo bash
```

脚本克隆到 `/opt/vultr-panel`，检查 git 和 Go >= 1.26，编译静态二进制（面板 + probe-agent），写 systemd 单元并启动。装完用 `systemctl status vultr-panel` 看状态，`journalctl -u vultr-panel -f` 看日志。

改安装目录要把变量传给 sudo，写在 `sudo` 后面才生效：

```bash
curl -fsSL https://raw.githubusercontent.com/soapsama1337/vultr-panel/main/install.sh | sudo PANEL_DIR=/your/path bash
```

只准备文件、不启用 systemd：`PANEL_NO_SYSTEMD=1` 跳过 systemctl，`PANEL_UNIT=/path/to/unit` 改单元路径。同样的写法传给 sudo。

### systemd 常驻

```bash
# 放到 /opt/vultr-panel
git clone https://github.com/soapsama1337/vultr-panel.git /opt/vultr-panel
```

新建 `/etc/systemd/system/vultr-panel.service`：

```ini
[Unit]
Description=Vultr Panel
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=/opt/vultr-panel
ExecStart=/opt/vultr-panel/vultr-panel
Restart=always
RestartSec=5
Environment=PANEL_STATE=/opt/vultr-panel/data/state.json

[Install]
WantedBy=multi-user.target
```

```bash
systemctl daemon-reload
systemctl enable --now vultr-panel
systemctl status vultr-panel
```

日志用 `journalctl -u vultr-panel -f` 看，首次启动的随机管理员密码也在里面。

### 反向代理

面板默认只监听 `127.0.0.1`。要远程访问，前面挂 Nginx + TLS，不要把 `PANEL_BIND` 改成 `0.0.0.0` 裸奔公网。

```nginx
server {
    listen 443 ssl;
    server_name panel.example.com;

    ssl_certificate     /path/to/fullchain.pem;
    ssl_certificate_key /path/to/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8787;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

Vultr 后台 **Account → API → Access Control** 要把面板服务器的出口 IP 加进白名单，否则所有 API 调用返回 401。

### 国内探测机

面板在海外时，自愈必须从大陆视角判定。把 `probe-agent.js` 放到一台国内机上运行，详细配置见「被墙自愈 → 国内探测机」。

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `PANEL_BIND` | `127.0.0.1` | 监听地址，对外暴露必须加反向代理和 TLS |
| `PANEL_PORT` | `8787` | 端口 |
| `PANEL_STATE` | `./data/state.json` | 状态文件（0600） |
| `PANEL_SSH_PORT` | `22` | 生成 SSH 命令与端口探测的端口 |
| `VULTR_PANEL_SECRET_KEY` | 自动生成 `<state>.key` | 加密主密钥，生产环境建议放到数据目录之外 |
| `VULTR_API_BASE` | `https://api.vultr.com/v2` | API 地址（可用于代理或测试） |
| `PANEL_MONITOR` | 开启 | 设为 `0` 关闭后台监测 |
| `PANEL_MONITOR_TICK` | `60000` | 后台扫描周期（毫秒） |
| `PANEL_SELF_HEAL_PROBE` | `https://api.24kplus.com/ipcheck?host={ip}&port={port}&_t={ts}` | 全局探测接口，支持 `{ip}` `{port}` `{ts}` 占位。默认走国内 ipcheck API；可覆盖为自带 probe-agent 或其它第三方 API |

## 被墙自愈

在实例行点「管理」→「自愈设置」开启。

原理：从观测点对实例公网 IP 的指定端口做 TCP 握手（默认走国内 ipcheck API）。通则大陆访问正常，不通则计一次失败；连续失败达到阈值后自动删机重建换 IP。

- 只探测运行中且有公网 IPv4 的实例，关机或无 IP 直接跳过
- 探测接口本身报错不计入失败次数，避免误判误删机
- 连续失败达到阈值触发删机重建，开机脚本和自愈配置自动跟随新实例
- 每日重建上限默认 3 次，达到上限后停止重建并记录告警
- 触发重建后 15 分钟冷却期，期间不再探测该机

### 探测方式

面板默认使用国内 ipcheck API（`api.24kplus.com/ipcheck`）从大陆视角探测，无需自建探测机。接口返回 `{"code":1, "data":{"ping":true/false, "tcp":true/false}}`，面板以 `data.tcp` 判定连通性：`true` = 连通，`false` = 被墙。

要改用其它探测方式，设 `PANEL_SELF_HEAL_PROBE` 环境变量覆盖（支持 `{ip}` `{port}` `{ts}` 占位符）：

#### 方式一：自带探测机（probe-agent）

在一台国内机上部署：

```bash
go run ./cmd/probe-agent --port 8788 --token YOUR_SECRET
```

设 `PANEL_SELF_HEAL_PROBE=http://国内机IP:8788/probe?token=YOUR_SECRET&ip={ip}&port={port}`。

探测器接口：`GET /probe?ip=<IP>&port=<端口>&token=<密钥>`

- `200` + `{"ok":true}` = TCP 握手成功
- `503` + `{"ok":false}` = 握手失败，判定疑似被墙
- `401` = token 错误

必须设 token，否则探测器拒绝启动。建议用 systemd 常驻，并在国内机防火墙上只放行面板服务器 IP 访问 8788 端口。

注意：探测器必须跑在真实国内机上。带出口代理的沙箱环境里，任意外部 TCP 连接都会被代理接受，探测结果无意义。

#### 方式二：其它第三方检测 API

直接填第三方提供的国内 IP 端口检测接口，参考 linode-panel 的实现：

```
https://example.com/check?host={ip}&port={port}
```

注意：第三方接口的可用性与判定准确性由提供方决定，建议先手动验证再启用自愈。

## 账号组替换

在「账号」页创建账号组，至少 2 个账号。

触发条件：

- 凭证失效（`GET /v2/account` 返回 401 / 403）
- 可用额度低于组里设置的阈值，可用额度 = `-balance - pending_charges`

触发后流程：

1. 选组内可用且未隔离的账号作为目标，没有可用账号时只告警不替换
2. 列出故障账号下的实例，账号已失效时回退用缓存快照
3. 逐台在健康账号上用组内预填配置重建，留空的字段沿用原实例
4. 尝试删除旧实例。旧账号失效导致删除失败时只记警告，需要手动去 Vultr 控制台删除，否则继续计费
5. 脚本和自愈配置迁移到新实例，故障账号被隔离，确认无误后点「重置隔离」

同一时间只跑一个替换任务，所有步骤写入「事件」页。

## Vultr 的坑

1. **关机不停计费**。`halt` 之后照样扣钱，只有 `DELETE /v2/instances/{id}` 才停。
2. **`balance` 为负数是信用额度，不是欠费**。实测赠送 $300 的账号返回 `balance: -300`。可用额度按 `-balance - pending_charges` 算，拿 `balance < 0` 当欠费判定会让账号替换天天误触发。
3. **`os_id` 是数字且会变**。从 `GET /v2/os` 动态拉取，不要硬编码。
4. **分页是 cursor**，不是 `page/pages`，按 `meta.links.next` 处理。
5. **API Key 是全账户权限**，只能加密存本机，前端只看到尾 4 位。
6. **实例 ID 是 UUID 字符串**，不是整数。
7. **初始 root 密码只在创建响应里返回一次**，面板加密存库，建议改用 SSH 公钥注入。
8. **Vultr 没有串口控制台**。Linode 有 Lish/Weblish 能在开机后以 root 执行脚本，Vultr 没有等价接口，脚本只能在创建时通过 `user_data` 注入，重建时自动带上。机器开起来后再补跑脚本做不到。

## API 端点

```
POST   /api/auth/login|logout        GET /api/auth/me       PUT /api/auth/password
GET    /api/account/tokens           POST/DELETE /api/account/tokens
GET    /api/account/health           各 Key 余额 / 可用额度 / 开机权限 / 可用性结论
POST   /api/account/tokens/:id/check 单账号可用性检测
GET    /api/account/options          地区/套餐/镜像/SSH Key/启动脚本
POST   /api/account/options/refresh
GET    /api/instances               读缓存，按账号分组
POST   /api/instances/refresh       重新拉取
GET    /api/instances/:id/status    实时状态
POST   /api/instances/:id/start|halt|reboot
DELETE /api/instances/:id           删除（停止计费）
POST   /api/instances/:id/rebuild   删机重建
GET/PUT /api/instances/:id/script    GET 本地无记录时回退 Vultr API 读取已部署 user_data    GET /api/instances/:id/password
POST   /api/account/instances       创建（返回 taskId；IPv6 默认启用，传 enable_ipv6=false 关闭）
GET    /api/tasks  /api/tasks/:id   异步任务
GET    /api/self-heal               所有自愈配置与状态
GET/PUT/DELETE /api/instances/:id/self-heal
POST   /api/instances/:id/self-heal/check   立即探测（可能触发重建）
GET/POST /api/account-groups        PATCH/DELETE /api/account-groups/:id
POST   /api/account-groups/:id/check        立即检测（可能触发替换）
POST   /api/account-groups/:id/reset        重置故障账号隔离
GET    /api/events                  事件日志
GET    /api/users  /api/groups      POST/PATCH/DELETE /api/users  (admin)
```

## 目录

```
cmd/panel/         Go 入口：环境变量解析、启动 HTTP 服务与后台监测
cmd/probe-agent/   国内探测机入口（独立二进制）
internal/store/    状态、AES-256-GCM 加密、scrypt、权限、缓存、自愈/账号组/事件
internal/vultr/    Vultr API v2 客户端（分页 / 错误 / 归一化）
internal/task/    异步任务（创建轮询、删机重建、requestId 幂等去重）
internal/monitor/ 后台监测：被墙自愈、账号状态、账号组替换
internal/probe/   TCP 直连 + HTTP 探测（面板与 probe-agent 共用）
internal/server/  HTTP 路由、鉴权中间件、各业务 handler、静态资源
web/              前端（index.html / app.js / style.css，编译进二进制）
tests/            Go 端到端测试（自带 mock 模拟器，-race 可跑）
data/             state.json + state.key（0600，已 gitignore）
```

## 离线自测

不想用真实 API Key 验证逻辑时，用自带的本地 Vultr API 模拟器跑全流程，不开真机、不产生费用（模拟器内嵌在测试里，无需单独启动）：

```bash
go test ./tests/ -v            # 全部 33 项
go test ./tests/ -run TestE2E -v
go test -race ./tests/         # 带竞态检测
```

- `TestE2E`（19 项）：登录、Key 加密与脱敏、动态选项、刷新、创建、任务轮询、SSH 命令、初始密码加解密、脚本读写与重建继承、电源操作、删机重建、删除清理、requestId 幂等。
- `TestE2EMonitor`（14 项）：可用额度计算、欠费判定、探测失败触发自愈、自愈配置迁移、每日重建计数、账号组创建、欠费触发替换、故障账号隔离、实例落到健康账号、隔离后不重复替换、事件日志。

模拟器约定：token 含 `POOR` = 额度不足账号、含 `BAD` = 凭证失效；`/v2/probe` 是可控探测端点，`203.0.113.x` 一律判定被墙。

模拟器里 token 含 `POOR` 表示欠费账号、含 `BAD` 表示凭证失效；`/v2/probe` 是可控探测端点，`203.0.113.x` 一律判定被墙。

## 反馈问题

在 [GitHub Issues](https://github.com/soapsama1337/vultr-panel/issues) 提交。

## 免责声明

本项目仅用于个人学习和研究。使用本项目产生的实例费用、账号风险由使用者自行承担。
