package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"taphabit/internal/auth"
	"taphabit/internal/security"
	"taphabit/internal/store"
)

var devDeviceRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// secure 是所有业务接口的守门人：Bearer → 签名校验 → 防重放 → 每用户限流。
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" || len(token) < 40 || len(token) > 64 {
			unauthorized(w)
			return
		}

		now := time.Now().UnixMilli()
		tokenHash := auth.TokenHash(token)
		user, sess, err := s.st.SessionUser(r.Context(), tokenHash, now)
		if err != nil {
			// 过期 / 伪造 / 已登出，一律不区分，避免给攻击者反馈。
			unauthorized(w)
			return
		}

		limit := s.cfg.MaxBodyBytes
		if r.URL.Path == "/v1/sync/import" {
			limit = s.cfg.MaxImportBytes
		}
		body, err := readBody(w, r, limit)
		if err != nil {
			return
		}

		tsStr := r.Header.Get("X-Ts")
		nonce := r.Header.Get("X-Nonce")
		sign := r.Header.Get("X-Sign")

		ts, err := strconv.ParseInt(tsStr, 10, 64)
		if err != nil {
			badReq(w, "缺少或非法的时间戳")
			return
		}
		skew := s.cfg.MaxClockSkew.Milliseconds()
		delta := now - ts*1000
		if delta < 0 {
			delta = -delta
		}
		if delta > skew {
			s.alerter.Alert(security.AlertSignatureBad,
				"reason=clock_skew user="+user.ID+" ip="+security.ClientIP(r, s.cfg.TrustedProxies))
			unauthorized(w)
			return
		}
		if !security.ValidateNonceShape(nonce) {
			badReq(w, "缺少或非法的 nonce")
			return
		}
		if len(sign) != 64 {
			badReq(w, "缺少或非法的签名")
			return
		}

		want := auth.SignHex(token, r.Method, r.URL.RequestURI(), tsStr, nonce, body)
		if !auth.ConstantTimeEqual(want, strings.ToLower(sign)) {
			s.alerter.Alert(security.AlertSignatureBad,
				"reason=bad_sign user="+user.ID+" ip="+security.ClientIP(r, s.cfg.TrustedProxies))
			unauthorized(w)
			return
		}

		// 签名有效之后才登记 nonce：未通过签名的请求不能污染缓存。
		if !s.nonces.CheckAndMark(user.ID+":"+nonce) {
			s.alerter.Alert(security.AlertNonceReplay,
				"user="+user.ID+" ip="+security.ClientIP(r, s.cfg.TrustedProxies))
			unauthorized(w)
			return
		}

		if !s.userLimiter.Allow(user.ID) {
			s.alerter.Alert(security.AlertRateLimited, "limit=user user="+user.ID)
			tooMany(w)
			return
		}

		// 滑动续期，但最多每小时写一次，避免每个请求都产生写事务。
		if now-sess.LastUsedAt > 3600_000 {
			exp := now + s.cfg.SessionTTL.Milliseconds()
			_ = s.st.TouchSession(r.Context(), sess.ID, now, exp)
		}

		ctx := withValue(r.Context(), ctxUser, user)
		ctx = withValue(ctx, ctxSession, sess)
		ctx = withValue(ctx, ctxToken, token)
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ---------- 登录 ----------

type loginReq struct {
	Code     string `json:"code"`
	DeviceID string `json:"deviceId"`
}

type loginUser struct {
	ID         string `json:"id"`
	FirstLogin bool   `json:"firstLogin"`
}

type loginResp struct {
	Token     string    `json:"token"`
	ExpiresAt int64     `json:"expiresAt"`
	User      loginUser `json:"user"`
	ServerTime int64    `json:"serverTime"`
}

func (s *Server) handleWeChatLogin(w http.ResponseWriter, r *http.Request) {
	if !s.authRateLimit(w, r) {
		return
	}
	body, err := readBody(w, r, s.cfg.MaxBodyBytes)
	if err != nil {
		return
	}
	var req loginReq
	if err := strictJSON(body, &req); err != nil {
		badReq(w, "请求格式错误")
		return
	}
	if req.Code == "" || len(req.Code) > 128 || strings.ContainsAny(req.Code, "\r\n") {
		badReq(w, "登录凭证非法")
		return
	}
	if s.wx == nil {
		writeErr(w, http.StatusServiceUnavailable, "WECHAT_NOT_CONFIGURED", "服务端尚未配置微信登录")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	openid, unionid, err := s.wx.Code2Session(ctx, req.Code)
	if err != nil {
		// 不把微信错误原文返回给客户端。
		s.alerter.Alert(security.AlertAuthFailed,
			"type=wechat ip="+security.ClientIP(r, s.cfg.TrustedProxies)+" err="+err.Error())
		writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "微信登录失败")
		return
	}
	s.issueSession(w, r, openid, unionid)
}

