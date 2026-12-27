package store

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// LocalBackend 本地文件系统后端。Path 为根目录（绝对或相对均可）。
type LocalBackend struct {
	id   string
	name string
	root string
}

func NewLocal(id, name, root string) *LocalBackend {
	return &LocalBackend{id: id, name: name, root: filepath.Clean(root)}
}

func (b *LocalBackend) ID() string   { return b.id }
func (b *LocalBackend) Name() string { return b.name }
func (b *LocalBackend) Type() string { return "local" }

func (b *LocalBackend) abs(p string) string {
	p = filepath.FromSlash(CleanPath(p))
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(b.root, p)
}

func (b *LocalBackend) rel(absPath string) string {
	rel, err := filepath.Rel(b.root, absPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(absPath)
	}
	return filepath.ToSlash(rel)
}

func (b *LocalBackend) Ping(_ context.Context) error {
	st, err := os.Stat(b.root)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return ErrNotFound{P: b.root}
	}
	return nil
}

func (b *LocalBackend) List(_ context.Context, dir string) ([]Entry, error) {
	entries, err := os.ReadDir(b.abs(dir))
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		p := Join(dir, e.Name())
		out = append(out, Entry{
			Name:      e.Name(),
			Path:      p,
			IsDir:     e.IsDir(),
			Size:      info.Size(),
			ModTime:   info.ModTime(),
			StorageID: b.id,
		})
	}
	return out, nil
}

func (b *LocalBackend) Walk(_ context.Context, dir string, fn func(Entry) error) error {
	return filepath.WalkDir(b.abs(dir), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		return fn(Entry{
			Name:      d.Name(),
			Path:      b.rel(p),
			IsDir:     false,
			Size:      info.Size(),
			ModTime:   info.ModTime(),
			StorageID: b.id,
		})
	})
}

func (b *LocalBackend) Stat(_ context.Context, p string) (Entry, error) {
	info, err := os.Stat(b.abs(p))
	if err != nil {
		if os.IsNotExist(err) {
			return Entry{}, ErrNotFound{P: p}
		}
		return Entry{}, err
	}
	return Entry{
		Name:      filepath.Base(p),
		Path:      CleanPath(p),
		IsDir:     info.IsDir(),
		Size:      info.Size(),
		ModTime:   info.ModTime(),
		StorageID: b.id,
	}, nil
}

func (b *LocalBackend) Exists(ctx context.Context, p string) (bool, error) {
	_, err := b.Stat(ctx, p)
	if err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (b *LocalBackend) IsDir(ctx context.Context, p string) (bool, error) {
	e, err := b.Stat(ctx, p)
	if err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return e.IsDir, nil
}

func (b *LocalBackend) MkdirAll(_ context.Context, dir string) error {
	return os.MkdirAll(b.abs(dir), 0o755)
}

func (b *LocalBackend) Read(_ context.Context, p string) (io.ReadCloser, int64, error) {
	f, err := os.Open(b.abs(p))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, ErrNotFound{P: p}
		}
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

func (b *LocalBackend) Write(_ context.Context, p string, r io.Reader, _ int64) error {
	abs := b.abs(p)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	tmp := abs + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, abs)
}

func (b *LocalBackend) Rename(_ context.Context, from, to string) error {
	if err := os.MkdirAll(filepath.Dir(b.abs(to)), 0o755); err != nil {
		return err
	}
	return os.Rename(b.abs(from), b.abs(to))
}

func (b *LocalBackend) Remove(_ context.Context, p string) error {
	return os.Remove(b.abs(p))
}

func (b *LocalBackend) Close() error { return nil }

// IsVideoExt 判断扩展名是否为视频文件。
func IsVideoExt(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".mkv", ".mp4", ".avi", ".ts", ".m2ts", ".mov", ".wmv", ".flv", ".webm", ".m4v", ".mpg", ".mpeg", ".rm", ".rmvb", ".strm", ".iso", ".vob", ".ogm", ".divx", ".3gp":
		return true
	}
	return false
}