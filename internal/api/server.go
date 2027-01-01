// Package api 提供 REST API 与静态 WebUI 服务。
package api

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/cache"
	metacache "github.com/mediasorter/mediasorter/internal/cache/metadata"
	tmdbcache "github.com/mediasorter/mediasorter/internal/cache/tmdb"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/organize"
	"github.com/mediasorter/mediasorter/internal/scan"
	"github.com/mediasorter/mediasorter/internal/scheduler"
	"github.com/mediasorter/mediasorter/internal/store"
	"github.com/mediasorter/mediasorter/internal/tmdb"
)

//go:embed dist
var webFS embed.FS

// Server HTTP 服务。
type Server struct {
	cfg        *config.ConfigStore
	mgr        *store.Manager
	scanner    *scan.Scanner
	engine     *organize.Engine
	scheduler  *scheduler.Scheduler
	authToken  string         // 空表示不启用旧版令牌鉴权
	sessions   *authSessions  // Web 登录会话
	cacheMgr   *cache.Manager // 文件扫描缓存 + AI 解析缓存（按需打开 SQLite）
	cacheCfgMu sync.Mutex     // 串行化缓存配置的局部读取、合并与保存，避免并发保存丢失其他卡片的修改

	scanMu     chan struct{} // 防止并发扫描
	lastScanMu sync.Mutex
	lastScanAt time.Time

	// 每条规则的最近一次执行结果（供规则页状态列展示）
	ruleResultsMu sync.Mutex
	ruleResults   map[string]*RuleRunResult
	runningRuleID string

	// TMDB 客户端（按配置缓存，配置变更后自动重建）
	tmdbMu     sync.Mutex
	tmdbClient *tmdb.Client
	tmdbCfg    config.TMDBConfig

	// 规则预览串行锁（使用独立扫描器，不占用全局 scanMu）
	previewMu sync.Mutex
}

// RuleRunResult 一条规则最近一次执行的统计结果。
type RuleRunResult struct {
	Status     string `json:"status"` // running / done / failed
	Total      int    `json:"total"`
	Renamed    int    `json:"renamed"`
	Moved      int    `json:"moved"`
	Failed     int    `json:"failed"`
	FinishedAt string `json:"finished_at,omitempty"`
}

func NewServer(cfg *config.ConfigStore, mgr *store.Manager, sch *scheduler.Scheduler, authToken string) *Server {
	if sch == nil {
		sch = scheduler.New()
	}
	s := &Server{
		cfg:         cfg,
		mgr:         mgr,
		scanner:     scan.NewScanner(),
		engine:      organize.NewEngine(mgr, func() config.Config { return cfg.Get() }),
		scheduler:   sch,
		authToken:   authToken,
		sessions:    newAuthSessions(),
		cacheMgr:    cache.NewManager(cfg.Get().Cache, cfg.Get().DataDir),
		scanMu:      make(chan struct{}, 1),
		ruleResults: map[string]*RuleRunResult{},
	}
	// WebDAV / SMB 后端注册时自动套上元数据缓存装饰器（本地后端不受影响）。
	mgr.SetDecorator(func(b store.Backend) store.Backend {
		return metacache.Wrap(b, s.cacheMgr.Metadata())
	})
	return s
}

// Close 释放缓存数据库连接（优雅退出时调用）。
func (s *Server) Close() {
	if s != nil && s.cacheMgr != nil {
		_ = s.cacheMgr.Close()
	}
}

// Handler 返回根 http.Handler（含静态资源与 API）。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// 登录（免鉴权）
	mux.HandleFunc("/api/login", s.handleLogin)
	mux.HandleFunc("/api/logout", s.handleLogout)
	mux.HandleFunc("/api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("/api/auth/account", s.wrap(s.handleAuthAccount))
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	// API
	mux.HandleFunc("/api/status", s.wrap(s.handleStatus))
	mux.HandleFunc("/api/ai/info", s.wrap(s.handleAIInfo))
	mux.HandleFunc("/api/ai/models", s.wrap(s.handleAIModels))
	mux.HandleFunc("/api/tmdb", s.wrap(s.handleTMDB))
	mux.HandleFunc("/api/tmdb/test", s.wrap(s.handleTMDBTest))
	mux.HandleFunc("/api/tmdb/search", s.wrap(s.handleTMDBSearch))
	mux.HandleFunc("/api/storages", s.wrap(s.handleStorages))
	mux.HandleFunc("/api/storages/", s.wrap(s.handleStorageItem))
	mux.HandleFunc("/api/storages/test", s.wrap(s.handleStorageTest))
	mux.HandleFunc("/api/rules", s.wrap(s.handleRules))
	mux.HandleFunc("/api/rules/preview", s.wrap(s.handleRulePreview))
	mux.HandleFunc("/api/rules/", s.wrap(s.handleRuleItem))
	mux.HandleFunc("/api/schedules", s.wrap(s.handleSchedules))
	mux.HandleFunc("/api/schedules/", s.wrap(s.handleScheduleItem))
	mux.HandleFunc("/api/scan", s.wrap(s.handleScan))
	mux.HandleFunc("/api/scan/stop", s.wrap(s.handleScanStop))
	mux.HandleFunc("/api/prescan", s.wrap(s.handlePrescan))
	mux.HandleFunc("/api/cache/stats", s.wrap(s.handleCacheStats))
	mux.HandleFunc("/api/cache/entries", s.wrap(s.handleCacheEntries))
	mux.HandleFunc("/api/cache/tmdb", s.wrap(s.handleTMDBCacheList))
	mux.HandleFunc("/api/cache/clear", s.wrap(s.handleCacheClear))
	mux.HandleFunc("/api/duplicates", s.wrap(s.handleDuplicates))
	mux.HandleFunc("/api/logs", s.wrap(s.handleLogs))
	mux.HandleFunc("/api/organize", s.wrap(s.handleOrganize))
	mux.HandleFunc("/api/browse", s.wrap(s.handleBrowse))
	mux.HandleFunc("/api/config", s.wrap(s.handleConfig))

	// 静态 WebUI
	dist, err := fs.Sub(webFS, "dist")
	if err != nil {
		log.Printf("[web] 嵌入资源失败: %v", err)
	} else {
		fileServer := http.FileServer(http.FS(dist))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			// SPA fallback：非文件路径返回 index.html
			p := strings.TrimPrefix(r.URL.Path, "/")
			if p == "" {
				p = "index.html"
			}
			if _, err := fs.Stat(dist, p); err == nil {
				fileServer.ServeHTTP(w, r)
				return
			}
			http.ServeFileFS(w, r, dist, "index.html")
		})
	}
	return mux
}

func (s *Server) wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authenticated(r) {
			writeErr(w, http.StatusUnauthorized, "请先登录")
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

// ---------------------------------------------------------------------------
// handlers
// ---------------------------------------------------------------------------

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Get()
	enabled, next, last := s.scheduler.Status()
	scheduleCount := len(cfg.Schedules)
	enabledCount := 0
	for _, sc := range cfg.Schedules {
		if sc.Enabled {
			enabledCount++
		}
	}
	s.lastScanMu.Lock()
	lastScan := s.lastScanAt
	s.lastScanMu.Unlock()
	s.ruleResultsMu.Lock()
	ruleStatus := make(map[string]RuleRunResult, len(s.ruleResults))
	for k, v := range s.ruleResults {
		ruleStatus[k] = *v
	}
	runningRuleID := s.runningRuleID
	s.ruleResultsMu.Unlock()
	lastScheduleRun := lastFormat(last)
	if lastScheduleRun == "" {
		lastScheduleRun = latestConfigRun(cfg.Schedules)
	}
	writeJSON(w, 200, map[string]any{
		"version":            "1.0.0",
		"ai_ready":           ai.Ready(),
		"ai_engine":          aiEngineName(),
		"tmdb_enabled":       cfg.TMDB.Effective(),
		"tmdb_replace_title": cfg.TMDB.Effective() && cfg.TMDB.ReplaceTitle,
		"dir_title_fallback": cfg.TitleFallback.IsEnabled(),
		"dir_title_levels":   cfg.TitleFallback.Levels(),
		"scheduled":          enabled,
		"next_run":           nextFormat(next),
		"last_run":           lastScheduleRun,
		"schedule_count":     scheduleCount,
		"scheduled_count":    enabledCount,
		"last_scan":          lastScan.Format(time.RFC3339),
		"storages":           len(cfg.Storages),
		"rules":              len(cfg.Rules),
		"scanning":           len(s.scanMu) > 0,
		"running_rule_id":    runningRuleID,
		"rule_status":        ruleStatus,
	})
}

