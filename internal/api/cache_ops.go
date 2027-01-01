package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mediasorter/mediasorter/internal/cache"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/store"
)

// handlePrescan 手动触发一次预扫描（异步）；只遍历存储并更新缓存，不移动/重命名任何文件。
func (s *Server) handlePrescan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		Scope string `json:"scope"`
	}
	_ = readJSON(r, &body)
	scope := strings.TrimSpace(body.Scope)
	if scope != "" {
		sid, _ := splitSourcePrefix(scope)
		if sid == "" {
			writeErr(w, 400, "扫描范围格式应为 存储ID:路径")
			return
		}
		found := false
		for _, st := range s.cfg.Get().Storages {
			if st.ID == sid {
				found = true
				break
			}
		}
		if !found {
			writeErr(w, 400, "扫描范围的存储不存在: "+sid)
			return
		}
	}
	go s.preScan(context.Background(), scope)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "预扫描已在后台启动"})
}

// scanScopeLabel 返回扫描范围的可读描述："存储名 · 路径" 或 "全部存储"。
func scanScopeLabel(cfg config.Config, scope string) string {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return "全部存储"
	}
	sid, dir := splitSourcePrefix(scope)
	if sid == "" {
		return dir
	}
	name := sid
	for _, st := range cfg.Storages {
		if st.ID == sid {
			name = st.Name
			break
		}
	}
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "/" {
		dir = "/"
	}
	return name + " · " + dir
}

// preScan 按范围遍历启用的存储，填充文件扫描缓存、AI 解析缓存与 WebDAV/SMB 元数据缓存。
// 与整理任务共用 scanMu 防止重复执行；整理结果全部回写为 pending，保证后续真实整理仍会处理这些文件。
func (s *Server) preScan(ctx context.Context, scope string) {
	select {
	case s.scanMu <- struct{}{}:
		defer func() { <-s.scanMu }()
	default:
		log.Printf("[Prescan] 已有扫描或整理任务在运行，跳过")
		s.engine.AddSystemLog("warning", "已有扫描或整理任务正在运行，预扫描已跳过")
		return
	}
	cfg := s.cfg.Get()
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Hour)
	defer cancel()

	s.scanner.Reset()
	s.scanner.TitleResolver = nil
	s.scanner.DirTitleLevels = 0
	s.scanner.TitleOverrides = nil
	s.scanner.Excluded = nil
	if cfg.TitleFallback.IsEnabled() {
		s.scanner.DirTitleLevels = cfg.TitleFallback.Levels()
	}
	s.attachScanCache(cfg, false)
	// 预扫描阶段只做解析与缓存，不做 TMDB 校验（避免未命中文件在预扫描中被跳过，影响预热覆盖）。
	defer func() {
		s.scanner.ClearCache()
		s.scanner.TitleResolver = nil
		s.scanner.DirTitleLevels = 0
	}()

	started := time.Now()
	complete := true
	cancelled := false
	errMsg := ""
	var storageErrs []string
	scopeSID, scopeDir := splitSourcePrefix(scope)
	scanned := 0
	for _, st := range cfg.Storages {
		if !st.Enabled {
			continue
		}
		if scopeSID != "" && st.ID != scopeSID {
			continue
		}
		b, ok := s.mgr.Get(st.ID)
		if !ok {
			var err error
			b, err = store.New(st)
			if err != nil {
				complete = false
				storageErrs = append(storageErrs, st.Name+": "+err.Error())
				continue
			}
			s.mgr.Register(b)
		}
		root := st.Path
		if st.Type == config.StorageSMB {
			root = st.SubDir
		}
		if scopeSID != "" && scopeDir != "" && scopeDir != "/" {
			// 与整理规则的 source_dir 一致：去掉前导斜杠，按存储内相对路径遍历
			root = strings.TrimPrefix(scopeDir, "/")
		}
		if err := s.scanner.ScanStorage(ctx, b, root, nil); err != nil {
			if ctx.Err() != nil {
				cancelled = true
				complete = false
				errMsg = ctx.Err().Error()
				break
			}
			complete = false
			storageErrs = append(storageErrs, st.Name+": "+err.Error())
			log.Printf("[Prescan] 存储 %s 遍历失败: %v", st.Name, err)
		} else {
			scanned++
		}
	}
	if errMsg == "" && len(storageErrs) > 0 {
		errMsg = strings.Join(storageErrs, "; ")
	}
	outcomes := map[string]string{}
	for _, vf := range s.scanner.Index.All() {
		if vf.KeeperOnly {
			continue
		}
		outcomes[vf.StorageID+":"+vf.Path] = "pending"
	}
	s.scanner.FinalizeCache(outcomes, complete, cancelled, errMsg)

	elapsed := time.Since(started).Round(time.Millisecond)
	summary := fmt.Sprintf("预扫描完成：范围 %s，存储 %d 个，耗时 %s，文件索引已更新（未移动/重命名任何文件）", scanScopeLabel(cfg, scope), scanned, elapsed)
	if errMsg != "" {
		summary = fmt.Sprintf("预扫描部分完成：范围 %s，成功存储 %d 个，耗时 %s，存储异常：%s（未确认缺失，未移动文件）", scanScopeLabel(cfg, scope), scanned, elapsed, errMsg)
	}
	log.Printf("[Prescan] %s", summary)
	s.engine.AddSystemLog("info", summary)
}

