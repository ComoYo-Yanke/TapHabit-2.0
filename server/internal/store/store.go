// Package store 是唯一访问数据库的层。
//
// 零信任约定：
//   - 任何按 id 的读写都必须同时带 user_id，禁止“先查再判断归属”；
//   - 客户端提交的所有字段先校验再落库，超长/非法字符/NaN 一律拒绝；
//   - 删除是软删（墓碑），保证多设备与离线端能收到“已删除”而不是永远收不到。
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Store struct {
	DB *sql.DB
}

func New(db *sql.DB) *Store { return &Store{DB: db} }

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
)

// OpError 表示单条同步操作的可回传错误（不包含任何内部细节）。
type OpError struct {
	Code    string
	Message string
}

func (e *OpError) Error() string { return e.Code + ": " + e.Message }

func bad(code, msg string) *OpError { return &OpError{Code: code, Message: msg} }

// NewID 生成 16 字节随机 id（hex），用于用户 / 会话等内部主键。
func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败意味着进程环境已经不可信。
		panic("crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b)
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var colorRe = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

func validID(s string) bool { return idRe.MatchString(s) }

func validDate(s string) bool {
	t, err := time.Parse("2006-01-02", s)
	return err == nil && t.Format("2006-01-02") == s
}

func validClock(s string) bool {
	t, err := time.Parse("15:04", s)
	return err == nil && t.Format("15:04") == s
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func validText(s string, maxRunes int) bool {
	return runeLen(s) <= maxRunes && !hasControl(s)
}

func validNumber(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) <= 1e9
}

// clampTS 把客户端时间夹到可接受区间：未来最多 5 分钟，过去最多 5 年。
// 这样 LWW 不会因为一台设备时钟错乱而让数据永远“最新”。
func clampTS(now, ts int64) int64 {
	if ts <= 0 {
		return now
	}
	if ts > now+5*60*1000 {
		return now
	}
	if ts < now-5*365*24*3600*1000 {
		return now - 5*365*24*3600*1000
	}
	return ts
}

func nullableJSON(raw []byte) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "{}"
	}
	return string(raw)
}

func (s *Store) insertChange(tx *sql.Tx, userID, entity, entityID string, now int64) (int64, error) {
	res, err := tx.Exec(
		`INSERT INTO changes(user_id, entity, entity_id, created_at) VALUES (?, ?, ?, ?)`,
		userID, entity, entityID, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func chunkStrings(ids []string, size int) [][]string {
	var out [][]string
	for i := 0; i < len(ids); i += size {
		end := i + size
		if end > len(ids) {
			end = len(ids)
		}
		out = append(out, ids[i:end])
	}
	return out
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func inClause(ids []string, size int) (string, []any) {
	ph := placeholders(len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return ph, args
}

func fmtConflict(what string) error { return fmt.Errorf("%w: %s", ErrConflict, what) }
