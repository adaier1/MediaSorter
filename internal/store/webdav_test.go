package store

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebDAVRetryTransportRetriesRateLimitAndGatewayErrors(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		switch n {
		case 1, 2:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		case 3:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		}
	}))
	defer srv.Close()

	client := &http.Client{Transport: &webdavRetryTransport{base: http.DefaultTransport, maxRetries: 3, baseDelay: time.Millisecond}}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET after retries: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Errorf("response = %d %q, want 200 ok", resp.StatusCode, body)
	}
	if got := atomic.LoadInt32(&calls); got != 4 {
		t.Errorf("calls = %d, want 4 (429, 429, 503, 200)", got)
	}
}

func TestWebDAVRetryTransportNeverRetriesAuthOrUnsafePost(t *testing.T) {
	var authCalls int32
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&authCalls, 1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer authSrv.Close()
	client := &http.Client{Transport: &webdavRetryTransport{base: http.DefaultTransport, maxRetries: 3, baseDelay: time.Millisecond}}
	resp, err := client.Get(authSrv.URL)
	if err != nil {
		t.Fatalf("GET 401: %v", err)
	}
	resp.Body.Close()
	if authCalls != 1 {
		t.Errorf("401 calls = %d, want 1 (must not retry bad credentials)", authCalls)
	}

	var postCalls int32
	postSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&postCalls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer postSrv.Close()
	resp, err = client.Post(postSrv.URL, "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("POST 503: %v", err)
	}
	resp.Body.Close()
	if postCalls != 1 {
		t.Errorf("POST 503 calls = %d, want 1 (unsafe method must not be replayed)", postCalls)
	}
}

func TestNewWebDAVMissingPasswordGetsFriendlyAuthError(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("WWW-Authenticate", `Basic realm="openlist"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := NewWebDAV("dav", "网盘", srv.URL, "adaier", "", "/")
	if err == nil {
		t.Fatal("NewWebDAV with missing password = nil error, want 401 hint")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "未配置密码") {
		t.Errorf("error = %q, want friendly 401 missing-password hint", err)
	}
	// gowebdav 会先发一次无认证探测请求，再带凭据请求；两次 401 后不得继续退避重试。
	if calls > 2 {
		t.Errorf("401 attempts = %d, want at most 2 (auto-auth probe + credentialed attempt, no retry loop)", calls)
	}
}

func TestNewWebDAVWithTokenUsesBearerPreemptively(t *testing.T) {
	var calls, unauthorized int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if r.Header.Get("Authorization") != "Bearer test-api-token" {
			atomic.AddInt32(&unauthorized, 1)
			w.Header().Set("WWW-Authenticate", `Basic realm="openlist"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodOptions:
			w.Header().Set("DAV", "1")
			w.WriteHeader(http.StatusOK)
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<D:multistatus xmlns:D="DAV:"><D:response><D:href>/dav/</D:href><D:propstat><D:prop>
<D:displayname>dav</D:displayname><D:resourcetype><D:collection/></D:resourcetype>
<D:getlastmodified>Wed, 23 Dec 2026 12:00:00 GMT</D:getlastmodified>
</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	b, err := NewWebDAVWithToken("dav", "aliyun", srv.URL, "", "", "test-api-token", "/")
	if err != nil {
		t.Fatalf("NewWebDAVWithToken: %v", err)
	}
	if err := b.Ping(context.Background()); err != nil {
		t.Fatalf("token Ping: %v", err)
	}
	if unauthorized != 0 {
		t.Errorf("token auth got %d unauthorized requests, want 0 (Bearer must be preemptive)", unauthorized)
	}
	if calls < 2 {
		t.Errorf("calls = %d, want OPTIONS + PROPFIND at least", calls)
	}
}

func TestNormalizeWebDAVURL(t *testing.T) {
	cases := map[string]string{
		"http://host:5244":        "http://host:5244/dav",
		"http://host:5244/":       "http://host:5244/dav",
		"http://host:5244/dav/":   "http://host:5244/dav",
		"http://host:5244/custom": "http://host:5244/custom",
		"host:5244":               "http://host:5244/dav",
	}
	for in, want := range cases {
		if got := normalizeWebDAVURL(in); got != want {
			t.Errorf("normalizeWebDAVURL(%q) = %q, want %q", in, got, want)
		}
	}
}