func aiEngineName() string {
	if ai.Ready() {
		return "onnx-cpu"
	}
	return "regex-fallback"
}

func nextFormat(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func lastFormat(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func (s *Server) handleAIInfo(w http.ResponseWriter, r *http.Request) {
	in, out, err := ai.ModelInfo()
	writeJSON(w, 200, map[string]any{
		"ready":        ai.Ready(),
		"engine":       aiEngineName(),
		"model_path":   s.cfg.Get().AI.ModelPath,
		"input_nodes":  in,
		"output_nodes": out,
		"error":        errString(err),
	})
}

type aiModelOption struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	File     string `json:"file,omitempty"`
	Size     int64  `json:"size"`
	SizeText string `json:"size_text"`
	ModTime  string `json:"mod_time"`
	Usable   bool   `json:"usable"`
	Reason   string `json:"reason,omitempty"`
	Selected bool   `json:"selected"`
}

type aiModelList struct {
	Dir         string          `json:"dir"`
	VocabReady  bool            `json:"vocab_ready"`
	UsableCount int             `json:"usable_count"`
	Models      []aiModelOption `json:"models"`
	Error       string          `json:"error,omitempty"`
}

// defaultAIModelsRoot 容器内模型卷的固定挂载点。
const defaultAIModelsRoot = "/models"

func dirHasOnnxFile(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".onnx") {
			return true
		}
	}
	return false
}

// aiModelsRootDir 模型根目录：容器内优先 /models；否则取当前模型文件所在目录，
// 若该目录没有 .onnx（说明 ModelPath 指向模型文件夹内部）则再向上取根。
func aiModelsRootDir(cfg config.Config) string {
	if st, err := os.Stat(defaultAIModelsRoot); err == nil && st.IsDir() {
		return defaultAIModelsRoot
	}
	modelPath := strings.TrimSpace(cfg.AI.ModelPath)
	if modelPath == "" {
		modelPath = defaultAIModelsRoot + "/model.onnx"
	}
	dir := filepath.Dir(modelPath)
	if !dirHasOnnxFile(dir) {
		if parent := filepath.Dir(dir); parent != dir {
			return parent
		}
	}
	return dir
}

func hasVocabAssets(dir string) bool {
	for _, name := range []string{"tokenizer.json", "vocab.json", "tokenizer/tokenizer.json", "vocab.txt"} {
		if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func formatModelSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// handleAIModels 扫描模型根目录：每个子文件夹即一个模型，名称跟随文件夹名；
// 根目录下散放的 .onnx 兼容旧布局，仍按文件名列出。
func (s *Server) handleAIModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cfg := s.cfg.Get()
	dir := aiModelsRootDir(cfg)
	resp := aiModelList{Dir: dir, Models: []aiModelOption{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		resp.Error = "读取模型目录失败: " + err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	selectedPath := filepath.Clean(strings.TrimSpace(cfg.AI.ModelPath))
	add := func(opt aiModelOption) {
		if filepath.Clean(opt.Path) == selectedPath {
			opt.Selected = true
		}
		if opt.Usable {
			resp.UsableCount++
			resp.VocabReady = true
		}
		resp.Models = append(resp.Models, opt)
	}
	// 模型文件夹：文件夹名即模型名
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			continue
		}
		fdir := filepath.Join(dir, name)
		sub, err := os.ReadDir(fdir)
		if err != nil {
			continue
		}
		var onnxFiles []string
		for _, e := range sub {
			if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".onnx") {
				onnxFiles = append(onnxFiles, e.Name())
			}
		}
		if len(onnxFiles) == 0 {
			continue
		}
		sort.Strings(onnxFiles)
		vocab := hasVocabAssets(fdir)
		for _, fname := range onnxFiles {
			info, err := os.Stat(filepath.Join(fdir, fname))
			if err != nil {
				continue
			}
			usable := info.Size() > 0 && vocab
			reason := ""
			if info.Size() <= 0 {
				reason = "模型文件为空"
			} else if !vocab {
				reason = "缺少词表文件 tokenizer.json / vocab.json"
			}
			add(aiModelOption{
				Name:     name,
				Path:     filepath.Join(fdir, fname),
				File:     fname,
				Size:     info.Size(),
				SizeText: formatModelSize(info.Size()),
				ModTime:  info.ModTime().Format(time.RFC3339),
				Usable:   usable,
				Reason:   reason,
			})
		}
	}
	// 根目录散放的 .onnx（旧布局兼容）
	looseVocab := hasVocabAssets(dir)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(name), ".onnx") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		usable := info.Size() > 0 && looseVocab
		reason := ""
		if info.Size() <= 0 {
			reason = "模型文件为空"
		} else if !looseVocab {
			reason = "缺少词表文件 tokenizer.json / vocab.json"
		}
		add(aiModelOption{
			Name:     name,
			Path:     filepath.Join(dir, name),
			Size:     info.Size(),
			SizeText: formatModelSize(info.Size()),
			ModTime:  info.ModTime().Format(time.RFC3339),
			Usable:   usable,
			Reason:   reason,
		})
	}
	writeJSON(w, http.StatusOK, resp)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---------------------------------------------------------------------------
// TMDB 设置与查询
// ---------------------------------------------------------------------------

const maskedSecret = "******"

func tmdbView(cfg config.TMDBConfig) map[string]any {
	status := "未启用"
	if cfg.Enabled {
		switch {
		case strings.TrimSpace(cfg.APIKey) == "":
			status = "已启用，但未配置 API Key"
		default:
			status = "已启用"
		}
	} else if strings.TrimSpace(cfg.APIKey) != "" {
		status = "已配置 API Key（未启用）"
	}
	return map[string]any{
		"enabled":       cfg.Enabled,
		"replace_title": cfg.ReplaceTitle,
		"api_key":       cfg.MaskedAPIKey(),
		"api_key_set":   cfg.APIKey != "",
		"language":      cfg.Language,
		"status":        status,
	}
}

// tmdbBaseURL 允许用 TMDB_BASE_URL 环境变量覆盖 TMDB API 地址（如镜像/测试）。
func tmdbBaseURL() string {
	return strings.TrimSpace(os.Getenv("TMDB_BASE_URL"))
}

func (s *Server) tmdbClientFor(cfg config.Config) *tmdb.Client {
	s.tmdbMu.Lock()
	defer s.tmdbMu.Unlock()
	if s.tmdbClient != nil && s.tmdbCfg == cfg.TMDB {
		return s.tmdbClient
	}
	s.tmdbCfg = cfg.TMDB
	s.tmdbClient = tmdb.NewClient(tmdb.Config{
		APIKey:   cfg.TMDB.APIKey,
		Language: cfg.TMDB.Language,
		BaseURL:  tmdbBaseURL(),
	})
	return s.tmdbClient
}

// applyTMDBResult 把 TMDB 查询结果应用到解析出的媒体信息上。
// 手动修改的片名优先级最高；仅在替换开关开启且结果片名不同的时候替换，
// 原片名保留在 OriginalTitle。没有年份线索时使用 TMDB 返回的年份。
func applyTMDBResult(info *ai.MediaInfo, cfg config.TMDBConfig, res tmdb.Result) {
	if cfg.ReplaceTitle && res.Title != "" && res.Title != info.Title && !info.ManualTitle {
		info.OriginalTitle = info.Title
		info.Title = res.Title
	}
	info.TMDBID = res.TMDBID
	if info.Year == 0 && res.Year > 0 {
		info.Year = res.Year
	}
}

