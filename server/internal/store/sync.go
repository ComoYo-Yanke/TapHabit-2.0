package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"time"

	"taphabit/internal/model"
)

const (
	maxOpsPerPush   = 500
	maxOpsPerImport = 5000
	maxBlobBytes    = 256 << 10
	idemTTL         = 24 * time.Hour
	pullChunk       = 400
)

var blobKeys = map[string]bool{
	"settings":     true,
	"coins":        true,
	"achievements": true,
	"themePresets": true,
}

type deletePayload struct {
	ID        string `json:"id"`
	UpdatedAt int64  `json:"updatedAt"`
}

// ApplyOps 处理一次普通推送。批量在一个事务里完成；单条校验失败只影响那一条。
func (s *Store) ApplyOps(ctx context.Context, userID string, ops []model.Op, now int64) ([]model.OpResult, error) {
	return s.applyOps(ctx, userID, ops, now, false)
}

// Import 只允许调用一次：用于把 1.x 的本地数据一次性搬上云。
func (s *Store) Import(ctx context.Context, userID string, ops []model.Op, now int64) ([]model.OpResult, error) {
	if len(ops) > maxOpsPerImport {
		return nil, bad("BAD_REQUEST", "单次导入条目过多")
	}
	return s.applyOps(ctx, userID, ops, now, true)
}

