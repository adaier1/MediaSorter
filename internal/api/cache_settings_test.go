package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mediasorter/mediasorter/internal/config"
)

func putCacheSettings(t *testing.T, env *cacheTestEnv, mutate func(*config.CacheConfig)) *httptest.ResponseRecorder {
	t.Helper()
	cur := env.cfgStore.Get().Cache
	mutate(&cur)
	return putCachePatch(t, env, map[string]any{"cache": cur})
}

// putCachePatch 提交任意 /api/config 局部请求；不经过登录路由，直接调用配置处理器。
func putCachePatch(t *testing.T, env *cacheTestEnv, patch map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(patch)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.srv.handleConfig(rec, req)
	return rec
}

// 每张缓存卡片独立保存：只更新提交的配置段，其余字段（包括另一张卡片尚未保存的修改）保持原值。
func TestCacheSettingsPerCardSavePreservesOtherSections(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	before := env.cfgStore.Get().Cache
	want := before
	checkSaved := func(t *testing.T) {
		t.Helper()
		got := env.cfgStore.Get().Cache
		if want != got {
			t.Fatalf("saving one card changed unrelated cache settings:\nwant=%+v\n got=%+v", want, got)
		}
	}
	// 元数据缓存卡片只提交 metadata。
	meta := before.Metadata
	meta.Enabled, meta.Persist, meta.TTLSeconds = false, false, 900
	rec := putCachePatch(t, env, map[string]any{"cache": map[string]any{"metadata": meta}})
	if rec.Code != 200 {
		t.Fatalf("PUT metadata card: %d %s", rec.Code, rec.Body.String())
	}
	want.Metadata = meta
	checkSaved(t)
	if got := env.cfgStore.Get().Cache.Metadata; got != meta {
		t.Fatalf("metadata not saved: %+v", got)
	}
	if env.srv.cacheMgr.Metadata() != nil {
		t.Fatal("metadata cache should be disabled immediately after its card is saved")
	}
	// 文件扫描缓存卡片只提交 file_scan：不重新启用元数据或改动 AI 解析配置。
	fileScan := before.FileScan
	fileScan.Incremental, fileScan.VerifyInterval, fileScan.MissingRetentionDays = false, 5400, 17
	rec = putCachePatch(t, env, map[string]any{"cache": map[string]any{"file_scan": fileScan}})
	if rec.Code != 200 {
		t.Fatalf("PUT file scan card: %d %s", rec.Code, rec.Body.String())
	}
	want.FileScan = fileScan
	checkSaved(t)
	// AI 解析缓存卡片只提交 ai_parse：元数据保持禁用，扫描设置不被覆盖。
	aiParse := before.AIParse
	aiParse.MaxEntries, aiParse.RetentionDays, aiParse.Persist = 321, 5, false
	rec = putCachePatch(t, env, map[string]any{"cache": map[string]any{"ai_parse": aiParse}})
	if rec.Code != 200 {
		t.Fatalf("PUT ai parse card: %d %s", rec.Code, rec.Body.String())
	}
	want.AIParse = aiParse
	checkSaved(t)
	// TMDB 缓存卡片独立保存；总开关卡片修改 enabled 不改变任何子配置。
	tmdb := before.TMDB
	tmdb.Persist = false
	rec = putCachePatch(t, env, map[string]any{"cache": map[string]any{"tmdb": tmdb}})
	if rec.Code != 200 {
		t.Fatalf("PUT tmdb card: %d %s", rec.Code, rec.Body.String())
	}
	want.TMDB = tmdb
	checkSaved(t)
	rec = putCachePatch(t, env, map[string]any{"cache": map[string]any{"enabled": false}})
	if rec.Code != 200 {
		t.Fatalf("PUT cache system card: %d %s", rec.Code, rec.Body.String())
	}
	want.Enabled = false
	checkSaved(t)
	if env.srv.cacheMgr.Scan() != nil || env.srv.cacheMgr.TMDB() != nil {
		t.Fatal("cache services should be disabled immediately after saving master switch")
	}
	// 重新开启总开关也应只更新 enabled，留在卡片中的其他修改（不提交）仍未保存。
	rec = putCachePatch(t, env, map[string]any{"cache": map[string]any{"enabled": true}})
	if rec.Code != 200 || !env.cfgStore.Get().Cache.Enabled {
		t.Fatalf("re-enable cache system: %d", rec.Code)
	}
	want.Enabled = true
	checkSaved(t)
	// 落盘内容与内存一致，没有其他配置被局部保存意外改写。
	raw, err := os.ReadFile(env.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var disk config.Config
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	if disk.Cache != env.cfgStore.Get().Cache {
		t.Fatalf("disk cache settings mismatch: disk=%+v memory=%+v", disk.Cache, env.cfgStore.Get().Cache)
	}
	// 单个段非法时返回 400，且不会产生部分保存。
	prev := env.cfgStore.Get().Cache
	bad := prev.Metadata
	bad.TTLSeconds = -1
	rec = putCachePatch(t, env, map[string]any{"cache": map[string]any{"metadata": bad}})
	if rec.Code != 400 || env.cfgStore.Get().Cache != prev {
		t.Fatalf("invalid metadata patch must be rejected without side effects: %d %s", rec.Code, rec.Body.String())
	}
}

// 缓存设置保存：落盘到 config.json、GET 可回读、非法值/运行中改数据库路径被拒绝。
func TestCacheSettingsAPIPersistAndValidation(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)

	rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.FileScan.Incremental = false
		c.FileScan.VerifyInterval = 7200
		c.FileScan.MissingRetentionDays = 30
		c.AIParse.RetentionDays = 7
		c.AIParse.MaxEntries = 500
	})
	if rec.Code != 200 {
		t.Fatalf("PUT cache settings status=%d body=%s", rec.Code, rec.Body.String())
	}
	// 配置落盘并可重新加载
	raw, err := os.ReadFile(env.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved config.Config
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Cache.FileScan.Incremental || saved.Cache.FileScan.VerifyInterval != 7200 || saved.Cache.FileScan.MissingRetentionDays != 30 ||
		saved.Cache.AIParse.RetentionDays != 7 || saved.Cache.AIParse.MaxEntries != 500 {
		t.Fatalf("cache settings not persisted: %+v", saved.Cache)
	}
	if !strings.Contains(string(raw), `"missing_retention_days": 30`) || !strings.Contains(string(raw), `"retention_days": 7`) {
		t.Fatalf("config.json missing retention fields: %s", string(raw))
	}
	// GET /api/config 返回最新缓存设置
	greq := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	grec := httptest.NewRecorder()
	env.srv.handleConfig(grec, greq)
	var got struct {
		Cache config.CacheConfig `json:"cache"`
	}
	if err := json.Unmarshal(grec.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET config: %v body=%s", err, grec.Body.String())
	}
	if got.Cache.FileScan.VerifyInterval != 7200 || got.Cache.AIParse.RetentionDays != 7 || got.Cache.AIParse.MaxEntries != 500 {
		t.Fatalf("GET cache settings mismatch: %+v", got.Cache)
	}

	// 非法值：全部 400，且配置保持不变
	before := env.cfgStore.Get().Cache
	badCases := []struct {
		name   string
		mutate func(*config.CacheConfig)
		want   string
	}{
		{"negative verify", func(c *config.CacheConfig) { c.FileScan.VerifyInterval = -1 }, "核对间隔"},
		{"negative missing retention", func(c *config.CacheConfig) { c.FileScan.MissingRetentionDays = -1 }, "缺失记录保留"},
		{"negative max entries", func(c *config.CacheConfig) { c.AIParse.MaxEntries = -1 }, "最大记录数"},
		{"negative retention", func(c *config.CacheConfig) { c.AIParse.RetentionDays = -1 }, "保存天数"},
		{"change database path", func(c *config.CacheConfig) { c.DatabasePath = "/other/cache.db" }, "重启服务后生效"},
	}
	for _, tc := range badCases {
		rec := putCacheSettings(t, env, tc.mutate)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s: status=%d body=%s, want 400 containing %q", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
		if after := env.cfgStore.Get().Cache; after != before {
			t.Fatalf("%s: rejected request must not change config", tc.name)
		}
	}
	// 空 database_path 提交时保留当前路径（UI 只读显示场景兼容）
	rec = putCacheSettings(t, env, func(c *config.CacheConfig) { c.DatabasePath = "" })
	if rec.Code != 200 {
		t.Fatalf("empty database_path should keep current path: %d %s", rec.Code, rec.Body.String())
	}
	if env.cfgStore.Get().Cache.DatabasePath != before.DatabasePath {
		t.Fatalf("database_path changed unexpectedly: %q", env.cfgStore.Get().Cache.DatabasePath)
	}
	// 保存缓存设置会写入系统日志
	logs := env.srv.engine.Logs()
	found := false
	for _, a := range logs {
		if strings.Contains(a.Reason, "更新缓存设置") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected 更新缓存设置 system log entry")
	}
}