// cacheStatsResponse 总览「缓存管理」卡片的数据契约。
type cacheStatsResponse struct {
	Enabled        bool               `json:"enabled"`
	DatabaseSize   int64              `json:"database_size"`
	OverallHitRate float64            `json:"overall_hit_rate"`
	FileScan       cacheFileScanStats `json:"file_scan"`
	AIParse        cacheAIParseStats  `json:"ai_parse"`
	TMDB           cacheTMDBStats     `json:"tmdb"`
	Metadata       cacheMetadataStats `json:"metadata"`
}

type cacheFileScanStats struct {
	Enabled        bool           `json:"enabled"`
	Incremental    bool           `json:"incremental"`
	DetectMissing  bool           `json:"detect_missing"`
	Records        int            `json:"records"`
	ByStatus       map[string]int `json:"by_status"`
	Runs           int            `json:"runs"`
	TotalFiles     int64          `json:"total_files"`
	NewFiles       int64          `json:"new_files"`
	ChangedFiles   int64          `json:"changed_files"`
	UnchangedFiles int64          `json:"unchanged_files"`
	MissingFiles   int64          `json:"missing_files"`
	HitRate        float64        `json:"hit_rate"`
	LastRun        string         `json:"last_run"`
}

type cacheAIParseStats struct {
	Enabled       bool    `json:"enabled"`
	Entries       int     `json:"entries"`
	HitCount      int64   `json:"hit_count"`
	Hits          int64   `json:"hits"`
	Misses        int64   `json:"misses"`
	Inferences    int64   `json:"inferences"`
	WriteErrors   int64   `json:"write_errors"`
	HitRate       float64 `json:"hit_rate"`
	MaxEntries    int     `json:"max_entries"`
	RetentionDays int     `json:"retention_days"`
}

type cacheMetadataStats struct {
	Enabled    bool    `json:"enabled"`
	Entries    int     `json:"entries"`
	TTLSeconds int64   `json:"ttl_seconds"`
	Hits       int64   `json:"hits"`
	Misses     int64   `json:"misses"`
	Stores     int64   `json:"stores"`
	Fallbacks  int64   `json:"fallbacks"`
	HitRate    float64 `json:"hit_rate"`
}

// cacheTMDBStats 是 TMDB 查询缓存的统计；不参与既有综合命中率，避免改变其它缓存的口径。
type cacheTMDBStats struct {
	Enabled     bool    `json:"enabled"`
	Entries     int     `json:"entries"`
	Hits        int64   `json:"hits"`
	Misses      int64   `json:"misses"`
	Stores      int64   `json:"stores"`
	WriteErrors int64   `json:"write_errors"`
	HitRate     float64 `json:"hit_rate"`
}

