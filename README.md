# TapHabit 2.0

习惯打卡应用：Go 后端 + 微信小程序客户端。

## 目录结构

| 目录 | 说明 |
|---|---|
| `server/` | Go + SQLite 后端（单二进制、无 CGO、只监听本机），详见 `server/README.md` |
| `client/` | 微信小程序客户端（原生 JavaScript，含自定义 tabBar） |
| `deploy/` | Linux 部署脚本与服务文件：systemd 服务、定时备份、logrotate、环境变量模板 `taphabit.env.example` |
| `docs/` | 文档：`API.md`（接口）、`DEPLOY.md`（部署）、`SECURITY.md`（安全设计）、`SYNC.md`（同步） |

## 快速开始

```bash
cd server
go mod tidy
make run            # 或 go run ./cmd/taphabit
```

- 后端配置全部走环境变量（`WX_SECRET`、`DEV_KEY`、数据库路径、SMTP 等），模板见 `deploy/taphabit.env.example`，真实 `.env` 不入库。
- 小程序私有配置 `project.config.json` / `project.private.config.json`（含 AppID 等）已在 `.gitignore` 中排除，仓库内只保留公开模板 `project.config.example.json`。
