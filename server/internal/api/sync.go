package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"taphabit/internal/model"
	"taphabit/internal/security"
	"taphabit/internal/store"
)

type pushReq struct {
	Ops []model.Op `json:"ops"`
}

type pushResp struct {
	Results    []model.OpResult `json:"results"`
	ServerTime int64            `json:"serverTime"`
}

func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	body, err := readBody(w, r, s.cfg.MaxBodyBytes)
	if err != nil {
		return
	}
	var req pushReq
	if err := strictJSON(body, &req); err != nil {
		badReq(w, "同步数据格式错误")
		return
	}
	if len(req.Ops) > 500 {
		badReq(w, "单次同步条目过多")
		return
	}

	now := time.Now().UnixMilli()
	results, err := s.st.ApplyOps(r.Context(), user.ID, req.Ops, now)
	if err != nil {
		s.writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pushResp{Results: results, ServerTime: now})
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	body, err := readBody(w, r, s.cfg.MaxImportBytes)
	if err != nil {
		return
	}
	var req pushReq
	if err := strictJSON(body, &req); err != nil {
		badReq(w, "导入数据格式错误")
		return
	}
	if len(req.Ops) == 0 {
		badReq(w, "导入内容为空")
		return
	}
	if len(req.Ops) > 5000 {
		s.alerter.Alert(security.AlertImportAbuse, "user="+user.ID+" ops="+strconv.Itoa(len(req.Ops)))
		badReq(w, "单次导入条目过多，请分批")
		return
	}

	now := time.Now().UnixMilli()
	results, err := s.st.Import(r.Context(), user.ID, req.Ops, now)
	if err != nil {
		s.writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pushResp{Results: results, ServerTime: now})
}

func (s *Server) handlePull(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r)
	q := r.URL.Query()

	var since int64
	if v := q.Get("since"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			badReq(w, "since 参数非法")
			return
		}
		since = n
	}
	limit := 500
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 2000 {
			badReq(w, "limit 参数非法")
			return
		}
		limit = n
	}

	pull, err := s.st.Pull(r.Context(), user.ID, since, limit, time.Now().UnixMilli())
	if err != nil {
		s.writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pull)
}

func (s *Server) writeStoreErr(w http.ResponseWriter, err error) {
	var oe *store.OpError
	if errors.As(err, &oe) {
		writeErr(w, http.StatusBadRequest, oe.Code, oe.Message)
		return
	}
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "CONFLICT", "数据冲突，无法执行该操作")
		return
	}
	s.log.Error("store error", "err", err)
	writeErr(w, http.StatusInternalServerError, "INTERNAL", "服务器内部错误")
}
