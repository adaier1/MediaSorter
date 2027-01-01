// Package scancache 实现文件扫描缓存：文件指纹、扫描批次（scan_runs）与文件状态（file_scan_cache）。
package scancache

import (
	"database/sql"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/config"
)

// FileMeta 是一次目录遍历中发现的视频文件属性（由 store.Entry 转换）。
type FileMeta struct {
	Path    string
	Name    string
	Size    int64
	ModTime int64 // UnixNano；属性缺失时为 0
	ETag    string
}

// Verdict 是对单个文件的增量判定结果。
type Verdict struct {
	Skip         bool   // true：指纹一致且上次已完成、整理上下文未变化，可跳过处理
	Status       string // discovered / changed / pending / unchanged
	Fingerprint  string
	OrganizeInfo string // Skip 时为上次完成整理的结构化结果 JSON（用于重名检测参照）
}

// Outcome 是整理完成后回写单个文件的结果。
type Outcome struct {
	Path     string
	Status   string // completed / failed / pending
	InfoJSON string // completed 时持久化，供后续未变化扫描作为重名检测参照
}

// Run 表示一个扫描批次（对应 scan_runs 一行）。
type Run struct {
	ID             string
	StorageID      string
	Root           string // 遍历时传入的根参数（诊断用）
	Scope          string // 存储内相对路径前缀；空表示整个存储根
	OrgFingerprint string
	StartedAt      int64
	Total          int
	New            int
	Changed        int
	Unchanged      int
	Retried        int
	Missing        int
	ForceReprocess bool
}

// Stats 是进程内累计的扫描缓存指标。
type Stats struct {
	Runs      int64
	Total     int64
	New       int64
	Changed   int64
	Unchanged int64
	Retried   int64
	Missing   int64
}

// Service 文件扫描缓存服务。线程安全，由 Manager 在进程内单例持有。
type Service struct {
	db    *sql.DB
	cfgMu sync.RWMutex
	cfg   config.FileScanCacheConfig
	now   func() time.Time

	mu    sync.Mutex // 生成 scan_id 与插入 scan_runs 的串行化
	statM sync.Mutex
	stats Stats
}