// titleResolverFor 构造「先查 TMDB、命中才继续；可选将识别片名替换为译名」的片名校验回调。
// 扫描与预览共用同一套逻辑，避免两者行为不一致。启用缓存时优先复用持久化的命中结果：
// 即使没有配置 API Key，已缓存的片名、年份与 ID 仍然可以应用；缓存未命中又没有 Key 时，
// 保持原有行为不做 TMDB 校验。只有未命中且配置了 Key 才请求 TMDB API。
func (s *Server) titleResolverFor(cfg config.Config, logWarn bool) func(context.Context, *ai.MediaInfo) (bool, string) {
	if !cfg.TMDB.Enabled {
		return nil
	}
	cacheSvc := s.cacheMgr.TMDB()
	keyMissing := strings.TrimSpace(cfg.TMDB.APIKey) == ""
	if keyMissing && cacheSvc == nil {
		if logWarn {
			s.engine.AddSystemLog("warning", "已启用 TMDB 片名校验，但尚未在「TMDB 设置」中填写 API Key，本次跳过 TMDB 校验")
		}
		return nil
	}
	var client *tmdb.Client
	if !keyMissing {
		client = s.tmdbClientFor(cfg)
	}
	var warnOnce sync.Once
	warnNoKey := func() {
		warnOnce.Do(func() {
			log.Printf("[TMDBCache] TMDB API Key 未配置，缓存未命中时跳过 TMDB 校验")
			if logWarn {
				s.engine.AddSystemLog("warning", "已启用 TMDB 片名校验，但尚未在「TMDB 设置」中填写 API Key，缓存未命中的文件本次跳过 TMDB 校验")
			}
		})
	}
	return func(ctx context.Context, info *ai.MediaInfo) (bool, string) {
		req := tmdbcache.Request{
			Title:     info.Title,
			MediaType: info.Type,
			YearHint:  info.Year,
			Language:  cfg.TMDB.Language,
		}
		var (
			res tmdb.Result
			err error
		)
		if keyMissing {
			// 无 Key 时只读缓存：命中照常应用，未命中沿用「跳过 TMDB 校验」的旧行为。
			if cacheSvc == nil {
				return true, ""
			}
			cached, ok := cacheSvc.Get(ctx, req)
			if !ok {
				warnNoKey()
				return true, ""
			}
			res = cached
		} else {
			compute := func() (tmdb.Result, error) {
				return client.Lookup(ctx, info.Title, info.Type, info.Year)
			}
			if cacheSvc != nil {
				res, err = cacheSvc.Lookup(ctx, req, compute)
			} else {
				res, err = compute()
			}
		}
		if err != nil {
			return false, "TMDB 查询失败：" + err.Error()
		}
		if !res.Found {
			return false, res.Reason
		}
		applyTMDBResult(info, cfg.TMDB, res)
		return true, ""
	}
}

// resolveTMDBKey 从请求中取 API Key：表单新值优先，留空或掩码时回退到已保存的 Key。
func (s *Server) resolveTMDBKey(input string) string {
	key := strings.TrimSpace(input)
	if key == "" || key == maskedSecret {
		return strings.TrimSpace(s.cfg.Get().TMDB.APIKey)
	}
	return key
}

func (s *Server) handleTMDB(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, tmdbView(s.cfg.Get().TMDB))
	case http.MethodPut:
		var body struct {
			Enabled      *bool   `json:"enabled"`
			ReplaceTitle *bool   `json:"replace_title"`
			APIKey       *string `json:"api_key"`
			Language     *string `json:"language"`
		}
		if err := readJSON(r, &body); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		var updated config.TMDBConfig
		err := s.cfg.Update(func(c *config.Config) {
			updated = c.TMDB
			if body.Enabled != nil {
				updated.Enabled = *body.Enabled
			}
			if body.ReplaceTitle != nil {
				updated.ReplaceTitle = *body.ReplaceTitle
			}
			if body.APIKey != nil {
				key := strings.TrimSpace(*body.APIKey)
				if key != "" && key != maskedSecret {
					updated.APIKey = key
				}
			}
			if body.Language != nil {
				lang := strings.TrimSpace(*body.Language)
				if lang != "" {
					updated.Language = lang
				} else {
					updated.Language = "zh-CN"
				}
			}
			if updated.Language == "" {
				updated.Language = "zh-CN"
			}
			c.TMDB = updated
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.tmdbMu.Lock()
		s.tmdbClient = nil
		s.tmdbMu.Unlock()
		s.engine.AddSystemLog("info", fmt.Sprintf("更新 TMDB 设置：片名校验=%v，中文名替换=%v，中文语言=%s", updated.Enabled, updated.ReplaceTitle, updated.Language))
		writeJSON(w, 200, tmdbView(updated))
	default:
		writeErr(w, 405, "method not allowed")
	}
}

func (s *Server) handleTMDBTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		APIKey string `json:"api_key"`
	}
	_ = readJSON(r, &body)
	key := s.resolveTMDBKey(body.APIKey)
	if key == "" {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "请先填写 TMDB API Key"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	username, err := tmdb.TestKey(ctx, key, tmdbBaseURL())
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "username": username})
}

