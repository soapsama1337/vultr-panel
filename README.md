# 多云开机面板（Vultr / Linode / DigitalOcean / AWS（EC2/Lightsail））

[![GitHub release](https://img.shields.io/github/v/release/soapsama1337/vultr-panel?logo=github)](https://github.com/soapsama1337/vultr-panel/releases)
[![Stars](https://img.shields.io/github/stars/soapsama1337/vultr-panel?style=social)](https://github.com/soapsama1337/vultr-panel/stargazers)

多厂商云实例管理面板：同一个面板里管理 Vultr、Linode、DigitalOcean、AWS 账号，单进程 Web 服务，编译为单静态二进制。支持开机、删机重建、被墙自动换 IP、账号异常自动替换、DDNS、Telegram 告警。

云厂商是**可插拔模块**：`internal/provider/` 下每个厂商一个包，实现统一的 `provider.Module` 契约；新增厂商只需加一个模块并在注册表登记，后端业务与前端页面自动适配。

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
- [x] 多厂商模块化：Vultr、Linode、DigitalOcean、AWS（EC2/Lightsail）已接入，同一面板聚合多账号实例（按厂商 + 账号分组）
- [x] 每个厂商独立的下拉选项缓存、实例配置命名空间（`provider:instanceId`），互不串数据
- [x] Linode：创建 / 开机 / 关机 / 重启 / 删除 / 删机重建、Cloud Firewall 自动放行全部端口
- [x] DigitalOcean：Droplet 创建 / 电源 action / 删除 / 删机重建、SSH Key、user_data
- [x] AWS：EC2 / Lightsail 创建 / 电源操作 / 删除 / 删机重建、user_data 注入开机脚本与密码、promo 赠金码自动兑换
- [x] 开机 / 关机 / 重启 / 删除 / 删机重建
- [x] 创建实例，异步任务轮询到就绪
- [x] 地区、套餐、系统镜像从官方 API 动态拉取，中文地区按大洲分组
- [x] 实例搜索、状态筛选、预估月费用
- [x] 实例流量：本月出站（计费）/入站（免费）用量，Vultr 显示配额进度（计费由云厂商处理）
- [x] 账号可用性检测：凭证有效性、可用额度、开机权限（acls）
- [x] 被墙自愈：TCP/HTTP 探测（第三方 API），连续失败自动删机重建换 IP，带每日上限
- [x] 账号替换：赠金消耗完 / 赠金过期（billing history 自动推算）/ 凭证失效时实例自动迁移到替代 Token 账号，原 Token 立即作废
- [x] 实例守护：每分钟实时拉取实例列表，实例被外部删除时自动用保存配置重建一模一样的新实例（只有面板删除才真正删除）
- [x] DDNS：实例 IP 变化（重建 / 账号替换）后自动同步 Cloudflare DNS A 记录，监测循环周期兜底
- [x] Telegram 通知：可用额度低于阈值、赠金到期前 N 天（或已过期）、赠金剩余 ≤10% 或还能撑 ≤5 天推送告警，每类每天最多一次
- [x] 开机脚本：创建时注入 cloud-init `user_data`，重建自动继承
- [x] 初始 root 密码加密保存，按需解密查看；创建时可自定义 SSH 密码（开关控制，不勾选则 Vultr 自动生成）；重建 / 外部删除重建 / 账号迁移均沿用旧密码，SSH 凭证不变
- [x] 事件日志，双主题（深色 / 白天）
- [ ] 双机轮换、远程 Agent

## 运行要求

- Go 1.26 或更高版本（go.mod 要求；依赖 `golang.org/x/crypto` 与 `github.com/gorilla/websocket`）
- 至少一个云厂商 API Key（Vultr API Key、Linode PAT、DigitalOcean Token，或 AWS 访问密钥 JSON，见下方 AWS 一节）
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

### Docker

```bash
docker run -d \
  --name vultr-panel \
  -p 127.0.0.1:8787:8787 \
  -v panel-data:/data \
  -e PANEL_BIND=0.0.0.0 \
  ghcr.io/soapsama1337/vultr-panel:latest
```

> `PANEL_BIND=0.0.0.0` 仅在容器内需要；对外暴露仍须挂反向代理 + TLS，不要把宿主机端口直接映射到公网。

### Docker Compose

项目自带 `docker-compose.yml`，默认启动面板：

```bash
docker compose up -d
```

### 一键安装（Linux + systemd）

```bash
curl -fsSL https://raw.githubusercontent.com/soapsama1337/vultr-panel/main/install.sh | sudo bash
```

脚本克隆到 `/opt/vultr-panel`，检查 git 和 Go >= 1.26，编译静态二进制，写 systemd 单元并启动。装完用 `systemctl status vultr-panel` 看状态，`journalctl -u vultr-panel -f` 看日志。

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

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `PANEL_BIND` | `127.0.0.1` | 监听地址，对外暴露必须加反向代理和 TLS |
| `PANEL_PORT` | `8787` | 端口 |
| `PANEL_STATE` | `./data/state.json` | 状态文件（0600） |
| `PANEL_SSH_PORT` | `22` | 生成 SSH 命令的端口 |
| `PANEL_SECRET_KEY` | 自动生成 `<state>.key` | 加密主密钥（兼容旧名 `VULTR_PANEL_SECRET_KEY`），生产环境建议放到数据目录之外 |
| `VULTR_API_BASE` | `https://api.vultr.com/v2` | Vultr API 地址（可用于代理或测试） |
| `LINODE_API_BASE` | `https://api.linode.com/v4` | Linode API 地址（可用于代理或测试） |
| `DIGITALOCEAN_API_BASE` | `https://api.digitalocean.com/v2` | DigitalOcean API 地址（可用于代理或测试） |
| `AWS_API_BASE` | 空（官方地址） | AWS API 地址覆盖（可用于代理或测试），命令行 `-aws-api` 优先；空 = 按服务 / region 的官方域名 |
| `PANEL_MONITOR` | 开启 | 设为 `0` 关闭后台监测 |
| `PANEL_MONITOR_TICK` | `60000` | 后台扫描周期（毫秒） |
| `PANEL_INSTANCE_TICK` | `60000` | 实例守护周期（毫秒）：每分钟实时拉取实例列表，外部删除自动重建 |
| `PANEL_SELF_HEAL_PROBE` | `https://api.24kplus.com/ipcheck?host={ip}&port={port}&_t={ts}` | 全局探测接口，支持 `{ip}` `{port}` `{ts}` 占位。默认走国内 ipcheck API；可覆盖为其它第三方 API |

## 被墙自愈

在实例行点「管理」→「自愈设置」开启。

原理：从观测点对实例公网 IP 的指定端口做 TCP 握手（默认走国内 ipcheck API）。通则大陆访问正常，不通则计一次失败；连续失败达到阈值后自动删机重建换 IP。

- 只探测运行中且有公网 IPv4 的实例，关机或无 IP 直接跳过
- 探测接口本身报错不计入失败次数，避免误判误删机
- 连续失败达到阈值触发删机重建，开机脚本、自愈配置与 SSH 密码自动跟随新实例
- 每日重建上限默认 3 次，达到上限后停止重建并记录告警
- 触发重建后 15 分钟冷却期，期间不再探测该机

### 探测方式

面板默认使用国内 ipcheck API（`api.24kplus.com/ipcheck`）从大陆视角探测，无需自建探测机。接口返回 `{"code":1, "data":{"ping":true/false, "tcp":true/false}}`，面板以 `data.tcp` 判定连通性：`true` = 连通，`false` = 被墙。

要改用其它探测方式，设 `PANEL_SELF_HEAL_PROBE` 环境变量覆盖（支持 `{ip}` `{port}` `{ts}` 占位符）：

#### 其它第三方检测 API

直接填第三方提供的国内 IP 端口检测接口，参考 linode-panel 的实现：

```
https://example.com/check?host={ip}&port={port}
```

注意：第三方接口的可用性与判定准确性由提供方决定，建议先手动验证再启用自愈。

## 账号替换（替代 Token）

在「账号」页为账号配置「替代 Token」（迁移目标账号的 API Key）：

- 账号行点「替代 Token」填写并保存；留空保存 = 清除
- 替代 Token 可指向另一个 Vultr 账号，或同一个账号的新 Key

触发条件（监测循环自动执行，或点「立即迁移」手动触发）：

- **赠金消耗完**：预估赠金剩余归零（按实例月费折算，监测循环先折算再判定）
- **赠金过期**：赠金到期时间已过——到期当天起实例按真钱计费，这是最贵的坑。
  到期时间未手登记时由健康检测自动推算（手登记值优先）：
  实测 `GET /v2/billing/history` 的 credit/payment 条目**自带 `expire_date` 字段**
  （官方文档未列该字段，真实 API 返回），直接取最早一条的到期日；
  条目没有该字段时回退「最早发放日期 + 30 天」，再回退「最早实例创建时间 + 30 天」。
  **赠金总额**同理自动补全：未手登记时取最早发放条目 `amount`（负数 = 入账，取绝对值，如 `$300`），
  「赠金消耗完」判定不再依赖手登记
- **可用额度为负（欠费）**：与账号页「欠费，无法新开实例」判定一致
- API 探测失败（`GET /v2/account` 返回 401 / 403、网络失败）同样视为不可用

可用额度 = `-balance - pending_charges`，balance 为负数是信用额度不是欠费。

**暂无替代 Token 时**：账号不可用不会迁移，实例配置已保存在本地缓存，
账号标记「等待迁移」并写事件日志；之后配置替代 Token 会**立即**触发迁移
（不用等监测周期），迁移完成后原 Token 作废。删除账号时其实例缓存一并清除。

触发后流程：

1. 列出原账号下的实例，账号已失效拉不到时回退用缓存快照
2. 清空替代 Token 账号上已有的全部实例（读取列表或删除失败则中止迁移，原 Token 不作废）；替代 Token 与原账号同账号（同账号新 Key）时，清空的就是这些原实例，后续按已取到的列表重建
3. 逐台在替代 Token 账号上按原配置创建新实例（地区 / 套餐 / 镜像 / 标签 / 开机脚本全部沿用）
4. 立即删除旧实例（不等新实例运行，缩短双份计费窗口）。旧账号失效导致删除失败时只记警告，需手动去 Vultr 控制台删除，否则继续计费
5. 等新实例运行，然后把脚本 / 自愈 / DDNS 配置与 SSH 密码迁移到新实例（沿用旧密码，凭证不变）。若等待运行超时，旧实例已删除，需到替代账号手动检查新实例
6. 替代 Token 提升为正式账号（「原账号名（替代）」），实例列表/健康检测覆盖新实例
7. 全部实例迁移成功后原 Token 立即作废：主 Token 与替代 Token 密文全部清空并标记「已作废」，绝不再用
8. 有实例迁移失败时**不作废原 Token**：全部失败则不提升替代账号、保留替代配置并在 10 分钟后自动重试（也可手动「立即迁移」）；部分成功则替代 Token 提升为账号管理已迁实例、原 Token 保留管理剩余旧实例，并清除原账号的替代配置避免自动重试误删已迁实例

迁移是分钟级异步执行，同一账号防并发；所有步骤写入「事件」页。作废后的账号不会再被监测循环触碰。

## 实例守护（外部删除自动重建）

实例列表每分钟从 Vultr 实时拉取一次（`PANEL_INSTANCE_TICK`，默认 60s）。**缓存里有、但实时列表里消失的实例 = 被外部删除**（Vultr 控制台、API 或其他工具删的），面板自动用保存的配置重建一个一模一样的新实例：

- 重建参数：地区 / 套餐 / 镜像 / 标签 / 主机名 + 保存的开机脚本 + IPv6 开关（上游 features 含 ipv6 时保留）
- 开机脚本 / 自愈配置 / DDNS 配置迁移到新实例，SSH 密码沿用旧实例（凭证不变），DDNS 立即同步新 IP
- 事件日志记录 + TG 通知；重建中防并发（同一实例 15 分钟内不重复触发），失败 15 分钟后允许重试
- **只有从面板删除才会真正删除**：面板删除成功会清掉缓存与该实例的全部本地配置，外部删机永远触发重建

API 拉取失败的那一轮不动手（绝不基于陈旧数据误重建）。实例在面板创建时保存了完整创建参数，所以能原样重建；Vultr 控制台直接创建的实例（无保存脚本）按缓存字段尽力重建。

## 全局设置

「设置」页（仅管理员可见）集中管理全局配置：

- **Cloudflare 凭证**：所有实例的 DDNS 共用同一份邮箱 + API Key / Token。实例 DDNS 弹窗只配每实例的 Zone / 主机名 / TTL / 橙云，凭证未配置时弹窗会提示先去设置页配置
- **Telegram 通知**：Bot Token、Chat ID、额度告警阈值、赠金到期前 N 天告警、赠金剩余百分比与 runway 天数告警

## DDNS（Cloudflare）

实例行点「管理」→「DDNS 设置」开启。DNS 记录托管在 Cloudflare，实例 IP 变化时自动同步 A 记录。

首次配置填四项（Cloudflare 凭证全局存一次，所有实例共用）：

- **Cloudflare 邮箱 + API Key / Token**：邮箱 + Global API Key，或直接填 scoped Token（`Edit zone DNS` 权限）；Token 模式邮箱可留空。API Key 加密存储不回显，留空 = 保留原值
- **全局默认 Zone ID（可选）**：在 Cloudflare 凭证设置里填一次；实例 DDNS 未单独设置 Zone ID 时自动回退到它，实例单独设置则优先
- **Zone ID**：实例 DDNS 弹窗里填（留空则用全局默认）；Cloudflare 后台域名页复制 Zone ID；点「载入 Zone」可拉取账号下所有域名供选择
- **主机名**：如 `node1`，最终记录为 `node1.<你的域名>`
- **TTL**：默认 300 秒，`1` = Auto
- **橙云代理（Proxied）**：勾选后流量经 Cloudflare，隐藏源站 IP

同步时机：

- 删机重建 / 账号替换换 IP 后**立即**同步（不等周期）
- 监测循环每 5 分钟兜底同步一次：实例 IP 与上次同步一致时**直接跳过**（连 Cloudflare API 都不打）；IP 变了才 upsert
- 弹窗里可手动「立即同步」（IP 未变也校验一次，可修复记录被外部改动/删除的情况）

注意：Cloudflare 凭证与 Vultr 账号无关，全局一份；域名必须在 Cloudflare 账号下的某个 Zone 内。同步失败（Zone ID 错误 / Token 无权限）会记事件并在弹窗里显示原因。

## Telegram 通知

「账号」页底部「Telegram 通知」卡片配置：

- **Bot Token**：向 [@BotFather](https://t.me/BotFather) 申请，加密存储不回显；留空 = 保留原值
- **Chat ID**：给机器人发一条消息后访问 `https://api.telegram.org/bot<TOKEN>/getUpdates`，从 `"chat":{"id":...}` 里取
- **额度告警阈值**：可用额度低于此值时推送（默认 $10）
- **赠金到期前 N 天**：默认 3 天
- **赠金剩余告警（%）**：默认 10（剩余低于总额 10% 时告警）
- **赠金 runway 告警（天）**：默认 5（按当前消耗速度还能撑的天数 ≤ 5 时告警）

告警内容（每类每天最多推一次，避免刷屏）：

- ⚠️ 账号可用额度不足阈值
- ⏰ 赠金 N 天内到期 / 🚨 赠金已过期（实例若未删除将按真钱计费）
- 💸 预估赠金剩余低于总额 10%（可配），或按当前消耗速度还能撑 ≤ 5 天（可配）——赠金即将耗尽转真钱计费

赠金过期时间：Vultr API 不直接返回，但实测 `GET /v2/billing/history` 的 credit/payment 条目**自带 `expire_date` 字段**（官方文档未列），健康检测会自动推算写入（手登记值优先，未登记才推算）；赠金总额（`amount` 绝对值）同理自动补全。也可以添加账号时手填「赠金到期时间」与「赠金总额」（如试用赠金 $100），之后在账号行点「赠金到期」随时修改。到期前会先告警，到期当天起实例按真钱计费——这是最贵的坑。

赠金剩余金额：Vultr API 不返回赠金余额，面板按「实例月费 × 时长」自估——账号行显示「预估赠金剩余 $X / $总额」，监测循环每小时折算一次消耗，剩余低于阈值或耗尽时推送告警。口径是估算（套餐价 × 运行时长，不含实际账单差异），趋势参考足够，精确余额需查 Vultr 后台。

## 实例流量

实例列表的「本月流量」列按需查询（10 分钟缓存，不参与后台轮询）。三家厂商都**只对出站流量计费**，入站免费，因此列表把出站（计费）放在主位、入站标为免费。**流量计费与超额费用由各云厂商处理，面板只展示用量/配额，不做本地定价**，实际账单以厂商控制台为准。

- **Vultr**：`GET /v2/instances/{id}/bandwidth` 按日返回入/出字节，面板汇总当前计费周期；同时读取实例的 `allowed_bandwidth` 配额，显示「出站 / 配额」进度条。Vultr 的带宽实际按账号全球池结算，单实例进度仅供参考。
- **Linode**：`GET /v4/linode/instances/{id}/transfer` 返回本月 `bytes_in/bytes_out`。配额与超额由账号级网络池计算，单实例无法准确归因，面板只显示用量。
- **DigitalOcean**：没有实例流量汇总端点，改用 Monitoring 指标 `GET /v2/monitoring/metrics/droplet/bandwidth`（单位 Mbps，按采样间隔积分）。API Token 需要 `monitoring:read` 权限，且账号需开启 Monitoring；配额同样按账号池计算，取不到时该格显示「不可用」，点一下可重试。

流量查询失败不影响实例列表与其他操作。

## AWS（EC2 / Lightsail）

### 凭证格式

在「账号」页选择 AWS 厂商，凭证填一个 JSON 对象（不是单个 API Key）：

```json
{"ak":"AKIAxxxxxxxxxxxxxxxx","sk":"xxxxxxxxxxxxxxxxxxxx","region":"us-east-1","svc":"ec2","promo":"XXXX-XXXX-XXXX"}
```

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `ak` | 是 | Access Key ID |
| `sk` | 是 | Secret Access Key（加密存本机，前端只显示脱敏值） |
| `region` | 否 | 区域，如 `us-east-1`；不填用面板默认区域 |
| `svc` | 否 | 服务类型：`ec2`（默认）或 `lightsail`；不填按 `ec2` 处理。同一账号可在创建时二选一，套餐下拉即可区分将创建 EC2 还是 Lightsail 实例 |
| `promo` | 否 | 赠金码（推广码）；填了会在健康检测时自动兑换（见下） |

### 所需 IAM 权限（建议最小权限）

建议给该 IAM 用户/角色只授予下列动作（按所用服务二选一即可，全部授予则 EC2 与 Lightsail 都可创建）：

- EC2：`ec2:RunInstances`、`ec2:Describe*`、`ec2:StartInstances`、`ec2:StopInstances`、`ec2:RebootInstances`、`ec2:TerminateInstances`、`ec2:CreateSecurityGroup`、`ec2:AuthorizeSecurityGroupIngress`
- Lightsail：`lightsail:CreateInstances`、`lightsail:GetInstances`、`lightsail:GetInstance`、`lightsail:StartInstance`、`lightsail:StopInstance`、`lightsail:RebootInstance`、`lightsail:DeleteInstance`
- 通用：`sts:GetCallerIdentity`（账号可用性检测）、`ssm:GetParameter`（取最新镜像等参数）
- 赠金：`billing:GetCredits`、`billing:RedeemCredits`（仅在填 `promo` 时需要兑换权限）

实际所需动作以 AWS 控制台报错为准，权限不足时面板只会把对应操作记为失败，不会改用其它凭证。

### 赠金码自动兑换

凭证里填 `promo` 后，健康检测时面板调用 `billing:RedeemCredits` 兑换赠金码，并以 `billing:GetCredits` 返回的额度同步到既有的赠金监测（到期 / 耗尽判定、Telegram 告警与账号替换流程与其它厂商共用，不另起一套逻辑）。赠金到期或耗尽时若配置了替代 Token，走既有账号替换把实例迁移过去。

### 套餐价格与注入方式

- EC2 套餐的月价格为面板内置的**近似值**（仅用于列表预估月费用与赠金耗尽推算），不是 AWS 实时报价，实际账单以 AWS 控制台为准；
- 开机脚本与初始密码经 cloud-init `user_data` 在创建时注入，EC2 与 Lightsail 均为同一注入方式；没有串口控制台，开机后不支持补跑脚本，重建时自动重新注入；
- 关机（stop）不停计费，删除（terminate/delete）才停，与控制台行为一致。

## Vultr 的坑

1. **关机不停计费**。`halt` 之后照样扣钱，只有 `DELETE /v2/instances/{id}` 才停。
2. **`balance` 为负数是信用额度，不是欠费**。实测赠送 $300 的账号返回 `balance: -300`。可用额度按 `-balance - pending_charges` 算，拿 `balance < 0` 当欠费判定会让账号替换天天误触发。
3. **`os_id` 是数字且会变**。从 `GET /v2/os` 动态拉取，不要硬编码。
4. **分页是 cursor**，不是 `page/pages`，按 `meta.links.next` 处理。
5. **API Key 是全账户权限**，只能加密存本机，前端只看到尾 4 位。
6. **实例 ID 是 UUID 字符串**，不是整数。
7. **初始 root 密码只在创建响应里返回一次**，面板加密存库，建议改用 SSH 公钥注入。
8. **开机脚本统一走 `user_data`**。三家厂商都在创建时注入 cloud-init，重建时自动带上；不要假设有串口控制台可以在开机后补跑脚本。

## API 端点

```
POST   /api/auth/login|logout        GET /api/auth/me       PUT /api/auth/password
GET    /api/providers                已注册的云厂商模块与能力位
GET    /api/account/tokens           POST/DELETE /api/account/tokens（POST 带 provider 字段）
GET    /api/account/health           各 Key 余额 / 可用额度 / 开机权限 / 可用性结论
POST   /api/account/tokens/:id/check 单账号可用性检测
GET    /api/account/options?provider= 地区/套餐/镜像/SSH Key/启动脚本（按厂商缓存）
POST   /api/account/options/refresh
GET/PUT /api/account/tokens/:id       PATCH 更新名称/赠金到期时间
GET    /api/cf                        Cloudflare 凭证（邮箱可见，Key 不回显）
PUT    /api/cf                        保存凭证（apiKey 留空 = 保留）
GET    /api/cf/zones                  账号下的 Cloudflare Zone 列表（DDNS 下拉用）
GET    /api/tg                        Telegram 通知配置（admin，Token 不回显）
PUT    /api/tg                        保存通知配置（botToken 留空 = 保留）
GET    /api/instances               读缓存，按账号分组
POST   /api/instances/refresh       重新拉取
GET    /api/instances/:id/status    实时状态
GET    /api/instances/:id/bandwidth 本月已用流量（字节，按厂商汇总入/出；Vultr 带配额 limit）
GET    /api/instances/:id/rebuild-stats 今日 / 近 7 天 / 近 30 天重建次数
POST   /api/instances/:id/start|halt|reboot
DELETE /api/instances/:id           删除（停止计费）
POST   /api/instances/:id/rebuild   删机重建
GET/PUT /api/instances/:id/script    GET 本地无记录时回退云端读取已部署 user_data
GET    /api/instances/:id/password   初始 root 密码（加密保存）
POST   /api/account/instances       创建（返回 taskId；IPv6 默认启用，传 enable_ipv6=false 关闭；可选 promoExpireAt 登记赠金到期）
GET    /api/tasks  /api/tasks/:id   异步任务
GET    /api/self-heal               所有自愈配置与状态
GET/PUT/DELETE /api/instances/:id/self-heal
POST   /api/instances/:id/self-heal/check   立即探测（可能触发重建）
GET/PUT/DELETE /api/instances/:id/ddns     DDNS 配置（Zone ID/主机名/TTL/Proxied）
POST   /api/instances/:id/ddns/sync 立即同步 Cloudflare DNS 记录
GET/POST /api/account/tokens       PATCH/DELETE /api/account/tokens/:id
PUT    /api/account/tokens/:id/replacement  配置替代 Token
POST   /api/account/tokens/:id/replace     立即迁移（账号不可用时实例迁到替代 Token，原 Token 作废）
GET    /api/events                  事件日志
GET    /api/users  /api/groups      POST/PATCH/DELETE /api/users  (admin)
```

## 目录

```
cmd/panel/         Go 入口：环境变量解析、启动 HTTP 服务与后台监测
internal/provider/ 云厂商模块契约（Module / Registry / 统一实例与账户类型）
  vultr/            Vultr 模块：API v2 客户端 + Module 适配
  linode/           Linode 模块：API v4 客户端 + Module 适配
  digitalocean/     DigitalOcean 模块：API v2 客户端 + Module 适配
  aws/              AWS 模块：EC2 / Lightsail 客户端 + Module 适配、赠金兑换
internal/convert/  统一实例 ↔ 持久化缓存实例的转换
internal/store/    状态、AES-256-GCM 加密、scrypt、权限、缓存、自愈/DDNS/Cloudflare/TG通知/账号替换/事件
internal/task/    异步任务（创建轮询、删机重建、requestId 幂等去重）
internal/monitor/  后台监测：被墙自愈、DDNS 同步、额度/赠金告警、账号替换（替代 Token）
internal/probe/   TCP 直连 + HTTP 探测（被墙自愈用）
internal/cf/      Cloudflare DNS API 客户端（DDNS 同步用）
internal/server/  HTTP 路由、鉴权中间件、各业务 handler、静态资源
web/              前端（React + Vite，providers/ 是厂商 UI 注册表，编译进二进制）
tests/            Go 端到端测试（自带 mock 模拟器，-race 可跑）
  mock_aws.go       AWS 模拟器（EC2/Lightsail/计费接口）
  e2e_aws_test.go   AWS 端到端用例（TestAWSProviderEndToEnd）
data/             state.json + state.key（0600，已 gitignore）
```

## 离线自测

不想用真实 API Key 验证逻辑时，用自带的本地 Vultr API 模拟器跑全流程，不开真机、不产生费用（模拟器内嵌在测试里，无需单独启动）：

```bash
go test ./tests/ -v            # 全部端到端用例
go test ./tests/ -run TestE2E -v
go test -race ./tests/         # 带竞态检测
```

- `TestE2E`（19 项）：登录、Key 加密与脱敏、动态选项、刷新、创建、任务轮询、SSH 命令、初始密码加解密、脚本读写与重建继承、电源操作、删机重建、删除清理、requestId 幂等。
- `TestE2EMonitor`（14 项）：可用额度计算、欠费判定、探测失败触发自愈、自愈配置迁移、每日重建计数、替代 Token 配置、赠金过期自动触发迁移、赠金有效账号不误迁移、原 Token 作废、迁移后实例清空、作废后不重复迁移、事件日志。
- `TestE2EInstanceGuard`：面板创建实例 → 模拟外部删除（直接打 mock DELETE）→ 守护检测 → 自动重建、脚本/DDNS 配置迁移、新实例出现。

- `TestLinode*`：Linode 模块端到端（注册厂商、添加账号、拉选项、刷新、创建、密码、电源、脚本、删机重建、删除清理、401 归一化）。
- `TestDigitalOcean*`：DigitalOcean 模块端到端（注册厂商、添加账号、拉选项、刷新、创建、电源 action、删机重建、删除）。
- `TestAWSProviderEndToEnd`：AWS 模块端到端（`tests/e2e_aws_test.go`，mock 在 `tests/mock_aws.go`）：注册厂商、添加 AWS 账号（EC2/Lightsail 同一凭证 JSON）、拉选项、刷新、创建、电源操作、删机重建、删除、赠金兑换。

AWS mock 通过 `AWS_API_BASE` 环境变量或命令行 `-aws-api` 指向本地模拟器（`go test` 时自动注入），指向真实 AWS 时该变量留空、按服务 / region 走官方域名。

模拟器约定：token 含 `POOR` = 额度不足账号、含 `BAD` = 凭证失效；Vultr mock 的 `/v2/probe` 是可控探测端点，`203.0.113.x` 一律判定被墙。

## 新增一个云厂商面板

1. 在 `internal/provider/<name>/` 实现 `provider.Module`（参考 `vultr/module.go`、`linode/module.go`）；
2. 在 `internal/server/server.go` 的 `New()` 里注册模块；
3. 在 `web/src/providers/index.tsx` 加一份 UI 描述（徽标、表单文案）；
4. 在 `tests/` 加该厂商的 mock 与端到端用例。

面板核心（server / task / monitor / store）不需要改：实例配置按 `provider:instanceId` 命名空间隔离，任务与监测全部通过 `provider.Module` 执行。

## 反馈问题

在 [GitHub Issues](https://github.com/soapsama1337/vultr-panel/issues) 提交。

## 免责声明

本项目仅用于个人学习和研究。使用本项目产生的实例费用、账号风险由使用者自行承担。
