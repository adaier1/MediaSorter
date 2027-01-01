package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/store"
)

type cacheTestEnv struct {
	srv       *Server
	cfgStore  *config.ConfigStore
	cfgPath   string
	root      string
	mediaRoot string
	cachePath string
}

func cacheTestFileNameRule(dupTo string) config.Rule {
	return config.Rule{
		ID:                  "r1",
		Name:                "缓存测试规则",
		Enabled:             true,
		MediaType:           "movie",
		Action:              "rename_in_place",
		NameTemplateMovie:   "{{title}} ({{year}})",
		NameTemplateEpisode: "{{title}}.S{{season}}E{{episode}}",
		DuplicateAction:     "move",
		DuplicateTo:         dupTo,
	}
}

// newCacheTestEnv 用完整默认配置（cache 启用）启动一个 api.Server。
func newCacheTestEnv(t *testing.T, rules []config.Rule, mutate func(*config.CacheConfig, string)) *cacheTestEnv {
	t.Helper()
	root := t.TempDir()
	media := filepath.Join(root, "media")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(dataDir, "cache.db")
	cfg := config.Default()
	cfg.Listen = ":0"
	cfg.DataDir = dataDir
	cfg.Schedules = []config.Schedule{}
	cfg.Storages = []config.Storage{{ID: "local", Name: "本地", Type: config.StorageLocal, Enabled: true, Path: media}}
	cfg.Rules = rules
	cfg.TMDB = config.TMDBConfig{Enabled: false, ReplaceTitle: true, Language: "zh-CN"}
	cfg.TitleFallback = config.TitleFallbackConfig{}
	cfg.Cache = config.DefaultCacheConfig()
	cfg.Cache.DatabasePath = cachePath
	if mutate != nil {
		mutate(&cfg.Cache, root)
	}
	cfgPath := filepath.Join(root, "config.json")
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return startCacheTestEnv(t, root, media, cfgPath, cachePath)
}

func startCacheTestEnv(t *testing.T, root, media, cfgPath, cachePath string) *cacheTestEnv {
	t.Helper()
	cfgStore, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	mgr := store.NewManager()
	if err := mgr.SyncAll(cfgStore.Get().Storages); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	srv := NewServer(cfgStore, mgr, nil, "")
	t.Cleanup(srv.Close)
	return &cacheTestEnv{srv: srv, cfgStore: cfgStore, cfgPath: cfgPath, root: root, mediaRoot: media, cachePath: cachePath}
}

func writeMediaFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fileContent(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func cacheDBStatus(t *testing.T, db *sql.DB, storageID, filePath string) string {
	t.Helper()
	var st string
	if err := db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE storage_id=? AND file_path=?`, storageID, filePath).Scan(&st); err != nil {
		t.Fatalf("query scan status %s/%s: %v", storageID, filePath, err)
	}
	return st
}

// 验收：首次扫描建立索引并完成整理；第二次无变化不重复推理、不重复整理；重启后从 SQLite 恢复。
func TestScanCacheSecondRunSkipsInferenceAndSurvivesRestart(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	file := filepath.Join(env.mediaRoot, "Film0001 (2020).mkv")
	writeMediaFile(t, file, "movie")
	if err := os.Chtimes(file, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	env.srv.ScanAndOrganize(ctx, false)

	// 整理为原地重命名且名称已符合规范 → 无操作成功，文件留在原位
	if got := fileContent(t, file); got != "movie" {
		t.Fatalf("unexpected file content: %q", got)
	}
	scanSvc := env.srv.cacheMgr.Scan()
	parseSvc := env.srv.cacheMgr.Parse()
	if scanSvc == nil || parseSvc == nil {
		t.Fatal("cache services should be enabled with default cache config")
	}
	ss1, ps1 := scanSvc.Snapshot(), parseSvc.Snapshot()
	if ss1.New != 1 || ss1.Total != 1 || ps1.Inference != 1 || ps1.Miss != 1 {
		t.Fatalf("first run stats unexpected: scan=%+v parse=%+v", ss1, ps1)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(env.cachePath)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if st := cacheDBStatus(t, db, "local", "Film0001 (2020).mkv"); st != "completed" {
		t.Fatalf("first run status=%q want completed", st)
	}

	// 第二次扫描：文件未变化 → 跳过处理，不产生任何新的解析调用
	env.srv.ScanAndOrganize(ctx, false)
	ss2, ps2 := scanSvc.Snapshot(), parseSvc.Snapshot()
	if ss2.Runs-ss1.Runs != 1 || ss2.Unchanged-ss1.Unchanged != 1 || ss2.New != ss1.New || ss2.Changed != ss1.Changed || ss2.Missing != ss1.Missing {
		t.Fatalf("second run scan delta unexpected: before=%+v after=%+v", ss1, ss2)
	}
	if ps2.Hit != ps1.Hit || ps2.Miss != ps1.Miss || ps2.Inference != ps1.Inference || ps2.WriteError != ps1.WriteError {
		t.Fatalf("second run must not call parser at all: before=%+v after=%+v", ps1, ps2)
	}
	if st := cacheDBStatus(t, db, "local", "Film0001 (2020).mkv"); st != "unchanged" {
		t.Fatalf("second run status=%q want unchanged", st)
	}
	if got := fileContent(t, file); got != "movie" {
		t.Fatal("file must remain untouched on skipped run")
	}
	// 批次记录持久化
	rows, err := db.Query(`SELECT status, total_files, new_files, changed_files, unchanged_files, missing_files FROM scan_runs ORDER BY started_at, scan_id`)
	if err != nil {
		t.Fatal(err)
	}
	type runRow struct {
		status                                   string
		total, newN, changed, unchanged, missing int
	}
	var runs []runRow
	for rows.Next() {
		var r runRow
		if err := rows.Scan(&r.status, &r.total, &r.newN, &r.changed, &r.unchanged, &r.missing); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, r)
	}
	rows.Close()
	if len(runs) != 2 || runs[0].status != "completed" || runs[0].newN != 1 || runs[1].status != "completed" || runs[1].unchanged != 1 || runs[1].newN != 0 {
		t.Fatalf("scan_runs unexpected: %+v", runs)
	}
	_ = db.Close()

	// 模拟服务重启：关闭旧 Server，用同一配置文件与缓存库新建 Server
	env.srv.Close()
	env2 := startCacheTestEnv(t, env.root, env.mediaRoot, env.cfgPath, env.cachePath)
	env2.srv.ScanAndOrganize(ctx, false)
	ss3, ps3 := env2.srv.cacheMgr.Scan().Snapshot(), env2.srv.cacheMgr.Parse().Snapshot()
	if ss3.Runs != 1 || ss3.Unchanged != 1 || ss3.New != 0 || ss3.Changed != 0 || ss3.Missing != 0 {
		t.Fatalf("restart scan should reuse persisted state: %+v", ss3)
	}
	if ps3.Inference != 0 || ps3.Miss != 0 || ps3.Hit != 0 {
		t.Fatalf("restart scan should not invoke parser: %+v", ps3)
	}
	if got := fileContent(t, file); got != "movie" {
		t.Fatal("restart scan must keep file untouched")
	}
}

// 已完成的未变化文件仍以 KeeperOnly 参与重名检测：新增的旧重名文件被正确转移，已完成 keeper 不被重复处理。
func TestScanCacheKeeperOnlyParticipatesInDuplicateDetection(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	keeper := filepath.Join(env.mediaRoot, "FilmA (2020).mkv")
	writeMediaFile(t, keeper, "keeper")
	now := time.Now()
	_ = os.Chtimes(keeper, now, now)
	ctx := context.Background()
	env.srv.ScanAndOrganize(ctx, false)
	if st := cacheDBStatus(t, mustOpenCacheDB(t, env.cachePath), "local", "FilmA (2020).mkv"); st != "completed" {
		t.Fatalf("keeper first run status=%q", st)
	}
	ss1, ps1 := env.srv.cacheMgr.Scan().Snapshot(), env.srv.cacheMgr.Parse().Snapshot()

	// 新增一个同名同年的重名文件（较旧），位于子目录
	dup := filepath.Join(env.mediaRoot, "sub", "FilmA (2020).mkv")
	writeMediaFile(t, dup, "dup")
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(dup, old, old); err != nil {
		t.Fatal(err)
	}
	env.srv.ScanAndOrganize(ctx, false)

	// keeper 仍是原文件且内容未变；dup 被按规则转移到 local:dups/FilmA (2020).mkv
	if got := fileContent(t, keeper); got != "keeper" {
		t.Fatalf("keeper should stay untouched: %q", got)
	}
	if _, err := os.Stat(dup); !os.IsNotExist(err) {
		t.Fatalf("duplicate source should have been moved away: err=%v", err)
	}
	moved := filepath.Join(env.mediaRoot, "dups", "FilmA (2020).mkv")
	if got := fileContent(t, moved); got != "dup" {
		t.Fatalf("duplicate should be moved to dups/FilmA (2020).mkv, got %q", got)
	}
	ss2, ps2 := env.srv.cacheMgr.Scan().Snapshot(), env.srv.cacheMgr.Parse().Snapshot()
	if ss2.Unchanged-ss1.Unchanged != 1 || ss2.New-ss1.New != 1 {
		t.Fatalf("second run should skip keeper and discover one duplicate: before=%+v after=%+v", ss1, ss2)
	}
	if ps2.Inference-ps1.Inference != 1 || ps2.Miss-ps1.Miss != 1 {
		t.Fatalf("only the new duplicate should be parsed: before=%+v after=%+v", ps1, ps2)
	}
	db := mustOpenCacheDB(t, env.cachePath)
	if st := cacheDBStatus(t, db, "local", "sub/FilmA (2020).mkv"); st != "completed" {
		t.Fatalf("dup source record status=%q, want completed (moved)", st)
	}
}

func mustOpenCacheDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// 整理失败的文件下次必须重试；规则变化导致整理上下文指纹变化后，未变化文件重新进入整理但复用 AI 解析缓存。
func TestScanCacheFailureRetriesAndRuleChangeReprocesses(t *testing.T) {
	rule := config.Rule{
		ID: "r1", Name: "移动规则", Enabled: true, MediaType: "movie", Action: "move",
		MoveTo: "missing-store:out", NameTemplateMovie: "{{title}} ({{year}})",
		DuplicateAction: "move", DuplicateTo: "{{data_dir}}/duplicates",
	}
	env := newCacheTestEnv(t, []config.Rule{rule}, nil)
	ctx := context.Background()
	src := filepath.Join(env.mediaRoot, "FilmB (2020).mkv")
	writeMediaFile(t, src, "filmB")
	env.srv.ScanAndOrganize(ctx, false)
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source should remain after failed organize: %v", err)
	}
	db := mustOpenCacheDB(t, env.cachePath)
	if st := cacheDBStatus(t, db, "local", "FilmB (2020).mkv"); st != "failed" {
		t.Fatalf("failed organize should record failed, got %q", st)
	}
	ps1 := env.srv.cacheMgr.Parse().Snapshot()
	if ps1.Inference != 1 || ps1.Miss != 1 {
		t.Fatalf("first parse stats=%+v", ps1)
	}
	// 修正目标存储（规则变化）
	if err := env.cfgStore.Update(func(c *config.Config) {
		c.Rules[0].MoveTo = "local:library"
	}); err != nil {
		t.Fatal(err)
	}
	env.srv.ScanAndOrganize(ctx, false)
	moved := filepath.Join(env.mediaRoot, "library", "FilmB(2020)", "FilmB (2020).mkv")
	if got := fileContent(t, moved); got != "filmB" {
		t.Fatalf("fixed rule should move file to %s, got %q", moved, got)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("source should be moved away: %v", err)
	}
	ps2 := env.srv.cacheMgr.Parse().Snapshot()
	if ps2.Inference != 1 || ps2.Hit < 1 {
		t.Fatalf("rule change should reuse parse cache and not re-infer: %+v", ps2)
	}
	if st := cacheDBStatus(t, db, "local", "FilmB (2020).mkv"); st != "completed" {
		t.Fatalf("after successful move status=%q want completed", st)
	}
}

// 演练（dry-run）不算完成：下次真实执行必须重试，并复用解析缓存。
func TestScanCacheDryRunIsNotCompleted(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	file := filepath.Join(env.mediaRoot, "FilmC.2020.mkv")
	writeMediaFile(t, file, "filmC")
	ctx := context.Background()
	env.srv.ScanAndOrganize(ctx, true)
	db := mustOpenCacheDB(t, env.cachePath)
	if st := cacheDBStatus(t, db, "local", "FilmC.2020.mkv"); st != "pending" {
		t.Fatalf("dry-run result status=%q want pending", st)
	}
	ps1 := env.srv.cacheMgr.Parse().Snapshot()
	if ps1.Inference != 1 {
		t.Fatalf("dry-run should parse once: %+v", ps1)
	}
	if got := fileContent(t, file); got != "filmC" {
		t.Fatal("dry-run must not rename the file")
	}
	env.srv.ScanAndOrganize(ctx, false)
	if st := cacheDBStatus(t, db, "local", "FilmC.2020.mkv"); st != "completed" {
		t.Fatalf("real run after dry-run status=%q want completed", st)
	}
	ps2 := env.srv.cacheMgr.Parse().Snapshot()
	if ps2.Inference != 1 || ps2.Hit < 1 {
		t.Fatalf("real run should reuse parse cache: %+v", ps2)
	}
	renamed := filepath.Join(env.mediaRoot, "FilmC (2020).mkv")
	if got := fileContent(t, renamed); got != "filmC" {
		t.Fatalf("real run should rename file to %s", renamed)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("old path should be gone after rename: %v", err)
	}
}

// 缓存数据库损坏：自动隔离旧文件并重建空库，本次扫描完整执行、结果正确。
func TestScanCacheCorruptDatabaseRecovers(t *testing.T) {
	var cachePath string
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, func(c *config.CacheConfig, root string) {
		cachePath = filepath.Join(root, "data", "cache.db")
	})
	// newCacheTestEnv 启动 Server 时并未打开数据库；先写入损坏内容
	if err := os.WriteFile(cachePath, []byte("corrupted-not-sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(env.mediaRoot, "FilmD (2020).mkv")
	writeMediaFile(t, file, "filmD")
	ctx := context.Background()
	env.srv.ScanAndOrganize(ctx, false)

	entries, _ := os.ReadDir(filepath.Dir(cachePath))
	quarantined := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "cache.db.corrupt-") {
			quarantined = true
		}
	}
	if !quarantined {
		t.Fatalf("corrupt database should be quarantined, entries=%v", entries)
	}
	db := mustOpenCacheDB(t, cachePath)
	if st := cacheDBStatus(t, db, "local", "FilmD (2020).mkv"); st != "completed" {
		t.Fatalf("after recovery, scan should rebuild cache and complete: %q", st)
	}
	if got := fileContent(t, file); got != "filmD" {
		t.Fatal("file should be handled normally after cache recovery")
	}
	if ps := env.srv.cacheMgr.Parse().Snapshot(); ps.Inference != 1 || ps.WriteError != 0 {
		t.Fatalf("parse stats after recovery: %+v", ps)
	}
}

// 缓存数据库路径不可用：整个缓存降级为原有流程，扫描与整理仍正常完成。
func TestScanCacheUnavailableDegradesToLegacyFlow(t *testing.T) {
	var blocker string
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, func(c *config.CacheConfig, root string) {
		blocker = filepath.Join(root, "blocker")
		_ = os.WriteFile(blocker, []byte("x"), 0o600)
		c.DatabasePath = filepath.Join(blocker, "cache.db")
	})
	file := filepath.Join(env.mediaRoot, "FilmE.2020.mkv")
	writeMediaFile(t, file, "filmE")
	env.srv.ScanAndOrganize(context.Background(), false)
	renamed := filepath.Join(env.mediaRoot, "FilmE (2020).mkv")
	if got := fileContent(t, renamed); got != "filmE" {
		t.Fatalf("legacy flow should still rename file: %q", got)
	}
	if env.srv.cacheMgr.Scan() != nil || env.srv.cacheMgr.Parse() != nil {
		t.Fatal("unavailable cache should expose nil services")
	}
}

// 人工片名修正在解析缓存之后应用：强制重新整理、名称按修正结果生成；AI 原始解析缓存不被污染。
func TestScanCacheManualOverrideDoesNotTouchAIParseCache(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	ctx := context.Background()
	oldPath := filepath.Join(env.mediaRoot, "FilmF (2020).mkv")
	writeMediaFile(t, oldPath, "filmF")
	env.srv.ScanAndOrganize(ctx, false)
	ps1 := env.srv.cacheMgr.Parse().Snapshot()
	db := mustOpenCacheDB(t, env.cachePath)
	var rawBefore string
	if err := db.QueryRow(`SELECT result_json FROM ai_parse_cache`).Scan(&rawBefore); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawBefore, `"title":"FilmF"`) || strings.Contains(rawBefore, "Custom Title") {
		t.Fatalf("AI parse cache should store raw parser result: %s", rawBefore)
	}

	env.srv.scanAndOrganizeFull(ctx, false, "r1", map[string]string{"local:FilmF (2020).mkv": "Custom Title"}, nil)
	newPath := filepath.Join(env.mediaRoot, "Custom Title (2020).mkv")
	if got := fileContent(t, newPath); got != "filmF" {
		t.Fatalf("manual override should rename to Custom Title (2020).mkv, got %q", got)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("old path should be gone after rename: %v", err)
	}
	var rawAfter string
	if err := db.QueryRow(`SELECT result_json FROM ai_parse_cache`).Scan(&rawAfter); err != nil {
		t.Fatal(err)
	}
	if rawAfter != rawBefore {
		t.Fatalf("manual override must not rewrite AI parse cache:\nbefore=%s\nafter=%s", rawBefore, rawAfter)
	}
	ps2 := env.srv.cacheMgr.Parse().Snapshot()
	if ps2.Inference != ps1.Inference || ps2.Hit < ps1.Hit+1 {
		t.Fatalf("manual override run should reuse AI parse cache: before=%+v after=%+v", ps1, ps2)
	}
}

// 预览排除（exclude）的文件不整理，状态保持 pending；下次正常扫描会重新处理。
func TestScanCacheExcludedFileStaysPendingAndRetries(t *testing.T) {
	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	ctx := context.Background()
	src := filepath.Join(env.mediaRoot, "FilmG.2020.mkv")
	writeMediaFile(t, src, "filmG")
	env.srv.scanAndOrganizeFull(ctx, false, "r1", nil, map[string]bool{"local:FilmG.2020.mkv": true})
	if got := fileContent(t, src); got != "filmG" {
		t.Fatal("excluded file must stay in place with original name")
	}
	db := mustOpenCacheDB(t, env.cachePath)
	if st := cacheDBStatus(t, db, "local", "FilmG.2020.mkv"); st != "pending" {
		t.Fatalf("excluded file status=%q want pending", st)
	}
	// 不带排除的常规扫描：pending → 重新处理 → 重命名完成
	env.srv.ScanAndOrganize(ctx, false)
	renamed := filepath.Join(env.mediaRoot, "FilmG (2020).mkv")
	if got := fileContent(t, renamed); got != "filmG" {
		t.Fatalf("pending excluded file should be processed on next scan: %q", got)
	}
	if st := cacheDBStatus(t, db, "local", "FilmG.2020.mkv"); st != "completed" {
		t.Fatalf("after retry status=%q want completed", st)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("old path should be renamed away")
	}
}
