package store

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/studio-b12/gowebdav"
)

// WebDAVBackend WebDAV 后端。
// 注意：gowebdav 的 API 不带 context，这里通过超时控制兜底。
type WebDAVBackend struct {
	id   string
	name string
	cli  *gowebdav.Client
	root string // 服务器内根路径，如 "/mediastore"
}

// normalizeWebDAVURL 补全 WebDAV 端点路径。
// 大多数 WebDAV 服务（AList、群晖等）端点固定在 /dav；用户往往只填 http://host:port。
// 若 URL 路径为空或仅为 "/"，自动补 /dav；已带具体路径则原样保留。
func normalizeWebDAVURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	p := strings.TrimSuffix(u.Path, "/")
	if p == "" {
		u.Path = "/dav"
		return strings.TrimSuffix(u.String(), "/")
	}
	// path 已经是 /dav 或其他具体路径，保持原样（去掉尾部斜杠）
	u.Path = p
	return u.String()
}

func NewWebDAV(id, name, rawURL, username, password, root string) (*WebDAVBackend, error) {
	return NewWebDAVWithToken(id, name, rawURL, username, password, "", root)
}

// NewWebDAVWithToken 创建 WebDAV 后端。token 非空时使用 OpenList/AList 支持的
// Authorization: Bearer <API令牌> 预认证，不会产生 Basic 登录失败计数。
func NewWebDAVWithToken(id, name, rawURL, username, password, token, root string) (*WebDAVBackend, error) {
	rawURL = normalizeWebDAVURL(rawURL)
	if root == "" {
		root = "/"
	}
	root = CleanPath(root)
	token = strings.TrimSpace(token)
	var cli *gowebdav.Client
	if token != "" {
		cli = gowebdav.NewAuthClient(rawURL, gowebdav.NewPreemptiveAuth(&webdavBearerAuth{token: token}))
	} else {
		cli = gowebdav.NewClient(rawURL, username, password)
	}
	cli.SetHeader("User-Agent", "mediasorter/1.0")
	cli.SetTransport(newWebDAVTransport())
	cli.SetTimeout(60 * time.Second)
	if err := cli.Connect(); err != nil {
		if token != "" && gowebdav.IsErrCode(err, http.StatusUnauthorized) {
			return nil, fmt.Errorf("WebDAV 令牌认证失败 (401)：请检查 OpenList 后台的 API 令牌是否正确或已重置")
		}
		if password == "" && gowebdav.IsErrCode(err, http.StatusUnauthorized) {
			return nil, fmt.Errorf("WebDAV 认证失败 (401)：账号「%s」未配置密码，请在存储卡片右上角「编辑」中重新填写密码后保存", username)
		}
		return nil, webdavError(err)
	}
	return &WebDAVBackend{id: id, name: name, cli: cli, root: "/" + root}, nil
}

// webdavBearerAuth 为每个请求预先附加 Bearer 令牌。
// 使用预认证模式后不会先发送无凭据请求，也不会在 401 时反复尝试 Basic。
type webdavBearerAuth struct {
	token string
}

func (b *webdavBearerAuth) Authorize(_ *http.Client, rq *http.Request, _ string) error {
	rq.Header.Set("Authorization", "Bearer "+b.token)
	return nil
}

func (b *webdavBearerAuth) Verify(_ *http.Client, _ *http.Response, _ string) (bool, error) {
	return false, nil
}

func (b *webdavBearerAuth) Clone() gowebdav.Authenticator {
	return &webdavBearerAuth{token: b.token}
}

func (b *webdavBearerAuth) Close() error { return nil }

func (b *WebDAVBackend) ID() string   { return b.id }
func (b *WebDAVBackend) Name() string { return b.name }
func (b *WebDAVBackend) Type() string { return "webdav" }

func (b *WebDAVBackend) full(p string) string {
	p = CleanPath(p)
	if p == "" {
		return b.root
	}
	return strings.TrimSuffix(b.root, "/") + "/" + p
}

func (b *WebDAVBackend) Ping(_ context.Context) error {
	_, err := b.cli.Stat(b.root)
	return webdavError(err)
}

func (b *WebDAVBackend) List(_ context.Context, dir string) ([]Entry, error) {
	items, err := b.cli.ReadDir(b.full(dir))
	if err != nil {
		return nil, webdavError(err)
	}
	out := make([]Entry, 0, len(items))
	for _, it := range items {
		out = append(out, Entry{
			Name:      it.Name(),
			Path:      Join(dir, it.Name()),
			IsDir:     it.IsDir(),
			Size:      it.Size(),
			ModTime:   it.ModTime(),
			StorageID: b.id,
			ETag:      webdavETag(it),
		})
	}
	return out, nil
}