// 缓存设置保存后热生效：关闭增量立即全量核对；关闭总开关立即回退原有流程；关闭规则解析缓存立即旁路。
func TestCacheSettingsLiveApply(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	ctx := context.Background()
	// 文件名已符合规则模板：首次扫描无操作完成并留在原位，便于验证“未变化文件”的增量/重试行为
	file := filepath.Join(env.mediaRoot, "FilmH (2020).mkv")
	writeMediaFile(t, file, "filmH")
	env.srv.ScanAndOrganize(ctx, false)
	renamed := file
	if fileContent(t, renamed) != "filmH" {
		t.Fatal("first scan should keep normalized file in place")
	}
	scanSvc := env.srv.cacheMgr.Scan()
	parseSvc := env.srv.cacheMgr.Parse()
	ss1, ps1 := scanSvc.Snapshot(), parseSvc.Snapshot()
	if ss1.New != 1 || ps1.Inference != 1 {
		t.Fatalf("first scan stats: scan=%+v parse=%+v", ss1, ps1)
	}

	// 关闭增量扫描并保存 → 下一次扫描重新处理未变化文件（解析仍命中缓存，不重新推理）
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) { c.FileScan.Incremental = false }); rec.Code != 200 {
		t.Fatalf("PUT incremental=false: %d %s", rec.Code, rec.Body.String())
	}
	env.srv.ScanAndOrganize(ctx, false)
	ss2, ps2 := scanSvc.Snapshot(), parseSvc.Snapshot()
	if ss2.Retried-ss1.Retried != 1 || ss2.Unchanged-ss1.Unchanged != 0 {
		t.Fatalf("incremental=false should requeue unchanged file: before=%+v after=%+v", ss1, ss2)
	}
	if ps2.Hit-ps1.Hit != 1 || ps2.Inference-ps1.Inference != 0 {
		t.Fatalf("requeued file should reuse parse cache: before=%+v after=%+v", ps1, ps2)
	}

	// 重新开启增量，并保持文件为 completed
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) { c.FileScan.Incremental = true }); rec.Code != 200 {
		t.Fatalf("PUT incremental=true: %d", rec.Code)
	}
	env.srv.ScanAndOrganize(ctx, false)
	ss3, ps3 := scanSvc.Snapshot(), parseSvc.Snapshot()
	if ss3.Unchanged-ss2.Unchanged != 1 {
		t.Fatalf("incremental=true should skip unchanged file again: before=%+v after=%+v", ss2, ss3)
	}

	// 关闭缓存总开关 → 两套缓存都不再参与，原有扫描/整理照常完成（统计不再变化）
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) { c.Enabled = false }); rec.Code != 200 {
		t.Fatalf("PUT enabled=false: %d", rec.Code)
	}
	env.srv.ScanAndOrganize(ctx, false)
	ss4, ps4 := scanSvc.Snapshot(), parseSvc.Snapshot()
	if ss4.Runs != ss3.Runs || ps4.Inference != ps3.Inference || ps4.Hit != ps3.Hit || ps4.Miss != ps3.Miss {
		t.Fatalf("disabled cache should not be consulted: scan %+v -> %+v parse %+v -> %+v", ss3, ss4, ps3, ps4)
	}
	if fileContent(t, renamed) != "filmH" {
		t.Fatal("legacy flow should keep file valid")
	}

	// 重新启用总开关与增量，关闭规则解析缓存 → 新文件每次都真实解析（不读写解析缓存）
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.Enabled = true
		c.FileScan.Incremental = true
		c.AIParse.CacheRuleParser = false
		c.AIParse.CacheONNXParser = true
	}); rec.Code != 200 {
		t.Fatalf("PUT parser cache off: %d", rec.Code)
	}
	writeMediaFile(t, filepath.Join(env.mediaRoot, "FilmI.2020.mkv"), "filmI")
	before := parseSvc.Snapshot()
	env.srv.ScanAndOrganize(ctx, false)
	during := parseSvc.Snapshot()
	if during.Inference-before.Inference != 1 {
		t.Fatalf("rule parser cache disabled should still execute parse once: delta inference=%d", during.Inference-before.Inference)
	}
	if during.Miss != before.Miss || during.Hit != before.Hit {
		t.Fatalf("rule parser cache disabled should bypass cache read: before=%+v during=%+v", before, during)
	}
	if fileContent(t, filepath.Join(env.mediaRoot, "FilmI (2020).mkv")) != "filmI" {
		t.Fatal("new file should be renamed even with rule parser cache disabled")
	}
}

