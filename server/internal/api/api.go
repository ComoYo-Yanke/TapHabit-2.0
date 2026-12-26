// Package api 组装 HTTP 路由与中间件。
//
// 安全层次（从外到内）：
//  1. 连接 / 超时（main.go 的 http.Server）
//  2. 并发上限：满了立刻 503，不让压测把 goroutine 打爆
//  3. 请求 ID + 结构化访问日志
//  4. 安全响应头
//  5. 每 IP 限流
//  6. 鉴权 + 每用户限流 + 防重放签名（仅业务接口）
//  7. 请求体上限 + 严格 JSON 解码 + 字段校验（store 层）
package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"taphabit/internal/auth"
	"taphabit/internal/config"
	"taphabit/internal/security"
	"taphabit/internal/store"
)

type Server struct {
	cfg     *config.Config
	st      *store.Store
	wx      *auth.WeChat
	log     *slog.Logger
	alerter *security.Alerter

	ipLimiter   *security.Limiter
	userLimiter *security.Limiter
	authLimiter *security.Limiter
	nonces      *security.NonceCache
	sem         chan struct{}

	start time.Time
}

func New(cfg *config.Config, st *store.Store, log *slog.Logger, alerter *security.Alerter) *Server {
	return &Server{
		cfg:     cfg,
		st:      st,
		wx:      auth.NewWeChat(cfg.WXAppID, cfg.WXSecret),
		log:     log,
		alerter: alerter,
		ipLimiter:   security.NewLimiter(cfg.IPRate, cfg.IPBurst, 50000),
		userLimiter: security.NewLimiter(cfg.UserRate, cfg.UserBurst, 100000),
		authLimiter: security.NewLimiter(cfg.AuthRate, cfg.AuthBurst, 50000),
		nonces:      security.NewNonceCache(cfg.MaxClockSkew, 200000),
		sem:         make(chan struct{}, 128),
		start:       time.Now(),
	}
}

// Handler 返回完整的 http.Handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)

	mux.HandleFunc("POST /v1/auth/wechat", s.handleWeChatLogin)
	mux.HandleFunc("POST /v1/auth/dev", s.handleDevLogin)

	// 以下全部要求 Bearer + 请求签名。
	mux.Handle("POST /v1/auth/logout", s.secure(http.HandlerFunc(s.handleLogout)))
	mux.Handle("GET /v1/me", s.secure(http.HandlerFunc(s.handleMe)))
	mux.Handle("POST /v1/sync/push", s.secure(http.HandlerFunc(s.handlePush)))
	mux.Handle("GET /v1/sync/pull", s.secure(http.HandlerFunc(s.handlePull)))
	mux.Handle("POST /v1/sync/import", s.secure(http.HandlerFunc(s.handleImport)))
	mux.Handle("POST /v1/account/clear", s.secure(http.HandlerFunc(s.handleClear)))
	mux.Handle("DELETE /v1/account", s.secure(http.HandlerFunc(s.handleDeleteAccount)))

	var h http.Handler = mux
	h = s.withAccessLog(h)
	h = s.withIPLimit(h)
	h = s.withSecurityHeaders(h)
	h = s.withRequestID(h)
	h = s.withRecover(h)
	h = s.withConcurrency(h)
	return h
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"uptimeSec": int64(time.Since(s.start).Seconds()),
	})
}

type ctxKey int

const (
	ctxUser ctxKey = iota
	ctxSession
	ctxToken
	ctxRawBody
	ctxRequestID
)

func withValue[T any](ctx context.Context, key ctxKey, v T) context.Context {
	return context.WithValue(ctx, key, v)
}
