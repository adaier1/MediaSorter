// Package metacache 实现 WebDAV / SMB 远程存储元数据缓存：
// 持久化文件属性（大小、修改时间、ETag、指纹）与有效期，减少远程 Stat/List 请求，
// 并在远程短暂不可用时为只读 Stat 提供最近一次缓存降级；绝不伪造完整的目录遍历结果。
package metacache

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/cache/fp"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/store"
)

// MetricsRecorder 由上层 cache.Manager 注入的持久化指标记录器。
type MetricsRecorder interface {
	Inc(column string, n int64) error
}

// Stats 是进程内累计的元数据缓存指标。
type Stats struct {
	Hit      int64
	Miss     int64
	Store    int64
	Fallback int64
}

// Service 远程元数据缓存服务。线程安全，由 Manager 单例持有。
type Service struct {
	db      *sql.DB
	cfgMu   sync.RWMutex
	cfg     config.MetadataCacheConfig
	now     func() time.Time
	metrics MetricsRecorder

	statM sync.Mutex
	stats Stats
}

// New 创建元数据缓存服务。
func New(db *sql.DB, cfg config.MetadataCacheConfig) *Service {
	return &Service{db: db, cfg: cfg, now: time.Now}
}

// SetMetrics 注入持久化指标记录器。
func (s *Service) SetMetrics(m MetricsRecorder) {
	if s != nil {
		s.metrics = m
	}
}

func (s *Service) incMetric(column string, n int64) {
	if s != nil && s.metrics != nil {
		_ = s.metrics.Inc(column, n)
	}
}

// Snapshot 返回进程内累计指标。
func (s *Service) Snapshot() Stats {
	if s == nil {
		return Stats{}
	}
	s.statM.Lock()
	defer s.statM.Unlock()
	return s.stats
}

