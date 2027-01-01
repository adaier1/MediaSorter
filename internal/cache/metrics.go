package cache

import (
	"database/sql"
	"fmt"
	"time"
)

// Metrics 持久化缓存命中/写入指标，服务重启后仍可计算命中率。
type Metrics struct {
	db  *sql.DB
	now func() time.Time
}

// MetricsSnapshot 是指标的只读快照。
type MetricsSnapshot struct {
	ParseHit         int64
	ParseMiss        int64
	ParseInference   int64
	ParseWriteError  int64
	MetadataHit      int64
	MetadataMiss     int64
	MetadataStore    int64
	MetadataFallback int64
	TMDBHit          int64
	TMDBMiss         int64
	TMDBStore        int64
	TMDBWriteError   int64
}

var metricColumns = map[string]bool{
	"parse_hit": true, "parse_miss": true, "parse_inference": true, "parse_write_error": true,
	"metadata_hit": true, "metadata_miss": true, "metadata_store": true, "metadata_fallback": true,
	"tmdb_hit": true, "tmdb_miss": true, "tmdb_store": true, "tmdb_write_error": true,
}

// NewMetrics 创建指标存取器。
func NewMetrics(db *sql.DB) *Metrics {
	return &Metrics{db: db, now: time.Now}
}

// Inc 原子递增某个白名单指标（失败只返回错误，不影响主流程）。
func (m *Metrics) Inc(column string, n int64) error {
	if m == nil || m.db == nil || !metricColumns[column] || n <= 0 {
		return nil
	}
	_, err := m.db.Exec(fmt.Sprintf(`UPDATE cache_metrics SET %s = %s + ?, updated_at = ? WHERE id = 1`, column, column), n, m.now().Unix())
	return err
}

// Reset 重置指定前缀的指标（清理缓存时调用；prefix 为空重置全部）。
func (m *Metrics) Reset(prefixes ...string) error {
	if m == nil || m.db == nil {
		return nil
	}
	if len(prefixes) == 0 {
		_, err := m.db.Exec(`UPDATE cache_metrics SET
			parse_hit = 0, parse_miss = 0, parse_inference = 0, parse_write_error = 0,
			metadata_hit = 0, metadata_miss = 0, metadata_store = 0, metadata_fallback = 0,
			tmdb_hit = 0, tmdb_miss = 0, tmdb_store = 0, tmdb_write_error = 0,
			updated_at = ?`, m.now().Unix())
		return err
	}
	for _, p := range prefixes {
		switch p {
		case "parse":
			if _, err := m.db.Exec(`UPDATE cache_metrics SET parse_hit = 0, parse_miss = 0, parse_inference = 0, parse_write_error = 0, updated_at = ?`, m.now().Unix()); err != nil {
				return err
			}
		case "metadata":
			if _, err := m.db.Exec(`UPDATE cache_metrics SET metadata_hit = 0, metadata_miss = 0, metadata_store = 0, metadata_fallback = 0, updated_at = ?`, m.now().Unix()); err != nil {
				return err
			}
		case "tmdb":
			if _, err := m.db.Exec(`UPDATE cache_metrics SET tmdb_hit = 0, tmdb_miss = 0, tmdb_store = 0, tmdb_write_error = 0, updated_at = ?`, m.now().Unix()); err != nil {
				return err
			}
		}
	}
	return nil
}

// Snapshot 读取当前持久化指标。
func (m *Metrics) Snapshot() (MetricsSnapshot, error) {
	var out MetricsSnapshot
	if m == nil || m.db == nil {
		return out, sql.ErrConnDone
	}
	err := m.db.QueryRow(`SELECT parse_hit, parse_miss, parse_inference, parse_write_error,
		metadata_hit, metadata_miss, metadata_store, metadata_fallback,
		tmdb_hit, tmdb_miss, tmdb_store, tmdb_write_error FROM cache_metrics WHERE id = 1`).
		Scan(&out.ParseHit, &out.ParseMiss, &out.ParseInference, &out.ParseWriteError,
			&out.MetadataHit, &out.MetadataMiss, &out.MetadataStore, &out.MetadataFallback,
			&out.TMDBHit, &out.TMDBMiss, &out.TMDBStore, &out.TMDBWriteError)
	return out, err
}

// HitRate 计算命中率（命中 / (命中 + 未命中)），无样本时返回 0。
func HitRate(hit, miss int64) float64 {
	total := hit + miss
	if total <= 0 {
		return 0
	}
	return float64(hit) / float64(total)
}
