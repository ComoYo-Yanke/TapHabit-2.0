package store

import (
	"context"
	"database/sql"
	"errors"
)

type User struct {
	ID         string `json:"id"`
	OpenID     string `json:"-"`
	UnionID    string `json:"-"`
	Epoch      int64  `json:"epoch"`
	CreatedAt  int64  `json:"createdAt"`
	LastSeenAt int64  `json:"lastSeenAt"`
}

type Session struct {
	ID         string
	UserID     string
	TokenHash  string
	ExpiresAt  int64
	LastUsedAt int64
}

type MeStats struct {
	User       User  `json:"user"`
	Habits     int64 `json:"habits"`
	Records    int64 `json:"records"`
	Tasks      int64 `json:"tasks"`
	CoinBalance int64 `json:"coinBalance"`
	ServerTime int64 `json:"serverTime"`
}

// EnsureUser 按 openid 取用户，没有就创建。openid 是微信侧唯一标识，不接受客户端伪造。
func (s *Store) EnsureUser(ctx context.Context, openid, unionid string, now int64) (User, bool, error) {
	if openid == "" || len(openid) > 128 {
		return User{}, false, errors.New("invalid openid")
	}

	u, err := s.userByOpenID(ctx, openid)
	if err == nil {
		if unionid != "" && unionid != u.UnionID {
			if _, err := s.DB.ExecContext(ctx,
				`UPDATE users SET unionid = ?, last_seen_at = ? WHERE id = ? AND unionid = ''`,
				unionid, now, u.ID); err != nil {
				return User{}, false, err
			}
		} else if _, err := s.DB.ExecContext(ctx,
			`UPDATE users SET last_seen_at = ? WHERE id = ?`, now, u.ID); err != nil {
			return User{}, false, err
		}
		u.LastSeenAt = now
		return u, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return User{}, false, err
	}

	u = User{
		ID:         NewID(),
		OpenID:     openid,
		UnionID:    unionid,
		Epoch:      1,
		CreatedAt:  now,
		LastSeenAt: now,
	}
	_, err = s.DB.ExecContext(ctx,
		`INSERT INTO users(id, openid, unionid, data_epoch, created_at, last_seen_at)
		 VALUES (?, ?, ?, 1, ?, ?)`,
		u.ID, u.OpenID, u.UnionID, u.CreatedAt, u.LastSeenAt)
	if err != nil {
		// 并发登录同一 openid：回读一次。
		if uu, e2 := s.userByOpenID(ctx, openid); e2 == nil {
			return uu, false, nil
		}
		return User{}, false, err
	}
	return u, true, nil
}

func (s *Store) userByOpenID(ctx context.Context, openid string) (User, error) {
	return scanUser(s.DB.QueryRowContext(ctx,
		`SELECT id, openid, unionid, data_epoch, created_at, last_seen_at
		 FROM users WHERE openid = ?`, openid))
}

func (s *Store) UserByID(ctx context.Context, id string) (User, error) {
	return scanUser(s.DB.QueryRowContext(ctx,
		`SELECT id, openid, unionid, data_epoch, created_at, last_seen_at
		 FROM users WHERE id = ?`, id))
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanUser(r rowScanner) (User, error) {
	var u User
	if err := r.Scan(&u.ID, &u.OpenID, &u.UnionID, &u.Epoch, &u.CreatedAt, &u.LastSeenAt); err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *Store) CreateSession(ctx context.Context, userID, tokenHash string, now, expiresAt int64) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO sessions(id, user_id, token_hash, created_at, expires_at, last_used_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		NewID(), userID, tokenHash, now, expiresAt, now)
	return err
}

// SessionUser 按 token 哈希取会话与用户。过期视为不存在。
func (s *Store) SessionUser(ctx context.Context, tokenHash string, now int64) (User, Session, error) {
	var (
		u User
		sess Session
	)
	err := s.DB.QueryRowContext(ctx,
		`SELECT s.id, s.user_id, s.expires_at, s.last_used_at,
		        u.id, u.openid, u.unionid, u.data_epoch, u.created_at, u.last_seen_at
		 FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ? AND s.expires_at > ?`, tokenHash, now).
		Scan(&sess.ID, &sess.UserID, &sess.ExpiresAt, &sess.LastUsedAt,
			&u.ID, &u.OpenID, &u.UnionID, &u.Epoch, &u.CreatedAt, &u.LastSeenAt)
	if err != nil {
		return User{}, Session{}, err
	}
	sess.TokenHash = tokenHash
	return u, sess, nil
}

func (s *Store) TouchSession(ctx context.Context, sessionID string, now, expiresAt int64) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE sessions SET last_used_at = ?, expires_at = ? WHERE id = ?`,
		now, expiresAt, sessionID)
	return err
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// PurgeExpiredSessions 由后台定时任务调用。
func (s *Store) PurgeExpiredSessions(ctx context.Context, now int64) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteAccount 注销：用户行删除后，带 FK 的业务数据与会被级联清掉；
// changes / idempotency 没有 FK，手动清理。
func (s *Store) DeleteAccount(ctx context.Context, userID string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, q := range []string{
		`DELETE FROM changes WHERE user_id = ?`,
		`DELETE FROM idempotency WHERE user_id = ?`,
		`DELETE FROM imports WHERE user_id = ?`,
		`DELETE FROM coin_ledger WHERE user_id = ?`,
		`DELETE FROM user_blobs WHERE user_id = ?`,
		`DELETE FROM records WHERE user_id = ?`,
		`DELETE FROM tasks WHERE user_id = ?`,
		`DELETE FROM habits WHERE user_id = ?`,
		`DELETE FROM sessions WHERE user_id = ?`,
		`DELETE FROM users WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ClearData 清空一个用户的业务数据（保留账号）。
// data_epoch +1 让所有设备的旧游标立即失效，下一次同步全量拉取。
func (s *Store) ClearData(ctx context.Context, userID string, now int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, q := range []string{
		`DELETE FROM records WHERE user_id = ?`,
		`DELETE FROM tasks WHERE user_id = ?`,
		`DELETE FROM habits WHERE user_id = ?`,
		`DELETE FROM user_blobs WHERE user_id = ?`,
		`DELETE FROM coin_ledger WHERE user_id = ?`,
		`DELETE FROM changes WHERE user_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, userID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET data_epoch = data_epoch + 1, last_seen_at = ? WHERE id = ?`,
		now, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Me(ctx context.Context, userID string, now int64) (MeStats, error) {
	u, err := s.UserByID(ctx, userID)
	if err != nil {
		return MeStats{}, err
	}
	var m MeStats
	m.User = u
	m.ServerTime = now
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM habits WHERE user_id = ? AND deleted_at = 0`, userID).
		Scan(&m.Habits); err != nil {
		return m, err
	}
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM records WHERE user_id = ? AND deleted_at = 0`, userID).
		Scan(&m.Records); err != nil {
		return m, err
	}
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM tasks WHERE user_id = ? AND deleted_at = 0`, userID).
		Scan(&m.Tasks); err != nil {
		return m, err
	}
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(delta), 0) FROM coin_ledger WHERE user_id = ?`, userID).
		Scan(&m.CoinBalance); err != nil {
		return m, err
	}
	return m, nil
}