// handleCacheStats 返回缓存命中率、容量与记录数（不暴露数据库路径）。
func (s *Server) handleCacheStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, 405, "method not allowed")
		return
	}
	cfg := s.cfg.Get().Cache
	out := cacheStatsResponse{
		Enabled:  cfg.Enabled,
		FileScan: cacheFileScanStats{Enabled: cfg.Enabled && cfg.FileScan.Enabled && cfg.FileScan.Persist, Incremental: cfg.FileScan.Incremental, DetectMissing: cfg.FileScan.DetectMissing, ByStatus: map[string]int{}},
		AIParse:  cacheAIParseStats{Enabled: cfg.Enabled && cfg.AIParse.Enabled && cfg.AIParse.Persist, MaxEntries: cfg.AIParse.MaxEntries, RetentionDays: cfg.AIParse.RetentionDays},
		TMDB:     cacheTMDBStats{Enabled: cfg.Enabled && cfg.TMDB.Enabled && cfg.TMDB.Persist},
		Metadata: cacheMetadataStats{Enabled: cfg.Enabled && cfg.Metadata.Enabled && cfg.Metadata.Persist && cfg.Metadata.TTLSeconds > 0, TTLSeconds: cfg.Metadata.TTLSeconds},
	}
	if s.cacheMgr == nil {
		writeJSON(w, 200, out)
		return
	}
	db := s.cacheMgr.Metrics()
	if db == nil {
		writeJSON(w, 200, out)
		return
	}
	// 数据库与 WAL/SHM 文件大小（容量）
	dbPath := s.cacheMgr.Config().ResolveDatabasePath(s.cfg.Get().DataDir)
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if fi, err := os.Stat(p); err == nil {
			out.DatabaseSize += fi.Size()
		}
	}
	// 文件扫描缓存统计
	_ = s.cacheMgr.DB().QueryRow(`SELECT COUNT(*) FROM file_scan_cache`).Scan(&out.FileScan.Records)
	rows, err := s.cacheMgr.DB().Query(`SELECT scan_status, COUNT(*) FROM file_scan_cache GROUP BY scan_status`)
	if err == nil {
		for rows.Next() {
			var st string
			var n int
			if rows.Scan(&st, &n) == nil {
				out.FileScan.ByStatus[st] = n
			}
		}
		rows.Close()
	}
	var lastFinished sql.NullInt64
	_ = s.cacheMgr.DB().QueryRow(`SELECT COUNT(*), COALESCE(SUM(total_files),0), COALESCE(SUM(new_files),0),
		COALESCE(SUM(changed_files),0), COALESCE(SUM(unchanged_files),0), COALESCE(SUM(missing_files),0), MAX(finished_at)
		FROM scan_runs`).Scan(&out.FileScan.Runs, &out.FileScan.TotalFiles, &out.FileScan.NewFiles,
		&out.FileScan.ChangedFiles, &out.FileScan.UnchangedFiles, &out.FileScan.MissingFiles, &lastFinished)
	if lastFinished.Valid {
		out.FileScan.LastRun = time.Unix(lastFinished.Int64, 0).Format(time.RFC3339)
	}
	out.FileScan.HitRate = cache.HitRate(out.FileScan.UnchangedFiles, out.FileScan.TotalFiles-out.FileScan.UnchangedFiles)

	// 解析缓存统计
	_ = s.cacheMgr.DB().QueryRow(`SELECT COUNT(*), COALESCE(SUM(hit_count),0) FROM ai_parse_cache`).Scan(&out.AIParse.Entries, &out.AIParse.HitCount)
	// 元数据缓存统计
	_ = s.cacheMgr.DB().QueryRow(`SELECT COUNT(*) FROM remote_metadata_cache`).Scan(&out.Metadata.Entries)
	// TMDB 查询缓存统计
	_ = s.cacheMgr.DB().QueryRow(`SELECT COUNT(*) FROM tmdb_cache`).Scan(&out.TMDB.Entries)

	metrics, err := s.cacheMgr.Metrics().Snapshot()
	if err == nil {
		out.AIParse.Hits = metrics.ParseHit
		out.AIParse.Misses = metrics.ParseMiss
		out.AIParse.Inferences = metrics.ParseInference
		out.AIParse.WriteErrors = metrics.ParseWriteError
		out.AIParse.HitRate = cache.HitRate(metrics.ParseHit, metrics.ParseMiss)
		out.Metadata.Hits = metrics.MetadataHit
		out.Metadata.Misses = metrics.MetadataMiss
		out.Metadata.Stores = metrics.MetadataStore
		out.Metadata.Fallbacks = metrics.MetadataFallback
		out.Metadata.HitRate = cache.HitRate(metrics.MetadataHit, metrics.MetadataMiss)
		out.TMDB.Hits = metrics.TMDBHit
		out.TMDB.Misses = metrics.TMDBMiss
		out.TMDB.Stores = metrics.TMDBStore
		out.TMDB.WriteErrors = metrics.TMDBWriteError
		out.TMDB.HitRate = cache.HitRate(metrics.TMDBHit, metrics.TMDBMiss)
	}
	totalHits := out.FileScan.UnchangedFiles + out.AIParse.Hits + out.Metadata.Hits
	totalTries := out.FileScan.TotalFiles + out.AIParse.Hits + out.AIParse.Misses + out.Metadata.Hits + out.Metadata.Misses
	if totalTries > 0 && float64(totalHits) <= float64(totalTries) {
		out.OverallHitRate = float64(totalHits) / float64(totalTries)
	}
	writeJSON(w, 200, out)
}

