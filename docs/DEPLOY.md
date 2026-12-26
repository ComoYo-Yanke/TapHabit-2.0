# 部署（Ubuntu Server · 3020M 小主机）

目标形态：

```
微信小程序 ──HTTPS──> 第三方内网穿透 ──> 127.0.0.1:8080 taphabit(Go) ──> SQLite
```

服务器不开放任何公网端口（除 SSH）；穿透进程与后端同机。

## 1. 构建

在开发机（Windows 也可以）执行：

```bash
cd server
make build-linux
# 产物：server/dist/taphabit-linux-amd64（附 sha256）
```

ARM 小主机：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/taphabit-linux-arm64 ./cmd/taphabit
```

纯 Go 的 `modernc.org/sqlite`，**不需要 CGO / gcc**。

## 2. 上传与安装

```bash
scp server/dist/taphabit-linux-amd64 user@server:/tmp/taphabit
scp -r deploy user@server:/tmp/
ssh user@server
sudo /tmp/deploy/install.sh /tmp/taphabit
```

安装脚本会：

- 建 `taphabit` 系统用户
- 建 `/var/lib/taphabit`（数据，700）、`/var/log/taphabit`、`/var/backups/taphabit`
- 安装 `/usr/local/bin/taphabit`、`/usr/local/bin/taphabit-backup`
- 首次生成 `/etc/taphabit/taphabit.env`（600 root）
- 安装并启用 `taphabit.service`、`taphabit-backup.timer`
- 安装 logrotate

## 3. 配置

```bash
sudo nano /etc/taphabit/taphabit.env
```

生产必须：

```ini
APP_ENV=prod
WX_APPID=wx你的AppID
WX_SECRET=微信后台的AppSecret
DEV_LOGIN=0
TRUSTED_PROXIES=127.0.0.1/32
```

改完：

```bash
sudo systemctl restart taphabit
sudo journalctl -u taphabit -n 50 --no-pager
curl -s http://127.0.0.1:8080/healthz
```

> 后端**只绑定 127.0.0.1**。不要改成 `0.0.0.0`，否则等于绕过穿透直接暴露。

## 4. 内网穿透

以 cpolar / 花生壳一类为例：把本地 `8080` 映射到一个 **HTTPS 子域**。
拿到域名后：

1. 在小程序后台「开发 → 开发设置 → 服务器域名」把该 HTTPS 域名加入
   `request 合法域名`；
2. 域名需要 ICP 备案（微信要求），第三方免费子域通常无法满足 —— 这是
   上线前最大的阻塞项，需提前确认；
3. 开发者工具联调阶段可以勾选「不校验合法域名」，但**真机预览/发布无效**。

`PUBLIC_URL` 填该域名，仅作文档用途。

## 5. 日志

后端日志走 stdout → journald。开启持久化：

```bash
sudo mkdir -p /var/log/journal
sudo sed -i 's/^#\?Storage=.*/Storage=persistent/' /etc/systemd/journald.conf
sudo systemctl restart systemd-journald
```

查看：

```bash
journalctl -u taphabit -f
journalctl -u taphabit --since "1 hour ago" | grep high-risk
```

备份日志：`/var/log/taphabit/backup.log`（logrotate 每日轮转，保留 14 份）。

## 6. 备份

- 自动：`taphabit-backup.timer` 每天 03:30（`Persistent=true`，关机错过会补跑），
  保留 14 天，产物 `/var/backups/taphabit/taphabit-*.db.gz`。
- 手动：`sudo systemctl start taphabit-backup.service`
- 恢复：

```bash
sudo systemctl stop taphabit
sudo gunzip -c /var/backups/taphabit/taphabit-YYYYMMDD-HHMMSS.db.gz > /tmp/restore.db
sudo install -m 600 -o taphabit -g taphabit /tmp/restore.db /var/lib/taphabit/taphabit.db
sudo rm -f /var/lib/taphabit/taphabit.db-wal /var/lib/taphabit/taphabit.db-shm
sudo systemctl start taphabit
```

备份只是本机文件：**务必定期 `scp` 到另一台机器**，否则磁盘坏 = 全丢。

## 7. 高危邮件告警

在 `taphabit.env` 里配置：

```ini
SMTP_ENABLED=1
SMTP_HOST=smtp.qq.com
SMTP_PORT=587
SMTP_USER=你的邮箱
SMTP_PASS=授权码
SMTP_FROM=你的邮箱
SMTP_TO=收件邮箱
ALERT_COOLDOWN=10m
```

服务会聚合 `rate_limited / auth_failed / signature_failed / nonce_replay /
panic / import_abuse` 六类事件，同类 10 分钟内最多一封。邮件里不含 token、
密钥或请求体。

## 8. 防火墙

```bash
sudo ufw default deny incoming
sudo ufw allow OpenSSH
sudo ufw enable
```

8080 不对外，无需放行。穿透进程如果使用出站连接（推荐），也不需要入站规则。

## 9. 升级

```bash
sudo systemctl stop taphabit
sudo install -m 755 /tmp/taphabit-new /usr/local/bin/taphabit
sudo systemctl start taphabit
```

迁移在启动时自动执行（`internal/db` 内嵌 SQL，按文件名顺序、只跑一次）。
升级前先跑一次备份。

## 10. 验收清单

- [ ] `systemctl status taphabit` 为 active (running)
- [ ] `/healthz` 返回 ok
- [ ] 外网 HTTPS 域名能访问 `/healthz`
- [ ] 小程序后台已配置 request 合法域名
- [ ] `DEV_LOGIN=0`，日志里没有 “DEV LOGIN USED”
- [ ] 手动备份成功，恢复演练一次
- [ ] 重放一个旧请求返回 401（可用 `curl` 重复同一 `X-Nonce`）
- [ ] 快速循环 100 次登录请求会返回 429
- [ ] 高危事件邮件能收到（可临时把限流调低验证）
