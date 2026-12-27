// Web 登录鉴权：账号密码校验、会话 Cookie 与登录账号修改。
package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/config"
	"golang.org/x/crypto/bcrypt"
)

const (
	sessionCookieName = "ms_session"
	sessionTTL        = 30 * 24 * time.Hour

	defaultAuthUsername = "admin"
	defaultAuthPassword = "admin123"
)

// authSessions 内存会话表：登录令牌 -> 过期时间。重启服务后需重新登录。
type authSessions struct {
	mu    sync.Mutex
	items map[string]time.Time
}

func newAuthSessions() *authSessions {
	return &authSessions{items: map[string]time.Time{}}
}

func (a *authSessions) add(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for t, exp := range a.items {
		if exp.Before(now) {
			delete(a.items, t)
		}
	}
	a.items[token] = now.Add(sessionTTL)
}

func (a *authSessions) valid(token string) bool {
	if token == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.items[token]
	if !ok {
		return false
	}
	if exp.Before(time.Now()) {
		delete(a.items, token)
		return false
	}
	return true
}

func (a *authSessions) remove(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.items, token)
}

func (a *authSessions) clear() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.items = map[string]time.Time{}
}

func randomSessionToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))
	}
	return hex.EncodeToString(buf)
}

func (s *Server) sessionToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil {
		return c.Value
	}
	return ""
}

// authenticated 判断请求是否已通过登录：会话 Cookie 有效，或携带旧版访问令牌。
func (s *Server) authenticated(r *http.Request) bool {
	if s.authToken != "" {
		token := r.Header.Get("X-Auth-Token")
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.authToken)) == 1 {
			return true
		}
	}
	return s.sessions.valid(s.sessionToken(r))
}

// checkLoginCredentials 校验账号密码；未设置过密码时使用默认 admin/admin123。
func (s *Server) checkLoginCredentials(username, password string) bool {
	auth := s.cfg.Get().Auth
	wantUser := authUsername(auth)
	if subtle.ConstantTimeCompare([]byte(username), []byte(wantUser)) != 1 {
		return false
	}
	if strings.TrimSpace(auth.PasswordHash) == "" {
		return subtle.ConstantTimeCompare([]byte(password), []byte(defaultAuthPassword)) == 1
	}
	return bcrypt.CompareHashAndPassword([]byte(auth.PasswordHash), []byte(password)) == nil
}

func setSessionCookie(w http.ResponseWriter, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !s.checkLoginCredentials(strings.TrimSpace(body.Username), body.Password) {
		writeErr(w, 401, "账号或密码错误")
		return
	}
	token := randomSessionToken()
	s.sessions.add(token)
	setSessionCookie(w, token, sessionTTL)
	writeJSON(w, 200, map[string]any{"ok": true, "username": authUsername(s.cfg.Get().Auth)})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	s.sessions.remove(s.sessionToken(r))
	setSessionCookie(w, "", -1)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, 405, "method not allowed")
		return
	}
	auth := s.cfg.Get().Auth
	username := strings.TrimSpace(auth.Username)
	if username == "" {
		username = defaultAuthUsername
	}
	writeJSON(w, 200, map[string]any{
		"logged_in": s.authenticated(r),
		"username":  username,
		"changed":   strings.TrimSpace(auth.PasswordHash) != "",
	})
}

func authUsername(current config.AuthConfig) string {
	if n := strings.TrimSpace(current.Username); n != "" {
		return n
	}
	return defaultAuthUsername
}

// handleAuthAccount 修改登录账号与密码（需验证当前密码）。
func (s *Server) handleAuthAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		CurrentPassword string `json:"current_password"`
		Username        string `json:"username"`
		Password        string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	current := s.cfg.Get().Auth
	if !s.checkLoginCredentials(authUsername(current), body.CurrentPassword) {
		writeErr(w, 401, "当前密码错误")
		return
	}
	newUser := strings.TrimSpace(body.Username)
	if newUser == "" {
		newUser = authUsername(current)
	}
	if len([]rune(newUser)) > 64 {
		writeErr(w, 400, "账号名称不能超过 64 个字符")
		return
	}
	newHash := current.PasswordHash
	changed := false
	if pw := body.Password; pw != "" && pw != maskedSecret {
		if len([]rune(pw)) < 6 {
			writeErr(w, 400, "新密码至少需要 6 个字符")
			return
		}
		if len([]rune(pw)) > 128 {
			writeErr(w, 400, "新密码不能超过 128 个字符")
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			writeErr(w, 500, "生成密码哈希失败: "+err.Error())
			return
		}
		newHash = string(hash)
		changed = true
	}
	if err := s.cfg.Update(func(c *config.Config) {
		c.Auth.Username = newUser
		c.Auth.PasswordHash = newHash
	}); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if changed {
		// 密码已变更：踢掉全部旧会话，仅保留当前设备。
		token := s.sessionToken(r)
		s.sessions.clear()
		if token != "" {
			s.sessions.add(token)
		}
		s.engine.AddSystemLog("info", "登录密码已修改，其他设备需重新登录")
	}
	if newUser != authUsername(current) {
		s.engine.AddSystemLog("info", "登录账号已修改为「"+newUser+"」")
	}
	writeJSON(w, 200, map[string]any{"ok": true, "username": newUser})
}