// 保存“保存天数 / 最大记录数 / 缺失记录保留天数”后立即清理已有过期数据，且不清理在用的 completed 记录。
func TestCacheSettingsPruneImmediately(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	ctx := context.Background()
	writeMediaFile(t, filepath.Join(env.mediaRoot, "FilmJ.2020.mkv"), "j")
	writeMediaFile(t, filepath.Join(env.mediaRoot, "FilmK.2020.mkv"), "k")
	env.srv.ScanAndOrganize(ctx, false)
	// 第二次扫描：新文件名被发现并解析，旧路径记录在完整成功后标为 missing
	env.srv.ScanAndOrganize(ctx, false)
	parseSvc := env.srv.cacheMgr.Parse()
	if n, _ := parseSvc.Count(ctx); n != 4 {
		t.Fatalf("expected 4 parse cache rows (old + renamed names), got %d", n)
	}
	db := mustOpenCacheDB(t, env.cachePath)
	old := time.Now().AddDate(0, 0, -10).Unix()
	// 旧重命名路径 FilmJ.2020.mkv / FilmK.2020.mkv 已是 missing 记录；回填时间为 10 天前
	for _, q := range []string{
		`UPDATE ai_parse_cache SET last_used_at = ?`,
		`UPDATE file_scan_cache SET updated_at = ? WHERE scan_status = 'missing'`,
		`UPDATE file_scan_cache SET updated_at = ? WHERE scan_status = 'completed'`,
	} {
		if _, err := db.Exec(q, old); err != nil {
			t.Fatalf("backdate %q: %v", q, err)
		}
	}
	var missing int
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status='missing'`).Scan(&missing)
	if missing != 2 {
		t.Fatalf("expected 2 missing records, got %d", missing)
	}

	// 1) 最大记录数改为 1 → 立即删到 1 条
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.AIParse.MaxEntries = 1
		c.AIParse.RetentionDays = 0
	}); rec.Code != 200 {
		t.Fatalf("PUT max_entries: %d %s", rec.Code, rec.Body.String())
	}
	if n, _ := parseSvc.Count(ctx); n != 1 {
		t.Fatalf("max_entries=1 should prune immediately to 1 row, got %d", n)
	}
	// 2) 保存天数改为 7 天 → 剩余记录 last_used_at 为 10 天前，立即清理
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.AIParse.MaxEntries = 0
		c.AIParse.RetentionDays = 7
	}); rec.Code != 200 {
		t.Fatalf("PUT retention_days: %d %s", rec.Code, rec.Body.String())
	}
	if n, _ := parseSvc.Count(ctx); n != 0 {
		t.Fatalf("retention_days=7 should prune expired rows immediately, got %d", n)
	}
	// 3) 缺失记录保留 7 天 → 立即清理两条 missing，completed 记录保留
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.FileScan.MissingRetentionDays = 7
	}); rec.Code != 200 {
		t.Fatalf("PUT missing_retention_days: %d %s", rec.Code, rec.Body.String())
	}
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status='missing'`).Scan(&missing)
	if missing != 0 {
		t.Fatalf("missing_retention_days=7 should prune old missing rows, remaining=%d", missing)
	}
	var completed int
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status='completed'`).Scan(&completed)
	if completed != 2 {
		t.Fatalf("completed records must not be pruned by retention, remaining=%d", completed)
	}
}

// 前端静态资源：左侧导航“识别设置”下方有“缓存设置”，页面包含对应控件与加载/保存逻辑。
func TestCacheSettingsPageAssets(t *testing.T) {
	index, err := os.ReadFile("dist/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(index)
	aiPos := strings.Index(html, `data-view="ai"`)
	cachePos := strings.Index(html, `data-view="cache"`)
	logsPos := strings.Index(html, `data-view="logs"`)
	if aiPos < 0 || cachePos < 0 || logsPos < 0 || !(aiPos < cachePos && cachePos < logsPos) {
		t.Fatalf("cache nav must be placed between ai and logs (ai=%d cache=%d logs=%d)", aiPos, cachePos, logsPos)
	}
	for _, needle := range []string{
		`aria-label="缓存设置"`, `<span class="nav-text">缓存设置</span>`, `id="view-cache"`,
		`id="cacheEnabled"`, `id="cacheFileEnabled"`, `id="cacheFileIncremental"`, `id="cacheFilePersist"`,
		`id="cacheFileDetectMissing"`, `id="cacheVerifyHours"`, `id="cacheMissingRetention"`,
		`id="cacheParseEnabled"`, `id="cacheParsePersist"`, `id="cacheParseRule"`, `id="cacheParseOnnx"`,
		`id="cacheMaxEntries"`, `id="cacheRetentionDays"`, `id="btnSaveCacheSystem"`,
		`id="btnSaveCacheTMDB"`, `id="btnSaveCacheFile"`, `id="btnSaveCacheParse"`, `id="btnSaveCacheMeta"`,
		// 解析记录保存天数改为胶囊分段：30天 / 60天 / 90天 / 永久（0）。
		`<select id="cacheRetentionDays"`, `data-seg-label="30天"`, `data-seg-label="60天"`,
		`data-seg-label="90天"`, `data-seg-label="永久"`,
	} {
		if !strings.Contains(html, needle) {
			t.Fatalf("index.html missing %s", needle)
		}
	}
	appJS, err := os.ReadFile("dist/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"cache:     { title: '缓存设置'", "case 'cache': loadCacheSettings()", "async function loadCacheSettings()", "btnSaveCacheFile", "btnSaveCacheParse", "missing_retention_days", "retention_days", "verify_interval: Math.round(verifyHours * 3600)"} {
		if !strings.Contains(string(appJS), needle) {
			t.Fatalf("app.js missing %q", needle)
		}
	}
	// 保存天数必须走分段控件：注册 enhanceSegmented、旧值就近归入档位。
	for _, needle := range []string{
		"'#cacheRetentionDays'].forEach(enhanceSegmented)",
		"rd <= 0 ? 0 : (rd <= 30 ? 30 : rd <= 60 ? 60 : 90)",
		"if (el.disabled) return;",
		"wrap.classList.toggle('seg-disabled', curDisabled)",
	} {
		if !strings.Contains(string(appJS), needle) {
			t.Fatalf("app.js missing retention segmented logic %q", needle)
		}
	}
	for _, forbidden := range []string{"id=\"cacheDbPath\"", "cacheDbPath", "缓存数据库位置"} {
		if strings.Contains(html, forbidden) || strings.Contains(string(appJS), forbidden) {
			t.Fatalf("cache database path row should not be displayed, found %q", forbidden)
		}
	}
}

// 前端静态资源：TMDB 缓存设置开关、导航标签、三列表格与分页/搜索逻辑。
func TestTMDBCachePageAssets(t *testing.T) {
	index, err := os.ReadFile("dist/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(index)
	settingsTab := strings.Index(html, `id="cacheTabSettings"`)
	contentTab := strings.Index(html, `id="cacheTabContent"`)
	tmdbTab := strings.Index(html, `id="cacheTabTMDB"`)
	if settingsTab < 0 || contentTab < 0 || tmdbTab < 0 || !(settingsTab < contentTab && contentTab < tmdbTab) {
		t.Fatalf("TMDB tab must follow 缓存内容 tab: settings=%d content=%d tmdb=%d", settingsTab, contentTab, tmdbTab)
	}
	for _, needle := range []string{
		`id="cacheTabTMDB"`, `aria-controls="cachePaneTMDB"`, `id="cachePaneTMDB"`,
		`id="cachePaneContent"`, `aria-controls="cachePaneContent"`,
		`id="cacheTMDBEnabled"`, `id="cacheTMDBPersist"`, `id="btnSaveCacheTMDB"`,
		`<thead><tr><th>名称</th><th>年份</th><th>id</th></tr></thead>`,
		`id="tmdbCacheTable"`, `id="tmdbCacheSearch"`, `id="btnTMDBCacheRefresh"`,
		`id="tmdbCacheCount"`, `id="btnTMDBCachePrev"`, `id="btnTMDBCacheNext"`,
		`data-value="tmdb"`,
	} {
		if !strings.Contains(html, needle) {
			t.Fatalf("index.html missing %s", needle)
		}
	}
	appJS, err := os.ReadFile("dist/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(appJS)
	for _, needle := range []string{
		"cacheTMDBEnabled", "cacheTMDBPersist", "syncCacheFormState", "cacheTabTMDB",
		"loadTMDBCache", "renderTMDBCacheRows", "/cache/tmdb?q=", "switchCacheTab('tmdb')",
		"tmdb: {\n      enabled:", "case 'cache': loadCacheSettings()",
	} {
		if !strings.Contains(js, needle) {
			t.Fatalf("app.js missing %q", needle)
		}
	}
	// 标签页切换必须按当前标签显示相应面板，且缓存内容只加载自己的面板。
	for _, needle := range []string{
		"$('#cachePaneSettings').classList.toggle('hidden', !onSettings);",
		"$('#cachePaneContent').classList.toggle('hidden', !onContent);",
		"$('#cachePaneTMDB').classList.toggle('hidden', !onTMDB);",
		"if (onContent) { loadCacheContent(); loadCacheEntries(); }",
		"if (onTMDB) loadTMDBCache();",
	} {
		if !strings.Contains(js, needle) {
			t.Fatalf("app.js missing tab switch logic %q", needle)
		}
	}
	// 保存缓存设置必须包含 TMDB 两个开关；历史数据库路径仍不展示。
	for _, needle := range []string{"enabled: $('#cacheTMDBEnabled').checked,", "persist: $('#cacheTMDBPersist').checked,"} {
		if !strings.Contains(js, needle) {
			t.Fatalf("app.js save payload missing %q", needle)
		}
	}
	// 每张设置卡片有独立保存按钮，按钮均提交局部 cache 补丁，不再提交所有缓存配置段。
	for _, id := range []string{"btnSaveCacheSystem", "btnSaveCacheTMDB", "btnSaveCacheFile", "btnSaveCacheParse", "btnSaveCacheMeta"} {
		if !strings.Contains(html, `id="`+id+`"`) || !strings.Contains(js, `$('#`+id+`').addEventListener('click'`) {
			t.Fatalf("card save button %s must exist and have its own handler", id)
		}
	}
	if strings.Contains(html, `id="btnSaveCache"`) || strings.Contains(js, `btnSaveCache'`) || strings.Contains(js, `#cacheSaveHint`) {
		t.Fatal("obsolete shared save button or hint should be removed")
	}
	// 每张卡片都应有自己可见的保存按钮（总开关、TMDB、扫描、解析、元数据），而不是只在解析卡片放一个按钮。
	for _, title := range []string{"缓存系统", "TMDB 缓存", "文件扫描缓存", "AI 解析缓存", "WebDAV / SMB 元数据缓存"} {
		at := strings.Index(html, `<div class="card-title" style="margin-bottom:4px">`+title+`</div>`)
		if at < 0 {
			t.Fatalf("missing cache settings card %q", title)
		}
		rest := html[at:]
		end := strings.Index(rest, `<div class="card">`)
		if end < 0 {
			end = len(rest)
		}
		if !strings.Contains(rest[:end], `class="btn btn-primary" id="btnSaveCache`) {
			t.Fatalf("cache card %q lacks its own primary save button", title)
		}
	}
	for _, needle := range []string{
		"function saveCachePatch(patch, message)",
		"body: { cache: patch }",
		"cacheConfigCache = { ...(cacheConfigCache || {}), ...patch };",
		"$('#btnSaveCacheMeta').addEventListener('click'",
		"saveCachePatch({\n      metadata: {",
		"$('#btnSaveCacheParse').addEventListener('click'",
		"saveCachePatch({\n      ai_parse: {",
		"$('#btnSaveCacheFile').addEventListener('click'",
		"saveCachePatch({\n      file_scan: {",
		"$('#btnSaveCacheTMDB').addEventListener('click'",
		"saveCachePatch({\n    tmdb: {",
	} {
		if !strings.Contains(js, needle) {
			t.Fatalf("independent cache card save logic missing %q", needle)
		}
	}
	for _, forbidden := range []string{"cacheDbPath", "缓存数据库位置"} {
		if strings.Contains(html, forbidden) || strings.Contains(js, forbidden) {
			t.Fatalf("unexpected cache database path UI %q", forbidden)
		}
	}
}