func (s *Server) handleTMDBSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		Title     string `json:"title"`
		MediaType string `json:"media_type"`
		Year      int    `json:"year"`
		APIKey    string `json:"api_key"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	key := s.resolveTMDBKey(body.APIKey)
	if key == "" {
		writeErr(w, 400, "请先配置 TMDB API Key")
		return
	}
	cfg := s.cfg.Get()
	client := tmdb.NewClient(tmdb.Config{APIKey: key, Language: cfg.TMDB.Language, BaseURL: tmdbBaseURL()})
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	res, err := client.Lookup(ctx, body.Title, body.MediaType, body.Year)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleStorages(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.cfg.Get()
		// 脱敏
		out := make([]config.Storage, len(cfg.Storages))
		for i, st := range cfg.Storages {
			out[i] = st
			out[i].Password = ""
			out[i].Pass = ""
			out[i].Token = ""
		}
		writeJSON(w, 200, out)
	case http.MethodPost:
		var st config.Storage
		if err := readJSON(r, &st); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if st.ID == "" {
			st.ID = fmt.Sprintf("st-%d", time.Now().UnixNano()%1000000)
		}
		if st.Name == "" {
			st.Name = st.ID
		}
		err := s.cfg.Update(func(c *config.Config) {
			c.Storages = append(c.Storages, st)
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.mgr.SyncAll(s.cfg.Get().Storages); err != nil {
			log.Printf("[store] 部分存储初始化失败: %v", err)
		}
		if st.Enabled {
			if _, ok := s.mgr.Get(st.ID); !ok {
				writeErr(w, 500, "保存成功但该存储后端初始化失败，请检查该存储配置")
				return
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		writeErr(w, 405, "method not allowed")
	}
}

func (s *Server) handleStorageItem(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/storages/")
	if id == "" || strings.Contains(id, "/") {
		writeErr(w, 400, "bad id")
		return
	}
	switch r.Method {
	case http.MethodPut:
		var st config.Storage
		if err := readJSON(r, &st); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		st.ID = id
		err := s.cfg.Update(func(c *config.Config) {
			for i := range c.Storages {
				if c.Storages[i].ID == id {
					// 保留原密码（若未提供新密码）
					if st.Password == "" {
						st.Password = c.Storages[i].Password
					}
					if st.Pass == "" {
						st.Pass = c.Storages[i].Pass
					}
					if st.Token == "" {
						st.Token = c.Storages[i].Token
					}
					c.Storages[i] = st
					return
				}
			}
			c.Storages = append(c.Storages, st)
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.mgr.SyncAll(s.cfg.Get().Storages); err != nil {
			log.Printf("[store] 部分存储初始化失败: %v", err)
		}
		if st.Enabled {
			if _, ok := s.mgr.Get(id); !ok {
				writeErr(w, 500, "保存成功但该存储后端初始化失败，请检查该存储配置")
				return
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	case http.MethodDelete:
		err := s.cfg.Update(func(c *config.Config) {
			out := c.Storages[:0]
			for _, st := range c.Storages {
				if st.ID != id {
					out = append(out, st)
				}
			}
			c.Storages = out
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.mgr.Remove(id)
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		writeErr(w, 405, "method not allowed")
	}
}

func (s *Server) handleStorageTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var st config.Storage
	if err := readJSON(r, &st); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 卡片菜单「测试连接」和编辑弹窗不回传已保存密码；按存储 ID 补回服务端保存的凭证再测试。
	if st.ID != "" {
		for _, saved := range s.cfg.Get().Storages {
			if saved.ID != st.ID {
				continue
			}
			if st.Password == "" {
				st.Password = saved.Password
			}
			if st.Pass == "" {
				st.Pass = saved.Pass
			}
			if st.Token == "" {
				st.Token = saved.Token
			}
			break
		}
	}
	b, err := store.New(st)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	defer b.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := b.Ping(ctx); err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ruleTemplatesUseTMDB 检查规则的目录/文件名模板（含旧版通用字段）是否引用了 tmdb_id 变量。
func ruleTemplatesUseTMDB(rule *config.Rule) bool {
	for _, tpl := range []string{
		rule.DirTemplate, rule.DirTemplateMovie, rule.DirTemplateEpisode,
		rule.NameTemplate, rule.NameTemplateMovie, rule.NameTemplateEpisode,
	} {
		if strings.Contains(tpl, "{{tmdb_id}}") || strings.Contains(tpl, "{{{tmdb_id}}}") {
			return true
		}
	}
	return false
}

// validateRuleTMDBUsage TMDB 未启用时禁止模板引用 {{tmdb_id}}，前后端一致拦截。
func validateRuleTMDBUsage(rule *config.Rule, cfg config.Config) error {
	if !cfg.TMDB.Effective() && ruleTemplatesUseTMDB(rule) {
		return fmt.Errorf("TMDB 校验未启用，模板中不能使用 {{tmdb_id}}；请先在「TMDB 设置」中启用并填写 API Key，或从模板中移除该变量")
	}
	return nil
}

func (s *Server) handleRules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, s.cfg.Get().Rules)
	case http.MethodPost:
		var rule config.Rule
		if err := readJSON(r, &rule); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("r-%d", time.Now().UnixNano()%1000000)
		}
		if err := validateRuleTMDBUsage(&rule, s.cfg.Get()); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		err := s.cfg.Update(func(c *config.Config) {
			c.Rules = append(c.Rules, rule)
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.engine.AddSystemLog("info", fmt.Sprintf("新建整理规则「%s」", ruleNameOrID(rule.Name, rule.ID)))
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		writeErr(w, 405, "method not allowed")
	}
}

func (s *Server) handleRuleItem(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/rules/")
	switch r.Method {
	case http.MethodPut:
		var rule config.Rule
		if err := readJSON(r, &rule); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		rule.ID = id
		if err := validateRuleTMDBUsage(&rule, s.cfg.Get()); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		err := s.cfg.Update(func(c *config.Config) {
			for i := range c.Rules {
				if c.Rules[i].ID == id {
					c.Rules[i] = rule
					return
				}
			}
			c.Rules = append(c.Rules, rule)
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.engine.AddSystemLog("info", fmt.Sprintf("更新整理规则「%s」", ruleNameOrID(rule.Name, rule.ID)))
		writeJSON(w, 200, map[string]any{"ok": true})
	case http.MethodDelete:
		cfgBefore := s.cfg.Get()
		removedName := id
		removedSchedules := 0
		for _, ru := range cfgBefore.Rules {
			if ru.ID == id {
				removedName = ruleNameOrID(ru.Name, ru.ID)
			}
		}
		for _, sc := range cfgBefore.Schedules {
			if sc.RuleID == id {
				removedSchedules++
			}
		}
		err := s.cfg.Update(func(c *config.Config) {
			out := c.Rules[:0]
			for _, ru := range c.Rules {
				if ru.ID != id {
					out = append(out, ru)
				}
			}
			c.Rules = out
			// 一条定时任务绑定一条规则：规则被删除时一并清理其定时任务，避免孤儿任务。
			schedOut := c.Schedules[:0]
			for _, sc := range c.Schedules {
				if sc.RuleID != id {
					schedOut = append(schedOut, sc)
				}
			}
			c.Schedules = schedOut
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.syncScheduler(); err != nil {
			writeErr(w, 500, "同步定时任务失败: "+err.Error())
			return
		}
		s.engine.AddSystemLog("info", fmt.Sprintf("删除整理规则「%s」，同步删除 %d 条定时任务", removedName, removedSchedules))
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		writeErr(w, 405, "method not allowed")
	}
}

type scheduleView struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	TaskType        string `json:"task_type"`
	RuleID          string `json:"rule_id"`
	ScanScope       string `json:"scan_scope"`
	RuleName        string `json:"rule_name"`
	RuleEnabled     bool   `json:"rule_enabled"`
	TriggerType     string `json:"trigger_type"`
	DailyTime       string `json:"daily_time"`
	IntervalMinutes int    `json:"interval_minutes"`
	Cron            string `json:"cron"`
	Enabled         bool   `json:"enabled"`
	Running         bool   `json:"running"`
	NextRun         string `json:"next_run"`
	LastRun         string `json:"last_run"`
}

func latestConfigRun(schedules []config.Schedule) string {
	var latest time.Time
	raw := ""
	for _, sc := range schedules {
		if sc.LastRun == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, sc.LastRun)
		if err == nil && (latest.IsZero() || t.After(latest)) {
			latest = t
			raw = sc.LastRun
		}
	}
	return raw
}

func ruleNameOrID(name, id string) string {
	if n := strings.TrimSpace(name); n != "" {
		return n
	}
	return id
}

func ruleNameByID(cfg config.Config, id string) string {
	for _, rule := range cfg.Rules {
		if rule.ID == id {
			return ruleNameOrID(rule.Name, rule.ID)
		}
	}
	return id
}

func (s *Server) scheduleViews(cfg config.Config) []scheduleView {
	rules := make(map[string]config.Rule, len(cfg.Rules))
	for _, rule := range cfg.Rules {
		rules[rule.ID] = rule
	}
	runtime := s.scheduler.TaskStatuses()
	views := make([]scheduleView, 0, len(cfg.Schedules))
	for _, sc := range cfg.Schedules {
		rule, ok := rules[sc.RuleID]
		v := scheduleView{
			ID:              sc.ID,
			Name:            sc.Name,
			TaskType:        sc.TaskType,
			RuleID:          sc.RuleID,
			ScanScope:       sc.ScanScope,
			RuleName:        rule.Name,
			RuleEnabled:     ok && rule.Enabled,
			TriggerType:     sc.TriggerType,
			DailyTime:       sc.DailyTime,
			IntervalMinutes: sc.IntervalMinutes,
			Cron:            sc.Cron,
			Enabled:         sc.Enabled,
			LastRun:         sc.LastRun,
		}
		if !ok {
			v.RuleName = "（整理规则不存在）"
		}
		if v.TaskType == config.ScheduleTaskPrescan {
			v.RuleName = "只更新缓存，不移动文件（范围：" + scanScopeLabel(cfg, sc.ScanScope) + "）"
			v.RuleEnabled = true
		}
		if st, ok := runtime[sc.ID]; ok {
			v.Running = st.Running
			if !st.NextRun.IsZero() {
				v.NextRun = st.NextRun.Format(time.RFC3339)
			}
			if !st.LastRun.IsZero() {
				v.LastRun = st.LastRun.Format(time.RFC3339)
			}
		}
		views = append(views, v)
	}
	return views
}

// validateScheduleInput 校验创建/修改定时任务时绑定的整理规则与触发时间。
func (s *Server) validateScheduleInput(task *config.Schedule) error {
	task.Name = strings.TrimSpace(task.Name)
	if len([]rune(task.Name)) > 40 {
		return fmt.Errorf("任务名称不能超过 40 个字符")
	}
	task.TaskType = strings.TrimSpace(task.TaskType)
	if task.TaskType == "" {
		task.TaskType = config.ScheduleTaskOrganize
	}
	if task.TaskType != config.ScheduleTaskOrganize && task.TaskType != config.ScheduleTaskPrescan {
		return fmt.Errorf("不支持的任务类型: %s", task.TaskType)
	}
	if task.TaskType == config.ScheduleTaskPrescan {
		// 预扫描范围："storageID:路径"；为空兼容旧任务（全部存储）。存储必须存在。
		task.ScanScope = strings.TrimSpace(task.ScanScope)
		if task.ScanScope != "" {
			sid, _ := splitSourcePrefix(task.ScanScope)
			if sid == "" {
				return fmt.Errorf("扫描范围格式应为 存储ID:路径")
			}
			found := false
			for _, st := range s.cfg.Get().Storages {
				if st.ID == sid {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("扫描范围的存储不存在: %s", sid)
			}
		}
	} else {
		task.ScanScope = ""
	}
	task.RuleID = strings.TrimSpace(task.RuleID)
	if task.TaskType == config.ScheduleTaskPrescan {
		// 预扫描任务不绑定整理规则，只遍历并更新缓存。
		task.RuleID = ""
	} else {
		if task.RuleID == "" {
			return fmt.Errorf("请选择要绑定的整理规则")
		}
		found := false
		for _, rule := range s.cfg.Get().Rules {
			if rule.ID == task.RuleID {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("所选整理规则不存在")
		}
	}
	rawTrigger := strings.TrimSpace(task.TriggerType)
	if rawTrigger == "" && strings.TrimSpace(task.Cron) == "" && strings.TrimSpace(task.DailyTime) == "" && task.IntervalMinutes == 0 {
		return fmt.Errorf("请选择触发方式并设置时间")
	}
	if err := config.NormalizeScheduleTrigger(task); err != nil {
		return err
	}
	if task.TriggerType == config.ScheduleTriggerDaily || task.TriggerType == config.ScheduleTriggerCron {
		if err := scheduler.ValidateCron(task.Cron); err != nil {
			return fmt.Errorf("cron 表达式无效: %w", err)
		}
	}
	return nil
}

func nextScheduleID(schedules []config.Schedule) string {
	for n := time.Now().UnixNano(); ; n++ {
		id := fmt.Sprintf("sch-%d", n)
		used := false
		for _, sc := range schedules {
			if sc.ID == id {
				used = true
				break
			}
		}
		if !used {
			return id
		}
	}
}

func (s *Server) handleSchedules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, s.scheduleViews(s.cfg.Get()))
	case http.MethodPost:
		var task config.Schedule
		if err := readJSON(r, &task); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if err := s.validateScheduleInput(&task); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cfg := s.cfg.Get()
		task.ID = strings.TrimSpace(task.ID)
		if task.ID == "" {
			task.ID = nextScheduleID(cfg.Schedules)
		} else {
			for _, sc := range cfg.Schedules {
				if sc.ID == task.ID {
					writeErr(w, 400, "定时任务 ID 已存在")
					return
				}
			}
		}
		task.LastRun = ""
		if err := s.cfg.Update(func(c *config.Config) {
			c.Schedules = append(c.Schedules, task)
		}); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.syncScheduler(); err != nil {
			writeErr(w, 500, "同步定时任务失败: "+err.Error())
			return
		}
		if task.TaskType == config.ScheduleTaskPrescan {
			s.engine.AddSystemLog("info", "新建定时预扫描任务（只更新缓存，不移动文件）")
		} else {
			s.engine.AddSystemLog("info", fmt.Sprintf("新建定时任务，绑定整理规则「%s」", ruleNameByID(s.cfg.Get(), task.RuleID)))
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": task.ID})
	default:
		writeErr(w, 405, "method not allowed")
	}
}

func (s *Server) handleScheduleItem(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/schedules/"))
	if id == "" || strings.Contains(id, "/") {
		writeErr(w, 404, "定时任务不存在")
		return
	}
	found := false
	oldRuleID := ""
	oldTaskType := ""
	for _, sc := range s.cfg.Get().Schedules {
		if sc.ID == id {
			found = true
			oldRuleID = sc.RuleID
			oldTaskType = sc.TaskType
			break
		}
	}
	if !found {
		writeErr(w, 404, "定时任务不存在")
		return
	}

	switch r.Method {
	case http.MethodPut:
		var task config.Schedule
		if err := readJSON(r, &task); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if err := s.validateScheduleInput(&task); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		task.ID = id
		err := s.cfg.Update(func(c *config.Config) {
			for i := range c.Schedules {
				if c.Schedules[i].ID == id {
					task.LastRun = c.Schedules[i].LastRun
					c.Schedules[i] = task
					return
				}
			}
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.syncScheduler(); err != nil {
			writeErr(w, 500, "同步定时任务失败: "+err.Error())
			return
		}
		s.engine.AddSystemLog("info", fmt.Sprintf("更新定时任务，绑定整理规则「%s」", ruleNameByID(s.cfg.Get(), task.RuleID)))
		writeJSON(w, 200, map[string]any{"ok": true})
	case http.MethodDelete:
		err := s.cfg.Update(func(c *config.Config) {
			out := c.Schedules[:0]
			for _, sc := range c.Schedules {
				if sc.ID != id {
					out = append(out, sc)
				}
			}
			c.Schedules = out
		})
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.syncScheduler(); err != nil {
			writeErr(w, 500, "同步定时任务失败: "+err.Error())
			return
		}
		if oldTaskType == config.ScheduleTaskPrescan {
			s.engine.AddSystemLog("info", "删除定时预扫描任务")
		} else {
			s.engine.AddSystemLog("info", fmt.Sprintf("删除定时任务（原绑定整理规则「%s」）", ruleNameByID(s.cfg.Get(), oldRuleID)))
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		writeErr(w, 405, "method not allowed")
	}
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		DryRun         *bool             `json:"dry_run"`
		RuleID         string            `json:"rule_id"`
		TitleOverrides map[string]string `json:"title_overrides"`
		ExcludeSources []string          `json:"exclude_sources"`
	}
	_ = readJSON(r, &body)
	dry := body.DryRun != nil && *body.DryRun
	ruleID := strings.TrimSpace(body.RuleID)
	overrides := normalizeTitleOverrides(body.TitleOverrides)
	excludes := normalizeExcludes(body.ExcludeSources)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Hour)
		defer cancel()
		s.scanAndOrganizeFull(ctx, dry, ruleID, overrides, excludes)
	}()
	writeJSON(w, 200, map[string]any{"ok": true, "message": "扫描已在后台启动"})
}

func (s *Server) handleScanStop(w http.ResponseWriter, r *http.Request) {
	// 扫描通过 context 控制；此处仅提示（简化实现）
	writeJSON(w, 200, map[string]any{"ok": true, "message": "扫描将在当前文件完成后停止"})
}

func (s *Server) handleDuplicates(w http.ResponseWriter, r *http.Request) {
	groups := s.scanner.Index.Groups()
	out := make([]map[string]any, 0, len(groups))
	for k, files := range groups {
		out = append(out, map[string]any{"key": k, "files": files})
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	logs := s.engine.Logs()
	if ruleID := strings.TrimSpace(r.URL.Query().Get("rule_id")); ruleID != "" {
		filtered := make([]organize.Action, 0, len(logs))
		for _, a := range logs {
			if a.RuleID == ruleID {
				filtered = append(filtered, a)
			}
		}
		logs = filtered
	}
	writeJSON(w, 200, logs)
}

func (s *Server) handleOrganize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		DryRun bool `json:"dry_run"`
	}
	_ = readJSON(r, &body)
	actions, err := s.engine.Run(r.Context(), s.scanner.Index, body.DryRun)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, actions)
}

func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("storage")
	dir := r.URL.Query().Get("path")
	b, ok := s.mgr.Get(sid)
	if !ok {
		writeErr(w, 404, "存储不存在")
		return
	}
	// 本地存储的浏览路径是存储根目录下的相对路径；前导 / 仅用于界面展示，不能当作系统绝对路径。
	if b.Type() == "local" {
		dir = strings.TrimPrefix(store.CleanPath(dir), "/")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	entries, err := b.List(ctx, dir)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, entries)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.cfg.Get()
		// 必须深拷贝存储切片后再脱敏；Get() 返回的是浅拷贝，直接改会把 ConfigStore 里的真实密码/令牌清空，
		// 后续任意保存配置就会把空密码写回磁盘。
		cfg.Storages = append([]config.Storage(nil), cfg.Storages...)
		for i := range cfg.Storages {
			cfg.Storages[i].Password = ""
			cfg.Storages[i].Pass = ""
			cfg.Storages[i].Token = ""
		}
		if cfg.TMDB.APIKey != "" {
			cfg.TMDB.APIKey = maskedSecret
		}
		cfg.Auth.PasswordHash = ""
		writeJSON(w, 200, cfg)
	case http.MethodPut:
		var patch struct {
			DataDir       *string                     `json:"data_dir"`
			MaxMoveMB     *int64                      `json:"max_move_mb"`
			AI            *config.AIConfig            `json:"ai"`
			TMDB          *config.TMDBConfig          `json:"tmdb"`
			TitleFallback *config.TitleFallbackConfig `json:"title_fallback"`
			Cache         *cacheConfigPatch           `json:"cache"`
			Listen        *string                     `json:"listen"`
		}
		if err := readJSON(r, &patch); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if patch.Cache != nil {
			// 局部保存需对“读取当前配置→合并→写盘”整个流程加锁，避免并发保存互相覆盖。
			s.cacheCfgMu.Lock()
		}
		var cacheNext config.CacheConfig
		if patch.Cache != nil {
			cur := s.cfg.Get()
			cacheNext = cur.Cache
			patch.Cache.merge(&cacheNext)
			if err := validateCacheConfig(cacheNext, cur.Cache); err != nil {
				s.cacheCfgMu.Unlock()
				writeErr(w, 400, err.Error())
				return
			}
		}
		err := s.cfg.Update(func(c *config.Config) {
			if patch.DataDir != nil {
				c.DataDir = *patch.DataDir
			}
			if patch.MaxMoveMB != nil {
				c.MaxMoveMB = *patch.MaxMoveMB
			}
			if patch.AI != nil {
				c.AI = *patch.AI
			}
			if patch.TMDB != nil {
				next := *patch.TMDB
				if key := strings.TrimSpace(next.APIKey); key == "" || key == maskedSecret {
					next.APIKey = c.TMDB.APIKey
				}
				if strings.TrimSpace(next.Language) == "" {
					next.Language = "zh-CN"
				}
				c.TMDB = next
			}
			if patch.TitleFallback != nil {
				c.TitleFallback = *patch.TitleFallback
			}
			if patch.Cache != nil {
				c.Cache = cacheNext
			}
		})
		if err != nil {
			if patch.Cache != nil {
				s.cacheCfgMu.Unlock()
			}
			writeErr(w, 500, err.Error())
			return
		}
		if patch.AI != nil {
			s.engine.AddSystemLog("info", fmt.Sprintf("更新识别模型配置：%s（线程数 %d）", patch.AI.ModelPath, patch.AI.Threads))
		}
		if patch.TMDB != nil {
			s.tmdbMu.Lock()
			s.tmdbClient = nil
			s.tmdbMu.Unlock()
			s.engine.AddSystemLog("info", fmt.Sprintf("更新 TMDB 设置：片名校验=%v，中文名替换=%v，中文语言=%s", patch.TMDB.Enabled, patch.TMDB.ReplaceTitle, patch.TMDB.Language))
		}
		if patch.TitleFallback != nil {
			s.engine.AddSystemLog("info", fmt.Sprintf("更新目录名补片名规则：启用=%v，最多向上读取 %d 层", patch.TitleFallback.IsEnabled(), patch.TitleFallback.Levels()))
		}
		if patch.Cache != nil {
			// 保存后立即热更新缓存服务：开关/增量/引擎缓存下一轮扫描生效，容量与保留天数立即清理。
			if s.cacheMgr != nil {
				s.cacheMgr.UpdateConfig(cacheNext)
			}
			// 保持锁到热更新完成，避免并发保存时较旧配置最后写入缓存服务。
			s.cacheCfgMu.Unlock()
			s.engine.AddSystemLog("info", fmt.Sprintf("更新缓存设置：总开关=%v，文件扫描=%v（增量=%v、缺失检测=%v、核对间隔=%ds、缺失记录保留=%d天），解析缓存=%v（规则=%v、ONNX=%v、最大记录=%d、保存=%d天）",
				cacheNext.Enabled, cacheNext.FileScan.Enabled, cacheNext.FileScan.Incremental, cacheNext.FileScan.DetectMissing,
				cacheNext.FileScan.VerifyInterval, cacheNext.FileScan.MissingRetentionDays,
				cacheNext.AIParse.Enabled, cacheNext.AIParse.CacheRuleParser, cacheNext.AIParse.CacheONNXParser,
				cacheNext.AIParse.MaxEntries, cacheNext.AIParse.RetentionDays)+
				fmt.Sprintf("，TMDB 缓存=%v（持久化=%v），远程元数据=%v（有效期=%ds）", cacheNext.TMDB.Enabled, cacheNext.TMDB.Persist, cacheNext.Metadata.Enabled, cacheNext.Metadata.TTLSeconds))
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		writeErr(w, 405, "method not allowed")
	}
}

func readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)) // 最多 1MB
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, v)
}

// ScanAndOrganize 执行一次完整扫描+整理（供调度器与手动触发共用）。
func (s *Server) ScanAndOrganize(ctx context.Context, dryRun bool) {
	s.scanAndOrganize(ctx, dryRun, "")
}

// splitSourcePrefix 解析规则 source_dir 中的 "storageID:路径" 前缀。
func splitSourcePrefix(sourceDir string) (string, string) {
	sourceDir = strings.TrimSpace(sourceDir)
	if sourceDir == "" {
		return "", ""
	}
	i := strings.IndexByte(sourceDir, ':')
	if i <= 1 {
		return "", sourceDir
	}
	cand := sourceDir[:i]
	for _, r := range cand {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return "", sourceDir
		}
	}
	return cand, sourceDir[i+1:]
}

func (s *Server) setRuleResult(id string, res *RuleRunResult) {
	s.ruleResultsMu.Lock()
	defer s.ruleResultsMu.Unlock()
	if s.ruleResults == nil {
		s.ruleResults = map[string]*RuleRunResult{}
	}
	s.ruleResults[id] = res
}

// scanAndOrganize 执行一次扫描+整理。ruleID 非空时仅执行该规则并缩小扫描范围。
func (s *Server) scanAndOrganize(ctx context.Context, dryRun bool, ruleID string) {
	s.scanAndOrganizeWithOverrides(ctx, dryRun, ruleID, nil)
}

// normalizeTitleOverrides 清理手动片名覆盖表：键为源文件引用，值为非空片名。
func normalizeTitleOverrides(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// normalizeExcludes 清理预览中删除（排除）的源文件引用集合：去空白、去重。
// key 为 "storageID:存储内路径"，与扫描器 TitleOverrides 使用同一引用格式。
func normalizeExcludes(in []string) map[string]bool {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]bool, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out[v] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// scanAndOrganizeWithOverrides 与 scanAndOrganize 相同，但可携带预览中手动修改的片名，
// 这些片名会覆盖自动识别结果，并作为 TMDB 查询与最终命名的首选片名。
func (s *Server) scanAndOrganizeWithOverrides(ctx context.Context, dryRun bool, ruleID string, titleOverrides map[string]string) {
	s.scanAndOrganizeFull(ctx, dryRun, ruleID, titleOverrides, nil)
}

// scanAndOrganizeFull 与 scanAndOrganizeWithOverrides 相同，但可再携带预览中删除（排除）的
// 文件引用集合；被排除的文件不参与本次整理，源文件保留，不会被移动、重命名或删除。
func (s *Server) scanAndOrganizeFull(ctx context.Context, dryRun bool, ruleID string, titleOverrides map[string]string, excludeSources map[string]bool) {
	// 防止并发
	select {
	case s.scanMu <- struct{}{}:
		defer func() { <-s.scanMu }()
	default:
		log.Printf("[scan] 已有扫描在运行，跳过")
		s.engine.AddSystemLog("warning", "已有扫描或整理任务正在运行，本次触发已跳过")
		return
	}
	s.lastScanMu.Lock()
	s.lastScanAt = time.Now()
	s.lastScanMu.Unlock()
	cfg := s.cfg.Get()

	// 确定本次要执行的规则列表与扫描范围
	var rules []config.Rule
	var onlySID, onlyDir string
	if ruleID != "" {
		found := false
		for _, ru := range cfg.Rules {
			if ru.ID == ruleID {
				rules = []config.Rule{ru}
				onlySID, onlyDir = splitSourcePrefix(ru.SourceDir)
				found = true
				break
			}
		}
		if !found {
			log.Printf("[scan] 规则不存在: %s", ruleID)
			s.engine.AddSystemLog("warning", fmt.Sprintf("执行失败：整理规则不存在（%s）", ruleID))
			return
		}
		s.ruleResultsMu.Lock()
		s.runningRuleID = ruleID
		if s.ruleResults == nil {
			s.ruleResults = map[string]*RuleRunResult{}
		}
		s.ruleResults[ruleID] = &RuleRunResult{Status: "running"}
		s.ruleResultsMu.Unlock()
	} else {
		rules = cfg.Rules
		for _, ru := range cfg.Rules {
			s.setRuleResult(ru.ID, &RuleRunResult{Status: "running"})
		}
	}
	log.Printf("[scan] 开始扫描，存储数=%d 规则数=%d dryRun=%v ruleID=%q", len(cfg.Storages), len(rules), dryRun, ruleID)
	scanLabel := "全部规则"
	startMessage := fmt.Sprintf("开始全量扫描并整理（%d 条规则）", len(rules))
	if ruleID != "" {
		scanLabel = ruleNameByID(cfg, ruleID)
		startMessage = fmt.Sprintf("开始执行整理规则「%s」", scanLabel)
	}
	if dryRun {
		startMessage += "（演练模式）"
	}
	s.engine.AddSystemLog("info", startMessage)

	// 按规则汇总本次执行统计（项/改/移/失）
	stats := map[string]*RuleRunResult{}
	for _, ru := range rules {
		stats[ru.ID] = &RuleRunResult{Status: "done"}
	}
	recordAction := func(a organize.Action) {
		id := a.RuleID
		if id == "" && ruleID != "" {
			id = ruleID
		}
		st, ok := stats[id]
		if !ok {
			return
		}
		st.Total++
		switch a.Status {
		case "moved", "dry-run":
			if a.Kind == "rename" {
				st.Renamed++
			} else {
				st.Moved++
			}
		case "skipped-error":
			st.Failed++
		}
	}

	s.scanner.Reset()
	s.scanner.TitleResolver = nil
	s.scanner.DirTitleLevels = 0
	s.scanner.TitleOverrides = normalizeTitleOverrides(titleOverrides)
	cacheBeforeScan, cacheBeforeParse := s.attachScanCache(cfg, len(s.scanner.TitleOverrides) > 0)
	if len(s.scanner.TitleOverrides) > 0 {
		s.engine.AddSystemLog("info", fmt.Sprintf("本次整理应用 %d 个手动修改的片名", len(s.scanner.TitleOverrides)))
	}
	if len(excludeSources) > 0 {
		s.scanner.Excluded = excludeSources
		s.engine.AddSystemLog("info", fmt.Sprintf("本次整理按预览计划排除 %d 个文件（不移动、不重命名）", len(excludeSources)))
	}
	if cfg.TitleFallback.IsEnabled() {
		s.scanner.DirTitleLevels = cfg.TitleFallback.Levels()
	}
	defer func() {
		s.scanner.TitleResolver = nil
		s.scanner.DirTitleLevels = 0
		s.scanner.TitleOverrides = nil
		s.scanner.Excluded = nil
		s.scanner.ClearCache()
		if n, sample := s.scanner.DirTitleSnapshot(); n > 0 {
			s.engine.AddSystemLog("info", fmt.Sprintf("目录名补片名：%d 个无片名/乱码/纯序号文件已从上级目录（最多 %d 层）补全，例如 %s", n, cfg.TitleFallback.Levels(), sample))
		}
		if skipped := s.scanner.SkippedSnapshot(); len(skipped) > 0 {
			sample := skipped[0].Name + "（" + skipped[0].Reason + "）"
			s.engine.AddSystemLog("warning", fmt.Sprintf("TMDB 校验：跳过 %d 个未匹配/查询失败的文件，例如 %s", len(skipped), sample))
		}
	}()
	// 启用 TMDB 后：每个文件解析出片名后先查 TMDB；未找到则跳过不整理，
	// 找到英文名则替换为中文译名（若 TMDB 存在中文译名），使重名索引与归档模板一致使用中文名。
	s.scanner.TitleResolver = s.titleResolverFor(cfg, true)
	for _, st := range cfg.Storages {
		if !st.Enabled {
			continue
		}
		if onlySID != "" && st.ID != onlySID {
			continue
		}
		b, ok := s.mgr.Get(st.ID)
		if !ok {
			var err error
			b, err = store.New(st)
			if err != nil {
				log.Printf("[scan] 存储 %s 初始化失败: %v", st.Name, err)
				s.engine.AddSystemLog("warning", fmt.Sprintf("扫描存储「%s」初始化失败：%v", st.Name, err))
				continue
			}
			s.mgr.Register(b)
		}
		// 扫描根：本地用 Path；SMB 用 SubDir；WebDAV 用 Path（服务器内根路径）
		root := st.Path
		if st.Type == config.StorageSMB {
			root = st.SubDir
		}
		if onlySID != "" && onlyDir != "" {
			// 存储内路径不带前导斜杠，避免 LocalBackend.abs 将其当作容器绝对路径
			root = strings.TrimPrefix(onlyDir, "/")
		}
		if err := s.scanner.ScanStorage(ctx, b, root, nil); err != nil {
			if ctx.Err() != nil {
				s.scanner.FinalizeCache(nil, false, true, ctx.Err().Error())
				s.logScanCache(cacheBeforeScan, cacheBeforeParse)
				return
			}
			log.Printf("[scan] 存储 %s 扫描失败: %v", st.Name, err)
			s.engine.AddSystemLog("warning", fmt.Sprintf("扫描存储「%s」失败：%v", st.Name, err))
			continue
		}
	}

	actions, err := s.engine.RunRules(ctx, s.scanner.Index, dryRun, rules)
	if err != nil {
		s.scanner.FinalizeCache(organizeOutcomes(actions), false, ctx.Err() != nil, "整理执行失败: "+err.Error())
		s.logScanCache(cacheBeforeScan, cacheBeforeParse)
		log.Printf("[scan] 整理失败: %v", err)
		s.engine.AddSystemLog("error", fmt.Sprintf("整理执行失败：%v", err))
		s.ruleResultsMu.Lock()
		for id, st := range stats {
			st.Status = "failed"
			st.FinishedAt = time.Now().Format(time.RFC3339)
			s.ruleResults[id] = st
		}
		s.runningRuleID = ""
		s.ruleResultsMu.Unlock()
		return
	}
	s.scanner.FinalizeCache(organizeOutcomes(actions), true, false, "")
	s.logScanCache(cacheBeforeScan, cacheBeforeParse)
	for _, a := range actions {
		recordAction(a)
	}
	moved, skipped := 0, 0
	for _, a := range actions {
		if a.Status == "moved" {
			moved++
		} else {
			skipped++
		}
	}
	log.Printf("[scan] 完成：移动 %d，跳过/异常 %d", moved, skipped)
	if ruleID != "" {
		s.engine.AddSystemLog("info", fmt.Sprintf("整理规则「%s」执行完成：共处理 %d 项，成功 %d 项，其他 %d 项", scanLabel, len(actions), moved, skipped))
	} else {
		s.engine.AddSystemLog("info", fmt.Sprintf("全量整理完成：共处理 %d 项，成功 %d 项，其他 %d 项", len(actions), moved, skipped))
	}
	s.ruleResultsMu.Lock()
	for id, st := range stats {
		st.Status = "done"
		st.FinishedAt = time.Now().Format(time.RFC3339)
		s.ruleResults[id] = st
	}
	s.runningRuleID = ""
	s.ruleResultsMu.Unlock()
}

// ---------------------------------------------------------------------------
// 规则整理计划预览（只读，不移动文件、不写操作日志）
// ---------------------------------------------------------------------------

type rulePreviewItem struct {
	ID           string `json:"id"`
	Group        string `json:"group"`
	TMDBID       int    `json:"tmdb_id"`
	Type         string `json:"type"`
	TypeLabel    string `json:"type_label"`
	Source       string `json:"source"`
	SourceName   string `json:"source_name"`
	Target       string `json:"target"`
	TargetName   string `json:"target_name"`
	TargetPath   string `json:"target_path"` // 最终归档完整路径（含目录模板生成的文件夹层级）
	Action       string `json:"action"`
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	Engine       string `json:"engine,omitempty"`
	Title        string `json:"title,omitempty"`
	ManualTitle  bool   `json:"manual_title,omitempty"`
	OriginalName string `json:"original_name,omitempty"`
	Year         int    `json:"year,omitempty"`
	Season       int    `json:"season,omitempty"`
	Episode      int    `json:"episode,omitempty"`
}

type rulePreviewSkipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
	Source string `json:"source,omitempty"`
	Title  string `json:"title,omitempty"`
	Type   string `json:"type,omitempty"`
	Year   int    `json:"year,omitempty"`
	Engine string `json:"engine,omitempty"`
}

type rulePreviewResponse struct {
	RuleID       string               `json:"rule_id"`
	RuleName     string               `json:"rule_name"`
	Total        int                  `json:"total"`
	Scanned      int                  `json:"scanned"`
	Unmatched    int                  `json:"unmatched"`
	Truncated    bool                 `json:"truncated"`
	Items        []rulePreviewItem    `json:"items"`
	SkippedCount int                  `json:"skipped_count"`
	Skipped      []rulePreviewSkipped `json:"skipped"`
	Excluded     int                  `json:"excluded_count"`
}

func splitStorageRef(ref string) (string, string) {
	ref = strings.TrimSpace(ref)
	i := strings.IndexByte(ref, ':')
	if i <= 1 {
		return "", ref
	}
	for _, r := range ref[:i] {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return "", ref
		}
	}
	return ref[:i], ref[i+1:]
}

func displayStoragePath(cfg config.Config, ref string) string {
	sid, p := splitStorageRef(ref)
	if sid == "" {
		return p
	}
	for _, st := range cfg.Storages {
		if st.ID == sid {
			return st.Name + " · " + p
		}
	}
	return sid + " · " + p
}

func (s *Server) handleRulePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method not allowed")
		return
	}
	var body struct {
		RuleID         string            `json:"rule_id"`
		Rule           *config.Rule      `json:"rule"`
		TitleOverrides map[string]string `json:"title_overrides"`
		ExcludeSources []string          `json:"exclude_sources"`
		Limit          int               `json:"limit"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	cfg := s.cfg.Get()
	var rule config.Rule
	found := false
	if body.Rule != nil {
		rule = *body.Rule
		found = true
		// 草稿预览与保存走同一校验；已存旧规则直接预览不受限（渲染层会清空未命中的 tmdb_id）。
		if err := validateRuleTMDBUsage(&rule, cfg); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	} else {
		for _, ru := range cfg.Rules {
			if ru.ID == body.RuleID {
				rule = ru
				found = true
				break
			}
		}
	}
	if !found {
		writeErr(w, 404, "整理规则不存在")
		return
	}
	if rule.ID == "" {
		rule.ID = ruleNameOrID(body.RuleID, "preview")
	}
	// 预览时强制启用，便于在规则停用或草稿编辑中查看效果。
	rule.Enabled = true
	limit := body.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}

	s.previewMu.Lock()
	defer s.previewMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()

	sc := scan.NewScanner()
	if cfg.TitleFallback.IsEnabled() {
		sc.DirTitleLevels = cfg.TitleFallback.Levels()
	}
	sc.TitleOverrides = normalizeTitleOverrides(body.TitleOverrides)
	sc.Excluded = normalizeExcludes(body.ExcludeSources)
	sc.TitleResolver = s.titleResolverFor(cfg, false)

	onlySID, onlyDir := splitSourcePrefix(rule.SourceDir)
	for _, st := range cfg.Storages {
		if !st.Enabled {
			continue
		}
		if onlySID != "" && st.ID != onlySID {
			continue
		}
		b, ok := s.mgr.Get(st.ID)
		if !ok {
			var err error
			b, err = store.New(st)
			if err != nil {
				continue
			}
			s.mgr.Register(b)
		}
		root := st.Path
		if st.Type == config.StorageSMB {
			root = st.SubDir
		}
		if onlySID != "" && onlyDir != "" {
			root = strings.TrimPrefix(onlyDir, "/")
		}
		if err := sc.ScanStorage(ctx, b, root, nil); err != nil {
			if ctx.Err() != nil {
				writeErr(w, 504, "预览扫描超时")
				return
			}
			continue
		}
	}

	actions, err := s.engine.PreviewRules(ctx, sc.Index, []config.Rule{rule})
	if err != nil {
		writeErr(w, 500, "生成预览失败："+err.Error())
		return
	}

	items := make([]rulePreviewItem, 0, len(actions))
	for _, a := range actions {
		_, srcPath := splitStorageRef(a.Source)
		_, dstPath := splitStorageRef(a.Target)
		group := strings.TrimSpace(a.Info.Title)
		if group == "" {
			group = strings.TrimSuffix(path.Base(srcPath), path.Ext(srcPath))
		}
		actLabel := "移动并重命名"
		switch a.Status {
		case "skipped-duplicate":
			actLabel = "重名跳过"
		case "skipped-error":
			actLabel = "已跳过"
		default:
			if rule.Action == "rename_in_place" || a.Kind == "rename" {
				actLabel = "原地重命名"
			} else if path.Dir(srcPath) == path.Dir(dstPath) {
				actLabel = "重命名"
			}
		}
		typeLabel := "电影"
		if a.Info.Type == "episode" {
			typeLabel = "剧集"
		}
		items = append(items, rulePreviewItem{
			ID:           a.ID,
			Group:        group,
			TMDBID:       a.Info.TMDBID,
			Type:         a.Info.Type,
			TypeLabel:    typeLabel,
			Source:       a.Source,
			SourceName:   path.Base(srcPath),
			Target:       a.Target,
			TargetName:   path.Base(dstPath),
			TargetPath:   displayStoragePath(cfg, a.Target),
			Action:       actLabel,
			Status:       a.Status,
			Reason:       a.Reason,
			Engine:       a.Info.Engine,
			Title:        a.Info.Title,
			ManualTitle:  a.Info.ManualTitle,
			OriginalName: a.Info.OriginalTitle,
			Year:         a.Info.Year,
			Season:       a.Info.Season,
			Episode:      a.Info.Episode,
		})
	}
	skippedRaw := sc.SkippedSnapshot()
	// TMDB 未命中的文件也并入预览列表（status=skipped-tmdb，不计入 Total）：
	// 前端按片名分组展示，并在分组右侧提供「重试」按钮，修改片名后重新查询 TMDB 校验。
	for _, sk := range skippedRaw {
		if sk.Source == "" {
			continue
		}
		_, srcPath := splitStorageRef(sk.Source)
		group := strings.TrimSpace(sk.Title)
		if group == "" {
			group = strings.TrimSuffix(path.Base(srcPath), path.Ext(srcPath))
		}
		typeLabel := "电影"
		if sk.Type == "episode" {
			typeLabel = "剧集"
		} else if sk.Type == "" || sk.Type == "unknown" {
			typeLabel = "未知"
		}
		items = append(items, rulePreviewItem{
			ID:         "skip:" + sk.Source,
			Group:      group,
			Type:       sk.Type,
			TypeLabel:  typeLabel,
			Source:     sk.Source,
			SourceName: path.Base(srcPath),
			Action:     "TMDB 未命中，暂不整理",
			Status:     "skipped-tmdb",
			Reason:     sk.Reason,
			Engine:     sk.Engine,
			Title:      sk.Title,
			Year:       sk.Year,
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Group != items[j].Group {
			return items[i].Group < items[j].Group
		}
		return items[i].SourceName < items[j].SourceName
	})
	truncated := len(items) > limit
	if truncated {
		items = items[:limit]
	}

	skippedCap := 20
	if len(skippedRaw) < skippedCap {
		skippedCap = len(skippedRaw)
	}
	skipped := make([]rulePreviewSkipped, 0, skippedCap)
	for _, sk := range skippedRaw[:skippedCap] {
		skipped = append(skipped, rulePreviewSkipped{
			Name: sk.Name, Reason: sk.Reason, Source: sk.Source,
			Title: sk.Title, Type: sk.Type, Year: sk.Year, Engine: sk.Engine,
		})
	}
	scanned := len(sc.Index.All())
	unmatched := scanned - len(actions) - len(skippedRaw)
	if unmatched < 0 {
		unmatched = 0
	}
	writeJSON(w, 200, rulePreviewResponse{
		RuleID:       rule.ID,
		RuleName:     ruleNameOrID(rule.Name, rule.ID),
		Total:        len(actions),
		Scanned:      scanned,
		Unmatched:    unmatched,
		Truncated:    truncated,
		Items:        items,
		SkippedCount: len(skippedRaw),
		Skipped:      skipped,
		Excluded:     len(sc.Excluded),
	})
}

