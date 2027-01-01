// Package cache 统一初始化缓存系统：打开 SQLite（WAL）、执行迁移、恢复中断状态，并提供
// 文件扫描缓存（cache/scan）、AI 解析缓存（cache/parse）、TMDB 查询缓存（cache/tmdb）
// 与远程元数据缓存（cache/metadata）。
package cache

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/cache/metadata"
	"github.com/mediasorter/mediasorter/internal/cache/parse"
	"github.com/mediasorter/mediasorter/internal/cache/scan"
	tmdbcache "github.com/mediasorter/mediasorter/internal/cache/tmdb"
	"github.com/mediasorter/mediasorter/internal/config"
)

// Manager 持有缓存数据库与四个缓存服务，进程内单例、按需（首次使用）打开。
type Manager struct {
	mu       sync.Mutex
	cfg      config.CacheConfig
	dataDir  string
	db       *sql.DB
	metrics  *Metrics
	opened   bool
	failed   bool
	scanSvc  *scancache.Service
	parseSvc *parsecache.Service
	metaSvc  *metacache.Service
	tmdbSvc  *tmdbcache.Service
}

// NewManager 创建缓存管理器。配置来自 config.json 的 cache 段（旧配置缺字段时已由默认值补齐）。
func NewManager(cfg config.CacheConfig, dataDir string) *Manager {
	return &Manager{cfg: cfg, dataDir: dataDir}
}

// ensureLocked 在持有 m.mu 时打开并校验数据库；失败时禁用缓存并返回 false（调用方回退原有流程）。
// 只有数据库损坏时 OpenDatabase 会自动隔离旧库并重建空库；其他不可用情况直接降级。
func (m *Manager) ensureLocked() bool {
	if m.failed {
		return false
	}
	if !m.cfg.Enabled {
		return false
	}
	if m.opened {
		return true
	}
	path := m.cfg.ResolveDatabasePath(m.dataDir)
	db, recovered, err := OpenDatabase(path)
	if err != nil {
		log.Printf("[Cache] 缓存不可用，已降级为原有处理流程: %v", err)
		m.failed = true
		return false
	}
	if recovered {
		log.Printf("[Cache] 检测到损坏的缓存数据库，已隔离旧文件并重建空库: %s", path)
	}
	log.Printf("[Cache] SQLite 已打开 path=%s journal=WAL", path)
	m.db = db
	m.metrics = NewMetrics(db)
	m.scanSvc = scancache.New(db, m.cfg.FileScan)
	m.parseSvc = parsecache.New(db, m.cfg.AIParse)
	m.parseSvc.SetMetrics(m.metrics)
	m.metaSvc = metacache.New(db, m.cfg.Metadata)
	m.metaSvc.SetMetrics(m.metrics)
	m.tmdbSvc = tmdbcache.New(db, m.cfg.TMDB)
	m.tmdbSvc.SetMetrics(m.metrics)
	m.opened = true

	// 启动时按“保存时间 / 容量”配置清理过期缓存。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.parseSvc.EnforceLimits(ctx); err != nil {
		log.Printf("[Cache] 启动清理解析缓存失败: %v", err)
	}
	if n, err := m.scanSvc.PruneExpired(ctx); err != nil {
		log.Printf("[Cache] 启动清理过期扫描记录失败: %v", err)
	} else if n > 0 {
		log.Printf("[Cache] 已清理过期缺失记录 %d 条", n)
	}
	if n, err := m.metaSvc.PruneExpired(ctx); err != nil {
		log.Printf("[Cache] 启动清理过期元数据失败: %v", err)
	} else if n > 0 {
		log.Printf("[Cache] 已清理过期远程元数据 %d 条", n)
	}
	return true
}

// Scan 返回文件扫描缓存服务；未启用/未持久化/数据库不可用时返回 nil。
func (m *Manager) Scan() *scancache.Service {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.cfg.Enabled || !m.cfg.FileScan.Enabled || !m.cfg.FileScan.Persist {
		return nil
	}
	if !m.ensureLocked() {
		return nil
	}
	return m.scanSvc
}

// Parse 返回 AI 解析缓存服务；未启用/未持久化/数据库不可用时返回 nil。
func (m *Manager) Parse() *parsecache.Service {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.cfg.Enabled || !m.cfg.AIParse.Enabled || !m.cfg.AIParse.Persist {
		return nil
	}
	if !m.ensureLocked() {
		return nil
	}
	return m.parseSvc
}

// Metadata 返回 WebDAV / SMB 元数据缓存服务；未启用/未持久化/数据库不可用时返回 nil。
func (m *Manager) Metadata() *metacache.Service {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.cfg.Enabled || !m.cfg.Metadata.Enabled || !m.cfg.Metadata.Persist || m.cfg.Metadata.TTLSeconds <= 0 {
		return nil
	}
	if !m.ensureLocked() {
		return nil
	}
	return m.metaSvc
}

