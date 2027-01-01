package api

import (
	"fmt"
	"log"
	"strings"

	"github.com/mediasorter/mediasorter/internal/cache/fp"
	parsecache "github.com/mediasorter/mediasorter/internal/cache/parse"
	scancache "github.com/mediasorter/mediasorter/internal/cache/scan"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/organize"
)

// cacheConfigPatch 是缓存设置的局部更新请求。各段按需提交，未提交的段保持原值；
// 旧客户端整段提交 CacheConfig 的全部字段时，效果与原先的整段保存一致。
type cacheConfigPatch struct {
	Enabled      *bool                       `json:"enabled"`
	DatabasePath *string                     `json:"database_path"`
	FileScan     *config.FileScanCacheConfig `json:"file_scan"`
	AIParse      *config.AIParseCacheConfig  `json:"ai_parse"`
	TMDB         *config.TMDBCacheConfig     `json:"tmdb"`
	Metadata     *config.MetadataCacheConfig `json:"metadata"`
}

// merge 把已提交的缓存总开关和各配置段合并到当前完整缓存配置中；
// 未出现的字段保持原值，因此保存一张卡片不会覆盖其他卡片。
func (p *cacheConfigPatch) merge(cur *config.CacheConfig) {
	if p == nil {
		return
	}
	if p.Enabled != nil {
		cur.Enabled = *p.Enabled
	}
	if p.DatabasePath != nil {
		// 空路径表示沿用当前值，兼容不展示数据库路径的页面提交。
		if path := strings.TrimSpace(*p.DatabasePath); path != "" {
			cur.DatabasePath = path
		}
	}
	if p.FileScan != nil {
		cur.FileScan = *p.FileScan
	}
	if p.AIParse != nil {
		cur.AIParse = *p.AIParse
	}
	if p.TMDB != nil {
		cur.TMDB = *p.TMDB
	}
	if p.Metadata != nil {
		cur.Metadata = *p.Metadata
	}
}

// validateCacheConfig 校验“缓存设置”提交的配置；数据库路径不支持运行时切换。
func validateCacheConfig(next, cur config.CacheConfig) error {
	if strings.TrimSpace(next.DatabasePath) != strings.TrimSpace(cur.DatabasePath) {
		return fmt.Errorf("缓存数据库路径需在 config.json 中修改并重启服务后生效")
	}
	if next.FileScan.VerifyInterval < 0 {
		return fmt.Errorf("强制完整核对间隔不能为负数")
	}
	if next.FileScan.MissingRetentionDays < 0 {
		return fmt.Errorf("缺失记录保留天数不能为负数")
	}
	if next.AIParse.MaxEntries < 0 {
		return fmt.Errorf("AI 解析缓存最大记录数不能为负数")
	}
	if next.AIParse.RetentionDays < 0 {
		return fmt.Errorf("解析缓存保存天数不能为负数")
	}
	if next.Metadata.TTLSeconds < 0 {
		return fmt.Errorf("元数据缓存有效期不能为负数")
	}
	return nil
}

// OpenCache 在服务启动阶段初始化缓存数据库（WAL/迁移/恢复中断状态）。
// 初始化失败只记录日志并降级为原有完整流程，不影响服务启动。
func (s *Server) OpenCache() {
	if s == nil || s.cacheMgr == nil {
		return
	}
	s.cacheMgr.Scan()
	s.cacheMgr.Parse()
	s.cacheMgr.Metadata()
	s.cacheMgr.TMDB()
	// 重新注册存储后端，使 WebDAV / SMB 套上元数据缓存装饰器（main 中首次 SyncAll 早于 NewServer）。
	if s.mgr != nil {
		if err := s.mgr.SyncAll(s.cfg.Get().Storages); err != nil {
			log.Printf("[Cache] 重新注册存储后端失败: %v", err)
		}
	}
}

// attachScanCache 在扫描开始前把缓存服务挂到扫描器上，并返回当前累计指标快照用于计算本轮增量。
// 缓存关闭或不可用时服务为 nil，扫描器自动回退原有完整流程。人工片名修正会强制重新处理受影响文件。
func (s *Server) attachScanCache(cfg config.Config, forceReprocess bool) (scancache.Stats, parsecache.Stats) {
	var beforeScan scancache.Stats
	var beforeParse parsecache.Stats
	if s.cacheMgr == nil {
		return beforeScan, beforeParse
	}
	if svc := s.cacheMgr.Scan(); svc != nil {
		s.scanner.ScanCache = svc
		s.scanner.SetCacheContext(fp.OrganizeFingerprint(cfg), forceReprocess)
		beforeScan = svc.Snapshot()
	}
	if ps := s.cacheMgr.Parse(); ps != nil {
		s.scanner.ParseCache = ps
		beforeParse = ps.Snapshot()
	}
	return beforeScan, beforeParse
}

// logScanCache 把本轮扫描/解析缓存指标写入程序日志与系统日志（仅当有活动时）。
func (s *Server) logScanCache(beforeScan scancache.Stats, beforeParse parsecache.Stats) {
	if s.cacheMgr == nil {
		return
	}
	msg := ""
	if svc := s.cacheMgr.Scan(); svc != nil {
		after := svc.Snapshot()
		if after.Runs > beforeScan.Runs {
			msg += fmt.Sprintf("扫描缓存：批次 %d，文件 %d（新增 %d，变化 %d，未变化跳过 %d，待重试 %d，缺失 %d）",
				after.Runs-beforeScan.Runs, after.Total-beforeScan.Total,
				after.New-beforeScan.New, after.Changed-beforeScan.Changed,
				after.Unchanged-beforeScan.Unchanged, after.Retried-beforeScan.Retried,
				after.Missing-beforeScan.Missing)
		}
	}
	if ps := s.cacheMgr.Parse(); ps != nil {
		after := ps.Snapshot()
		dh := after.Hit - beforeParse.Hit
		dm := after.Miss - beforeParse.Miss
		di := after.Inference - beforeParse.Inference
		dw := after.WriteError - beforeParse.WriteError
		if dh+dm+di+dw > 0 {
			if msg != "" {
				msg += "；"
			}
			msg += fmt.Sprintf("解析缓存：命中 %d，未命中 %d，实际解析 %d，写入失败 %d", dh, dm, di, dw)
		}
	}
	if msg == "" {
		return
	}
	log.Printf("[Cache] %s", msg)
	s.engine.AddSystemLog("info", msg)
}

// organizeOutcomes 把整理动作映射为文件扫描缓存的回写状态：
//   - moved / skipped-duplicate / 原地重命名已符合规范（无操作）→ completed；
//   - dry-run → pending（未真正执行，下次继续处理）；
//   - 其他 skipped-error → failed（下次重试）。
func organizeOutcomes(actions []organize.Action) map[string]string {
	out := make(map[string]string, len(actions))
	for _, a := range actions {
		if a.Source == "" {
			continue
		}
		switch a.Status {
		case "moved", "skipped-duplicate":
			out[a.Source] = "completed"
		case "skipped-error":
			if a.Kind == "rename" && a.Reason == organize.ReasonRenameNoop {
				out[a.Source] = "completed"
			} else {
				out[a.Source] = "failed"
			}
		case "dry-run":
			out[a.Source] = "pending"
		default:
			out[a.Source] = "failed"
		}
	}
	return out
}
