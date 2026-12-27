package store

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/hirochachacha/go-smb2"
)

// SMBBackend SMB/CIFS 后端（go-smb2，SMB2/3，NTLM）。
// 每次操作建立独立连接，避免长连接状态问题。
type SMBBackend struct {
	id     string
	name   string
	host   string
	share  string
	sub    string // share 内子目录
	domain string
	user   string
	pass   string
}

func NewSMB(id, name, host, share, subDir, domain, user, pass string) *SMBBackend {
	return &SMBBackend{
		id: id, name: name,
		host: host, share: strings.Trim(share, "/\\"),
		sub: strings.Trim(CleanPath(subDir), "/"), domain: domain, user: user, pass: pass,
	}
}

func (b *SMBBackend) ID() string   { return b.id }
func (b *SMBBackend) Name() string { return b.name }
func (b *SMBBackend) Type() string { return "smb" }

// dial 建立到 share 的连接，返回 Share 与释放函数。
func (b *SMBBackend) dial(ctx context.Context) (*smb2.Share, func(), error) {
	d := &net.Dialer{Timeout: 15 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(b.host, "445"))
	if err != nil {
		return nil, nil, fmt.Errorf("连接 %s:445 失败: %w", b.host, err)
	}
	dialer := &smb2.Dialer{
		Initiator: &smb2.NTLMInitiator{
			User:     b.user,
			Password: b.pass,
			Domain:   b.domain,
		},
	}
	sess, err := dialer.DialContext(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("SMB 会话建立失败: %w", err)
	}
	sh, err := sess.Mount(b.share)
	if err != nil {
		_ = sess.Logoff()
		_ = conn.Close()
		return nil, nil, fmt.Errorf("挂载共享 %s 失败: %w", b.share, err)
	}
	closeFn := func() {
		_ = sh.Umount()
		_ = sess.Logoff()
		_ = conn.Close()
	}
	return sh, closeFn, nil
}

// full 将后端内相对路径转换为 share 内路径（反斜杠分隔，SMB 惯例）。
func (b *SMBBackend) full(p string) string {
	// SMB2 协议要求 share 内相对路径，不允许前导反斜杠；界面传入的 "/"、"/目录" 这里统一归一化。
	p = strings.Trim(CleanPath(p), "/")
	segs := []string{}
	if b.sub != "" {
		for _, seg := range strings.Split(strings.Trim(b.sub, "/"), "/") {
			if seg != "" {
				segs = append(segs, seg)
			}
		}
	}
	if p != "" {
		for _, seg := range strings.Split(p, "/") {
			if seg != "" {
				segs = append(segs, seg)
			}
		}
	}
	if len(segs) == 0 {
		return ""
	}
	return strings.Join(segs, "\\")
}

func (b *SMBBackend) Ping(ctx context.Context) error {
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	_, err = sh.Lstat("")
	return err
}

func (b *SMBBackend) List(ctx context.Context, dir string) ([]Entry, error) {
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer closeFn()
	items, err := sh.ReadDir(b.full(dir))
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(items))
	for _, info := range items {
		out = append(out, Entry{
			Name:      info.Name(),
			Path:      Join(dir, info.Name()),
			IsDir:     info.IsDir(),
			Size:      info.Size(),
			ModTime:   info.ModTime(),
			StorageID: b.id,
		})
	}
	return out, nil
}

func (b *SMBBackend) Walk(ctx context.Context, dir string, fn func(Entry) error) error {
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	return b.walkShare(sh, dir, fn)
}

func (b *SMBBackend) walkShare(sh *smb2.Share, dir string, fn func(Entry) error) error {
	items, err := sh.ReadDir(b.full(dir))
	if err != nil {
		return err
	}
	for _, info := range items {
		sub := Join(dir, info.Name())
		if info.IsDir() {
			if err := b.walkShare(sh, sub, fn); err != nil {
				return err
			}
			continue
		}
		if err := fn(Entry{
			Name:      info.Name(),
			Path:      sub,
			IsDir:     false,
			Size:      info.Size(),
			ModTime:   info.ModTime(),
			StorageID: b.id,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (b *SMBBackend) Stat(ctx context.Context, p string) (Entry, error) {
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return Entry{}, err
	}
	defer closeFn()
	name := b.full(p)
	if name == "" {
		name = "."
	}
	info, err := sh.Lstat(name)
	if err != nil {
		if os.IsNotExist(err) || strings.Contains(err.Error(), "File Not Found") {
			return Entry{}, ErrNotFound{P: p}
		}
		return Entry{}, err
	}
	return Entry{
		Name:      info.Name(),
		Path:      CleanPath(p),
		IsDir:     info.IsDir(),
		Size:      info.Size(),
		ModTime:   info.ModTime(),
		StorageID: b.id,
	}, nil
}

func (b *SMBBackend) Exists(ctx context.Context, p string) (bool, error) {
	_, err := b.Stat(ctx, p)
	if err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (b *SMBBackend) IsDir(ctx context.Context, p string) (bool, error) {
	e, err := b.Stat(ctx, p)
	if err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return e.IsDir, nil
}

func (b *SMBBackend) MkdirAll(ctx context.Context, dir string) error {
	full := b.full(dir)
	if full == "" {
		return nil
	}
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	return sh.MkdirAll(full, 0o755)
}

type readCloserAdapter struct {
	f       *smb2.File
	closeFn func()
}

func (r *readCloserAdapter) Read(b []byte) (int, error) { return r.f.Read(b) }
func (r *readCloserAdapter) Close() error {
	_ = r.f.Close()
	r.closeFn()
	return nil
}

func (b *SMBBackend) Read(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	st, err := b.Stat(ctx, p)
	if err != nil {
		return nil, 0, err
	}
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return nil, 0, err
	}
	f, err := sh.Open(b.full(p))
	if err != nil {
		closeFn()
		return nil, 0, err
	}
	return &readCloserAdapter{f: f, closeFn: closeFn}, st.Size, nil
}

func (b *SMBBackend) Write(ctx context.Context, p string, r io.Reader, size int64) error {
	if err := b.MkdirAll(ctx, parentOf(p)); err != nil {
		return err
	}
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	f, err := sh.Create(b.full(p))
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, r); err != nil {
		return err
	}
	return f.Close()
}

func (b *SMBBackend) Rename(ctx context.Context, from, to string) error {
	if err := b.MkdirAll(ctx, parentOf(to)); err != nil {
		return err
	}
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	return sh.Rename(b.full(from), b.full(to))
}

func (b *SMBBackend) Remove(ctx context.Context, p string) error {
	sh, closeFn, err := b.dial(ctx)
	if err != nil {
		return err
	}
	defer closeFn()
	return sh.Remove(b.full(p))
}

func (b *SMBBackend) Close() error { return nil }
