-- 001_init.sql —— TapHabit 2.0 初始结构
-- 所有业务表都以 user_id 作用域隔离；查询必须同时带 user_id，防止越权。

CREATE TABLE IF NOT EXISTS users (
    id           TEXT PRIMARY KEY,
    openid       TEXT NOT NULL UNIQUE,
    unionid      TEXT NOT NULL DEFAULT '',
    data_epoch   INTEGER NOT NULL DEFAULT 1,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash   TEXT NOT NULL UNIQUE,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_exp  ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS habits (
    id         TEXT NOT NULL,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    unit       TEXT NOT NULL DEFAULT '',
    icon       TEXT NOT NULL DEFAULT '',
    color      TEXT NOT NULL DEFAULT '',
    target     REAL NOT NULL DEFAULT 0,
    step       REAL NOT NULL DEFAULT 1,
    enabled    INTEGER NOT NULL DEFAULT 1,
    sort       INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL,
    deleted_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (user_id, id)
);
CREATE INDEX IF NOT EXISTS idx_habits_user_updated ON habits(user_id, updated_at);

CREATE TABLE IF NOT EXISTS records (
    id         TEXT NOT NULL,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    habit_id   TEXT NOT NULL,
    d          TEXT NOT NULL,
    v          REAL NOT NULL DEFAULT 0,
    n          TEXT NOT NULL DEFAULT '',
    t          INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL,
    deleted_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (user_id, id)
);
CREATE INDEX IF NOT EXISTS idx_records_user_habit ON records(user_id, habit_id);
CREATE INDEX IF NOT EXISTS idx_records_user_date  ON records(user_id, d);

CREATE TABLE IF NOT EXISTS tasks (
    id         TEXT NOT NULL,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    habit_id   TEXT NOT NULL,
    enabled    INTEGER NOT NULL DEFAULT 1,
    time       TEXT NOT NULL DEFAULT '',
    days       TEXT NOT NULL DEFAULT '[]',
    value      REAL NOT NULL DEFAULT 0,
    note       TEXT NOT NULL DEFAULT '',
    last_run_d TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL,
    deleted_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (user_id, id)
);
CREATE INDEX IF NOT EXISTS idx_tasks_user ON tasks(user_id);

CREATE TABLE IF NOT EXISTS user_blobs (
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key        TEXT NOT NULL,
    json       TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, key)
);

-- 服务端权威金币账本：只由服务端在满足规则时写入，客户端只能读。
CREATE TABLE IF NOT EXISTS coin_ledger (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    delta      INTEGER NOT NULL,
    reason     TEXT NOT NULL,
    ref        TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE (user_id, reason, ref)
);
CREATE INDEX IF NOT EXISTS idx_coin_user ON coin_ledger(user_id);

-- 单调递增的变更日志。客户端增量游标用它，不用 updated_at：
-- 时钟回拨 / 同毫秒多次写入都不会丢变更。
CREATE TABLE IF NOT EXISTS changes (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    TEXT NOT NULL,
    entity     TEXT NOT NULL,
    entity_id  TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_changes_user_seq ON changes(user_id, seq);

CREATE TABLE IF NOT EXISTS idempotency (
    user_id       TEXT NOT NULL,
    key           TEXT NOT NULL,
    response_json TEXT NOT NULL,
    expires_at    INTEGER NOT NULL,
    PRIMARY KEY (user_id, key)
);
CREATE INDEX IF NOT EXISTS idx_idem_exp ON idempotency(expires_at);

CREATE TABLE IF NOT EXISTS imports (
    user_id TEXT PRIMARY KEY,
    done_at INTEGER NOT NULL
);
