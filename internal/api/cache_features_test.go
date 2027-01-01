package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/store"
)

func doAPI(t *testing.T, s *Server, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func loginTestSession(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	rec := doAPI(t, s, http.MethodPost, "/api/login", map[string]string{"username": "admin", "password": "admin123"})
	if rec.Code != 200 {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "ms_session" {
			return c
		}
	}
	t.Fatal("no session cookie")
	return nil
}

func authedCall(t *testing.T, s *Server, cookie *http.Cookie, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// 预扫描只更新文件扫描缓存与 AI 解析缓存，不移动/重命名媒体文件；后续整理仍能正常处理。
func TestPreScanPopulatesCachesWithoutMovingFiles(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	src := filepath.Join(env.mediaRoot, "PreScanFilm.2020.mkv")
	writeMediaFile(t, src, "prescan-film")
	before := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(src, before, before)

	env.srv.preScan(context.Background(), "")
	// 源文件仍在原位且未改名
	if got := fileContent(t, src); got != "prescan-film" {
		t.Fatal("pre-scan must not rename or move files")
	}
	scanSvc := env.srv.cacheMgr.Scan()
	parseSvc := env.srv.cacheMgr.Parse()
	ss, ps := scanSvc.Snapshot(), parseSvc.Snapshot()
	if ss.Runs != 1 || ss.New != 1 || ss.Missing != 0 {
		t.Fatalf("pre-scan stats unexpected: %+v", ss)
	}
	if ps.Inference != 1 || ps.Miss != 1 {
		t.Fatalf("pre-scan should populate AI parse cache: %+v", ps)
	}
	db := mustOpenCacheDB(t, env.cachePath)
	if st := cacheDBStatus(t, db, "local", "PreScanFilm.2020.mkv"); st != "pending" {
		t.Fatalf("pre-scan outcome should stay pending for organize, got %q", st)
	}
	// 后续真实整理仍会处理该文件，并复用 AI 解析缓存
	env.srv.ScanAndOrganize(context.Background(), false)
	renamed := filepath.Join(env.mediaRoot, "PreScanFilm (2020).mkv")
	if got := fileContent(t, renamed); got != "prescan-film" {
		t.Fatalf("organize after pre-scan should rename file to %s", renamed)
	}
	ps2 := parseSvc.Snapshot()
	if ps2.Inference != ps.Inference || ps2.Hit < ps.Hit+1 {
		t.Fatalf("organize should reuse parse cache populated by pre-scan: before=%+v after=%+v", ps, ps2)
	}
}

// 定时预扫描任务：可无规则创建、不绑定规则、调度回调分发到 preScan。
func TestScheduledPrescanTaskAPIAndDispatch(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	cookie := loginTestSession(t, env.srv)
	writeMediaFile(t, filepath.Join(env.mediaRoot, "Schedule Film.2020.mkv"), "sched-film")

	rec := authedCall(t, env.srv, cookie, http.MethodPost, "/api/schedules", map[string]any{
		"name":         "每日预扫描",
		"task_type":    "prescan",
		"enabled":      true,
		"trigger_type": "daily",
		"daily_time":   "04:00",
	})
	if rec.Code != 200 {
		t.Fatalf("create prescan schedule: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.ID == "" {
		t.Fatal("missing schedule id")
	}
	views := env.srv.scheduleViews(env.cfgStore.Get())
	if len(views) != 1 || views[0].TaskType != "prescan" || views[0].RuleID != "" {
		t.Fatalf("prescan schedule view unexpected: %+v", views)
	}
	// 回调分发：预扫描任务不会移动文件，只更新缓存
	env.srv.runScheduledTaskTyped(context.Background(), created.ID, "", config.ScheduleTaskPrescan)
	src := filepath.Join(env.mediaRoot, "Schedule Film.2020.mkv")
	if fileContent(t, src) != "sched-film" {
		t.Fatal("scheduled prescan must not move files")
	}
	if n := env.srv.cacheMgr.Parse().Snapshot().Inference; n < 1 {
		t.Fatalf("scheduled prescan should populate parse cache, inference=%d", n)
	}
	// PUT 开关切换必须保留 task_type
	rec = authedCall(t, env.srv, cookie, http.MethodPut, "/api/schedules/"+created.ID, map[string]any{
		"name":         "每日预扫描",
		"task_type":    "prescan",
		"enabled":      false,
		"trigger_type": "daily",
		"daily_time":   "04:00",
	})
	if rec.Code != 200 {
		t.Fatalf("toggle prescan schedule: %d %s", rec.Code, rec.Body.String())
	}
	if env.cfgStore.Get().Schedules[0].TaskType != config.ScheduleTaskPrescan {
		t.Fatal("task_type lost after PUT")
	}
	// 整理任务仍要求绑定规则
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/schedules", map[string]any{
		"task_type": "organize", "trigger_type": "daily", "daily_time": "03:00",
	})
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "整理规则") {
		t.Fatalf("organize schedule without rule should be 400, got %d %s", rec.Code, rec.Body.String())
	}
}

