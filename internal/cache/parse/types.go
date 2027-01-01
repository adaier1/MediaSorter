package parsecache

import (
	"database/sql"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/config"
	"golang.org/x/sync/singleflight"
)

// Stats 是进程内累计的解析缓存指标。
type Stats struct {
	Hit        int64
	Miss       int64
	Inference  int64
	WriteError int64
}

// Service AI 解析缓存服务。线程安全，由 Manager 在进程内单例持有。
type Service struct {
	db      *sql.DB
	cfgMu   sync.RWMutex
	cfg     config.AIParseCacheConfig
	now     func() time.Time
	metrics MetricsRecorder // 可选：持久化命中率指标

	group singleflight.Group

	statM sync.Mutex
	stats Stats
}

// MetricsRecorder 由上层 cache.Manager 注入的持久化指标记录器。
type MetricsRecorder interface {
	Inc(column string, n int64) error
}
