#!/usr/bin/env bash
# Vultr 开机面板一键部署（Linux + systemd，Go 版）
# 用法：curl -fsSL https://raw.githubusercontent.com/soapsama1337/vultr-panel/main/install.sh | sudo bash
# 改安装目录要把变量传给 sudo，写在 sudo 后面才生效：
#   curl -fsSL ... | sudo PANEL_DIR=/your/path bash
set -euo pipefail

REPO="https://github.com/soapsama1337/vultr-panel.git"
DEST="${PANEL_DIR:-/opt/vultr-panel}"
UNIT="${PANEL_UNIT:-/etc/systemd/system/vultr-panel.service}"

echo "== Vultr 开机面板部署（Go 版）=="

if ! command -v git >/dev/null 2>&1; then
  echo "错误：没找到 git。请先安装 git。"
  exit 1
fi

if ! command -v go >/dev/null 2>&1; then
  echo "错误：没找到 go。请先安装 Go 1.26 或更高版本。"
  echo "  https://go.dev/dl/ 下载安装，或用系统包管理器"
  exit 1
fi

GO_VER="$((go env GOVERSION | sed 's/^go//' | cut -d. -f1))"
if [ "$GO_VER" -lt 1 ]; then
  echo "错误：无法解析 Go 版本（$(go env GOVERSION)）"
  exit 1
fi
GO_MINOR="$(go env GOVERSION | sed 's/^go//' | cut -d. -f2)"
if [ "$GO_MINOR" -lt 26 ]; then
  echo "错误：Go 版本过低（$(go env GOVERSION)），需要 1.26 或更高（go.mod 要求）。"
  exit 1
fi
echo "Go: $(go env GOVERSION)"

if [ ! -d "$DEST/.git" ]; then
  echo "克隆项目到 $DEST ..."
  git clone "$REPO" "$DEST"
else
  echo "目录已存在，拉取更新 ..."
  git -C "$DEST" pull --ff-only
fi

echo "编译前端（React + Vite，输出到 web/dist） ..."
if command -v npm >/dev/null 2>&1; then
  (cd "$DEST/web" && npm install --no-audit --no-fund && npm run build)
else
  echo "错误：没找到 npm。前端已改为 React 构建，需要 Node.js + npm。"
  echo "  https://nodejs.org/ 下载安装，或用系统包管理器"
  exit 1
fi

echo "编译面板（静态二进制，零运行时依赖） ..."
(cd "$DEST" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o vultr-panel ./cmd/panel)

# systemd 单元
if [ ! -f "$UNIT" ]; then
  echo "写入 systemd 单元 ..."
  cat > "$UNIT" <<EOF
[Unit]
Description=Vultr Panel
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=$DEST
ExecStart=$DEST/vultr-panel
Restart=always
RestartSec=5
Environment=PANEL_STATE=$DEST/data/state.json

[Install]
WantedBy=multi-user.target
EOF
fi

if [ "${PANEL_NO_SYSTEMD:-0}" = "1" ]; then
  echo "PANEL_NO_SYSTEMD=1，跳过 systemctl，只准备文件。"
else
  systemctl daemon-reload
  systemctl enable --now vultr-panel
fi

echo ""
echo "== 完成 =="
echo "状态：systemctl status vultr-panel"
echo "日志：journalctl -u vultr-panel -f"
echo "首次启动的随机管理员密码在日志里，登录后请立即修改。"
echo "面板默认只监听 127.0.0.1:8787，远程访问请加反向代理 + TLS。"
