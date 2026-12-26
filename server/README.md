# TapHabit 后端（Go + SQLite）

单二进制、无 CGO、只监听本机，靠内网穿透对外提供 HTTPS。

## 本地跑起来

```bash
cd server
go mod tidy          # 首次需要联网拉取 modernc.org/sqlite
make run             # 或 go run ./cmd/taphabit
```

开发配置（PowerShell / bash 均可）：

```bash
export APP_ENV=dev
export LISTEN_ADDR=127.0.0.1:8080
export DB_PATH=./data/taphabit.db
export DEV_LOGIN=1
export DEV_KEY=$(openssl rand -base64 48)
go run ./cmd/taphabit
```

`APP_ENV=dev` 不要求微信凭证。假登录：

```bash
curl -s -X POST http://127.0.0.1:8080/v1/auth/dev \
  -H "X-Dev-Key: $DEV_KEY" \
  -H "Content-Type: application/json" \
  -d '{"deviceId":"dev-1"}'
```

## 目录

```
cmd/taphabit          入口（含 -backup 子命令）
internal/config       环境变量与启动校验
internal/db           SQLite 打开、WAL、内嵌迁移
internal/auth         微信 code2session、令牌、签名
internal/security     限流、nonce、IP 解析、邮件告警
internal/store        全部 SQL（按 user_id 隔离）
internal/api          路由、中间件、handler
```

## 构建

```bash
make build-linux     # dist/taphabit-linux-amd64 + sha256
```

## 约定

- 敏感值只从环境变量读，仓库里只有 `../deploy/taphabit.env.example`。
- 所有查询必须带 `user_id`。
- 客户端时间戳一律夹取；客户端 id 必须匹配 `[A-Za-z0-9_-]{1,64}`。
- 删除是软删墓碑，客户端靠 `changes.seq` 增量拉取。
- 详细契约见 `../docs/API.md`，安全模型见 `../docs/SECURITY.md`，
  部署见 `../docs/DEPLOY.md`。