func (s *Store) applyOps(ctx context.Context, userID string, ops []model.Op, now int64, importMode bool) ([]model.OpResult, error) {
	limit := maxOpsPerPush
	if importMode {
		limit = maxOpsPerImport
	}
	if len(ops) == 0 {
		return []model.OpResult{}, nil
	}
	if len(ops) > limit {
		return nil, bad("BAD_REQUEST", "单次推送条目过多")
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if importMode {
		var done int
		err := tx.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM imports WHERE user_id = ?`, userID).Scan(&done)
		if err != nil {
			return nil, err
		}
		if done > 0 {
			return nil, fmtConflict("已经导入过")
		}
		// 只有完全空的账号才允许导入，避免覆盖已经在云端的数据。
		var existing int
		err = tx.QueryRowContext(ctx,
			`SELECT (SELECT COUNT(1) FROM habits WHERE user_id = ?)
			      + (SELECT COUNT(1) FROM records WHERE user_id = ?)
			      + (SELECT COUNT(1) FROM tasks WHERE user_id = ?)
			      + (SELECT COUNT(1) FROM user_blobs WHERE user_id = ?)`,
			userID, userID, userID, userID).Scan(&existing)
		if err != nil {
			return nil, err
		}
		if existing > 0 {
			return nil, fmtConflict("云端已有数据，不能重复导入")
		}
	}

	results := make([]model.OpResult, 0, len(ops))
	for _, op := range ops {
		res, err := s.applyOneIdempotent(ctx, tx, userID, op, now)
		if err != nil {
			var oe *OpError
			if errors.As(err, &oe) {
				results = append(results, model.OpResult{
					IdemKey: op.IdemKey,
					OK:      false,
					Code:    oe.Code,
					Message: oe.Message,
				})
				continue
			}
			return nil, err
		}
		results = append(results, res)
	}

	if importMode {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO imports(user_id, done_at) VALUES (?, ?)`, userID, now); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) applyOneIdempotent(ctx context.Context, tx *sql.Tx, userID string, op model.Op, now int64) (model.OpResult, error) {
	if !validID(op.IdemKey) {
		return model.OpResult{}, bad("BAD_REQUEST", "idemKey 非法")
	}

	var cached string
	err := tx.QueryRowContext(ctx,
		`SELECT response_json FROM idempotency
		 WHERE user_id = ? AND key = ? AND expires_at > ?`,
		userID, op.IdemKey, now).Scan(&cached)
	if err == nil {
		var r model.OpResult
		if json.Unmarshal([]byte(cached), &r) == nil {
			return r, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return model.OpResult{}, err
	}

	seq, err := s.applyOne(ctx, tx, userID, op, now)
	if err != nil {
		return model.OpResult{}, err
	}

	res := model.OpResult{IdemKey: op.IdemKey, OK: true, Seq: seq}
	raw, _ := json.Marshal(res)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO idempotency(user_id, key, response_json, expires_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_id, key) DO UPDATE SET response_json = excluded.response_json,
		     expires_at = excluded.expires_at`,
		userID, op.IdemKey, string(raw), now+idemTTL.Milliseconds()); err != nil {
		return model.OpResult{}, err
	}
	return res, nil
}

func (s *Store) applyOne(ctx context.Context, tx *sql.Tx, userID string, op model.Op, now int64) (int64, error) {
	switch op.Type {
	case "habit.upsert":
		return s.upsertHabit(ctx, tx, userID, op.Payload, now)
	case "habit.delete":
		return s.deleteHabit(ctx, tx, userID, op.Payload, now)
	case "record.upsert":
		return s.upsertRecord(ctx, tx, userID, op.Payload, now)
	case "record.delete":
		return s.deleteRecord(ctx, tx, userID, op.Payload, now)
	case "task.upsert":
		return s.upsertTask(ctx, tx, userID, op.Payload, now)
	case "task.delete":
		return s.deleteTask(ctx, tx, userID, op.Payload, now)
	case "blob.put":
		return s.putBlob(ctx, tx, userID, op.Payload, now)
	default:
		return 0, bad("BAD_REQUEST", "未知操作类型")
	}
}

func decodeStrict(raw []byte, dst any) error {
	if len(raw) == 0 {
		return errors.New("empty payload")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// 只允许一个 JSON 值。
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

// ---------- habits ----------

func normalizeHabit(h *model.Habit, now int64) error {
	h.Name = strings.TrimSpace(h.Name)
	if !validID(h.ID) {
		return bad("BAD_REQUEST", "习惯 id 非法")
	}
	if h.Name == "" || runeLen(h.Name) > 64 || hasControl(h.Name) {
		return bad("BAD_REQUEST", "习惯名称非法")
	}
	if !validText(h.Unit, 16) || !validText(h.Icon, 16) {
		return bad("BAD_REQUEST", "单位或图标过长")
	}
	if h.Color != "" && !colorRe.MatchString(h.Color) {
		return bad("BAD_REQUEST", "颜色格式非法")
	}
	if !validNumber(h.Target) || !validNumber(h.Step) {
		return bad("BAD_REQUEST", "数值非法")
	}
	if h.Sort < -1_000_000 || h.Sort > 1_000_000 {
		return bad("BAD_REQUEST", "排序值非法")
	}
	h.UpdatedAt = clampTS(now, h.UpdatedAt)
	h.DeletedAt = 0
	return nil
}

func (s *Store) upsertHabit(ctx context.Context, tx *sql.Tx, userID string, raw []byte, now int64) (int64, error) {
	var h model.Habit
	if err := decodeStrict(raw, &h); err != nil {
		return 0, bad("BAD_REQUEST", "习惯数据格式错误")
	}
	if err := normalizeHabit(&h, now); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO habits(id, user_id, name, unit, icon, color, target, step, enabled, sort, updated_at, deleted_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		 ON CONFLICT(user_id, id) DO UPDATE SET
		   name = excluded.name, unit = excluded.unit, icon = excluded.icon,
		   color = excluded.color, target = excluded.target, step = excluded.step,
		   enabled = excluded.enabled, sort = excluded.sort,
		   updated_at = excluded.updated_at, deleted_at = 0
		 WHERE excluded.updated_at >= habits.updated_at`,
		h.ID, userID, h.Name, h.Unit, h.Icon, h.Color, h.Target, h.Step,
		boolInt(h.Enabled), h.Sort, h.UpdatedAt)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// 旧数据，忽略但不报错 —— 客户端仍可从 outbox 移除。
		return 0, nil
	}
	return s.insertChange(tx, userID, "habit", h.ID, now)
}

