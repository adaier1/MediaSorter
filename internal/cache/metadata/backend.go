package metacache

import (
	"context"
	"io"
	"log"
	"path"
	"time"

	"github.com/mediasorter/mediasorter/internal/store"
)

// Wrap 对 WebDAV / SMB 后端套上元数据缓存装饰器；本地后端与其他类型原样返回。
// 装饰器只缓存元数据与只读 Stat/List，绝不伪造完整 Walk/List 结果：
// 远端遍历失败时错误原样上抛，避免扫描批次误判文件已删除。
func Wrap(b store.Backend, svc *Service) store.Backend {
	if b == nil || svc == nil || !svc.Enabled() {
		return b
	}
	if b.Type() != "webdav" && b.Type() != "smb" {
		return b
	}
	return &cachedBackend{Backend: b, svc: svc}
}

type cachedBackend struct {
	store.Backend
	svc *Service
}

func (b *cachedBackend) ctx(c context.Context) context.Context {
	if c == nil {
		return context.Background()
	}
	return c
}

// List 缓存目录列表元数据；远端失败时原样返回错误，不伪造目录内容。
func (b *cachedBackend) List(ctx context.Context, dir string) ([]store.Entry, error) {
	ctx = b.ctx(ctx)
	items, err := b.Backend.List(ctx, dir)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i] = b.svc.EnrichETag(ctx, b.Type(), items[i])
		b.svc.Put(ctx, b.Type(), items[i])
	}
	return items, nil
}

// Walk 透传真实遍历，同时把发现的每个文件元数据写入缓存；远端失败时原样返回错误。
func (b *cachedBackend) Walk(ctx context.Context, dir string, fn func(store.Entry) error) error {
	ctx = b.ctx(ctx)
	return b.Backend.Walk(ctx, dir, func(e store.Entry) error {
		e = b.svc.EnrichETag(ctx, b.Type(), e)
		b.svc.Put(ctx, b.Type(), e)
		return fn(e)
	})
}

// Stat 先查未过期缓存；未命中或过期时查询远端并回填缓存；远端失败且有未过期缓存时降级返回缓存（只读）。
func (b *cachedBackend) Stat(ctx context.Context, p string) (store.Entry, error) {
	ctx = b.ctx(ctx)
	if cached, ok := b.svc.Get(ctx, b.ID(), p); ok {
		return cached, nil
	}
	e, err := b.Backend.Stat(ctx, p)
	if err == nil {
		e = b.svc.EnrichETag(ctx, b.Type(), e)
		b.svc.Put(ctx, b.Type(), e)
		return e, nil
	}
	if cached, ok := b.svc.Get(ctx, b.ID(), p); ok {
		b.svc.RecordFallback()
		log.Printf("[MetadataCache] 远端 Stat 失败，使用缓存降级 storage=%s path=%s err=%v", b.ID(), p, err)
		return cached, nil
	}
	if stale, ok := b.svc.GetStale(ctx, b.ID(), p); ok {
		b.svc.RecordFallback()
		log.Printf("[MetadataCache] 远端 Stat 失败，使用过期缓存降级 storage=%s path=%s err=%v", b.ID(), p, err)
		return stale, nil
	}
	b.svc.RecordMiss()
	return store.Entry{}, err
}

func (b *cachedBackend) Exists(ctx context.Context, p string) (bool, error) {
	_, err := b.Stat(ctx, p)
	if err != nil {
		if store.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (b *cachedBackend) IsDir(ctx context.Context, p string) (bool, error) {
	e, err := b.Stat(ctx, p)
	if err != nil {
		if store.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return e.IsDir, nil
}

// Write 成功后失效该文件与父目录的元数据缓存。
func (b *cachedBackend) Write(ctx context.Context, p string, r io.Reader, size int64) error {
	ctx = b.ctx(ctx)
	if err := b.Backend.Write(ctx, p, r, size); err != nil {
		return err
	}
	b.svc.Invalidate(ctx, b.ID(), p)
	b.svc.InvalidatePrefix(ctx, b.ID(), path.Dir(store.CleanPath(p)))
	return nil
}

// Rename 成功后失效源路径、目标路径及各自父目录的元数据缓存。
func (b *cachedBackend) Rename(ctx context.Context, from, to string) error {
	ctx = b.ctx(ctx)
	if err := b.Backend.Rename(ctx, from, to); err != nil {
		return err
	}
	b.svc.Invalidate(ctx, b.ID(), from)
	b.svc.Invalidate(ctx, b.ID(), to)
	b.svc.InvalidatePrefix(ctx, b.ID(), path.Dir(store.CleanPath(from)))
	b.svc.InvalidatePrefix(ctx, b.ID(), path.Dir(store.CleanPath(to)))
	return nil
}

// Remove 成功后失效该文件与父目录的元数据缓存。
func (b *cachedBackend) Remove(ctx context.Context, p string) error {
	ctx = b.ctx(ctx)
	if err := b.Backend.Remove(ctx, p); err != nil {
		return err
	}
	b.svc.Invalidate(ctx, b.ID(), p)
	b.svc.InvalidatePrefix(ctx, b.ID(), path.Dir(store.CleanPath(p)))
	return nil
}

// MkdirAll 成功后失效父目录元数据缓存。
func (b *cachedBackend) MkdirAll(ctx context.Context, dir string) error {
	ctx = b.ctx(ctx)
	if err := b.Backend.MkdirAll(ctx, dir); err != nil {
		return err
	}
	b.svc.InvalidatePrefix(ctx, b.ID(), dir)
	return nil
}

// StatFallbackAge 返回当前缓存有效期（用于测试与状态展示）。
func (s *Service) StatFallbackAge() time.Duration {
	return time.Duration(s.config().TTLSeconds) * time.Second
}
