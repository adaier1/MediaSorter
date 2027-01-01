package tmdbcache

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/tmdb"
	"golang.org/x/sync/singleflight"
)

// MetricsRecorder 由上层 cache.Manager 注入的持久化指标记录器。
type MetricsRecorder interface {
	Inc(column string, n int64) error
}

// Stats 是进程内累计的 TMDB 缓存指标。
type Stats struct {
	Hit        int64
	Miss       int64
	Store      int64
	WriteError int64
}

// Service 是 TMDB 查询缓存服务。线程安全，由 Manager 在进程内单例持有。
type Service struct {
	db      *sql.DB
	cfgMu   sync.RWMutex
	cfg     config.TMDBCacheConfig
	now     func() time.Time
	metrics MetricsRecorder

	group singleflight.Group

	statM sync.Mutex
	stats Stats
}

// New 创建 TMDB 缓存服务。
func New(db *sql.DB, cfg config.TMDBCacheConfig) *Service {
	return &Service{db: db, cfg: cfg, now: time.Now}
}

// SetMetrics 注入持久化指标记录器（缓存不可用时忽略）。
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

// Snapshot 返回进程内累计的 TMDB 缓存指标快照。
func (s *Service) Snapshot() Stats {
	if s == nil {
		return Stats{}
	}
	s.statM.Lock()
	defer s.statM.Unlock()
	return s.stats
}

func (s *Service) inc(fn func(*Stats)) {
	s.statM.Lock()
	fn(&s.stats)
	s.statM.Unlock()
}

