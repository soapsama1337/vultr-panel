# Vultr 开机面板

参考 [Fearless743/linode-panel](https://github.com/Fearless743/linode-panel) 的架构做的 Vultr 版：单进程 Web 面板，多用户 / 权限组 / 多 API Key 聚合。

**核心功能**
- 实例：列表（按账号分组）、开机 / 关机 / 重启、创建、删除、删机重建、异步任务轮询到就绪、SSH 命令与端口探测
- 实例搜索与状态筛选、账号数 / 实例数 / 运行中 / **预估月费用**概览（关机也计费，所以按全部实例计）
- **账号可用性检测**：凭证有效性、可用额度、是否欠费、**是否具备开机权限**（读 `/v2/account` 的 `acls`，`root` 或 `provisioning`），支持单账号一键检测并给出原因
- **被墙自愈**：按实例探测 TCP 端口，连续失败达阈值后自动删机重建换公网 IP，带每日重建上限
- **账号组替换**：某账号凭证失效或可用额度不足时，自动把它的实例在组内健康账号上重建，并隔离故障账号
- 开机脚本：创建时注入 cloud-init `user_data`，按实例保存、重建时继承
- 其他：实例缓存 + 手动刷新、初始 root 密码加密保存、可选「允许全部端口」防火墙、事件日志

## 界面

用 [unslop](https://github.com/heydamir/unslop) 的流程返工过（先审计 → 定方向 → 分层改 → 真实渲染验证）。

- **方向**：深空任务控制台。精确、冷静、仪器感；深墨中性色阶 + 单一冰青 accent，语义色只表状态；签名细节是 **HUD 角标 + 实时状态点**。
- **双主题**：深色（默认）/ 白天可切换，侧栏底部和登录页都有切换入口，选择存 localStorage 并在启动时同步设置避免闪帧。CSS 用一套变量覆盖两套主题。
- **布局**：左侧 248px 导航 + 内容区铺满可用宽度（不设 max-width，宽屏不留白）；1100px 以下登录页隐藏右栏，900px 以下侧栏转顶部横排。
- **登录页**：左表单 / 右**用代码画的实例状态面板**（真实产品内容，不依赖图片），底部是账号 / 运行中 / 可用额度读数。
- **实例行**：行内只留开机 / 关机 / 重启 / 管理 / 删除，其余（SSH 命令、初始密码、开机脚本、自愈设置、删机重建）收进「管理」弹窗，避免按钮挤压。
- **地区选择**：机房来自官方 `GET /v2/regions`，中文名为展示层翻译，按大洲分组、支持搜索展开全部地区；未覆盖的新机房回退显示 API 的英文城市/国家。
- **镜像选择**：来自官方 `GET /v2/os`，按发行商分组（Ubuntu / Debian / Rocky Linux / Alpine / Arch…），组内 A-Z 排序；**已排除快照 / ISO / 市场应用**，因为它们不能用 `os_id` 创建实例。

**零外部依赖**，Node 22+ 直接跑，不需要 npm install。

## 快速启动

```bash
cd vultr-panel
node server.js
```

打开 `http://127.0.0.1:8787`。首次启动会在终端打印随机管理员密码：

```
初始管理员账号：admin / 密码：xxxxxxxx（请尽快登录修改）
```

登录后先去「账号」页添加 Vultr API Key，再回「实例」页点「刷新」。

### 必须先做的一件事

Vultr 后台 → **Account → API → Access Control**，把**运行面板的这台机器的出口 IP** 加进白名单。否则所有 API 调用返回 401，面板会明确提示这个原因。这是 Vultr 和 Linode PAT 最大的运维差异。

### 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `PANEL_BIND` | `127.0.0.1` | 监听地址。对外暴露时务必前面挂反向代理 + TLS |
| `PANEL_PORT` | `8787` | 端口 |
| `PANEL_STATE` | `./data/state.json` | 状态文件（0600） |
| `PANEL_SSH_PORT` | `22` | 生成的 SSH 命令与端口探测端口 |
| `VULTR_PANEL_SECRET_KEY` | 自动生成 `<state>.key` | 加密主密钥。生产环境建议放到数据目录之外 |
| `VULTR_API_BASE` | `https://api.vultr.com/v2` | API 基础地址（可用于代理/测试） |
| `PANEL_MONITOR` | 开启 | 设为 `0` 关闭后台监测（自愈 + 账号组） |
| `PANEL_MONITOR_TICK` | `60000` | 后台监测周期（毫秒）。各实例/账号组仍按自己的间隔真正探测 |
| `PANEL_SELF_HEAL_PROBE` | 空 | 全局自愈探测接口，支持 `{ip}` `{port}` 占位，HTTP 2xx 视为连通。不设置则用面板本机 TCP 直连 |

## 与参考项目的对照

| 能力 | linode-panel | 本面板 |
| --- | --- | --- |
| 架构 | Go 单二进制 + `go:embed` React/Vite | Node 单进程 + 内嵌静态前端 |
| 持久化 | SQLite（modernc） | 原子写 JSON 文件（0600） |
| 凭证加密 | AES-256-GCM | AES-256-GCM（`node:crypto`） |
| 密码哈希 | bcrypt | scrypt |
| 首次启动 | 随机 admin 密码打日志 | 同 |
| 权限 | view/power/rebuild/script/admin | view/power/create/script/admin |
| 多账号 | 每用户多个 Linode PAT，按账号聚合 | 每用户多个 Vultr API Key，按账号聚合 |
| 列表 | 默认读缓存，分组手动刷新 | 同 |
| 电源 | boot / shutdown / reboot | start / halt / reboot |
| 创建 | region/type/image | region/plan/os_id（下拉动态拉取） |
| 异步任务 | 重建任务 + 状态轮询 | 创建/重建任务 + 创建后轮询到就绪、探测 SSH 端口 |
| 开机脚本 | **Lish/Weblish 串口控制台**，开机后以 root 执行 | **创建时注入 cloud-init `user_data`** 或 `script_id` |
| 防火墙 | Cloud Firewall 自动放行 | 可选「允许全部端口」防火墙组（尽力而为） |
| 删机重建 | 有 | 有（沿用原配置 + 已保存脚本） |
| 被墙自愈换 IP | 有（按账号，自动换 IP / 双机轮换） | 有（按实例，删机重建换 IP + 每日上限） |
| 账号组故障替换 | 有（目标开机配置严格模式） | 有（组预填配置 + 欠费/失效判定 + 故障账号隔离） |
| 账号状态 | 余额阈值判定 | 可用额度 = `-balance - pending_charges` |
| 事件日志 | 任务详情 | 独立「事件」页（自愈 / 替换 / 重建全记录） |
| 远程 Agent / 双机轮换 / TG 通知 | 有 | **未移植**，见下 |

### 为什么砍掉 Lish 开机脚本

Linode 有 `POST /v4/linode/instances/{id}/lish`，能换一次性 Weblish WebSocket 凭证，从串口以 root 登录执行脚本 —— 不依赖公网 IP 和 sshd。**Vultr 没有等价 API**。所以脚本只能在**创建实例时**通过 `user_data`（cloud-init）注入，重建时自动带上。别指望"机器开起来后再补跑脚本"，那是做不到的。

未移植的高级功能（双机轮换、远程 Agent、Telegram 通知）不是 API 限制，是工程量，可以在 `server.js` 的任务层和 `lib/monitor.js` 上直接扩。

## 被墙自愈（自动换 IP）

在实例行点「自愈」开启。逻辑在 `lib/monitor.js`：

1. 后台每 `PANEL_MONITOR_TICK`（默认 60s）扫描一次，每台实例按自己的「检测间隔」真正探测。
2. **只探测运行中且有公网 IPv4 的实例**。关机或无 IPv4 直接跳过，避免把关机误判成被墙。
3. 默认从**面板所在服务器**发起 TCP 连接探测；填了探测 URL 则走 HTTP（2xx 视为连通）。**探测接口自己出错不计入失败次数**，防止误判导致误删机。
4. 连续失败达到阈值 → 删机重建（复用重建任务：删除旧机 → 同配置新建 → 等待就绪 → 探测 SSH）。开机脚本、自愈配置自动跟随新实例 ID。
5. **每日重建上限**（默认 3 次）。达到上限后停止自动重建并记录警告，防止在被墙严重的时段反复删机把费用烧穿。
6. 触发重建后有 15 分钟冷却期，期间不再探测该机。

**要让"被墙"判定真的有意义**：默认探测是从面板本机发起的。面板放在国外，测出来的只是"国外到这台机器通不通"，**不代表国内被墙**。两种正确做法：
- 把面板部署在国内机器上；
- 或者用随项目附带的 `probe-agent.js`，在一台国内机上跑一个探测端点（推荐）。

### 国内探测机（probe-agent.js）

原理和 linode-panel 一致：**一台国内机持续 tcping Vultr 机子的特定端口，通则大陆访问正常，不通则删机重建**。探测器零依赖，Node 18+ 即可。

在国内机上部署：

```bash
# 拷贝 probe-agent.js 到国内机，然后运行
node probe-agent.js --port 8788 --token YOUR_SECRET
# 或用环境变量
PROBE_TOKEN=YOUR_SECRET PROBE_PORT=8788 node probe-agent.js
```

探测器接口：`GET /probe?ip=<IP>&port=<端口>&token=<密钥>`
- `200 {"ok":true}` = TCP 握手成功，大陆可访问
- `503 {"ok":false}` = 握手失败，判定疑似被墙
- `401` = token 错误。必须设 token，否则探测器拒绝启动，避免公网暴露被滥用

然后在面板的实例「自愈设置」里填探测 URL：

```
http://国内机IP:8788/probe?token=YOUR_SECRET&ip={ip}&port={port}
```

`{ip}` `{port}` 是占位符，面板会替换成实例公网 IP 和检测端口。也可以设全局 `PANEL_SELF_HEAL_PROBE` 环境变量，让所有实例共用一台探测机；实例级 URL 优先级更高。

建议用 systemd / supervisor 常驻探测机，并在国内机防火墙上只放行面板服务器的 IP 访问 8788 端口。

**注意**：探测器必须跑在真实国内机上。在某些带出口代理的沙箱环境里，任意外部 TCP 连接（甚至 RFC5737 保留地址）都会被代理接受，探测结果无意义。本机 127.0.0.1 端口探测不受影响，可用于验证探测器本身是否正常。

## 账号组替换（账号不可用自动换账号）

「账号」页创建账号组，至少 2 个账号。判定与动作：

| 触发条件 | 说明 |
| --- | --- |
| 凭证失效 | `GET /v2/account` 返回 401 / 403，立即视为不可用 |
| 可用额度不足 | `-balance - pending_charges` 低于组里设置的阈值 |

触发后：
1. 选出组内**可用且未被隔离**的账号作为目标；没有可用账号时只记录告警，**不替换**。
2. 列出故障账号下的实例（账号已 401 拉不到时，回退用缓存快照）。
3. 逐台在健康账号上用**组里预填的配置**重建（region/plan/os_id/标签/脚本；留空的字段沿用原实例），等待就绪。
4. 尝试删除旧实例。**旧账号可能已失效导致删除失败，只记警告不阻塞**——这种情况要手动去 Vultr 控制台删，否则继续计费。
5. 脚本、自愈配置迁移到新实例；故障账号被**隔离**，不再重复触发。确认无误后在页面上「重置隔离」。

同一时间只跑一个替换任务，所有步骤写入「事件」页。

## Vultr 特有的坑

1. **关机不停计费**。Vultr 的 `halt` 之后照样扣钱，只有 `DELETE /v2/instances/{id}` 才停。所以「删除」是一等公民，UI 里明确标注。
2. **`balance` 为负数 = 有信用额度，不是欠费**。实测赠送 $300 的账号返回 `balance: -300`、`last_payment_amount: -300`。可用额度必须按 `-balance - pending_charges` 算；要是拿 `balance < 0` 当欠费判定，账号替换会天天误触发。
3. **`os_id` 是数字且会变**。镜像 ID 由 `GET /v2/os` 动态拉取，绝不硬编码。
4. **分页是 cursor**，不是 Linode 的 `page/pages`。客户端已按 `meta.links.next` 处理。
5. **API Key 是全账户权限**，不能按产品收窄（组织用户可用 IAM 策略）。Key 只存后端，前端只看到尾 4 位；面板自己必须加登录，别裸奔公网。
6. **实例 ID 是 UUID 字符串**，不是整数。
7. **初始 root 密码** 只在创建响应里返回一次，面板 AES-256-GCM 加密存库，在实例行「密码」按钮解密查看。建议改用 SSH 公钥注入。

## API 端点（面板自身）

```
POST   /api/auth/login|logout        GET /api/auth/me       PUT /api/auth/password
GET    /api/account/tokens           POST/DELETE /api/account/tokens
GET    /api/account/health           各 Key 的余额 / 可用额度 / 开机权限 / 可用性结论
POST   /api/account/tokens/:id/check 单账号可用性检测（返回 verdict 与原因）
GET    /api/account/options          地区/套餐/镜像/SSH Key/启动脚本（缓存 1h）
POST   /api/account/options/refresh
GET    /api/instances               读缓存，按账号分组
POST   /api/instances/refresh       重新拉取（可指定 keyId）
GET    /api/instances/:id/status    实时状态
POST   /api/instances/:id/start|halt|reboot
DELETE /api/instances/:id           删除（停止计费）
POST   /api/instances/:id/rebuild   删机重建
GET/PUT /api/instances/:id/script  GET /api/instances/:id/password
POST   /api/account/instances       创建（返回 taskId）
GET    /api/tasks  /api/tasks/:id   异步任务
GET    /api/self-heal               所有自愈配置与状态
GET/PUT/DELETE /api/instances/:id/self-heal
POST   /api/instances/:id/self-heal/check   立即探测（可能触发重建）
GET/POST /api/account-groups        PATCH/DELETE /api/account-groups/:id
POST   /api/account-groups/:id/check        立即检测（可能触发替换）
POST   /api/account-groups/:id/reset        重置故障账号隔离
GET    /api/events                  事件日志（自愈 / 替换 / 重建）
GET    /api/users  /api/groups      POST/PATCH/DELETE /api/users  (admin)
```

## 目录

```
server.js            HTTP 入口、路由、异步任务、静态资源、监测装配
lib/vultr.js         Vultr API v2 客户端（分页 / 错误 / 归一化）
lib/store.js         状态、AES-256-GCM 加密、scrypt、权限、缓存、自愈/账号组/事件
lib/monitor.js       后台监测：被墙自愈、账号状态判定、账号组替换
web/                 内嵌前端（index.html / app.js / style.css）
tests/               mock-vultr.js（本地模拟器）、e2e.js、e2e-monitor.js
data/                state.json + state.key（0600，已 gitignore）
```

前端视觉遵循参考项目的 `DESIGN.md`：90/10 中性色 + 单一强调色、无渐变、4px 间距网格、行内操作 hover 才显示。

## 离线自测

不想用真实 API Key 验证逻辑时，用自带的本地 Vultr API 模拟器跑全流程（不会开真机、不产生费用）：

```bash
# 终端 1：模拟 Vultr API
node tests/mock-vultr.js

# 终端 2：面板指向模拟器
VULTR_API_BASE=http://127.0.0.1:8788/v2 \
PANEL_PORT=8789 PANEL_STATE=/tmp/vp-test-state.json node server.js

# 终端 3：跑端到端测试（密码取自终端 2 的启动日志）
ADMIN_PASS='<日志里的密码>' PANEL_PORT=8789 node tests/e2e.js
ADMIN_PASS='<日志里的密码>' PANEL_PORT=8789 node tests/e2e-monitor.js
```

- `e2e.js`（19 项）：登录、Key 加密与脱敏、动态选项、刷新、创建、任务轮询到就绪、SSH 命令、初始密码加解密、脚本读写与重建继承、开机/关机、删机重建、删除清理。
- `e2e-monitor.js`（14 项）：可用额度计算（欠费/正常）、欠费账号创建实例、探测失败触发自愈重建、自愈配置迁移、每日重建计数、账号组创建、欠费触发替换、故障账号隔离、实例落到健康账号、隔离后不重复替换、事件日志。

模拟器里 token 含 `POOR` 表示欠费账号、含 `BAD` 表示凭证失效；`/v2/probe` 是可控探测端点，`203.0.113.x` 一律判定被墙（沙箱/CI 里对不可达 IP 的 TCP 直连结果不可靠，所以自愈测试走 HTTP 探测分支）。
