package store

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// webdavRetryTransport 为 WebDAV 请求增加退避重试：
// 服务端限流(429)、临时网关错误(502/503/504)或读请求的网络瞬断时自动重试。
// 仅对可安全重放的幂等请求重试；401/403 永不重试，避免错误密码触发更长时间的封禁。
type webdavRetryTransport struct {
	base       http.RoundTripper
	maxRetries int
	baseDelay  time.Duration
}

func newWebDAVTransport() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		base = &http.Transport{}
	}
	tr := base.Clone()
	tr.MaxIdleConns = 32
	tr.MaxIdleConnsPerHost = 8
	tr.IdleConnTimeout = 90 * time.Second
	return &webdavRetryTransport{base: tr, maxRetries: 4, baseDelay: 400 * time.Millisecond}
}

func webdavIdempotentRead(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions, "PROPFIND":
		return true
	}
	return false
}

func (t *webdavRetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	attempts := t.maxRetries + 1
	if attempts < 1 {
		attempts = 1
	}
	var lastResp *http.Response
	var lastErr error

	for attempt := 0; attempt < attempts; attempt++ {
		clone := req.Clone(req.Context())
		if attempt > 0 && req.Body != nil {
			if req.GetBody == nil {
				break
			}
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			clone.Body = body
		}

		resp, err := t.base.RoundTrip(clone)
		lastResp, lastErr = resp, err
		retryable := false
		if err == nil && resp != nil {
			status := resp.StatusCode
			switch {
			case status == http.StatusTooManyRequests:
				retryable = req.Body == nil || req.GetBody != nil
			case webdavIdempotentRead(req.Method):
				retryable = status == http.StatusRequestTimeout || status == http.StatusInternalServerError ||
					status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
			}
			if !retryable {
				return resp, nil
			}
		} else {
			retryable = webdavIdempotentRead(req.Method) && req.Context().Err() == nil
			if !retryable {
				return resp, err
			}
		}
		if attempt == attempts-1 {
			break
		}
		if req.Context().Err() != nil {
			if resp != nil && resp.Body != nil {
				resp.Body.Close()
			}
			return nil, req.Context().Err()
		}
		delay := t.retryDelay(resp, attempt)
		if resp != nil && resp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}
		if !sleepWithContext(req.Context(), delay) {
			return nil, req.Context().Err()
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return lastResp, nil
}

func (t *webdavRetryTransport) retryDelay(resp *http.Response, attempt int) time.Duration {
	delay := t.baseDelay << attempt
	if delay <= 0 {
		delay = 100 * time.Millisecond
	}
	if delay > 5*time.Second {
		delay = 5 * time.Second
	}
	if resp != nil {
		if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
			if seconds, err := strconv.Atoi(v); err == nil && seconds > 0 {
				d := time.Duration(seconds) * time.Second
				if d > 5*time.Second {
					d = 5 * time.Second
				}
				return d
			}
		}
	}
	return delay
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