// syncScheduler 把当前配置中的每条定时任务同步到调度器。
func (s *Server) syncScheduler() error {
	cfg := s.cfg.Get()
	specs := make([]scheduler.TaskSpec, 0, len(cfg.Schedules))
	for _, sc := range cfg.Schedules {
		specs = append(specs, scheduler.TaskSpec{
			ID:              sc.ID,
			RuleID:          sc.RuleID,
			TaskType:        sc.TaskType,
			TriggerType:     sc.TriggerType,
			Cron:            sc.Cron,
			IntervalMinutes: sc.IntervalMinutes,
			Enabled:         sc.Enabled,
		})
	}
	return s.scheduler.SyncTyped(specs, s.runScheduledTaskTyped)
}

// runScheduledTask 是调度器兼容回调：执行整理任务。
func (s *Server) runScheduledTask(ctx context.Context, taskID, ruleID string) {
	s.runScheduledTaskTyped(ctx, taskID, ruleID, config.ScheduleTaskOrganize)
}

// runScheduledTaskTyped 按任务类型分发：预扫描只更新缓存，整理任务执行绑定规则。
func (s *Server) runScheduledTaskTyped(ctx context.Context, taskID, ruleID, taskType string) {
	if taskType == config.ScheduleTaskPrescan {
		scope := ""
		for _, sc := range s.cfg.Get().Schedules {
			if sc.ID == taskID {
				scope = sc.ScanScope
				break
			}
		}
		s.engine.AddSystemLog("info", fmt.Sprintf("定时预扫描任务触发：范围 %s，只遍历并更新缓存，不移动文件", scanScopeLabel(s.cfg.Get(), scope)))
		s.preScan(ctx, scope)
		s.cfg.TouchSchedule(taskID, time.Now())
		return
	}
	s.engine.AddSystemLog("info", fmt.Sprintf("定时任务触发：执行整理规则「%s」", ruleNameByID(s.cfg.Get(), ruleID)))
	s.scanAndOrganize(ctx, false, ruleID)
	s.cfg.TouchSchedule(taskID, time.Now())
}

// StartScheduler 用当前配置中的定时任务启动调度器。
func (s *Server) StartScheduler() error {
	if err := s.syncScheduler(); err != nil {
		s.engine.AddSystemLog("error", "定时任务初始化失败："+err.Error())
		return err
	}
	cfg := s.cfg.Get()
	s.engine.AddSystemLog("info", fmt.Sprintf("服务启动：识别引擎 %s，整理规则 %d 条，定时任务 %d 条", aiEngineName(), len(cfg.Rules), len(cfg.Schedules)))
	return nil
}

// 确保 strconv 被使用（保留给未来分页参数）。
var _ = strconv.Itoa
