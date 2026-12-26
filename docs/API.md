# TapHabit API v1

Base URL：`https://<你的穿透域名>`。
所有响应都是 JSON，UTF-8；错误统一为：

```json
{ "error": { "code": "BAD_REQUEST", "message": "可读说明" } }
```

错误码：`BAD_REQUEST` / `UNAUTHORIZED` / `FORBIDDEN` / `NOT_FOUND` /
`CONFLICT` / `TOO_LARGE` / `RATE_LIMITED` / `BUSY` / `INTERNAL` /
`WECHAT_NOT_CONFIGURED` / `HABIT_NOT_FOUND`。

所有响应带 `X-Request-Id`，排障时提供它即可定位日志。

---

## 鉴权与签名

除登录和 `/healthz` 外，所有请求必须带：

```
Authorization: Bearer <token>
X-Ts: <unix 秒>
X-Nonce: <16-64 位 [A-Za-z0-9_-]，每次唯一>
X-Sign: <hex(HMAC-SHA256)>
```

签名原文（换行是字面 `\n`）：

```
METHOD
path?query
X-Ts
X-Nonce
hex(SHA256(rawBody))
```

HMAC 的 key 就是**明文 token**。GET 请求 body 为空，`SHA256("")` 的 hex 参与拼接。

服务端校验：签名 → 时间窗 ±300 秒 → nonce 未使用 → 用户限流。

---

## POST /v1/auth/wechat

无需鉴权。

请求：

```json
{ "code": "wx.login 返回的 code" }
```

响应：

```json
{
  "token": "……",
  "expiresAt": 1760000000000,
  "user": { "id": "……", "firstLogin": true },
  "serverTime": 1760000000000
}
```

失败：微信拒绝 → 401 `UNAUTHORIZED`；服务端未配置 → 503 `WECHAT_NOT_CONFIGURED`。

## POST /v1/auth/dev

仅 `DEV_LOGIN=1` 时存在，且必须带 `X-Dev-Key: <DEV_KEY>`。未开启返回 404。

```json
{ "deviceId": "dev-machine-1" }
```

响应同 `/v1/auth/wechat`。相同 `deviceId` 稳定映射到同一个开发用户。

## POST /v1/auth/logout

鉴权 + 签名。作废当前 token。返回 `{"ok":true}`。

## GET /v1/me

鉴权 + 签名。响应：

```json
{
  "user": { "id": "...", "epoch": 1, "createdAt": 0, "lastSeenAt": 0 },
  "habits": 3, "records": 120, "tasks": 2, "coinBalance": 5,
  "serverTime": 1760000000000
}
```

---

## POST /v1/sync/push

鉴权 + 签名。单次最多 **500** 条操作，body ≤ 1MB。

```json
{
  "ops": [
    { "idemKey": "a1b2c3d4", "type": "habit.upsert", "payload": { "id": "h1", "name": "...", "unit": "次", "icon": "🏃", "color": "#FF7A45", "target": 1, "step": 1, "enabled": true, "sort": 0, "updatedAt": 1760000000000 } },
    { "idemKey": "e5f6...", "type": "record.upsert", "payload": { "id": "h1-2026-11-15-ab12", "habitId": "h1", "d": "2026-11-15", "v": 1, "n": "", "t": 1760000000000, "updatedAt": 1760000000000 } },
    { "idemKey": "…", "type": "habit.delete", "payload": { "id": "h1", "updatedAt": 1760000000000 } },
    { "idemKey": "…", "type": "blob.put", "payload": { "key": "settings", "json": { "haptic": true }, "updatedAt": 1760000000000 } }
  ]
}
```

支持的类型：

| type | payload |
| --- | --- |
| `habit.upsert` | 习惯对象（见上） |
| `habit.delete` | `{id, updatedAt}`，服务端级联软删其记录与任务 |
| `record.upsert` | 记录对象；`habitId` 必须存在且未删除 |
| `record.delete` | `{id, updatedAt}` |
| `task.upsert` | 任务对象（`days` 为 0–6 数组） |
| `task.delete` | `{id, updatedAt}` |
| `blob.put` | `{key, json, updatedAt}`；key ∈ `settings/coins/achievements/themePresets` |

响应：

```json
{
  "results": [
    { "idemKey": "a1b2c3d4", "ok": true, "seq": 42 },
    { "idemKey": "e5f6", "ok": false, "code": "HABIT_NOT_FOUND", "message": "记录所属习惯不存在" }
  ],
  "serverTime": 1760000000000
}
```

- 批量在**一个事务**里提交；单条校验失败只影响该条，其余照常生效。
- 同一 `idemKey` 重放返回第一次的结果（24 小时）。
- 客户端应按 `habits → tasks → records` 的顺序发送，避免父对象尚未存在。
- `seq` 是服务端变更序号；`0` 表示该操作被较新的数据覆盖（LWW 跳过），仍算成功。

### 冲突规则

- 同一实体按 `updatedAt` 做 last-write-wins；相等时后到的覆盖。
- 删除是软删墓碑，`deletedAt > 0`；墓碑同样会出现在 pull 结果里。
- 客户端时间会被夹取（未来 +5 分钟、过去 −5 年）。

---

## GET /v1/sync/pull?since=<seq>&limit=<n>

鉴权 + 签名。`since` 是上次响应里的 `nextSince`；`limit` 默认 500，最大 2000。

响应：

```json
{
  "epoch": 1,
  "since": 0,
  "nextSince": 42,
  "hasMore": false,
  "serverTime": 1760000000000,
  "habits": [ { "id": "...", "deletedAt": 0, ... } ],
  "records": [],
  "tasks": [],
  "blobs": []
}
```

- 变更游标是服务端单调递增的 `seq`，**不是** `updatedAt`。
- 结果包含墓碑（`deletedAt > 0`），客户端据此删除本地副本。
- `epoch` 与本地保存的不一致 → 抛弃本地游标，从 `since=0` 全量拉取
  （服务端在“清空数据”后会 bump epoch）。
- `hasMore=true` 时继续用新的 `nextSince` 拉下一页。

## POST /v1/sync/import

鉴权 + 签名。用于 1.x 本地数据一次性上云。

- body 同 push，单次最多 **5000** 条，body ≤ 8MB。
- 只允许在**云端完全为空**且**从未导入过**时调用，否则 409 `CONFLICT`。
- 建议客户端按 500 条分批，全部成功后再标记迁移完成。

---

## POST /v1/account/clear

鉴权 + 签名。清空当前用户全部业务数据并把 `epoch + 1`。返回 `{"ok":true}`。

## DELETE /v1/account

鉴权 + 签名（body 为空）。注销账号：删除用户与会话，级联删除全部数据。不可恢复。

## GET /healthz

无需鉴权、不返回版本号。响应 `{"ok":true,"uptimeSec":123}`。
反向代理/监控只探测它，避免登录限流影响健康检查。
