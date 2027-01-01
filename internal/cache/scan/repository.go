package scancache

import (
	"context"
	"database/sql"
)

// scanRecord 是 file_scan_cache 中与增量判定相关的列。
type scanRecord struct {
	Path         string
	Fingerprint  string
	ScanStatus   string
	OrgFP        string
	ParsedResult string
}

// loadStorageRecords 读取某存储的全部扫描记录（按规范化 file_path 索引）。
func loadStorageRecords(ctx context.Context, tx *sql.Tx, storageID string) (map[string]scanRecord, error) {
	rows, err := tx.QueryContext(ctx, `SELECT file_path, fingerprint, scan_status, organize_fingerprint, parsed_result_json
		FROM file_scan_cache WHERE storage_id = ?`, storageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]scanRecord{}
	for rows.Next() {
		var r scanRecord
		if err := rows.Scan(&r.Path, &r.Fingerprint, &r.ScanStatus, &r.OrgFP, &r.ParsedResult); err != nil {
			return nil, err
		}
		out[r.Path] = r
	}
	return out, rows.Err()
}

func insertScanRecord(ctx context.Context, tx *sql.Tx, storageID string, f FileMeta, norm, fingerprint, status string, now int64, runID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO file_scan_cache
		(storage_id, file_path, file_name, file_size, mod_time, etag, fingerprint, scan_status, last_seen_scan, created_at, updated_at, organize_fingerprint, parsed_result_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '')`,
		storageID, norm, f.Name, f.Size, f.ModTime, f.ETag, fingerprint, status, runID, now, now)
	return err
}

// updateScanRecordChanged 更新指纹变化的记录：刷新属性与指纹、清空整理上下文与上次结果。
func updateScanRecordChanged(ctx context.Context, tx *sql.Tx, storageID string, f FileMeta, norm, fingerprint, status string, now int64, runID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE file_scan_cache SET
		file_name = ?, file_size = ?, mod_time = ?, etag = ?, fingerprint = ?,
		scan_status = ?, last_seen_scan = ?, updated_at = ?, organize_fingerprint = '', parsed_result_json = ''
		WHERE storage_id = ? AND file_path = ?`,
		f.Name, f.Size, f.ModTime, f.ETag, fingerprint, status, runID, now, storageID, norm)
	return err
}

// updateScanRecordRetry 更新同指纹但需要重新处理的记录（上次失败/未完成/整理上下文变化）。
// 保留 parsed_result_json 仅用于诊断，最终完成时会被本次整理结果覆盖。
func updateScanRecordRetry(ctx context.Context, tx *sql.Tx, storageID string, f FileMeta, norm, fingerprint string, now int64, runID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE file_scan_cache SET
		file_name = ?, file_size = ?, mod_time = ?, etag = ?, fingerprint = ?,
		scan_status = 'pending', last_seen_scan = ?, updated_at = ?, organize_fingerprint = ''
		WHERE storage_id = ? AND file_path = ?`,
		f.Name, f.Size, f.ModTime, f.ETag, fingerprint, runID, now, storageID, norm)
	return err
}

// markScanRecordUnchanged 标记指纹未变化且已完成：仅刷新 last_seen_scan / 状态 / 更新时间。
func markScanRecordUnchanged(ctx context.Context, tx *sql.Tx, storageID, norm, runID string, now int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE file_scan_cache SET
		scan_status = 'unchanged', last_seen_scan = ?, updated_at = ?
		WHERE storage_id = ? AND file_path = ?`, runID, now, storageID, norm)
	return err
}