// handleCacheClear 按范围清理缓存（all / scan / parse / metadata / tmdb），不触碰媒体文件。
func (s *Server) handleCacheClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		Scope string `json:"scope"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	scope := strings.TrimSpace(body.Scope)
	if scope == "" {
		scope = "all"
	}
	if scope != "all" && scope != "scan" && scope != "parse" && scope != "metadata" && scope != "tmdb" {
		writeErr(w, 400, "清理范围必须是 all / scan / parse / metadata / tmdb")
		return
	}
	if s.cacheMgr == nil || s.cacheMgr.DB() == nil {
		writeJSON(w, 200, map[string]any{"ok": true, "message": "缓存未启用，无需清理"})
		return
	}
	if err := s.cacheMgr.Clear(scope); err != nil {
		writeErr(w, 500, "清理缓存失败: "+err.Error())
		return
	}
	labels := map[string]string{"all": "全部缓存", "scan": "文件扫描缓存", "parse": "AI 解析缓存", "metadata": "远程元数据缓存", "tmdb": "TMDB 缓存"}
	s.engine.AddSystemLog("info", fmt.Sprintf("已清理%s（媒体文件未受影响）", labels[scope]))
	writeJSON(w, 200, map[string]any{"ok": true, "message": "已清理" + labels[scope]})
}

// cacheEntryItem 缓存内容页的单条缓存明细。
type cacheEntryItem struct {
	Source    string `json:"source"`               // ai_parse / file_scan / metadata
	Title     string `json:"title"`                // 影视名称（解析结果；缺失时回退文件名）
	MediaType string `json:"media_type,omitempty"` // movie / episode（含解析结果时）
	Year      int    `json:"year,omitempty"`
	Season    int    `json:"season,omitempty"`
	Episode   int    `json:"episode,omitempty"`
	Engine    string `json:"engine,omitempty"` // onnx / regex（仅 AI 解析缓存）
	FileName  string `json:"file_name"`
	FilePath  string `json:"file_path,omitempty"`
	Status    string `json:"status,omitempty"`  // scan_status（仅文件扫描缓存）
	Backend   string `json:"backend,omitempty"` // webdav / smb（仅元数据缓存）
	FileSize  int64  `json:"file_size,omitempty"`
	HitCount  int64  `json:"hit_count,omitempty"` // 解析缓存累计命中次数
	UpdatedAt string `json:"updated_at"`
}

// cachedMediaInfo 从缓存 JSON 中提取片名与媒体类型等关键字段。
type cachedMediaInfo struct {
	Title   string `json:"title"`
	Type    string `json:"type"`
	Year    int    `json:"year"`
	Season  int    `json:"season"`
	Episode int    `json:"episode"`
}

func parseCachedMedia(raw string) cachedMediaInfo {
	var m cachedMediaInfo
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	return m
}

// handleCacheEntries 返回缓存明细（影视名称、来源、文件与更新时间），供「缓存内容」页逐条展示。
func (s *Server) handleCacheEntries(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, 405, "method not allowed")
		return
	}
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	if source == "" {
		source = "all"
	}
	if source != "all" && source != "parse" && source != "scan" && source != "metadata" {
		writeErr(w, 400, "来源必须是 all / parse / scan / metadata")
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	limit := 50
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n >= 1 && n <= 200 {
		limit = n
	}
	offset := 0
	if n, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && n > 0 {
		offset = n
	}
	items := []cacheEntryItem{}
	if s.cacheMgr != nil && s.cacheMgr.DB() != nil {
		if source == "all" || source == "parse" {
			rows, err := s.cacheMgr.DB().Query(`SELECT filename, result_json, engine_type, hit_count, last_used_at FROM ai_parse_cache`)
			if err == nil {
				for rows.Next() {
					var filename, resultJSON, engine string
					var hits, lastUsed int64
					if rows.Scan(&filename, &resultJSON, &engine, &hits, &lastUsed) == nil {
						m := parseCachedMedia(resultJSON)
						title := m.Title
						if title == "" {
							title = filename
						}
						items = append(items, cacheEntryItem{Source: "ai_parse", Title: title, MediaType: m.Type, Year: m.Year, Season: m.Season, Episode: m.Episode, Engine: engine, FileName: filename, HitCount: hits, UpdatedAt: time.Unix(lastUsed, 0).Format(time.RFC3339)})
					}
				}
				rows.Close()
			}
		}
		if source == "all" || source == "scan" {
			rows, err := s.cacheMgr.DB().Query(`SELECT file_path, file_name, file_size, scan_status, parsed_result_json, updated_at FROM file_scan_cache`)
			if err == nil {
				for rows.Next() {
					var path, name, status, parsed string
					var size, updated int64
					if rows.Scan(&path, &name, &size, &status, &parsed, &updated) == nil {
						m := parseCachedMedia(parsed)
						title := m.Title
						if title == "" {
							title = name
						}
						items = append(items, cacheEntryItem{Source: "file_scan", Title: title, MediaType: m.Type, Year: m.Year, Season: m.Season, Episode: m.Episode, FileName: name, FilePath: path, Status: status, FileSize: size, UpdatedAt: time.Unix(updated, 0).Format(time.RFC3339)})
					}
				}
				rows.Close()
			}
		}
		if source == "all" || source == "metadata" {
			rows, err := s.cacheMgr.DB().Query(`SELECT file_path, file_name, backend_type, file_size, updated_at FROM remote_metadata_cache`)
			if err == nil {
				for rows.Next() {
					var path, name, backend string
					var size, updated int64
					if rows.Scan(&path, &name, &backend, &size, &updated) == nil {
						items = append(items, cacheEntryItem{Source: "metadata", Title: name, FileName: name, FilePath: path, Backend: backend, FileSize: size, UpdatedAt: time.Unix(updated, 0).Format(time.RFC3339)})
					}
				}
				rows.Close()
			}
		}
	}
	if q != "" {
		filtered := make([]cacheEntryItem, 0, len(items))
		for _, it := range items {
			if strings.Contains(strings.ToLower(it.Title), q) || strings.Contains(strings.ToLower(it.FileName), q) || strings.Contains(strings.ToLower(it.FilePath), q) {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UpdatedAt > items[j].UpdatedAt })
	total := len(items)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	writeJSON(w, 200, map[string]any{"total": total, "items": items[offset:end]})
}

// tmdbCacheItem 是「TMDB 缓存」表格的一行：TMDB 片名、年份与 TMDB ID。
type tmdbCacheItem struct {
	Title         string `json:"title"`          // 查询时使用的片名
	ResolvedTitle string `json:"resolved_title"` // TMDB 返回并用于归档的片名
	Year          int    `json:"year"`
	TMDBID        int    `json:"tmdb_id"`
	HitCount      int64  `json:"hit_count,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"` // 最近使用时间
}

// handleTMDBCacheList 返回持久化的 TMDB 查询结果，供「TMDB 缓存」标签分页展示。
// 支持 q 按查询片名或 TMDB 片名搜索、limit（1-200，默认 50）与 offset。
func (s *Server) handleTMDBCacheList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, 405, "method not allowed")
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	limit := 50
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n >= 1 && n <= 200 {
		limit = n
	}
	offset := 0
	if n, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && n > 0 {
		offset = n
	}
	items := []tmdbCacheItem{}
	total := 0
	if s.cacheMgr != nil && s.cacheMgr.DB() != nil {
		db := s.cacheMgr.DB()
		where := ""
		args := []any{}
		if q != "" {
			where = ` WHERE instr(lower(title), ?) > 0 OR instr(lower(resolved_title), ?) > 0`
			args = append(args, q, q)
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM tmdb_cache`+where, args...).Scan(&total); err != nil {
			writeErr(w, 500, "读取 TMDB 缓存失败: "+err.Error())
			return
		}
		rows, err := db.Query(`SELECT title, resolved_title, year, tmdb_id, hit_count, last_used_at FROM tmdb_cache`+where+
			` ORDER BY last_used_at DESC, tmdb_id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
		if err != nil {
			writeErr(w, 500, "读取 TMDB 缓存失败: "+err.Error())
			return
		}
		defer rows.Close()
		for rows.Next() {
			var it tmdbCacheItem
			var lastUsed int64
			if err := rows.Scan(&it.Title, &it.ResolvedTitle, &it.Year, &it.TMDBID, &it.HitCount, &lastUsed); err != nil {
				writeErr(w, 500, "读取 TMDB 缓存失败: "+err.Error())
				return
			}
			if lastUsed > 0 {
				it.UpdatedAt = time.Unix(lastUsed, 0).Format(time.RFC3339)
			}
			items = append(items, it)
		}
		if err := rows.Err(); err != nil {
			writeErr(w, 500, "读取 TMDB 缓存失败: "+err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"total": total, "items": items})
}
