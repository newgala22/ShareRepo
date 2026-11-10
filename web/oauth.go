package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"sharerepo/internal/auth"
	"sharerepo/internal/store"
)

const oauthStateCookie = "oh_oauth_state"

// Overridable for tests; production values point at GitHub.
var (
	githubAuthorizeURL = "https://github.com/login/oauth/authorize"
	githubTokenURL     = "https://github.com/login/oauth/access_token"
	githubAPIBase      = "https://api.github.com"
	githubHTTPClient   = &http.Client{Timeout: 10 * time.Second}
)

type githubTokenResponse struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	Scope            string `json:"scope"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

type githubUser struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	AvatarURL string `json:"avatar_url"`
}

type githubEmail struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

// githubStart 生成 state 写入 Cookie，并把用户重定向到 GitHub 授权页。
func (s *Server) githubStart(w http.ResponseWriter, r *http.Request) {
	if !s.githubConfigured() {
		s.oauthError(w, r, http.StatusNotImplemented,
			"GitHub 登录尚未配置：请设置 SHAREREPO_GITHUB_CLIENT_ID 和 SHAREREPO_GITHUB_CLIENT_SECRET")
		return
	}

	state, err := oauthRandomState()
	if err != nil {
		slog.Error("generate oauth state", "err", err)
		s.oauthError(w, r, http.StatusInternalServerError, "无法发起 GitHub 登录")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookie,
		Value:    state,
		Path:     "/auth/github",
		HttpOnly: true,
		Secure:   s.cfg.SessionSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})

	query := url.Values{}
	query.Set("client_id", s.cfg.GitHubClientID)
	query.Set("redirect_uri", s.cfg.BaseURL+"/auth/github/callback")
	query.Set("scope", "read:user user:email")
	query.Set("state", state)

	http.Redirect(w, r, githubAuthorizeURL+"?"+query.Encode(), http.StatusSeeOther)
}

// githubCallback 校验 state 后换取 access token，拉取 GitHub 用户信息并登录或创建本地账号。
func (s *Server) githubCallback(w http.ResponseWriter, r *http.Request) {
	if !s.githubConfigured() {
		s.oauthError(w, r, http.StatusNotImplemented,
			"GitHub 登录尚未配置：请设置 SHAREREPO_GITHUB_CLIENT_ID 和 SHAREREPO_GITHUB_CLIENT_SECRET")
		return
	}

	stateCookie, err := r.Cookie(oauthStateCookie)
	clearOAuthState(w)
	if err != nil || subtle.ConstantTimeCompare(
		[]byte(stateCookie.Value), []byte(r.URL.Query().Get("state")),
	) != 1 {
		s.oauthError(w, r, http.StatusBadRequest, "登录状态已失效，请重新发起 GitHub 登录")
		return
	}

	if e := r.URL.Query().Get("error"); e != "" {
		s.oauthError(w, r, http.StatusBadRequest, "你取消了 GitHub 授权，或授权失败")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		s.oauthError(w, r, http.StatusBadRequest, "GitHub 没有返回授权码")
		return
	}

	ctx := r.Context()
	accessToken, err := s.exchangeGithubCode(ctx, code)
	if err != nil {
		slog.Warn("github token exchange", "err", err)
		s.oauthError(w, r, http.StatusBadGateway, "GitHub 登录失败，请重试")
		return
	}

	ghUser, err := s.fetchGithubUser(ctx, accessToken)
	if err != nil {
		slog.Warn("github user", "err", err)
		s.oauthError(w, r, http.StatusBadGateway, "无法读取 GitHub 账号信息")
		return
	}
	email, err := s.fetchGithubEmail(ctx, accessToken)
	if err != nil {
		slog.Warn("github email", "err", err)
		s.oauthError(w, r, http.StatusBadGateway, "无法读取 GitHub 邮箱")
		return
	}
	if email == "" {
		s.oauthError(w, r, http.StatusBadRequest, "GitHub 账号没有可用的已验证邮箱")
		return
	}

	user, err := s.resolveGithubUser(ctx, strconv.FormatInt(ghUser.ID, 10), email, ghUser)
	if err != nil {
		slog.Error("resolve github user", "err", err)
		s.oauthError(w, r, http.StatusInternalServerError, "创建账号失败，请稍后重试")
		return
	}

	if _, err := auth.CreateSession(ctx, s.db, w, user.ID, s.cfg.SessionSecure); err != nil {
		slog.Error("create session", "err", err)
		s.oauthError(w, r, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// resolveGithubUser 按「身份绑定 → 同邮箱账号 → 新建账号」的顺序解析 GitHub 用户。
func (s *Server) resolveGithubUser(ctx context.Context, providerID, email string, gh githubUser) (*store.User, error) {
	identity, err := s.st.IdentityByProvider(ctx, "github", providerID)
	if err == nil {
		return s.st.UserByID(ctx, identity.UserID)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	user, err := s.st.UserByEmail(ctx, email)
	if err == nil {
		if err := s.st.CreateIdentity(ctx, user.ID, "github", providerID); err != nil {
			return nil, err
		}
		return user, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	username, err := s.allocateUsernameBase(ctx, gh.Login)
	if err != nil {
		return nil, err
	}
	display := strings.TrimSpace(gh.Name)
	if display == "" {
		display = gh.Login
	}
	user, err = s.st.CreateOAuthUser(ctx, username, email, display, gh.AvatarURL)
	if err != nil {
		return nil, err
	}
	if err := s.st.CreateIdentity(ctx, user.ID, "github", providerID); err != nil {
		return nil, err
	}
	return user, nil
}

// exchangeGithubCode 用授权码向 GitHub 换取 access token。
func (s *Server) exchangeGithubCode(ctx context.Context, code string) (string, error) {
	form := url.Values{}
	form.Set("client_id", s.cfg.GitHubClientID)
	form.Set("client_secret", s.cfg.GitHubClientSecret)
	form.Set("code", code)
	form.Set("redirect_uri", s.cfg.BaseURL+"/auth/github/callback")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, githubTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "ShareRepo")

	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint status %d", resp.StatusCode)
	}

	var token githubTokenResponse
	if err := json.Unmarshal(body, &token); err != nil {
		return "", err
	}
	if token.Error != "" {
		return "", fmt.Errorf("github error: %s", token.Error)
	}
	if token.AccessToken == "" {
		return "", errors.New("empty access token")
	}
	return token.AccessToken, nil
}

func (s *Server) fetchGithubUser(ctx context.Context, token string) (githubUser, error) {
	var user githubUser
	err := s.githubGet(ctx, token, "/user", &user)
	return user, err
}

// fetchGithubEmail 优先返回主邮箱且已验证的地址，否则回退到任意已验证邮箱。
func (s *Server) fetchGithubEmail(ctx context.Context, token string) (string, error) {
	var emails []githubEmail
	if err := s.githubGet(ctx, token, "/user/emails", &emails); err != nil {
		return "", err
	}

	for _, e := range emails {
		if e.Primary && e.Verified {
			return strings.ToLower(e.Email), nil
		}
	}
	for _, e := range emails {
		if e.Verified {
			return strings.ToLower(e.Email), nil
		}
	}
	return "", nil
}

// githubGet 带用户 token 调用 GitHub API，并把 JSON 响应解码到 out。
func (s *Server) githubGet(ctx context.Context, token, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubAPIBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "ShareRepo")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github api %s status %d", path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (s *Server) githubConfigured() bool {
	return s.cfg.GitHubClientID != "" && s.cfg.GitHubClientSecret != ""
}

func (s *Server) oauthError(w http.ResponseWriter, r *http.Request, status int, message string) {
	s.rn.render(w, status, "login", s.pageWithError(r, "登录", message))
}

func clearOAuthState(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookie,
		Value:    "",
		Path:     "/auth/github",
		HttpOnly: true,
		MaxAge:   -1,
	})
}

func oauthRandomState() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