func (s *Store) deleteHabit(ctx context.Context, tx *sql.Tx, userID string, raw []byte, now int64) (int64, error) {
	var p deletePayload
	if err := decodeStrict(raw, &p); err != nil || !validID(p.ID) {
		return 0, bad("BAD_REQUEST", "删除参数非法")
	}
	ts := clampTS(now, p.UpdatedAt)
	if ts <= 0 {
		ts = now
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE habits SET deleted_at = ?, updated_at = ?
		 WHERE user_id = ? AND id = ? AND (deleted_at = 0 OR updated_at < ?)`,
		ts, ts, userID, p.ID, ts)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}

	// 级联软删：客户端会依据这些墓碑清掉本地记录。
	var recordIDs []string
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM records WHERE user_id = ? AND habit_id = ? AND deleted_at = 0`,
		userID, p.ID)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		recordIDs = append(recordIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var taskIDs []string
	rows, err = tx.QueryContext(ctx,
		`SELECT id FROM tasks WHERE user_id = ? AND habit_id = ? AND deleted_at = 0`,
		userID, p.ID)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		taskIDs = append(taskIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE records SET deleted_at = ?, updated_at = ?
		 WHERE user_id = ? AND habit_id = ? AND deleted_at = 0`,
		ts, ts, userID, p.ID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE tasks SET deleted_at = ?, updated_at = ?
		 WHERE user_id = ? AND habit_id = ? AND deleted_at = 0`,
		ts, ts, userID, p.ID); err != nil {
		return 0, err
	}

	habSeq, err := s.insertChange(tx, userID, "habit", p.ID, now)
	if err != nil {
		return 0, err
	}
	for _, id := range recordIDs {
		if _, err := s.insertChange(tx, userID, "record", id, now); err != nil {
			return 0, err
		}
	}
	for _, id := range taskIDs {
		if _, err := s.insertChange(tx, userID, "task", id, now); err != nil {
			return 0, err
		}
	}
	return habSeq, nil
}

// ---------- records ----------

func (s *Store) habitExists(ctx context.Context, tx *sql.Tx, userID, habitID string) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM habits WHERE user_id = ? AND id = ? AND deleted_at = 0`,
		userID, habitID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return one == 1, nil
}

func normalizeRecord(r *model.Record, now int64) error {
	if !validID(r.ID) || !validID(r.HabitID) {
		return bad("BAD_REQUEST", "记录 id 非法")
	}
	if !validDate(r.D) {
		return bad("BAD_REQUEST", "日期格式非法")
	}
	if !validNumber(r.V) {
		return bad("BAD_REQUEST", "数值非法")
	}
	if !validText(r.N, 500) {
		return bad("BAD_REQUEST", "备注过长或含控制字符")
	}
	if r.T < 0 || r.T > now+24*3600*1000 {
		return bad("BAD_REQUEST", "时间戳非法")
	}
	r.UpdatedAt = clampTS(now, r.UpdatedAt)
	r.DeletedAt = 0
	return nil
}

func (s *Store) upsertRecord(ctx context.Context, tx *sql.Tx, userID string, raw []byte, now int64) (int64, error) {
	var r model.Record
	if err := decodeStrict(raw, &r); err != nil {
		return 0, bad("BAD_REQUEST", "记录数据格式错误")
	}
	if err := normalizeRecord(&r, now); err != nil {
		return 0, err
	}
	ok, err := s.habitExists(ctx, tx, userID, r.HabitID)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, bad("HABIT_NOT_FOUND", "记录所属习惯不存在")
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO records(id, user_id, habit_id, d, v, n, t, updated_at, deleted_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)
		 ON CONFLICT(user_id, id) DO UPDATE SET
		   habit_id = excluded.habit_id, d = excluded.d, v = excluded.v,
		   n = excluded.n, t = excluded.t, updated_at = excluded.updated_at, deleted_at = 0
		 WHERE excluded.updated_at >= records.updated_at`,
		r.ID, userID, r.HabitID, r.D, r.V, r.N, r.T, r.UpdatedAt)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}
	return s.insertChange(tx, userID, "record", r.ID, now)
}

