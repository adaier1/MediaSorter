package metacache_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cachepkg "github.com/mediasorter/mediasorter/internal/cache"
	metacache "github.com/mediasorter/mediasorter/internal/cache/metadata"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/store"
)

type fakeRemote struct {
	id          string
	typ         string
	statErr     error
	walkErr     error
	statCalls   int64
	walkCalls   int64
	entries     map[string]store.Entry
	removed     []string
	renamedFrom []string
	etag        string
}

func (f *fakeRemote) ID() string   { return f.id }
func (f *fakeRemote) Name() string { return f.id }
func (f *fakeRemote) Type() string { return f.typ }
func (f *fakeRemote) Ping(context.Context) error {
	if f.statErr != nil {
		return f.statErr
	}
	return nil
}
func (f *fakeRemote) List(ctx context.Context, dir string) ([]store.Entry, error) {
	atomic.AddInt64(&f.statCalls, 1)
	if f.statErr != nil {
		return nil, f.statErr
	}
	var out []store.Entry
	for _, e := range f.entries {
		if strings.HasPrefix(e.Path, dir) {
			out = append(out, e)
		}
	}
	return out, nil
}
func (f *fakeRemote) Walk(ctx context.Context, dir string, fn func(store.Entry) error) error {
	atomic.AddInt64(&f.walkCalls, 1)
	if f.walkErr != nil {
		return f.walkErr
	}
	for _, e := range f.entries {
		if err := fn(e); err != nil {
			return err
		}
	}
	return nil
}
func (f *fakeRemote) Stat(ctx context.Context, p string) (store.Entry, error) {
	atomic.AddInt64(&f.statCalls, 1)
	if f.statErr != nil {
		return store.Entry{}, f.statErr
	}
	e, ok := f.entries[p]
	if !ok {
		return store.Entry{}, store.ErrNotFound{P: p}
	}
	if f.etag != "" {
		e.ETag = f.etag
	}
	return e, nil
}
func (f *fakeRemote) Exists(ctx context.Context, p string) (bool, error) {
	_, err := f.Stat(ctx, p)
	if err != nil {
		if store.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
func (f *fakeRemote) IsDir(ctx context.Context, p string) (bool, error) {
	e, err := f.Stat(ctx, p)
	if err != nil {
		if store.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return e.IsDir, nil
}
func (f *fakeRemote) MkdirAll(context.Context, string) error                     { return nil }
func (f *fakeRemote) Read(context.Context, string) (io.ReadCloser, int64, error) { return nil, 0, nil }
func (f *fakeRemote) Write(_ context.Context, p string, _ io.Reader, _ int64) error {
	delete(f.entries, p)
	return nil
}
func (f *fakeRemote) Rename(_ context.Context, from, to string) error {
	f.renamedFrom = append(f.renamedFrom, from)
	if e, ok := f.entries[from]; ok {
		e.Path = to
		f.entries[to] = e
		delete(f.entries, from)
	}
	return nil
}
func (f *fakeRemote) Remove(_ context.Context, p string) error {
	f.removed = append(f.removed, p)
	delete(f.entries, p)
	return nil
}
func (f *fakeRemote) Close() error { return nil }

func newMetaService(t *testing.T, mutate func(*config.MetadataCacheConfig)) (*cachepkg.Metrics, *metacache.Service) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultCacheConfig().Metadata
	if mutate != nil {
		mutate(&cfg)
	}
	metrics := cachepkg.NewMetrics(db)
	svc := metacache.New(db, cfg)
	svc.SetMetrics(metrics)
	return metrics, svc
}

func TestWebDAVAndSMBMetadataCacheHitFallbackAndInvalidation(t *testing.T) {
	metrics, svc := newMetaService(t, func(c *config.MetadataCacheConfig) { c.TTLSeconds = 1 })
	ctx := context.Background()
	remote := &fakeRemote{
		id: "nas", typ: "webdav",
		entries: map[string]store.Entry{
			"a.mkv": {Name: "a.mkv", Path: "a.mkv", Size: 123, ModTime: time.Unix(1700000000, 0), StorageID: "nas", ETag: `"etag-a"`},
		},
	}
	b := metacache.Wrap(remote, svc)
	if b.Type() != "webdav" {
		t.Fatal("wrapper should preserve backend type")
	}
	// 首次 Stat → 远端命中并写入缓存
	e1, err := b.Stat(ctx, "a.mkv")
	if err != nil || e1.ETag != `"etag-a"` || e1.Size != 123 {
		t.Fatalf("first stat: %+v err=%v", e1, err)
	}
	if atomic.LoadInt64(&remote.statCalls) != 1 {
		t.Fatalf("expected 1 remote stat, got %d", remote.statCalls)
	}
	// 第二次 Stat → 命中元数据缓存，不再请求远端
	e2, err := b.Stat(ctx, "a.mkv")
	if err != nil || e2 != e1 {
		t.Fatalf("cache hit mismatch: %+v err=%v", e2, err)
	}
	if atomic.LoadInt64(&remote.statCalls) != 1 {
		t.Fatalf("cached Stat must not hit remote, calls=%d", remote.statCalls)
	}
	if n, _ := svc.Count(ctx); n != 1 {
		t.Fatalf("metadata rows=%d want 1", n)
	}
	// 远端短暂断开（缓存已过期）→ 过期缓存提供只读降级，不报错
	time.Sleep(2100 * time.Millisecond)
	remote.statErr = errors.New("webdav timeout")
	e3, err := b.Stat(ctx, "a.mkv")
	if err != nil || e3.ETag != `"etag-a"` {
		t.Fatalf("fallback should return cached metadata: %+v err=%v", e3, err)
	}
	ok, err := b.Exists(ctx, "a.mkv")
	if err != nil || !ok {
		t.Fatalf("Exists fallback: ok=%v err=%v", ok, err)
	}
	isDir, err := b.IsDir(ctx, "a.mkv")
	if err != nil || isDir {
		t.Fatalf("IsDir fallback: %v err=%v", isDir, err)
	}
	ms, _ := metrics.Snapshot()
	if ms.MetadataHit < 1 || ms.MetadataFallback < 3 || ms.MetadataStore < 1 {
		t.Fatalf("metrics unexpected: %+v", ms)
	}
	// 恢复远端后刷新缓存供后续 Walk 验证
	remote.statErr = nil
	if _, err := b.Stat(ctx, "a.mkv"); err != nil {
		t.Fatal(err)
	}
	// 远端断线时 Walk 必须原样报错，绝不伪造完整目录结果（避免扫描误判 missing）
	remote.walkErr = errors.New("smb disconnected")
	if err := b.Walk(ctx, "", func(store.Entry) error { return nil }); err == nil || !strings.Contains(err.Error(), "disconnected") {
		t.Fatalf("Walk must propagate remote error, got %v", err)
	}
	remote.statErr = nil
	remote.walkErr = nil

	// Walk 写入元数据、读取时命中缓存
	if err := b.Walk(ctx, "", func(store.Entry) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt64(&remote.walkCalls) != 2 {
		t.Fatalf("walk calls=%d", remote.walkCalls)
	}
	// 写入/重命名/删除后缓存自动失效
	if err := b.Rename(ctx, "a.mkv", "b.mkv"); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Get(ctx, "nas", "a.mkv"); ok {
		t.Fatal("renamed source path should be invalidated")
	}
	if _, ok := svc.Get(ctx, "nas", "b.mkv"); ok {
		t.Fatal("renamed target path should be invalidated before next stat")
	}
	if err := b.Remove(ctx, "b.mkv"); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Get(ctx, "nas", "b.mkv"); ok {
		t.Fatal("removed path should be invalidated")
	}
	// ETag 缺失时从缓存补齐（SMB 辅助指纹）
	_, svc2 := newMetaService(t, func(c *config.MetadataCacheConfig) { c.TTLSeconds = 3600 })
	remote2 := &fakeRemote{id: "smb", typ: "smb", entries: map[string]store.Entry{
		"x.mkv": {Name: "x.mkv", Path: "x.mkv", Size: 555, ModTime: time.Unix(1700000000, 0), StorageID: "smb", ETag: `"smb-etag"`},
	}}
	b2 := metacache.Wrap(remote2, svc2)
	_, _ = b2.Stat(ctx, "x.mkv")
	remote2.etag = "" // 模拟 SMB 无 ETag
	enriched := svc2.EnrichETag(ctx, "smb", store.Entry{Name: "x.mkv", Path: "x.mkv", Size: 555, ModTime: time.Unix(1700000000, 0), StorageID: "smb"})
	if enriched.ETag != `"smb-etag"` {
		t.Fatalf("ETag enrichment failed: %q", enriched.ETag)
	}
}

func TestMetadataTTLExpiryAndLocalBackendNotWrapped(t *testing.T) {
	db, _, err := cachepkg.OpenDatabase(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.DefaultCacheConfig().Metadata
	cfg.TTLSeconds = 60
	svc := metacache.New(db, cfg)
	ctx := context.Background()
	remote := &fakeRemote{id: "dav", typ: "webdav", entries: map[string]store.Entry{
		"f.mkv": {Name: "f.mkv", Path: "f.mkv", Size: 7, ModTime: time.Unix(1700000000, 0), StorageID: "dav", ETag: "e"},
	}}
	b := metacache.Wrap(remote, svc)
	if _, err := b.Stat(ctx, "f.mkv"); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt64(&remote.statCalls) != 1 {
		t.Fatal("first stat should hit remote")
	}
	if _, ok := svc.Get(ctx, "dav", "f.mkv"); !ok {
		t.Fatal("fresh metadata should hit cache")
	}
	// 把缓存时间戳改到 120 秒前 → 过期后必须重新请求远端
	if _, err := db.Exec(`UPDATE remote_metadata_cache SET updated_at = updated_at - 120`); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Get(ctx, "dav", "f.mkv"); ok {
		t.Fatal("expired metadata must not hit")
	}
	if _, err := b.Stat(ctx, "f.mkv"); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt64(&remote.statCalls) != 2 {
		t.Fatalf("expired metadata should trigger remote stat, calls=%d", remote.statCalls)
	}
	// 本地后端不被包装
	local := store.NewLocal("local", "本地", t.TempDir())
	if metacache.Wrap(local, svc) != local {
		t.Fatal("local backend must not be wrapped")
	}
	// 禁用时不包装
	_, disabled := newMetaService(t, func(c *config.MetadataCacheConfig) { c.Enabled = false })
	if metacache.Wrap(remote, disabled) != remote {
		t.Fatal("disabled metadata cache must not wrap backend")
	}
}

func TestMetadataPruneAndPurge(t *testing.T) {
	_, svc := newMetaService(t, func(c *config.MetadataCacheConfig) { c.TTLSeconds = 60 })
	ctx := context.Background()
	svc.Put(ctx, "webdav", store.Entry{Name: "a.mkv", Path: "a.mkv", Size: 1, ModTime: time.Unix(1, 0), StorageID: "dav", ETag: "e"})
	svc.Put(ctx, "smb", store.Entry{Name: "b.mkv", Path: "b.mkv", Size: 1, ModTime: time.Unix(1, 0), StorageID: "smb"})
	if n, _ := svc.Count(ctx); n != 2 {
		t.Fatalf("rows=%d want 2", n)
	}
	if err := svc.PurgeStorage(ctx, "dav"); err != nil {
		t.Fatal(err)
	}
	if n, _ := svc.Count(ctx); n != 1 {
		t.Fatalf("after purge storage rows=%d want 1", n)
	}
	if err := svc.PurgeStorage(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if n, _ := svc.Count(ctx); n != 0 {
		t.Fatalf("after purge all rows=%d want 0", n)
	}
}
