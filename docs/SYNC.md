# 同步设计（离线优先）

本地优先，后端是同步副本与备份。断网、隧道断连、服务端宕机时，
小程序必须能照常打卡，恢复后再补推。

## 客户端数据结构

| storage key | 内容 |
| --- | --- |
| `th:auth` | `{ token, userId, expiresAt }` |
| `th:outbox` | 待推送操作队列 |
| `th:sync` | `{ epoch, cursor, lastPullAt, lastPushAt, status }` |
| `th:migrated` | 1.x 本地数据是否已导入云端 |

outbox 条目：

```js
{
  idemKey: "随机 16 位",
  type: "habit.upsert",
  payload: { ... },
  at: 1760000000000,
  tries: 0
}
```

## 写路径

1. 页面调用 `storage.saveHabit()` 等 → **先写本地缓存** → 追加 outbox。
2. 网络恢复 / `app.onShow` / 写后 2 秒防抖触发 `flush()`。
3. `flush()` 取前 100 条，按 `habits → tasks → records` 排序后推送。
4. 逐条看结果：`ok` 的从 outbox 删除；`HABIT_NOT_FOUND` 等业务错误的
   进入死信并提示，不无限重试；网络错误则整批保留、指数退避。
5. 一次只有一个 flush 在跑（模块级 Promise 锁），避免重复推送。

## 读路径

1. `pull(since=cursor, limit=500)`，循环到 `hasMore=false`。
2. 校验响应 `epoch`，与本地不一致 → 清空本地业务数据与 outbox，
   从 `since=0` 全量拉取（服务端清空过数据）。
3. 合并：
   - 服务端行 `deletedAt > 0` → 删除本地对应实体；
   - 本地不存在 → 插入；
   - 本地存在且**没有未推送的 outbox 改动** → 按 `updatedAt` LWW；
   - 本地存在且有未推送改动 → 保留本地，等 push 完成后再对齐。
4. 全部写入完成后才更新 `cursor`，中途失败下次会重拉（幂等）。

## 删除

- 删除习惯：本地软删并追加 `habit.delete`；服务端级联软删其记录与任务，
  pull 时客户端收到多张墓碑。
- 客户端可保留墓碑 30 天再物理清理，防止慢设备重新“复活”已删数据。

## 401 处理

- **不清本地数据、不清 outbox。**
- 标记 `status=need_login`，暂停自动同步，打卡等本地功能照常。
- 用户重新登录（同一微信 → 同一 openid → 同一 userId）后继续推 outbox。

## 迁移（1.x → 2.0）

1. 首次登录成功且 `th:migrated` 未设置 → 询问用户是否上传本机数据。
2. 用户确认后把习惯 / 记录 / 任务 / 配置按每批 500 条调用 `/v1/sync/import`。
3. 批次间可中断；服务端按 `idemKey` 与 `(user_id, id)` 幂等，重跑安全。
4. 全部成功后写 `th:migrated`。失败保留本地数据，可再次尝试。
5. 背景图是设备本地文件：上传前**剥离** `customTheme.image` 与每个 preset 的
   `image`，云端只保存颜色配置。

## 已知取舍

- 金币 / 成就在客户端由纯函数从习惯+记录+任务现算，服务端不重复实现，
  避免两套口径漂移。若将来需要防作弊/跨设备统一，再迁到服务端账本。
- 设置等 blob 整块 LWW，不做字段级合并。
- 两台设备同时离线改同一条：最后同步的一方 `updatedAt` 更大则赢，
  输的一方下一次 pull 会看到回滚。