func (s *Store) deleteRecord(ctx context.Context, tx *sql.Tx, userID string, raw []byte, now int64) (int64, error) {
	var p deletePayload
	if err := decodeStrict(raw, &p); err != nil || !validID(p.ID) {
		return 0, bad("BAD_REQUEST", "删除参数非法")
	}
	ts := clampTS(now, p.UpdatedAt)
	res, err := tx.ExecContext(ctx,
		`UPDATE records SET deleted_at = ?, updated_at = ?
		 WHERE user_id = ? AND id = ? AND (deleted_at = 0 OR updated_at < ?)`,
		ts, ts, userID, p.ID, ts)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}
	return s.insertChange(tx, userID, "record", p.ID, now)
}

// ---------- tasks ----------

func normalizeTask(t *model.Task, now int64) error {
	if !validID(t.ID) || !validID(t.HabitID) {
		return bad("BAD_REQUEST", "任务 id 非法")
	}
	if t.Time != "" && !validClock(t.Time) {
		return bad("BAD_REQUEST", "时间格式非法")
	}
	if len(t.Days) > 7 {
		return bad("BAD_REQUEST", "星期数量非法")
	}
	seen := map[int]bool{}
	for _, d := range t.Days {
		if d < 0 || d > 6 || seen[d] {
			return bad("BAD_REQUEST", "星期取值非法")
		}
		seen[d] = true
	}
	if !validNumber(t.Value) || !validText(t.Note, 500) {
		return bad("BAD_REQUEST", "任务数值或备注非法")
	}
	if t.LastRunD != "" && !validDate(t.LastRunD) {
		return bad("BAD_REQUEST", "上次执行日期非法")
	}
	t.UpdatedAt = clampTS(now, t.UpdatedAt)
	t.DeletedAt = 0
	return nil
}