func (s *Service) config() config.TMDBCacheConfig {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

// UpdateConfig 热更新 TMDB 缓存配置（下一次查询生效）。
func (s *Service) UpdateConfig(cfg config.TMDBCacheConfig) {
	s.cfgMu.Lock()
	s.cfg = cfg
	s.cfgMu.Unlock()
}

// Enabled 返回缓存是否处于可用状态（总开关由 Manager 控制，此处检查子开关与持久化）。
func (s *Service) Enabled() bool {
	if s == nil || s.db == nil {
		return false
	}
	cfg := s.config()
	return cfg.Enabled && cfg.Persist
}

// Get 仅查询持久化缓存，不调用 TMDB API；未命中时返回 false。
// 供没有配置 API Key 时复用已有结果，缓存读取失败会降级为未命中。
func (s *Service) Get(ctx context.Context, req Request) (tmdb.Result, bool) {
	if s == nil || s.db == nil || !s.Enabled() {
		return tmdb.Result{}, false
	}
	key := BuildKey(req)
	if res, ok := s.read(ctx, key, req); ok {
		s.recordHit(req, key)
		return res, true
	}
	s.inc(func(st *Stats) { st.Miss++ })
	s.incMetric("tmdb_miss", 1)
	return tmdb.Result{}, false
}

// Lookup 查询持久化缓存；命中直接返回且不调用 compute，未命中时执行 compute
// （通常是一次 TMDB API 搜索），并仅把 Found=true 的结果写入缓存。
// 相同缓存键的并发请求由 singleflight 合并；缓存写入失败只记日志与指标，不影响查询结果。
func (s *Service) Lookup(ctx context.Context, req Request, compute func() (tmdb.Result, error)) (tmdb.Result, error) {
	if s == nil || s.db == nil || !s.Enabled() {
		return compute()
	}
	key := BuildKey(req)
	if res, ok := s.read(ctx, key, req); ok {
		s.recordHit(req, key)
		return res, nil
	}
	v, err, _ := s.group.Do(key, func() (any, error) {
		// 双重检查：等待期间可能已有其他请求写入了相同键。
		if res, ok := s.read(ctx, key, req); ok {
			s.recordHit(req, key)
			return res, nil
		}
		s.inc(func(st *Stats) { st.Miss++ })
		s.incMetric("tmdb_miss", 1)
		log.Printf("[TMDBCache] miss title=%q type=%s year_hint=%d key=%s", req.Title, req.MediaType, req.YearHint, shortKey(key))
		res, err := compute()
		if err != nil {
			return nil, err
		}
		if !res.Found {
			return res, nil
		}
		if err := s.store(ctx, key, req, res); err != nil {
			s.inc(func(st *Stats) { st.WriteError++ })
			s.incMetric("tmdb_write_error", 1)
			log.Printf("[TMDBCache] write failed title=%q key=%s: %v（已忽略，不影响整理）", req.Title, shortKey(key), err)
		} else {
			s.inc(func(st *Stats) { st.Store++ })
			s.incMetric("tmdb_store", 1)
			log.Printf("[TMDBCache] saved title=%q tmdb_id=%d year=%d key=%s", req.Title, res.TMDBID, res.Year, shortKey(key))
		}
		return res, nil
	})
	if err != nil {
		return tmdb.Result{}, err
	}
	res, ok := v.(tmdb.Result)
	if !ok {
		return tmdb.Result{}, fmt.Errorf("TMDB 缓存返回了意外的结果类型")
	}
	return res, nil
}

func (s *Service) recordHit(req Request, key string) {
	s.inc(func(st *Stats) { st.Hit++ })
	s.incMetric("tmdb_hit", 1)
	log.Printf("[TMDBCache] hit title=%q key=%s", req.Title, shortKey(key))
}

// read 按缓存键读取并校验结果；touch 更新命中次数与最近使用时间。
// 结果 JSON 损坏、未命中或读库出错时返回 false，由调用方回退到 TMDB API。
func (s *Service) read(ctx context.Context, key string, req Request) (tmdb.Result, bool) {
	var raw, resolvedTitle string
	var tmdbID, year int
	err := s.db.QueryRowContext(ctx, `SELECT result_json, tmdb_id, resolved_title, year FROM tmdb_cache WHERE cache_key = ?`, key).Scan(&raw, &tmdbID, &resolvedTitle, &year)
	if err != nil {
		if err != sql.ErrNoRows {
			log.Printf("[TMDBCache] read failed key=%s: %v（回退 TMDB API）", shortKey(key), err)
		}
		return tmdb.Result{}, false
	}
	var res tmdb.Result
	if err := json.Unmarshal([]byte(raw), &res); err != nil || !res.Found || res.TMDBID <= 0 || res.TMDBID != tmdbID ||
		res.Title == "" || res.Title != resolvedTitle || res.Year != year {
		log.Printf("[TMDBCache] corrupted result key=%s（回退 TMDB API）", shortKey(key))
		return tmdb.Result{}, false
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tmdb_cache SET last_used_at = ?, hit_count = hit_count + 1 WHERE cache_key = ?`, s.now().Unix(), key); err != nil {
		s.inc(func(st *Stats) { st.WriteError++ })
		s.incMetric("tmdb_write_error", 1)
		log.Printf("[TMDBCache] touch failed title=%q: %v（已忽略）", req.Title, err)
	}
	return res, true
}

// store 把已命中的 TMDB 结果写入缓存（UPSERT），不覆盖首次创建时间。
func (s *Service) store(ctx context.Context, key string, req Request, res tmdb.Result) error {
	if s.db == nil {
		return sql.ErrConnDone
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	now := s.now().Unix()
	mediaType := strings.TrimSpace(res.MediaType)
	if mediaType == "" {
		mediaType = NormalizeMediaType(req.MediaType)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO tmdb_cache
		(cache_key, title, resolved_title, media_type, year_hint, year, tmdb_id, language, result_json, created_at, last_used_at, hit_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT(cache_key) DO UPDATE SET
			title = excluded.title,
			resolved_title = excluded.resolved_title,
			media_type = excluded.media_type,
			year_hint = excluded.year_hint,
			year = excluded.year,
			tmdb_id = excluded.tmdb_id,
			language = excluded.language,
			result_json = excluded.result_json,
			last_used_at = excluded.last_used_at`,
		key, displayTitle(req.Title), res.Title, mediaType, max(req.YearHint, 0), res.Year, res.TMDBID,
		normalizeLanguage(req.Language), string(raw), now, now)
	return err
}