// 预扫描任务可指定扫描范围（storageID:路径），调度分发只遍历该文件夹，范围外文件不进缓存。
func TestPrescanScopeOnlyScansSelectedFolder(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	writeMediaFile(t, filepath.Join(env.mediaRoot, "in-scope", "ScopeFilm.2020.mkv"), "in")
	writeMediaFile(t, filepath.Join(env.mediaRoot, "out-scope", "OutFilm.2020.mkv"), "out")
	writeMediaFile(t, filepath.Join(env.mediaRoot, "RootFilm.2020.mkv"), "root")
	cookie := loginTestSession(t, env.srv)

	rec := authedCall(t, env.srv, cookie, http.MethodPost, "/api/schedules", map[string]any{
		"name": "目录预扫描", "task_type": "prescan", "scan_scope": "local:/in-scope",
		"enabled": true, "trigger_type": "daily", "daily_time": "04:30",
	})
	if rec.Code != 200 {
		t.Fatalf("create scoped prescan: %d %s", rec.Code, rec.Body.String())
	}
	views := env.srv.scheduleViews(env.cfgStore.Get())
	if len(views) != 1 || views[0].ScanScope != "local:/in-scope" {
		t.Fatalf("scoped prescan view unexpected: %+v", views)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	env.srv.runScheduledTaskTyped(context.Background(), created.ID, "", config.ScheduleTaskPrescan)
	db := mustOpenCacheDB(t, env.cachePath)
	var inScope, outScope, root int
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE file_path LIKE 'in-scope/%'`).Scan(&inScope)
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE file_path LIKE 'out-scope/%'`).Scan(&outScope)
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE file_path LIKE '%RootFilm%'`).Scan(&root)
	if inScope != 1 || outScope != 0 || root != 0 {
		t.Fatalf("scope prescan cached wrong set: in=%d out=%d root=%d", inScope, outScope, root)
	}
	for _, name := range []string{"in-scope/ScopeFilm.2020.mkv", "out-scope/OutFilm.2020.mkv", "RootFilm.2020.mkv"} {
		if _, err := os.Stat(filepath.Join(env.mediaRoot, name)); err != nil {
			t.Fatalf("media file disturbed: %s: %v", name, err)
		}
	}
	rec = authedCall(t, env.srv, cookie, http.MethodPut, "/api/schedules/"+created.ID, map[string]any{
		"name": "目录预扫描", "task_type": "prescan", "scan_scope": "local:/in-scope",
		"enabled": false, "trigger_type": "daily", "daily_time": "04:30",
	})
	if rec.Code != 200 {
		t.Fatalf("toggle scoped prescan: %d %s", rec.Code, rec.Body.String())
	}
	if env.cfgStore.Get().Schedules[0].ScanScope != "local:/in-scope" {
		t.Fatal("scan_scope lost after PUT")
	}
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/schedules", map[string]any{
		"task_type": "prescan", "scan_scope": "bad-format", "trigger_type": "daily", "daily_time": "03:00",
	})
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "扫描范围") {
		t.Fatalf("bad scope format should be 400, got %d %s", rec.Code, rec.Body.String())
	}
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/schedules", map[string]any{
		"task_type": "prescan", "scan_scope": "no-such:/x", "trigger_type": "daily", "daily_time": "03:00",
	})
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "存储不存在") {
		t.Fatalf("unknown storage scope should be 400, got %d %s", rec.Code, rec.Body.String())
	}
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/schedules", map[string]any{
		"name": "整理", "task_type": "organize", "rule_id": "r1", "scan_scope": "local:/in-scope",
		"trigger_type": "daily", "daily_time": "03:00",
	})
	if rec.Code != 200 {
		t.Fatalf("create organize schedule: %d %s", rec.Code, rec.Body.String())
	}
	if env.cfgStore.Get().Schedules[len(env.cfgStore.Get().Schedules)-1].ScanScope != "" {
		t.Fatal("organize schedule must not keep scan_scope")
	}
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/prescan", map[string]any{"scope": "local:/out-scope"})
	if rec.Code != 200 {
		t.Fatalf("POST prescan with scope: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 60; i++ {
		var outNow int
		db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE file_path LIKE 'out-scope/%'`).Scan(&outNow)
		if outNow == 1 {
			if fileContent(t, filepath.Join(env.mediaRoot, "out-scope", "OutFilm.2020.mkv")) != "out" {
				t.Fatal("scoped prescan via API moved media file")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("scoped manual prescan did not cache out-scope in time")
}

// 缓存统计：命中率、容量、记录数；清理各范围并重置指标；不暴露数据库路径。
func TestCacheStatsClearAndPrescanAPI(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	cookie := loginTestSession(t, env.srv)
	// 已规范文件名：首次写入 completed，第二次跳过形成 scan 命中
	file := filepath.Join(env.mediaRoot, "StatsFilm (2020).mkv")
	writeMediaFile(t, file, "stats-film")
	env.srv.ScanAndOrganize(context.Background(), false)
	env.srv.ScanAndOrganize(context.Background(), false)

	rec := authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/stats", nil)
	if rec.Code != 200 {
		t.Fatalf("GET /api/cache/stats: %d %s", rec.Code, rec.Body.String())
	}
	var stats cacheStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if !stats.Enabled || stats.DatabaseSize <= 0 || stats.FileScan.Records != 1 || stats.AIParse.Entries != 1 {
		t.Fatalf("cache stats unexpected: %+v", stats)
	}
	if stats.FileScan.HitRate <= 0 || stats.OverallHitRate <= 0 {
		t.Fatalf("expected positive hit rate after repeated scan: %+v", stats)
	}
	if strings.Contains(rec.Body.String(), "database_path") {
		t.Fatal("cache stats response must not expose database path")
	}

	// 清理解析缓存 → 解析记录清零、扫描索引仍在
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/cache/clear", map[string]any{"scope": "parse"})
	if rec.Code != 200 {
		t.Fatalf("clear parse: %d %s", rec.Code, rec.Body.String())
	}
	rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/stats", nil)
	var s2 cacheStatsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &s2)
	if s2.AIParse.Entries != 0 || s2.AIParse.Hits != 0 || s2.FileScan.Records != 1 {
		t.Fatalf("clear parse scope wrong: %+v", s2)
	}

	// 清理全部 → 所有记录清零，统计指标重置
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/cache/clear", map[string]any{"scope": "all"})
	if rec.Code != 200 {
		t.Fatalf("clear all: %d %s", rec.Code, rec.Body.String())
	}
	rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/stats", nil)
	var s3 cacheStatsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &s3)
	if s3.AIParse.Entries != 0 || s3.FileScan.Records != 0 || s3.FileScan.Runs != 0 || s3.AIParse.Hits != 0 {
		t.Fatalf("clear all should reset records and metrics: %+v", s3)
	}
	// 非法范围
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/cache/clear", map[string]any{"scope": "invalid"})
	if rec.Code != 400 {
		t.Fatalf("invalid clear scope should be 400, got %d", rec.Code)
	}
	// POST /api/prescan 触发后重建缓存
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/prescan", map[string]any{})
	if rec.Code != 200 {
		t.Fatalf("POST /api/prescan: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 40; i++ {
		rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/stats", nil)
		var st cacheStatsResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		if st.FileScan.Records == 1 && st.AIParse.Entries == 1 {
			if fileContent(t, file) != "stats-film" {
				t.Fatal("prescan via API moved or renamed media file")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("prescan did not rebuild caches in time")
}

// 元数据缓存配置通过 PUT /api/config 热更新，且被 Manager 服务与存储装饰器采用。
func TestMetadataCacheConfigLiveUpdate(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	if env.srv.cacheMgr.Metadata() == nil {
		t.Fatal("metadata cache should be enabled by default")
	}
	rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.Metadata.Enabled = false
		c.Metadata.TTLSeconds = 0
	})
	if rec.Code != 200 {
		t.Fatalf("PUT metadata disabled: %d %s", rec.Code, rec.Body.String())
	}
	if env.srv.cacheMgr.Metadata() != nil {
		t.Fatal("metadata cache should be disabled immediately after config save")
	}
	rec = putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.Metadata.Enabled = true
		c.Metadata.Persist = true
		c.Metadata.TTLSeconds = 120
	})
	if rec.Code != 200 {
		t.Fatalf("PUT metadata enabled: %d %s", rec.Code, rec.Body.String())
	}
	if env.srv.cacheMgr.Metadata() == nil {
		t.Fatal("metadata cache should be re-enabled immediately")
	}
	// WebDAV 后端注册时自动套上装饰器（stub 不需要真实网络）
	b := &webdavStub{id: "dav-test"}
	env.srv.mgr.Register(b)
	got, ok := env.srv.mgr.Get("dav-test")
	if !ok || got.Type() != "webdav" {
		t.Fatalf("webdav backend registration failed: ok=%v", ok)
	}
	if got == b {
		t.Fatal("webdav backend should be wrapped by metadata cache decorator")
	}
	// 负数 TTL 被拒绝
	rec = putCacheSettings(t, env, func(c *config.CacheConfig) { c.Metadata.TTLSeconds = -1 })
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "元数据缓存有效期") {
		t.Fatalf("negative metadata ttl should be 400, got %d %s", rec.Code, rec.Body.String())
	}
}

