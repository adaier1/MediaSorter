package cache

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const sqliteDriver = "sqlite"

// buildDSN 生成 SQLite URI：每个连接都应用 WAL、NORMAL、busy_timeout 与外键约束。
// WAL/SHM 文件由 SQLite 自动创建在数据库文件同目录（即持久化挂载目录）。
func buildDSN(dbPath string) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	return "file:" + filepath.ToSlash(dbPath) + "?" + q.Encode()
}

func openAndInit(dbPath string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建缓存目录失败: %w", err)
	}
	db, err := sql.Open(sqliteDriver, buildDSN(dbPath))
	if err != nil {
		return nil, fmt.Errorf("打开缓存数据库失败: %w", err)
	}
	// 单连接串行化读写，避免 SQLite 锁竞争；所有访问都经过 database/sql 连接池。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("连接缓存数据库失败: %w", err)
	}
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
	} {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("设置缓存数据库参数失败(%s): %w", pragma, err)
		}
	}
	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("读取缓存数据库日志模式失败: %w", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		_ = db.Close()
		return nil, fmt.Errorf("缓存数据库未能启用 WAL（当前 %s）", journalMode)
	}
	var check string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("缓存数据库完整性检查失败: %w", err)
	}
	if !strings.EqualFold(check, "ok") {
		_ = db.Close()
		return nil, fmt.Errorf("缓存数据库完整性检查异常: %s", check)
	}
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := recoverInterruptedState(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("恢复缓存运行状态失败: %w", err)
	}
	return db, nil
}

// recoverInterruptedState 在进程启动/缓存打开时处理上次异常退出遗留的中间状态：
// 运行中的扫描批次标记为 failed（不触发 missing 标记）；processing 文件退回 pending 等待重新处理。
func recoverInterruptedState(ctx context.Context, db *sql.DB) error {
	now := time.Now().Unix()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE scan_runs
		SET status = 'failed', finished_at = COALESCE(finished_at, ?),
		    error_message = CASE WHEN error_message = '' THEN '服务重启，扫描未完成' ELSE error_message END
		WHERE status = 'running'`, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE file_scan_cache
		SET scan_status = 'pending', updated_at = ?
		WHERE scan_status = 'processing'`, now); err != nil {
		return err
	}
	return tx.Commit()
}

// quarantineDatabase 将损坏的数据库及其 WAL/SHM 旁路文件改名保留（不删除），随后由调用方重建空库。
func quarantineDatabase(dbPath string) error {
	info, err := os.Stat(dbPath)
	if err != nil {
		return fmt.Errorf("缓存数据库文件不可用: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("缓存数据库路径不是普通文件: %s", dbPath)
	}
	ts := time.Now().Format("20060102-150405")
	base := dbPath + ".corrupt-" + ts
	target := base
	for i := 1; ; i++ {
		if _, err := os.Stat(target); os.IsNotExist(err) {
			break
		}
		target = fmt.Sprintf("%s-%d", base, i)
	}
	// 主库统一使用同一后缀，旁路文件沿用 SQLite 的 -wal / -shm 命名，避免新旧文件错配。
	if err := os.Rename(dbPath, target); err != nil {
		return err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		src := dbPath + suffix
		if st, err := os.Stat(src); err == nil && st.Mode().IsRegular() {
			_ = os.Rename(src, target+suffix)
		}
	}
	return nil
}

// OpenDatabase 打开并校验缓存数据库。若文件损坏，先隔离旧文件再重建空库（返回 recovered=true）；
// 若仍无法打开，返回错误，由上层降级为原有处理流程。
func OpenDatabase(dbPath string) (db *sql.DB, recovered bool, err error) {
	db, err = openAndInit(dbPath)
	if err == nil {
		return db, false, nil
	}
	firstErr := err
	if qerr := quarantineDatabase(dbPath); qerr != nil {
		return nil, false, fmt.Errorf("%v；隔离损坏数据库失败: %v", firstErr, qerr)
	}
	db2, err2 := openAndInit(dbPath)
	if err2 != nil {
		return nil, false, fmt.Errorf("%v；重建缓存数据库后仍失败: %v", firstErr, err2)
	}
	return db2, true, nil
}