func (s *Service) config() config.MetadataCacheConfig {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

// UpdateConfig 热更新元数据缓存配置。
func (s *Service) UpdateConfig(cfg config.MetadataCacheConfig) {
	s.cfgMu.Lock()
	s.cfg = cfg
	s.cfgMu.Unlock()
}

// Enabled 返回元数据缓存是否处于可用状态（总开关 + 子开关 + 有效期 > 0）。
func (s *Service) Enabled() bool {
	if s == nil || s.db == nil {
		return false
	}
	cfg := s.config()
	return cfg.Enabled && cfg.Persist && cfg.TTLSeconds > 0
}

// Get 读取未过期的元数据；未命中或已过期返回 ok=false。
func (s *Service) Get(ctx context.Context, storageID, p string) (store.Entry, bool) {
	if !s.Enabled() {
		return store.Entry{}, false
	}
	cfg := s.config()
	cutoff := s.now().Unix() - cfg.TTLSeconds
	var e store.Entry
	var etag string
	var mod int64
	err := s.db.QueryRowContext(ctx, `SELECT file_name, file_path, file_size, mod_time, etag
		FROM remote_metadata_cache WHERE storage_id = ? AND file_path = ? AND updated_at >= ?`,
		storageID, fp.NormalizePath(p), cutoff).Scan(&e.Name, &e.Path, &e.Size, &mod, &etag)
	if err != nil {
		return store.Entry{}, false
	}
	e.ModTime = time.Unix(0, mod)
	e.ETag = etag
	e.StorageID = storageID
	s.statM.Lock()
	s.stats.Hit++
	s.statM.Unlock()
	s.incMetric("metadata_hit", 1)
	return e, true
}

// GetStale 读取任意未失效删除的元数据（允许已过期），仅用于远端不可用时的只读降级。
func (s *Service) GetStale(ctx context.Context, storageID, p string) (store.Entry, bool) {
	if s == nil || s.db == nil {
		return store.Entry{}, false
	}
	var e store.Entry
	var etag string
	var mod int64
	err := s.db.QueryRowContext(ctx, `SELECT file_name, file_path, file_size, mod_time, etag
		FROM remote_metadata_cache WHERE storage_id = ? AND file_path = ?`,
		storageID, fp.NormalizePath(p)).Scan(&e.Name, &e.Path, &e.Size, &mod, &etag)
	if err != nil {
		return store.Entry{}, false
	}
	e.ModTime = time.Unix(0, mod)
	e.ETag = etag
	e.StorageID = storageID
	return e, true
}

// Put 写入一条远程文件元数据（仅用于 WebDAV / SMB 后端）。
func (s *Service) Put(ctx context.Context, backendType string, e store.Entry) {
	if !s.Enabled() {
		return
	}
	if backendType != "webdav" && backendType != "smb" {
		return
	}
	norm := fp.NormalizePath(e.Path)
	if norm == "" {
		return
	}
	now := s.now().Unix()
	fingerprint := fp.FileFingerprint(e.StorageID, norm, e.Size, unixNanoOrZero(e.ModTime), e.ETag)
	_, err := s.db.ExecContext(ctx, `INSERT INTO remote_metadata_cache
		(storage_id, file_path, file_name, backend_type, file_size, mod_time, etag, fingerprint, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(storage_id, file_path) DO UPDATE SET
			file_name = excluded.file_name, backend_type = excluded.backend_type,
			file_size = excluded.file_size, mod_time = excluded.mod_time,
			etag = excluded.etag, fingerprint = excluded.fingerprint, updated_at = excluded.updated_at`,
		e.StorageID, norm, e.Name, backendType, e.Size, unixNanoOrZero(e.ModTime), e.ETag, fingerprint, now, now)
	if err != nil {
		return
	}
	s.statM.Lock()
	s.stats.Store++
	s.statM.Unlock()
	s.incMetric("metadata_store", 1)
}

// RecordFallback 记录一次远程只读降级（远端失败，使用未过期缓存）。
func (s *Service) RecordFallback() {
	s.statM.Lock()
	s.stats.Fallback++
	s.statM.Unlock()
	s.incMetric("metadata_fallback", 1)
}

// RecordMiss 记录一次未命中。
func (s *Service) RecordMiss() {
	s.statM.Lock()
	s.stats.Miss++
	s.statM.Unlock()
	s.incMetric("metadata_miss", 1)
}

// Invalidate 删除指定路径的缓存元数据。
func (s *Service) Invalidate(ctx context.Context, storageID, p string) {
	if s == nil || s.db == nil {
		return
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM remote_metadata_cache WHERE storage_id = ? AND file_path = ?`,
		storageID, fp.NormalizePath(p))
}

// InvalidatePrefix 删除指定目录及其子路径的缓存元数据。
func (s *Service) InvalidatePrefix(ctx context.Context, storageID, dir string) {
	if s == nil || s.db == nil {
		return
	}
	norm := fp.NormalizePath(dir)
	if norm == "" {
		return
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM remote_metadata_cache
		WHERE storage_id = ? AND (file_path = ? OR file_path LIKE ?)`, storageID, norm, norm+"/%")
}

// PurgeStorage 清空某个存储的元数据缓存；storageID 为空时清空全部。
func (s *Service) PurgeStorage(ctx context.Context, storageID string) error {
	if s == nil || s.db == nil {
		return nil
	}
	if storageID == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM remote_metadata_cache`)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM remote_metadata_cache WHERE storage_id = ?`, storageID)
	return err
}

// PruneExpired 清理超过有效期的元数据记录。
func (s *Service) PruneExpired(ctx context.Context) (int64, error) {
	if !s.Enabled() {
		return 0, nil
	}
	cutoff := s.now().Unix() - s.config().TTLSeconds
	res, err := s.db.ExecContext(ctx, `DELETE FROM remote_metadata_cache WHERE updated_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// Count 返回当前元数据缓存记录数。
func (s *Service) Count(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, sql.ErrConnDone
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM remote_metadata_cache`).Scan(&n)
	return n, err
}

// EnrichETag 当远端条目未提供 ETag 时，从同指纹的缓存记录补齐 ETag（用于 SMB 辅助指纹）。
func (s *Service) EnrichETag(ctx context.Context, backendType string, e store.Entry) store.Entry {
	if !s.Enabled() || e.ETag != "" || (backendType != "webdav" && backendType != "smb") {
		return e
	}
	norm := fp.NormalizePath(e.Path)
	var etag string
	err := s.db.QueryRowContext(ctx, `SELECT etag FROM remote_metadata_cache
		WHERE storage_id = ? AND file_path = ? AND file_size = ? AND mod_time = ? AND etag <> ''`,
		e.StorageID, norm, e.Size, unixNanoOrZero(e.ModTime)).Scan(&etag)
	if err == nil && strings.TrimSpace(etag) != "" {
		e.ETag = etag
	}
	return e
}

func unixNanoOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}