type webdavStub struct{ id string }

func (w *webdavStub) ID() string   { return w.id }
func (w *webdavStub) Name() string { return w.id }
func (w *webdavStub) Type() string { return "webdav" }
func (w *webdavStub) Ping(context.Context) error {
	return nil
}
func (w *webdavStub) List(context.Context, string) ([]store.Entry, error) { return nil, nil }
func (w *webdavStub) Walk(context.Context, string, func(store.Entry) error) error {
	return nil
}
func (w *webdavStub) Stat(context.Context, string) (store.Entry, error) {
	return store.Entry{}, store.ErrNotFound{P: "x"}
}
func (w *webdavStub) Exists(context.Context, string) (bool, error) { return false, nil }
func (w *webdavStub) IsDir(context.Context, string) (bool, error)  { return false, nil }
func (w *webdavStub) MkdirAll(context.Context, string) error       { return nil }
func (w *webdavStub) Read(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, nil
}
func (w *webdavStub) Write(context.Context, string, io.Reader, int64) error { return nil }
func (w *webdavStub) Rename(context.Context, string, string) error          { return nil }
func (w *webdavStub) Remove(context.Context, string) error                  { return nil }
func (w *webdavStub) Close() error                                          { return nil }

func TestNewFeaturePageAssets(t *testing.T) {
	html, err := os.ReadFile("dist/index.html")
	if err != nil {
		t.Fatal(err)
	}
	js, err := os.ReadFile("dist/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{
		`id="cacheManageGrid"`, `id="cacheOverallRate"`, `id="cacheScanRate"`, `id="cacheParseRate"`,
		`id="cacheMetaRate"`, `id="cacheSize"`, `id="btnCacheRefresh"`,
		`id="cacheScanBadge"`, `id="cacheScanRecords"`, `id="cacheScanSkipped"`, `id="cacheScanMissing"`,
		`id="cacheParseBadge"`, `id="cacheParseRecords"`, `id="cacheParseHits"`, `id="cacheParseInference"`,
		`id="cacheMetaBadge"`, `id="cacheMetaRecords"`, `id="cacheMetaTtl"`, `id="cacheMetaFallbacks"`,
		`id="cacheRuns"`, `cache-box"`, `cache-box-stats`,
		`id="btnCacheClear"`, `id="btnCacheRebuild"`, `id="cacheClearScope"`,
		`id="schTaskTypeTabs"`, `id="schPrescanHint"`, `id="schScanScopeField"`,
		`id="schScanScope"`, `id="schScanScopeText"`, `id="btnPickScanScope"`,
		`id="cacheMetaEnabled"`, `id="cacheMetaPersist"`, `id="cacheMetaTtlMinutes"`,
	} {
		if !strings.Contains(string(html), needle) {
			t.Fatalf("index.html missing %s", needle)
		}
	}
	for _, needle := range []string{
		"loadCacheStats", "api('/cache/stats')", "api('/cache/clear'", "api('/prescan'",
		"btnCacheRebuild", "schTaskTypeTabs", "task_type: taskType", "scan_scope: scanScope",
		"scanScopeLabel", "btnPickScanScope", "openPicker('prescan')",
		"ttl_seconds: metaTtlMinutes * 60", "cacheMetaEnabled",
	} {
		if !strings.Contains(string(js), needle) {
			t.Fatalf("app.js missing %q", needle)
		}
	}
	if strings.Contains(string(html), `id="btnAddPrescan"`) || strings.Contains(string(js), "btnAddPrescan") {
		t.Fatal("btnAddPrescan should be removed; prescan is selected via task type tabs")
	}
}