// TMDB 返回 TMDB 查询缓存服务；未启用/未持久化/数据库不可用时返回 nil。
func (m *Manager) TMDB() *tmdbcache.Service {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.cfg.Enabled || !m.cfg.TMDB.Enabled || !m.cfg.TMDB.Persist {
		return nil
	}
	if !m.ensureLocked() {
		return nil
	}
	return m.tmdbSvc
}

// Metrics 返回持久化指标记录器（未打开数据库时返回 nil）。
func (m *Manager) Metrics() *Metrics {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ensureLocked() {
		return nil
	}
	return m.metrics
}

// DB 返回已初始化的 SQLite 连接（供只读统计查询；未打开时返回 nil）。
func (m *Manager) DB() *sql.DB {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ensureLocked() {
		return nil
	}
	return m.db
}

// Config 返回当前缓存配置。
func (m *Manager) Config() config.CacheConfig {
	if m == nil {
		return config.DefaultCacheConfig()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

// Clear 按范围清理缓存数据（不触碰媒体文件），并重置对应持久化指标。
// scope: all / parse / scan / metadata / tmdb。
func (m *Manager) Clear(scope string) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	db, metrics := m.db, m.metrics
	parseSvc, metaSvc := m.parseSvc, m.metaSvc
	m.mu.Unlock()
	if db == nil || metrics == nil {
		return nil
	}
	resetScopes := []string{}
	switch scope {
	case "parse":
		if _, err := db.Exec(`DELETE FROM ai_parse_cache`); err != nil {
			return err
		}
		resetScopes = append(resetScopes, "parse")
	case "scan":
		if _, err := db.Exec(`DELETE FROM file_scan_cache`); err != nil {
			return err
		}
		if _, err := db.Exec(`DELETE FROM scan_runs`); err != nil {
			return err
		}
	case "metadata":
		if err := metaSvc.PurgeStorage(context.Background(), ""); err != nil {
			return err
		}
		resetScopes = append(resetScopes, "metadata")
	case "tmdb":
		if _, err := db.Exec(`DELETE FROM tmdb_cache`); err != nil {
			return err
		}
		resetScopes = append(resetScopes, "tmdb")
	case "all":
		for _, q := range []string{`DELETE FROM ai_parse_cache`, `DELETE FROM file_scan_cache`, `DELETE FROM scan_runs`, `DELETE FROM remote_metadata_cache`, `DELETE FROM tmdb_cache`} {
			if _, err := db.Exec(q); err != nil {
				return err
			}
		}
		resetScopes = nil
	default:
		return fmt.Errorf("未知的清理范围: %s", scope)
	}
	if err := metrics.Reset(resetScopes...); err != nil {
		return err
	}
	_ = parseSvc
	return nil
}

// UpdateConfig 热更新缓存配置（来自“缓存设置”保存或配置更新）：
//   - 开关、增量、缺失检测、强制核对间隔、引擎缓存开关等在下一次扫描/解析立即生效；
//   - 已打开数据库时立即按新的容量上限与保留天数清理解析缓存、过期缺失记录与过期远程元数据；
//   - 关闭总开关或子模块开关后，Scan()/Parse()/Metadata()/TMDB() 返回 nil，扫描器自动回退原有流程。
//   - database_path 不在运行时切换（由 API 层校验拒绝修改路径）。
func (m *Manager) UpdateConfig(cfg config.CacheConfig) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.cfg = cfg
	if !m.opened {
		m.failed = false
	}
	opened := m.opened && m.db != nil
	if opened {
		m.scanSvc.UpdateConfig(cfg.FileScan)
		m.parseSvc.UpdateConfig(cfg.AIParse)
		m.metaSvc.UpdateConfig(cfg.Metadata)
		m.tmdbSvc.UpdateConfig(cfg.TMDB)
	}
	ps, sc, ms := m.parseSvc, m.scanSvc, m.metaSvc
	m.mu.Unlock()

	if !opened {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ps.EnforceLimits(ctx); err != nil {
		log.Printf("[Cache] 按新设置清理解析缓存失败: %v", err)
	}
	if n, err := sc.PruneExpired(ctx); err != nil {
		log.Printf("[Cache] 按新设置清理过期扫描记录失败: %v", err)
	} else if n > 0 {
		log.Printf("[Cache] 按保留时间清理缺失记录 %d 条", n)
	}
	if n, err := ms.PruneExpired(ctx); err != nil {
		log.Printf("[Cache] 按新设置清理过期元数据失败: %v", err)
	} else if n > 0 {
		log.Printf("[Cache] 按有效期清理远程元数据 %d 条", n)
	}
}

// Close 关闭数据库连接（优雅退出时调用，确保 WAL 合并落盘）。
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.db != nil {
		err := m.db.Close()
		m.db = nil
		m.metrics = nil
		m.opened = false
		m.scanSvc = nil
		m.parseSvc = nil
		m.metaSvc = nil
		m.tmdbSvc = nil
		return err
	}
	return nil
}
