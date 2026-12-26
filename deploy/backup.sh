#!/usr/bin/env bash
# TapHabit 每日备份。
#
# 用服务自身的 `-backup` 子命令（VACUUM INTO 生成一致性快照），
# 不要在 WAL 模式下直接 cp 数据库文件。
set -euo pipefail

BIN="${TAPHABIT_BIN:-/usr/local/bin/taphabit}"
DEST_DIR="${TAPHABIT_BACKUP_DIR:-/var/backups/taphabit}"
LOG="${TAPHABIT_LOG_DIR:-/var/log/taphabit}/backup.log"
KEEP_DAYS="${TAPHABIT_BACKUP_KEEP_DAYS:-14}"

mkdir -p "$DEST_DIR"
# 日志只保留最近 2000 行，避免小主机磁盘被慢慢吃掉
touch "$LOG"
if [[ "$(wc -l < "$LOG")" -gt 2000 ]]; then
  tail -n 1000 "$LOG" > "$LOG.tmp" && mv "$LOG.tmp" "$LOG"
fi

log() { echo "$(date '+%Y-%m-%d %H:%M:%S') $*" >> "$LOG"; }

TS="$(date +%Y%m%d-%H%M%S)"
SNAP="$DEST_DIR/taphabit-$TS.db"

if ! "$BIN" -backup "$SNAP" >>"$LOG" 2>&1; then
  log "ERROR backup failed"
  exit 1
fi

gzip -f "$SNAP"
log "OK backup $SNAP.gz"

# 清理过期备份
find "$DEST_DIR" -maxdepth 1 -name 'taphabit-*.db.gz' -type f -mtime +"$KEEP_DAYS" -delete
log "OK pruned backups older than ${KEEP_DAYS}d"
