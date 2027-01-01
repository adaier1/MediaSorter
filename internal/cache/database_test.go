package cache

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenDatabasePragmasAndSchema(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, recovered, err := OpenDatabase(dbPath)
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	defer db.Close()
	if recovered {
		t.Fatal("fresh database should not be marked recovered")
	}
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || !strings.EqualFold(mode, "wal") {
		t.Fatalf("journal_mode=%q err=%v", mode, err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version=%d err=%v", version, err)
	}
	for _, table := range []string{"scan_runs", "file_scan_cache", "ai_parse_cache", "remote_metadata_cache", "cache_metrics", "tmdb_cache"} {
		var name string
		if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}
	// 必需的列（文档表格 + 增量整理所需扩展列）
	checks := map[string][]string{
		"file_scan_cache": {"storage_id", "file_path", "file_name", "file_size", "mod_time", "etag", "fingerprint", "scan_status", "last_seen_scan", "created_at", "updated_at", "organize_fingerprint", "parsed_result_json"},
		"scan_runs":       {"scan_id", "storage_id", "status", "started_at", "finished_at", "total_files", "new_files", "changed_files", "unchanged_files", "missing_files", "error_message", "root_path"},
		"ai_parse_cache":  {"cache_key", "filename", "parser_version", "engine_type", "model_fingerprint", "context_fingerprint", "config_fingerprint", "result_json", "created_at", "last_used_at", "hit_count"},
		"tmdb_cache":      {"cache_key", "title", "resolved_title", "media_type", "year_hint", "year", "tmdb_id", "language", "result_json", "created_at", "last_used_at", "hit_count"},
		"cache_metrics":   {"tmdb_hit", "tmdb_miss", "tmdb_store", "tmdb_write_error"},
	}
	for table, cols := range checks {
		for _, col := range cols {
			if !tableHasColumn(t, db, table, col) {
				t.Fatalf("column %s.%s missing", table, col)
			}
		}
	}
	// 再次打开应幂等（迁移不重复执行、不破坏数据）
	if _, err := db.Exec(`INSERT INTO ai_parse_cache (cache_key, filename, parser_version, engine_type, model_fingerprint, context_fingerprint, config_fingerprint, result_json, created_at, last_used_at, hit_count) VALUES ('k','f','v','regex','m','c','g','{}',1,1,0)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	db2, recovered2, err := OpenDatabase(dbPath)
	if err != nil || recovered2 {
		t.Fatalf("reopen: recovered=%v err=%v", recovered2, err)
	}
	defer db2.Close()
	if version2 := 0; db2.QueryRow("PRAGMA user_version").Scan(&version2) != nil || version2 != schemaVersion {
		t.Fatalf("version after reopen=%d", version2)
	}
	var n int
	db2.QueryRow(`SELECT COUNT(*) FROM ai_parse_cache`).Scan(&n)
	if n != 1 {
		t.Fatalf("data lost after reopen: %d", n)
	}
}

func tableHasColumn(t *testing.T, db *sql.DB, table, col string) bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if name == col {
			return true
		}
	}
	return false
}

func TestOpenDatabaseCorruptRecovery(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cache.db")
	if err := os.WriteFile(dbPath, []byte("this is definitely not a sqlite database file"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, recovered, err := OpenDatabase(dbPath)
	if err != nil {
		t.Fatalf("corrupt database should be quarantined and rebuilt: %v", err)
	}
	defer db.Close()
	if !recovered {
		t.Fatal("recovered should be true for corrupt file")
	}
	entries, _ := os.ReadDir(dir)
	foundQuarantine := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "cache.db.corrupt-") {
			foundQuarantine = true
		}
	}
	if !foundQuarantine {
		t.Fatalf("corrupt file should be kept with quarantine name, entries=%v", entries)
	}
	if err := db.QueryRow("SELECT 1").Scan(new(int)); err != nil {
		t.Fatalf("rebuilt db not usable: %v", err)
	}
}

// schema v2 数据库升级到 v3：保留已有缓存行，新增 tmdb_cache 表和四项 TMDB 指标。
func TestMigrateV2ToV3PreservesData(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := OpenDatabase(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// 还原为只有 v1/v2 表结构的旧库（删 v3 表，重建无 TMDB 列的 cache_metrics）。
	for _, stmt := range []string{
		`DROP TABLE tmdb_cache`,
		`DROP TABLE cache_metrics`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range schemaV1 {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range schemaV2 {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	// 旧数据：解析记录、扫描批次、元数据记录与旧指标。
	if _, err := db.Exec(`INSERT INTO ai_parse_cache (cache_key, filename, parser_version, engine_type, model_fingerprint, context_fingerprint, config_fingerprint, result_json, created_at, last_used_at, hit_count) VALUES ('old-key','Old.mkv','v1','regex','m','c','g','{"title":"旧片名"}',1,1,5)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO scan_runs (scan_id, storage_id, status, started_at) VALUES ('scan_old','local','completed',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO remote_metadata_cache (storage_id, file_path, file_name, created_at, updated_at) VALUES ('local','a.mkv','a.mkv',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE cache_metrics SET parse_hit = 7, metadata_hit = 3 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if tableHasColumn(t, db, "cache_metrics", "tmdb_hit") {
		t.Fatal("simulated v2 metrics should not have TMDB columns")
	}
	_ = db.Close()

	db2, recovered, err := OpenDatabase(dbPath)
	if err != nil || recovered {
		t.Fatalf("upgrade v2 -> v3 failed: recovered=%v err=%v", recovered, err)
	}
	defer db2.Close()
	var version int
	if err := db2.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version after upgrade=%d err=%v", version, err)
	}
	if schemaVersion != 3 {
		t.Fatalf("schemaVersion=%d want 3", schemaVersion)
	}
	for _, table := range []string{"tmdb_cache", "cache_metrics"} {
		var name string
		if err := db2.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("table %s missing after upgrade: %v", table, err)
		}
	}
	for _, col := range []string{"tmdb_hit", "tmdb_miss", "tmdb_store", "tmdb_write_error"} {
		if !tableHasColumn(t, db2, "cache_metrics", col) {
			t.Fatalf("cache_metrics.%s missing after upgrade", col)
		}
	}
	var filename, resultJSON string
	var hitCount int64
	if err := db2.QueryRow(`SELECT filename, result_json, hit_count FROM ai_parse_cache WHERE cache_key='old-key'`).Scan(&filename, &resultJSON, &hitCount); err != nil {
		t.Fatalf("old parse cache row lost: %v", err)
	}
	if filename != "Old.mkv" || resultJSON != `{"title":"旧片名"}` || hitCount != 5 {
		t.Fatalf("old parse row changed: filename=%q json=%q hits=%d", filename, resultJSON, hitCount)
	}
	var runs, metas, parseHit, metaHit int
	db2.QueryRow(`SELECT COUNT(*) FROM scan_runs WHERE scan_id='scan_old'`).Scan(&runs)
	db2.QueryRow(`SELECT COUNT(*) FROM remote_metadata_cache WHERE file_path='a.mkv'`).Scan(&metas)
	db2.QueryRow(`SELECT parse_hit, metadata_hit FROM cache_metrics WHERE id=1`).Scan(&parseHit, &metaHit)
	if runs != 1 || metas != 1 || parseHit != 7 || metaHit != 3 {
		t.Fatalf("old data or metrics changed: runs=%d metas=%d parse_hit=%d meta_hit=%d", runs, metas, parseHit, metaHit)
	}
	// 新指标默认值为 0，TMDB 表可正常写入。
	metrics, err := NewMetrics(db2).Snapshot()
	if err != nil || metrics.TMDBHit != 0 || metrics.TMDBMiss != 0 || metrics.TMDBStore != 0 || metrics.TMDBWriteError != 0 {
		t.Fatalf("fresh TMDB metrics=%+v err=%v", metrics, err)
	}
	if _, err := db2.Exec(`INSERT INTO tmdb_cache (cache_key, title, tmdb_id, result_json, created_at, last_used_at) VALUES ('k','Inception',27205,'{}',1,1)`); err != nil {
		t.Fatalf("new tmdb_cache table not writable: %v", err)
	}
}

func TestOpenDatabaseUnavailablePath(t *testing.T) {
	dir := t.TempDir()
	// 把父路径占成普通文件，使其无法作为目录创建数据库
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(blocker, "cache.db")
	if db, recovered, err := OpenDatabase(dbPath); err == nil {
		db.Close()
		t.Fatalf("expected error for unavailable path, recovered=%v", recovered)
	}
}

func TestRecoverInterruptedStateOnOpen(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := OpenDatabase(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO scan_runs (scan_id, storage_id, status, started_at) VALUES ('scan_x_001','local','running',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO file_scan_cache (storage_id, file_path, file_name, fingerprint, scan_status, last_seen_scan, created_at, updated_at) VALUES ('local','a.mkv','a.mkv','fp','processing','scan_x_001',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO file_scan_cache (storage_id, file_path, file_name, fingerprint, scan_status, last_seen_scan, created_at, updated_at) VALUES ('local','b.mkv','b.mkv','fp2','completed','scan_x_001',1,1)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	db2, _, err := OpenDatabase(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var runStatus, errMsg string
	if err := db2.QueryRow(`SELECT status, error_message FROM scan_runs WHERE scan_id='scan_x_001'`).Scan(&runStatus, &errMsg); err != nil {
		t.Fatal(err)
	}
	if runStatus != "failed" || !strings.Contains(errMsg, "服务重启") {
		t.Fatalf("running scan should be marked failed after restart, got status=%q msg=%q", runStatus, errMsg)
	}
	var stA, stB string
	db2.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path='a.mkv'`).Scan(&stA)
	db2.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path='b.mkv'`).Scan(&stB)
	if stA != "pending" || stB != "completed" {
		t.Fatalf("processing should become pending and completed stay: a=%q b=%q", stA, stB)
	}
}

func TestManagerDisabledAndUnavailableFallback(t *testing.T) {
	ctx := context.Background()
	// 禁用：两个服务都为 nil
	m := NewManager(DefaultDisabledCfg(), t.TempDir())
	if m.Scan() != nil || m.Parse() != nil {
		t.Fatal("disabled cache manager should return nil services")
	}
	_ = m.Close()

	// 路径不可用：OpenDatabase 失败 → 服务为 nil（调用方回退原流程），不 panic
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	_ = os.WriteFile(blocker, []byte("x"), 0o600)
	cfg := DefaultEnabledCfg(filepath.Join(blocker, "cache.db"))
	m2 := NewManager(cfg, dir)
	if m2.Scan() != nil || m2.Parse() != nil {
		t.Fatal("unavailable cache should degrade to nil services")
	}
	_ = ctx
	_ = m2.Close()
}
