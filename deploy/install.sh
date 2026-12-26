#!/usr/bin/env bash
# TapHabit 后端安装 / 升级脚本（Ubuntu Server）。
#
# 用法：
#   sudo ./install.sh /path/to/taphabit-linux-amd64
#
# 做四件事：
#   1. 建系统用户与目录（数据 700、备份独立目录）
#   2. 安装二进制、systemd 服务、每日备份 timer、logrotate
#   3. 首次安装时生成 /etc/taphabit/taphabit.env（权限 600），缺敏感值会给出提示
#   4. 启动服务并打印后续检查命令
set -euo pipefail

BIN_SRC="${1:-}"
if [[ -z "$BIN_SRC" || ! -f "$BIN_SRC" ]]; then
  echo "用法: sudo $0 /path/to/taphabit-linux-amd64" >&2
  exit 1
fi
if [[ "$(id -u)" -ne 0 ]]; then
  echo "请用 root 运行（sudo）" >&2
  exit 1
fi

APP_USER="taphabit"
DATA_DIR="/var/lib/taphabit"
CONF_DIR="/etc/taphabit"
LOG_DIR="/var/log/taphabit"
BACKUP_DIR="/var/backups/taphabit"
BIN_DST="/usr/local/bin/taphabit"
BACKUP_BIN="/usr/local/bin/taphabit-backup"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

echo "==> 创建用户与目录"
if ! id "$APP_USER" >/dev/null 2>&1; then
  useradd --system --home-dir "$DATA_DIR" --shell /usr/sbin/nologin "$APP_USER"
fi
install -d -m 700 -o "$APP_USER" -g "$APP_USER" "$DATA_DIR"
install -d -m 700 -o root -g root "$CONF_DIR"
install -d -m 750 -o "$APP_USER" -g "$APP_USER" "$LOG_DIR"
install -d -m 700 -o "$APP_USER" -g "$APP_USER" "$BACKUP_DIR"

echo "==> 安装二进制"
install -m 755 -o root -g root "$BIN_SRC" "$BIN_DST"
install -m 755 -o root -g root "$SCRIPT_DIR/backup.sh" "$BACKUP_BIN"

echo "==> 安装配置模板"
if [[ ! -f "$CONF_DIR/taphabit.env" ]]; then
  install -m 600 -o root -g root "$SCRIPT_DIR/taphabit.env.example" "$CONF_DIR/taphabit.env"
  echo "    已生成 $CONF_DIR/taphabit.env —— 请填入 WX_APPID / WX_SECRET 等真实值"
else
  echo "    $CONF_DIR/taphabit.env 已存在，保持不动"
fi

echo "==> 安装 systemd 单元"
install -m 644 -o root -g root "$SCRIPT_DIR/taphabit.service" /etc/systemd/system/taphabit.service
install -m 644 -o root -g root "$SCRIPT_DIR/taphabit-backup.service" /etc/systemd/system/taphabit-backup.service
install -m 644 -o root -g root "$SCRIPT_DIR/taphabit-backup.timer" /etc/systemd/system/taphabit-backup.timer

echo "==> 安装 logrotate"
install -m 644 -o root -g root "$SCRIPT_DIR/logrotate-taphabit.conf" /etc/logrotate.d/taphabit

systemctl daemon-reload
systemctl enable taphabit.service
systemctl enable --now taphabit-backup.timer

if systemctl is-active --quiet taphabit.service; then
  systemctl restart taphabit.service
else
  systemctl start taphabit.service
fi

echo
echo "==> 完成。检查命令："
echo "    systemctl status taphabit"
echo "    journalctl -u taphabit -f"
echo "    curl -s http://127.0.0.1:8080/healthz"
echo
echo "别忘了："
echo "  1. 编辑 $CONF_DIR/taphabit.env（APP_ENV=prod 时必须填微信凭证）"
echo "  2. 防火墙只放行 SSH；后端不要直接暴露公网端口"
echo "  3. 内网穿透的 HTTPS 域名加入微信小程序 request 合法域名"
echo "  4. 手动跑一次备份验证：sudo systemctl start taphabit-backup.service"
