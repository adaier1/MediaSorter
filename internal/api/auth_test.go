package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func doRaw(t *testing.T, h http.Handler, method, path string, body any, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(raw))
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestLoginSessionAndAccountUpdate(t *testing.T) {
	env := newAPITestEnv(t, nil, nil)
	h := env.srv.Handler()

	// 未登录访问受保护 API → 401
	if rec := doRaw(t, h, http.MethodGet, "/api/status", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/status without session = %d, want 401", rec.Code)
	}

	// 状态接口免鉴权，默认账号 admin
	rec := doRaw(t, h, http.MethodGet, "/api/auth/status", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/status = %d", rec.Code)
	}
	var status map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &status)
	if status["logged_in"] != false || status["username"] != "admin" || status["changed"] != false {
		t.Fatalf("auth status = %v, want logged_in=false username=admin changed=false", status)
	}

	// 错误密码登录失败
	if rec := doRaw(t, h, http.MethodPost, "/api/login", map[string]any{"username": "admin", "password": "wrong"}, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("login with wrong password = %d, want 401", rec.Code)
	}

	// 默认 admin/admin123 登录成功并下发会话 Cookie
	rec = doRaw(t, h, http.MethodPost, "/api/login", map[string]any{"username": "admin", "password": "admin123"}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d body=%s", rec.Code, rec.Body.String())
	}
	var sessionCookie string
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c.Value
		}
	}
	if sessionCookie == "" {
		t.Fatal("login did not set session cookie")
	}
	if rec := doRaw(t, h, http.MethodGet, "/api/status", nil, sessionCookie); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/status with session = %d, want 200", rec.Code)
	}

	// 修改密码需当前密码正确
	if rec := doRaw(t, h, http.MethodPut, "/api/auth/account", map[string]any{
		"current_password": "bad", "password": "newpass6",
	}, sessionCookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("account update with wrong current password = %d, want 401", rec.Code)
	}
	// 新密码过短被拒
	if rec := doRaw(t, h, http.MethodPut, "/api/auth/account", map[string]any{
		"current_password": "admin123", "password": "abc",
	}, sessionCookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("short new password = %d, want 400", rec.Code)
	}

	// 改成 root / newpass6 成功；旧默认密码失效，其他会话被踢出
	rec = doRaw(t, h, http.MethodPut, "/api/auth/account", map[string]any{
		"current_password": "admin123", "username": "root", "password": "newpass6",
	}, sessionCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("account update = %d body=%s", rec.Code, rec.Body.String())
	}
	if env.cfgStore.Get().Auth.Username != "root" || !strings.HasPrefix(env.cfgStore.Get().Auth.PasswordHash, "$2") {
		t.Fatalf("stored auth = %+v, want root + bcrypt hash", env.cfgStore.Get().Auth)
	}
	if rec := doRaw(t, h, http.MethodPost, "/api/login", map[string]any{"username": "admin", "password": "admin123"}, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old default login after change = %d, want 401", rec.Code)
	}
	if rec := doRaw(t, h, http.MethodPost, "/api/login", map[string]any{"username": "root", "password": "newpass6"}, ""); rec.Code != http.StatusOK {
		t.Fatalf("new login = %d, want 200", rec.Code)
	}
	// 当前设备会话保留，其他设备（testSessionToken）已被踢出
	if rec := doRaw(t, h, http.MethodGet, "/api/status", nil, sessionCookie); rec.Code != http.StatusOK {
		t.Fatalf("current session after password change = %d, want 200", rec.Code)
	}
	if rec := doRaw(t, h, http.MethodGet, "/api/status", nil, testSessionToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("other session after password change = %d, want 401", rec.Code)
	}

	// 登出后会话失效
	rec = doRaw(t, h, http.MethodPost, "/api/logout", nil, sessionCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout = %d", rec.Code)
	}
	if rec := doRaw(t, h, http.MethodGet, "/api/status", nil, sessionCookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("after logout = %d, want 401", rec.Code)
	}
}
