package cache

import (
	"context"
	"database/sql"
	"fmt"
)

const schemaVersion = 3

// migrate 基于 PRAGMA user_version 顺序执行数据库迁移，重复启动幂等。
func migrate(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("读取缓存数据库版本失败: %w", err)
	}
	if version > schemaVersion {
		return fmt.Errorf("缓存数据库版本 %d 高于程序支持的版本 %d", version, schemaVersion)
	}
	for v := version + 1; v <= schemaVersion; v++ {
		if err := applyMigration(ctx, db, v); err != nil {
			return fmt.Errorf("缓存数据库迁移到 v%d 失败: %w", v, err)
		}
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, version int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var stmts []string
	switch version {
	case 1:
		stmts = schemaV1
	case 2:
		stmts = schemaV2
	case 3:
		stmts = schemaV3
	default:
		return fmt.Errorf("未知的迁移版本 %d", version)
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	return tx.Commit()
}

var schemaV1 = []string{
	`CREATE TABLE IF NOT EXISTS file_scan_cache (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		storage_id TEXT NOT NULL,
		file_path TEXT NOT NULL,
		file_name TEXT NOT NULL,
		file_size INTEGER NOT NULL DEFAULT 0,
		mod_time INTEGER NOT NULL DEFAULT 0,
		etag TEXT NOT NULL DEFAULT '',
		fingerprint TEXT NOT NULL,
		scan_status TEXT NOT NULL DEFAULT 'discovered',
		last_seen_scan TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		organize_fingerprint TEXT NOT NULL DEFAULT '',
		parsed_result_json TEXT NOT NULL DEFAULT '',
		UNIQUE(storage_id, file_path)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_scan_fingerprint ON file_scan_cache(storage_id, fingerprint)`,
	`CREATE INDEX IF NOT EXISTS idx_scan_status ON file_scan_cache(scan_status)`,
	`CREATE TABLE IF NOT EXISTS scan_runs (
		scan_id TEXT PRIMARY KEY,
		storage_id TEXT NOT NULL,
		status TEXT NOT NULL,
		started_at INTEGER NOT NULL,
		finished_at INTEGER,
		total_files INTEGER NOT NULL DEFAULT 0,
		new_files INTEGER NOT NULL DEFAULT 0,
		changed_files INTEGER NOT NULL DEFAULT 0,
		unchanged_files INTEGER NOT NULL DEFAULT 0,
		missing_files INTEGER NOT NULL DEFAULT 0,
		error_message TEXT NOT NULL DEFAULT '',
		root_path TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_scan_runs_storage ON scan_runs(storage_id, status, finished_at)`,
	`CREATE TABLE IF NOT EXISTS ai_parse_cache (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		cache_key TEXT NOT NULL UNIQUE,
		filename TEXT NOT NULL,
		parser_version TEXT NOT NULL,
		engine_type TEXT NOT NULL,
		model_fingerprint TEXT NOT NULL,
		context_fingerprint TEXT NOT NULL,
		config_fingerprint TEXT NOT NULL,
		result_json TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		last_used_at INTEGER NOT NULL,
		hit_count INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_parse_model ON ai_parse_cache(model_fingerprint)`,
	`CREATE INDEX IF NOT EXISTS idx_parse_last_used ON ai_parse_cache(last_used_at)`,
}

// schemaV2：WebDAV/SMB 元数据缓存 + 跨重启持久化命中率指标。
var schemaV2 = []string{
	`CREATE TABLE IF NOT EXISTS remote_metadata_cache (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		storage_id TEXT NOT NULL,
		file_path TEXT NOT NULL,
		file_name TEXT NOT NULL,
		backend_type TEXT NOT NULL DEFAULT '',
		file_size INTEGER NOT NULL DEFAULT 0,
		mod_time INTEGER NOT NULL DEFAULT 0,
		etag TEXT NOT NULL DEFAULT '',
		fingerprint TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		UNIQUE(storage_id, file_path)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_metadata_updated ON remote_metadata_cache(storage_id, updated_at)`,
	`CREATE TABLE IF NOT EXISTS cache_metrics (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		parse_hit INTEGER NOT NULL DEFAULT 0,
		parse_miss INTEGER NOT NULL DEFAULT 0,
		parse_inference INTEGER NOT NULL DEFAULT 0,
		parse_write_error INTEGER NOT NULL DEFAULT 0,
		metadata_hit INTEGER NOT NULL DEFAULT 0,
		metadata_miss INTEGER NOT NULL DEFAULT 0,
		metadata_store INTEGER NOT NULL DEFAULT 0,
		metadata_fallback INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL DEFAULT 0
	)`,
	`INSERT OR IGNORE INTO cache_metrics (id, updated_at) VALUES (1, 0)`,
}

// schemaV3：TMDB 查询缓存（仅保存成功命中的结果，重启后可复用）+ TMDB 命中/写入指标。
var schemaV3 = []string{
	`CREATE TABLE IF NOT EXISTS tmdb_cache (
		cache_key TEXT PRIMARY KEY,
		title TEXT NOT NULL,
		resolved_title TEXT NOT NULL DEFAULT '',
		media_type TEXT NOT NULL DEFAULT '',
		year_hint INTEGER NOT NULL DEFAULT 0,
		year INTEGER NOT NULL DEFAULT 0,
		tmdb_id INTEGER NOT NULL DEFAULT 0,
		language TEXT NOT NULL DEFAULT '',
		result_json TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		last_used_at INTEGER NOT NULL,
		hit_count INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_tmdb_last_used ON tmdb_cache(last_used_at)`,
	`CREATE INDEX IF NOT EXISTS idx_tmdb_title ON tmdb_cache(title)`,
	`ALTER TABLE cache_metrics ADD COLUMN tmdb_hit INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE cache_metrics ADD COLUMN tmdb_miss INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE cache_metrics ADD COLUMN tmdb_store INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE cache_metrics ADD COLUMN tmdb_write_error INTEGER NOT NULL DEFAULT 0`,
}
