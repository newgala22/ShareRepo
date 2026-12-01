package web

import (
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"sharerepo/internal/auth"
	"sharerepo/internal/store"
)

type settingsData struct {
	pageData
	BaseURL  string
	Tokens   []store.PushToken
	NewToken string
}

func (s *Server) settingsTokens(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	s.renderSettings(w, r, cu, http.StatusOK, "")
}

// createPushToken 生成新的推送令牌，明文只在此次响应中展示，数据库仅保存哈希。
func (s *Server) createPushToken(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		name = "default"
	}
	if len([]rune(name)) > 40 {
		s.renderSettings(w, r, cu, http.StatusBadRequest, "", "令牌名称不能超过 40 个字符")
		return
	}

	raw, hash, err := newPushToken()
	if err != nil {
		slog.Error("generate push token", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if _, err := s.st.CreatePushToken(r.Context(), cu.User.ID, name, hash); err != nil {
		slog.Error("store push token", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	s.renderSettings(w, r, cu, http.StatusOK, raw)
}

func (s *Server) revokePushToken(w http.ResponseWriter, r *http.Request) {
	cu := s.requireUser(w, r)
	if cu == nil {
		return
	}
	if !s.checkCSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid token id", http.StatusBadRequest)
		return
	}
	if _, err := s.st.DeletePushToken(r.Context(), cu.User.ID, id); err != nil {
		slog.Error("delete push token", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings/tokens", http.StatusSeeOther)
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, cu *currentUser, status int, newToken string, errMsg ...string) {
	tokens, err := s.st.ListPushTokens(r.Context(), cu.User.ID)
	if err != nil {
		slog.Error("list push tokens", "err", err)
	}
	d := settingsData{
		pageData: s.newPage(r, "推送令牌"),
		BaseURL:  s.cfg.BaseURL,
		Tokens:   tokens,
		NewToken: newToken,
	}
	if len(errMsg) > 0 {
		d.Err = errMsg[0]
	}
	s.rn.render(w, status, "settings", d)
}

// newPushToken 生成 srp_ 前缀的随机推送令牌，并返回明文与哈希。
func newPushToken() (raw, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	raw = "srp_" + base64.RawURLEncoding.EncodeToString(buf)
	return raw, auth.HashToken(raw), nil
}
