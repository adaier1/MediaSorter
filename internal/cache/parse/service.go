package parsecache

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"time"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/config"
)

// New 创建 AI 解析缓存服务。
func New(db *sql.DB, cfg config.AIParseCacheConfig) *Service {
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

// Snapshot 返回进程内累计的解析缓存指标快照。
func (s *Service) Snapshot() Stats {
	if s == nil {
		return Stats{}
	}
	s.statM.Lock()
	defer s.statM.Unlock()
	return s.stats
}

// config 返回当前生效的配置副本（支持运行时热更新）。
func (s *Service) config() config.AIParseCacheConfig {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

// UpdateConfig 热更新解析缓存配置（下一次解析/清理时生效）。
func (s *Service) UpdateConfig(cfg config.AIParseCacheConfig) {
	s.cfgMu.Lock()
	s.cfg = cfg
	s.cfgMu.Unlock()
}

func (s *Service) inc(fn func(*Stats)) {
	s.statM.Lock()
	fn(&s.stats)
	s.statM.Unlock()
}

func (s *Service) engineEnabled(cfg config.AIParseCacheConfig, engine string) bool {
	if s == nil || s.db == nil || !cfg.Enabled || !cfg.Persist {
		return false
	}
	switch engine {
	case "onnx":
		return cfg.CacheONNXParser
	case "regex":
		return cfg.CacheRuleParser
	}
	return false
}

// GetOrCompute 查询解析缓存；命中直接返回结构化结果，未命中（或缓存不可用）时执行 compute。
// 相同 cache_key 的并发请求由 singleflight 合并为一次计算。缓存读取/写入失败绝不影响解析结果返回。
func (s *Service) GetOrCompute(ctx context.Context, req Request, compute func() ai.MediaInfo) ai.MediaInfo {
	if s == nil {
		return compute()
	}
	if req.Engine == "" {
		req.Engine = "regex"
	}
	cfg := s.config()
	if !s.engineEnabled(cfg, req.Engine) {
		s.inc(func(st *Stats) { st.Inference++ })
		s.incMetric("parse_inference", 1)
		return compute()
	}
	req.Filename = NormalizeFilename(req.Filename)
	key := BuildKey(req)

	if info, ok := s.lookup(key, req); ok {
		s.inc(func(st *Stats) { st.Hit++ })
		s.incMetric("parse_hit", 1)
		s.touch(key, req.Filename)
		log.Printf("[ParseCache] hit filename=%s engine=%s key=%s", req.Filename, req.Engine, ShortKey(key))
		return info
	}

	v, err, _ := s.group.Do(key, func() (any, error) {
		// 双重检查：等待期间可能已有其他请求写入缓存。
		if info, ok := s.lookup(key, req); ok {
			s.inc(func(st *Stats) { st.Hit++ })
			s.incMetric("parse_hit", 1)
			s.touch(key, req.Filename)
			log.Printf("[ParseCache] hit filename=%s engine=%s key=%s", req.Filename, req.Engine, ShortKey(key))
			return info, nil
		}
		s.inc(func(st *Stats) { st.Miss++ })
		s.inc(func(st *Stats) { st.Inference++ })
		s.incMetric("parse_miss", 1)
		s.incMetric("parse_inference", 1)
		log.Printf("[ParseCache] miss filename=%s engine=%s key=%s", req.Filename, req.Engine, ShortKey(key))
		info := compute()
		log.Printf("[ParseCache] inference engine=%s filename=%s", req.Engine, req.Filename)
		// ONNX 推理失败回退正则时，实际结果不属于请求引擎，不写入 onnx 键，避免模型恢复后错误命中。
		if info.Engine != req.Engine {
			log.Printf("[ParseCache] skip store: requested=%s actual=%s filename=%s", req.Engine, info.Engine, req.Filename)
			return info, nil
		}
		if err := s.store(ctx, key, req, info, cfg); err != nil {
			s.inc(func(st *Stats) { st.WriteError++ })
			s.incMetric("parse_write_error", 1)
			log.Printf("[ParseCache] write failed key=%s: %v（已忽略，不影响解析结果）", ShortKey(key), err)
		} else {
			log.Printf("[ParseCache] saved key=%s filename=%s engine=%s", ShortKey(key), req.Filename, req.Engine)
		}
		return info, nil
	})
	if err != nil {
		return compute()
	}
	info, ok := v.(ai.MediaInfo)
	if !ok {
		return compute()
	}
	return info
}

func (s *Service) lookup(key string, req Request) (ai.MediaInfo, bool) {
	var resultJSON, engineType string
	err := s.db.QueryRow(`SELECT result_json, engine_type FROM ai_parse_cache WHERE cache_key = ?`, key).Scan(&resultJSON, &engineType)
	if err != nil {
		if err != sql.ErrNoRows {
			log.Printf("[ParseCache] read failed key=%s: %v（回退正常解析）", ShortKey(key), err)
		}
		return ai.MediaInfo{}, false
	}
	if engineType != req.Engine {
		return ai.MediaInfo{}, false
	}
	var info ai.MediaInfo
	if err := json.Unmarshal([]byte(resultJSON), &info); err != nil {
		log.Printf("[ParseCache] corrupted result key=%s: %v（回退正常解析）", ShortKey(key), err)
		return ai.MediaInfo{}, false
	}
	if info.Engine != req.Engine {
		return ai.MediaInfo{}, false
	}
	return info, true
}

func (s *Service) touch(key, filename string) {
	if s.db == nil {
		return
	}
	_, err := s.db.Exec(`UPDATE ai_parse_cache SET last_used_at = ?, hit_count = hit_count + 1 WHERE cache_key = ?`, s.now().Unix(), key)
	if err != nil {
		s.inc(func(st *Stats) { st.WriteError++ })
		log.Printf("[ParseCache] touch failed filename=%s: %v（已忽略）", filename, err)
	}
}

func (s *Service) store(ctx context.Context, key string, req Request, info ai.MediaInfo, cfg config.AIParseCacheConfig) error {
	if s.db == nil {
		return sql.ErrConnDone
	}
	resultJSON, err := json.Marshal(info)
	if err != nil {
		return err
	}
	now := s.now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO ai_parse_cache
		(cache_key, filename, parser_version, engine_type, model_fingerprint, context_fingerprint, config_fingerprint, result_json, created_at, last_used_at, hit_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT(cache_key) DO UPDATE SET
			filename = excluded.filename,
			parser_version = excluded.parser_version,
			engine_type = excluded.engine_type,
			model_fingerprint = excluded.model_fingerprint,
			context_fingerprint = excluded.context_fingerprint,
			config_fingerprint = excluded.config_fingerprint,
			result_json = excluded.result_json,
			last_used_at = excluded.last_used_at`,
		key, req.Filename, req.ParserVersion, req.Engine, req.ModelFingerprint,
		req.ContextFingerprint, req.ConfigFingerprint, string(resultJSON), now, now); err != nil {
		return err
	}
	if err := pruneParseCacheTx(ctx, tx, cfg, now); err != nil {
		return err
	}
	return tx.Commit()
}

// pruneParseCacheTx 按保留天数与 max_entries 清理解析缓存：
//   - retention_days>0 时删除 last_used_at 早于 now-retention_days 天的记录；
//   - max_entries>0 时只保留最近使用的 max_entries 条（按 last_used_at,id 从旧到新删除）。
func pruneParseCacheTx(ctx context.Context, tx *sql.Tx, cfg config.AIParseCacheConfig, now int64) error {
	if cfg.RetentionDays > 0 {
		cutoff := time.Unix(now, 0).AddDate(0, 0, -cfg.RetentionDays).Unix()
		if _, err := tx.ExecContext(ctx, `DELETE FROM ai_parse_cache WHERE last_used_at < ?`, cutoff); err != nil {
			return err
		}
	}
	if max := cfg.MaxEntries; max > 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ai_parse_cache`).Scan(&count); err != nil {
			return err
		}
		if count > max {
			excess := count - max
			if _, err := tx.ExecContext(ctx, `DELETE FROM ai_parse_cache WHERE id IN (
				SELECT id FROM ai_parse_cache ORDER BY last_used_at ASC, id ASC LIMIT ?)`, excess); err != nil {
				return err
			}
		}
	}
	return nil
}

// EnforceLimits 立即按当前配置执行保留天数与容量清理（保存设置或启动时调用）。
func (s *Service) EnforceLimits(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	cfg := s.config()
	if cfg.RetentionDays <= 0 && cfg.MaxEntries <= 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := pruneParseCacheTx(ctx, tx, cfg, s.now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// Purge 清空全部解析缓存记录（下次解析重新建立缓存）；用于维护/测试。
func (s *Service) Purge(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM ai_parse_cache`)
	return err
}

// Count 返回当前解析缓存记录数（用于观测与测试）。
func (s *Service) Count(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, sql.ErrConnDone
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ai_parse_cache`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}