func (b *WebDAVBackend) Walk(ctx context.Context, dir string, fn func(Entry) error) error {
	items, err := b.cli.ReadDir(b.full(dir))
	if err != nil {
		return webdavError(err)
	}
	for _, it := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sub := Join(dir, it.Name())
		if it.IsDir() {
			if err := b.Walk(ctx, sub, fn); err != nil {
				return err
			}
			continue
		}
		if err := fn(Entry{
			Name:      it.Name(),
			Path:      sub,
			IsDir:     false,
			Size:      it.Size(),
			ModTime:   it.ModTime(),
			StorageID: b.id,
			ETag:      webdavETag(it),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (b *WebDAVBackend) Stat(_ context.Context, p string) (Entry, error) {
	it, err := b.cli.Stat(b.full(p))
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			return Entry{}, ErrNotFound{P: p}
		}
		return Entry{}, webdavError(err)
	}
	return Entry{
		Name:      it.Name(),
		Path:      CleanPath(p),
		IsDir:     it.IsDir(),
		Size:      it.Size(),
		ModTime:   it.ModTime(),
		StorageID: b.id,
		ETag:      webdavETag(it),
	}, nil
}

// webdavETag 从 gowebdav 返回的 os.FileInfo（动态类型为 gowebdav.File）提取 ETag，缺失时返回空串。
func webdavETag(info os.FileInfo) string {
	if e, ok := info.(interface{ ETag() string }); ok {
		return e.ETag()
	}
	return ""
}

func (b *WebDAVBackend) Exists(ctx context.Context, p string) (bool, error) {
	_, err := b.Stat(ctx, p)
	if err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (b *WebDAVBackend) IsDir(ctx context.Context, p string) (bool, error) {
	e, err := b.Stat(ctx, p)
	if err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return e.IsDir, nil
}

func (b *WebDAVBackend) MkdirAll(_ context.Context, dir string) error {
	return webdavError(b.cli.MkdirAll(b.full(dir), 0o755))
}

func (b *WebDAVBackend) Read(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	st, err := b.Stat(ctx, p)
	if err != nil {
		return nil, 0, err
	}
	rc, err := b.cli.ReadStream(b.full(p))
	if err != nil {
		return nil, 0, webdavError(err)
	}
	return rc, st.Size, nil
}

func (b *WebDAVBackend) Write(_ context.Context, p string, r io.Reader, size int64) error {
	if err := b.MkdirAll(context.Background(), parentOf(p)); err != nil {
		return err
	}
	if size > 0 {
		return webdavError(b.cli.WriteStreamWithLength(b.full(p), r, size, 0o644))
	}
	return webdavError(b.cli.WriteStream(b.full(p), r, 0o644))
}

func (b *WebDAVBackend) Rename(_ context.Context, from, to string) error {
	if err := b.MkdirAll(context.Background(), parentOf(to)); err != nil {
		return err
	}
	return webdavError(b.cli.Rename(b.full(from), b.full(to), false))
}

func (b *WebDAVBackend) Remove(_ context.Context, p string) error {
	return webdavError(b.cli.Remove(b.full(p)))
}

func (b *WebDAVBackend) Close() error { return nil }

func parentOf(p string) string {
	p = CleanPath(p)
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return ""
}

// webdavError 把 WebDAV 服务端的 HTTP 状态码转换成用户能看懂的错误说明。
func webdavError(err error) error {
	if err == nil {
		return nil
	}
	if strings.HasPrefix(err.Error(), "WebDAV ") {
		return err
	}
	switch {
	case gowebdav.IsErrCode(err, http.StatusUnauthorized):
		return fmt.Errorf("WebDAV 认证失败 (401)：请检查用户名/密码，或 OpenList API 令牌是否正确")
	case gowebdav.IsErrCode(err, http.StatusForbidden):
		return fmt.Errorf("WebDAV 拒绝访问 (403)：当前账号没有该目录的权限")
	case gowebdav.IsErrCode(err, http.StatusTooManyRequests):
		return fmt.Errorf("WebDAV 服务端限流 (429)：请求过于频繁，已自动重试仍失败，请稍后再试")
	case gowebdav.IsErrCode(err, http.StatusNotFound):
		return fmt.Errorf("WebDAV 路径不存在 (404)：%v", err)
	}
	return err
}
