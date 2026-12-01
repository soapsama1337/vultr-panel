#!/usr/bin/env bash
# Vultr 开机面板一键部署（Linux + systemd）
# 用法：curl -fsSL https://raw.githubusercontent.com/soapsama1337/vultr-panel/main/install.sh | bash
set -euo pipefail

REPO="https://github.com/soapsama1337/vultr-panel.git"
DEST="${PANEL_DIR:-/opt/vultr-panel}"
UNIT="${PANEL_UNIT:-/etc/systemd/system/vultr-panel.service}"
NODE_BIN="$(command -v node || true)"

echo "== Vultr 开机面板部署 =="

if ! command -v git >/dev/null 2>&1; then
  echo "错误：没找到 git。请先安装 git。"
  exit 1
fi

if [ -z "$NODE_BIN" ]; then
  echo "错误：没找到 node。请先安装 Node.js 22 或更高版本。"
  echo "  curl -fsSL https://deb.nodesource.com/setup_22.x | sudo -E bash -"
  echo "  sudo apt-get install -y nodejs"
  exit 1
fi

NODE_VER="$("$NODE_BIN" -v | sed 's/^v//' | cut -d. -f1)"
if [ "$NODE_VER" -lt 22 ]; then
  echo "错误：Node 版本过低（$("$NODE_BIN" -v)），需要 22 或更高。"
  exit 1
fi
echo "Node: $("$NODE_BIN" -v)"

if [ ! -d "$DEST/.git" ]; then
  echo "克隆项目到 $DEST ..."
  git clone "$REPO" "$DEST"
else
  echo "目录已存在，拉取更新 ..."
  git -C "$DEST" pull --ff-only
fi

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
ExecStart=$NODE_BIN server.js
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