func (s *Server) handleDevLogin(w http.ResponseWriter, r *http.Request) {
	// 未开启时表现成“路由不存在”，不泄露存在性。
	if !s.cfg.DevLogin {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "not found")
		return
	}
	if !s.authRateLimit(w, r) {
		return
	}
	// 第二道门禁：即使知道接口，也必须持有服务器上的 DEV_KEY。
	got := r.Header.Get("X-Dev-Key")
	if len(got) != len(s.cfg.DevKey) ||
		subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.DevKey)) != 1 {
		s.alerter.Alert(security.AlertAuthFailed,
			"type=dev_key ip="+security.ClientIP(r, s.cfg.TrustedProxies))
		unauthorized(w)
		return
	}

	body, err := readBody(w, r, s.cfg.MaxBodyBytes)
	if err != nil {
		return
	}
	var req loginReq
	if err := strictJSON(body, &req); err != nil || !devDeviceRe.MatchString(req.DeviceID) {
		badReq(w, "dev 登录参数非法")
		return
	}
	sum := sha256.Sum256([]byte("taphabit-dev:" + req.DeviceID))
	openid := "dev_" + hex.EncodeToString(sum[:16])
	s.log.Warn("DEV LOGIN USED — 仅限开发环境", "ip", security.ClientIP(r, s.cfg.TrustedProxies))
	s.issueSession(w, r, openid, "")
}

func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, openid, unionid string) {
	now := time.Now().UnixMilli()
	user, created, err := s.st.EnsureUser(r.Context(), openid, unionid, now)
	if err != nil {
		s.log.Error("ensure user failed", "err", err)
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "登录失败")
		return
	}

	token, err := auth.NewToken()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "登录失败")
		return
	}
	expires := now + s.cfg.SessionTTL.Milliseconds()
	if err := s.st.CreateSession(r.Context(), user.ID, auth.TokenHash(token), now, expires); err != nil {
		s.log.Error("create session failed", "err", err)
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "登录失败")
		return
	}

	writeJSON(w, http.StatusOK, loginResp{
		Token:     token,
		ExpiresAt: expires,
		User:      loginUser{ID: user.ID, FirstLogin: created},
		ServerTime: now,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	token := tokenFrom(r)
	if token == "" {
		unauthorized(w)
		return
	}
	if err := s.st.DeleteSession(r.Context(), auth.TokenHash(token)); err != nil {
		s.log.Error("logout failed", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------- 账号 ----------

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	stats, err := s.st.Me(r.Context(), user.ID, time.Now().UnixMilli())
	if err != nil {
		s.log.Error("me failed", "err", err)
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "读取失败")
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleClear(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	if err := s.st.ClearData(r.Context(), user.ID, time.Now().UnixMilli()); err != nil {
		s.log.Error("clear data failed", "err", err)
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "清空失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	if err := s.st.DeleteAccount(r.Context(), user.ID); err != nil {
		s.log.Error("delete account failed", "err", err)
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "注销失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------- helpers ----------

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}

func userFrom(r *http.Request) store.User {
	if v, ok := r.Context().Value(ctxUser).(store.User); ok {
		return v
	}
	return store.User{}
}

func tokenFrom(r *http.Request) string {
	if v, ok := r.Context().Value(ctxToken).(string); ok {
		return v
	}
	return ""
}

func unauthorized(w http.ResponseWriter) {
	writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "登录状态无效，请重新登录")
}

func badReq(w http.ResponseWriter, msg string) {
	writeErr(w, http.StatusBadRequest, "BAD_REQUEST", msg)
}

// readBody 读取全量请求体（受上限约束），失败时已写好响应。
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, "TOO_LARGE", "请求内容过大")
		} else {
			badReq(w, "读取请求失败")
		}
		return nil, err
	}
	return body, nil
}

func strictJSON(body []byte, dst any) error {
	if len(body) == 0 {
		return errors.New("empty body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}