func (s *Store) upsertTask(ctx context.Context, tx *sql.Tx, userID string, raw []byte, now int64) (int64, error) {
	var t model.Task
	if err := decodeStrict(raw, &t); err != nil {
		return 0, bad("BAD_REQUEST", "任务数据格式错误")
	}
	if err := normalizeTask(&t, now); err != nil {
		return 0, err
	}
	ok, err := s.habitExists(ctx, tx, userID, t.HabitID)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, bad("HABIT_NOT_FOUND", "任务所属习惯不存在")
	}
	days, err := json.Marshal(t.Days)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO tasks(id, user_id, habit_id, enabled, time, days, value, note, last_run_d, updated_at, deleted_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		 ON CONFLICT(user_id, id) DO UPDATE SET
		   habit_id = excluded.habit_id, enabled = excluded.enabled, time = excluded.time,
		   days = excluded.days, value = excluded.value, note = excluded.note,
		   last_run_d = excluded.last_run_d, updated_at = excluded.updated_at, deleted_at = 0
		 WHERE excluded.updated_at >= tasks.updated_at`,
		t.ID, userID, t.HabitID, boolInt(t.Enabled), t.Time, string(days),
		t.Value, t.Note, t.LastRunD, t.UpdatedAt)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}
	return s.insertChange(tx, userID, "task", t.ID, now)
}

func (s *Store) deleteTask(ctx context.Context, tx *sql.Tx, userID string, raw []byte, now int64) (int64, error) {
	var p deletePayload
	if err := decodeStrict(raw, &p); err != nil || !validID(p.ID) {
		return 0, bad("BAD_REQUEST", "删除参数非法")
	}
	ts := clampTS(now, p.UpdatedAt)
	res, err := tx.ExecContext(ctx,
		`UPDATE tasks SET deleted_at = ?, updated_at = ?
		 WHERE user_id = ? AND id = ? AND (deleted_at = 0 OR updated_at < ?)`,
		ts, ts, userID, p.ID, ts)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}
	return s.insertChange(tx, userID, "task", p.ID, now)
}

// ---------- blobs ----------

type blobPayload struct {
	Key       string          `json:"key"`
	JSON      json.RawMessage `json:"json"`
	UpdatedAt int64           `json:"updatedAt"`
}

func (s *Store) putBlob(ctx context.Context, tx *sql.Tx, userID string, raw []byte, now int64) (int64, error) {
	var p blobPayload
	if err := decodeStrict(raw, &p); err != nil {
		return 0, bad("BAD_REQUEST", "配置数据格式错误")
	}
	if !blobKeys[p.Key] {
		return 0, bad("BAD_REQUEST", "未知配置键")
	}
	if len(p.JSON) == 0 || len(p.JSON) > maxBlobBytes || !json.Valid(p.JSON) {
		return 0, bad("BAD_REQUEST", "配置内容非法或过大")
	}
	first := bytes.TrimSpace(p.JSON)
	if len(first) == 0 || (first[0] != '{' && first[0] != '[') {
		return 0, bad("BAD_REQUEST", "配置内容必须是对象或数组")
	}
	ts := clampTS(now, p.UpdatedAt)
	res, err := tx.ExecContext(ctx,
		`INSERT INTO user_blobs(user_id, key, json, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_id, key) DO UPDATE SET json = excluded.json, updated_at = excluded.updated_at
		 WHERE excluded.updated_at >= user_blobs.updated_at`,
		userID, p.Key, string(p.JSON), ts)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}
	return s.insertChange(tx, userID, "blob", p.Key, now)
}

// ---------- pull ----------

func (s *Store) Pull(ctx context.Context, userID string, since int64, limit int, now int64) (*model.Pull, error) {
	if since < 0 {
		since = 0
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}

	u, err := s.UserByID(ctx, userID)
	if err != nil {
		return nil, err
	}

	rows, err := s.DB.QueryContext(ctx,
		`SELECT seq, entity, entity_id FROM changes
		 WHERE user_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
		userID, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	idsByEntity := map[string]map[string]struct{}{
		"habit": {}, "record": {}, "task": {}, "blob": {},
	}
	var next int64 = since
	count := 0
	for rows.Next() {
		var seq int64
		var entity, entityID string
		if err := rows.Scan(&seq, &entity, &entityID); err != nil {
			return nil, err
		}
		next = seq
		count++
		if m, ok := idsByEntity[entity]; ok {
			m[entityID] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := &model.Pull{
		Epoch:      u.Epoch,
		Since:      since,
		NextSince:  next,
		HasMore:    count >= limit,
		ServerTime: now,
		Habits:     []model.Habit{},
		Records:    []model.Record{},
		Tasks:      []model.Task{},
		Blobs:      []model.Blob{},
	}

	if ids := keysOf(idsByEntity["habit"]); len(ids) > 0 {
		if err := s.fetchHabits(ctx, userID, ids, &out.Habits); err != nil {
			return nil, err
		}
	}
	if ids := keysOf(idsByEntity["record"]); len(ids) > 0 {
		if err := s.fetchRecords(ctx, userID, ids, &out.Records); err != nil {
			return nil, err
		}
	}
	if ids := keysOf(idsByEntity["task"]); len(ids) > 0 {
		if err := s.fetchTasks(ctx, userID, ids, &out.Tasks); err != nil {
			return nil, err
		}
	}
	if ids := keysOf(idsByEntity["blob"]); len(ids) > 0 {
		if err := s.fetchBlobs(ctx, userID, ids, &out.Blobs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) fetchHabits(ctx context.Context, userID string, ids []string, dst *[]model.Habit) error {
	for _, chunk := range chunkStrings(ids, pullChunk) {
		ph, args := inClause(chunk, pullChunk)
		q := `SELECT id, name, unit, icon, color, target, step, enabled, sort, updated_at, deleted_at
		      FROM habits WHERE user_id = ? AND id IN (` + ph + `)`
		rows, err := s.DB.QueryContext(ctx, q, append([]any{userID}, args...)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var h model.Habit
			var enabled int
			if err := rows.Scan(&h.ID, &h.Name, &h.Unit, &h.Icon, &h.Color,
				&h.Target, &h.Step, &enabled, &h.Sort, &h.UpdatedAt, &h.DeletedAt); err != nil {
				rows.Close()
				return err
			}
			h.Enabled = enabled == 1
			*dst = append(*dst, h)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) fetchRecords(ctx context.Context, userID string, ids []string, dst *[]model.Record) error {
	for _, chunk := range chunkStrings(ids, pullChunk) {
		ph, args := inClause(chunk, pullChunk)
		q := `SELECT id, habit_id, d, v, n, t, updated_at, deleted_at
		      FROM records WHERE user_id = ? AND id IN (` + ph + `)`
		rows, err := s.DB.QueryContext(ctx, q, append([]any{userID}, args...)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r model.Record
			if err := rows.Scan(&r.ID, &r.HabitID, &r.D, &r.V, &r.N, &r.T,
				&r.UpdatedAt, &r.DeletedAt); err != nil {
				rows.Close()
				return err
			}
			*dst = append(*dst, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) fetchTasks(ctx context.Context, userID string, ids []string, dst *[]model.Task) error {
	for _, chunk := range chunkStrings(ids, pullChunk) {
		ph, args := inClause(chunk, pullChunk)
		q := `SELECT id, habit_id, enabled, time, days, value, note, last_run_d, updated_at, deleted_at
		      FROM tasks WHERE user_id = ? AND id IN (` + ph + `)`
		rows, err := s.DB.QueryContext(ctx, q, append([]any{userID}, args...)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var t model.Task
			var enabled int
			var days string
			if err := rows.Scan(&t.ID, &t.HabitID, &enabled, &t.Time, &days,
				&t.Value, &t.Note, &t.LastRunD, &t.UpdatedAt, &t.DeletedAt); err != nil {
				rows.Close()
				return err
			}
			t.Enabled = enabled == 1
			t.Days = []int{}
			if err := json.Unmarshal([]byte(days), &t.Days); err != nil {
				t.Days = []int{}
			}
			*dst = append(*dst, t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) fetchBlobs(ctx context.Context, userID string, ids []string, dst *[]model.Blob) error {
	for _, chunk := range chunkStrings(ids, pullChunk) {
		ph, args := inClause(chunk, pullChunk)
		q := `SELECT key, json, updated_at FROM user_blobs
		      WHERE user_id = ? AND key IN (` + ph + `)`
		rows, err := s.DB.QueryContext(ctx, q, append([]any{userID}, args...)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var b model.Blob
			var body string
			if err := rows.Scan(&b.Key, &body, &b.UpdatedAt); err != nil {
				rows.Close()
				return err
			}
			b.JSON = json.RawMessage(body)
			*dst = append(*dst, b)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func keysOf(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// PurgeIdempotency 清理过期的幂等记录，由后台任务调用。
func (s *Store) PurgeIdempotency(ctx context.Context, now int64) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM idempotency WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PurgeIdempotencyAndSessions 给运维/Graceful shutdown 用的组合。
func (s *Store) PurgeIdempotencyAndSessions(ctx context.Context, now int64) (int64, int64, error) {
	i, err := s.PurgeIdempotency(ctx, now)
	if err != nil {
		return 0, 0, err
	}
	n, err := s.PurgeExpiredSessions(ctx, now)
	return i, n, err
}
