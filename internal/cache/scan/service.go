package scancache

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/mediasorter/mediasorter/internal/cache/fp"
	"github.com/mediasorter/mediasorter/internal/config"
)

// New 创建文件扫描缓存服务。
func New(db *sql.DB, cfg config.FileScanCacheConfig) *Service {
	return &Service{db: db, cfg: cfg, now: time.Now}
}

// Snapshot 返回进程内累计的扫描指标快照。
func (s *Service) Snapshot() Stats {
	s.statM.Lock()
	defer s.statM.Unlock()
	return s.stats
}

// config 返回当前生效的配置副本（支持运行时热更新）。
func (s *Service) config() config.FileScanCacheConfig {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

// UpdateConfig 热更新文件扫描缓存配置（下一次扫描/结算批次时生效）。
func (s *Service) UpdateConfig(cfg config.FileScanCacheConfig) {
	s.cfgMu.Lock()
	s.cfg = cfg
	s.cfgMu.Unlock()
}

// PruneExpired 清理超过保留天数的 missing 记录（missing_retention_days=0 表示永久保留）。
func (s *Service) PruneExpired(ctx context.Context) (int64, error) {
	cfg := s.config()
	if s.db == nil || cfg.MissingRetentionDays <= 0 {
		return 0, nil
	}
	cutoff := s.now().AddDate(0, 0, -cfg.MissingRetentionDays).Unix()
	res, err := s.db.ExecContext(ctx, `DELETE FROM file_scan_cache WHERE scan_status = 'missing' AND updated_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Service) addStats(fn func(*Stats)) {
	s.statM.Lock()
	fn(&s.stats)
	s.statM.Unlock()
}

// BeginRun 创建一次扫描批次（scan_runs.status=running）。
func (s *Service) BeginRun(ctx context.Context, storageID, root, orgFingerprint string, forceReprocess bool) (*Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	day := now.Format("20060102")
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scan_runs WHERE scan_id LIKE ?`, "scan_"+day+"_%").Scan(&count); err != nil {
		return nil, err
	}
	var id string
	for seq := count + 1; ; seq++ {
		cand := fmt.Sprintf("scan_%s_%03d", day, seq)
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scan_runs WHERE scan_id = ?`, cand).Scan(&exists); err != nil {
			return nil, err
		}
		if exists == 0 {
			id = cand
			break
		}
	}
	started := now.Unix()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO scan_runs (scan_id, storage_id, root_path, status, started_at)
		VALUES (?, ?, ?, 'running', ?)`, id, storageID, root, started); err != nil {
		return nil, err
	}
	run := &Run{ID: id, StorageID: storageID, Root: root, OrgFingerprint: orgFingerprint, StartedAt: started, ForceReprocess: forceReprocess}
	log.Printf("[ScanCache] scan started scan_id=%s storage=%s root=%s", id, storageID, root)
	return run, nil
}

// Classify 在一个事务内比较本次发现的文件与历史记录，写入最新状态并返回每个文件的判定。
//   - 无历史记录 → discovered（新建索引）；
//   - 指纹变化 / 上次 missing 后重新出现 / 无法获取可靠属性 → changed（重新处理）；
//   - 指纹一致、上次 completed|unchanged、整理上下文指纹一致、增量开启且非强制重扫 → unchanged（跳过）；
//   - 其他（上次失败/未完成、整理上下文变化、增量关闭、强制核对）→ pending（重新处理，保留指纹）。
func (s *Service) Classify(ctx context.Context, run *Run, files []FileMeta) ([]Verdict, error) {
	cfg := s.config()
	now := s.now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := loadStorageRecords(ctx, tx, run.StorageID)
	if err != nil {
		return nil, err
	}

	forceAll := false
	if cfg.VerifyInterval > 0 {
		var lastFinished sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(finished_at) FROM scan_runs
			WHERE storage_id = ? AND root_path = ? AND status = 'completed' AND scan_id <> ?`,
			run.StorageID, run.Scope, run.ID).Scan(&lastFinished); err != nil {
			return nil, err
		}
		if lastFinished.Valid && lastFinished.Int64 > 0 && now-lastFinished.Int64 >= cfg.VerifyInterval {
			forceAll = true
		}
	}

	verdicts := make([]Verdict, len(files))
	run.Total = len(files)
	run.New, run.Changed, run.Unchanged, run.Retried = 0, 0, 0, 0
	seen := make(map[string]bool, len(files))
	for i, f := range files {
		norm := fp.NormalizePath(f.Path)
		if norm == "" || seen[norm] {
			// 遍历结果中重复或空路径：不重复处理，也不计入统计。
			verdicts[i] = Verdict{Skip: true, Status: "unchanged"}
			run.Unchanged++
			continue
		}
		seen[norm] = true
		fingerprint := fp.FileFingerprint(run.StorageID, norm, f.Size, f.ModTime, f.ETag)
		v := Verdict{Fingerprint: fingerprint}
		rec, ok := existing[norm]
		reliable := !(f.ModTime == 0 && f.Size == 0 && f.ETag == "")
		switch {
		case !ok:
			if err := insertScanRecord(ctx, tx, run.StorageID, f, norm, fingerprint, "discovered", now, run.ID); err != nil {
				return nil, err
			}
			v.Status = "discovered"
			run.New++
		case rec.Fingerprint != fingerprint || rec.ScanStatus == "missing" || !reliable:
			if err := updateScanRecordChanged(ctx, tx, run.StorageID, f, norm, fingerprint, "changed", now, run.ID); err != nil {
				return nil, err
			}
			v.Status = "changed"
			run.Changed++
		default:
			skip := cfg.Incremental && !forceAll && !run.ForceReprocess &&
				(rec.ScanStatus == "completed" || rec.ScanStatus == "unchanged") &&
				rec.OrgFP != "" && rec.OrgFP == run.OrgFingerprint && rec.ParsedResult != "" && reliable
			if skip {
				if err := markScanRecordUnchanged(ctx, tx, run.StorageID, norm, run.ID, now); err != nil {
					return nil, err
				}
				v.Skip = true
				v.Status = "unchanged"
				v.OrganizeInfo = rec.ParsedResult
				run.Unchanged++
			} else {
				if err := updateScanRecordRetry(ctx, tx, run.StorageID, f, norm, fingerprint, now, run.ID); err != nil {
					return nil, err
				}
				v.Status = "pending"
				run.Retried++
			}
		}
		verdicts[i] = v
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return verdicts, nil
}

// MarkProcessing 把文件标记为 processing（开始解析/整理前调用）。
func (s *Service) MarkProcessing(ctx context.Context, run *Run, filePath string) error {
	norm := fp.NormalizePath(filePath)
	_, err := s.db.ExecContext(ctx, `UPDATE file_scan_cache SET scan_status = 'processing', updated_at = ?
		WHERE storage_id = ? AND file_path = ? AND last_seen_scan = ?`,
		s.now().Unix(), run.StorageID, norm, run.ID)
	return err
}

// FinishRun 结束扫描批次：回写每个文件的最终状态、在“完整成功且启用 detect_missing”时标记缺失文件，并落盘批次统计。
func (s *Service) FinishRun(ctx context.Context, run *Run, outcomes []Outcome, complete, cancelled bool, errMsg string) error {
	cfg := s.config()
	nowTs := s.now()
	now := nowTs.Unix()
	status := "failed"
	switch {
	case cancelled:
		status = "cancelled"
		if errMsg == "" {
			errMsg = "扫描被取消"
		}
	case complete:
		if errMsg != "" {
			status = "partial"
		} else {
			status = "completed"
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, o := range outcomes {
		norm := fp.NormalizePath(o.Path)
		if norm == "" {
			continue
		}
		st := o.Status
		switch st {
		case "completed", "failed", "pending":
		default:
			st = "failed"
		}
		if st == "completed" {
			_, err = tx.ExecContext(ctx, `UPDATE file_scan_cache SET
				scan_status = 'completed', organize_fingerprint = ?,
				parsed_result_json = CASE WHEN ? <> '' THEN ? ELSE parsed_result_json END,
				updated_at = ?
				WHERE storage_id = ? AND file_path = ? AND last_seen_scan = ?`,
				run.OrgFingerprint, o.InfoJSON, o.InfoJSON, now, run.StorageID, norm, run.ID)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE file_scan_cache SET
				scan_status = ?, organize_fingerprint = '', updated_at = ?
				WHERE storage_id = ? AND file_path = ? AND last_seen_scan = ?`,
				st, now, run.StorageID, norm, run.ID)
		}
		if err != nil {
			return err
		}
	}

	missing := 0
	// 关键安全规则：只有完整成功（completed）的扫描批次才允许确认缺失；取消、失败、部分完成一律不动历史记录。
	if status == "completed" && cfg.DetectMissing {
		rows, err := tx.QueryContext(ctx, `SELECT id, file_path FROM file_scan_cache
			WHERE storage_id = ? AND last_seen_scan <> ? AND scan_status <> 'missing'`, run.StorageID, run.ID)
		if err != nil {
			return err
		}
		type cand struct {
			id   int64
			path string
		}
		var cands []cand
		for rows.Next() {
			var c cand
			if err := rows.Scan(&c.id, &c.path); err != nil {
				rows.Close()
				return err
			}
			if InScope(c.path, run.Scope) {
				cands = append(cands, c)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, c := range cands {
			if _, err := tx.ExecContext(ctx, `UPDATE file_scan_cache SET scan_status = 'missing', updated_at = ? WHERE id = ?`, now, c.id); err != nil {
				return err
			}
			missing++
		}
	}
	run.Missing = missing

	// 已确认缺失的记录按保留天数清理（missing_retention_days=0 表示永久保留）；不影响仍在用的文件记录。
	if status == "completed" && cfg.MissingRetentionDays > 0 {
		cutoff := nowTs.AddDate(0, 0, -cfg.MissingRetentionDays).Unix()
		if _, err := tx.ExecContext(ctx, `DELETE FROM file_scan_cache
			WHERE storage_id = ? AND scan_status = 'missing' AND updated_at < ?`, run.StorageID, cutoff); err != nil {
			return err
		}
	}

	if len(errMsg) > 2000 {
		errMsg = errMsg[:2000]
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scan_runs SET
		status = ?, finished_at = ?, total_files = ?, new_files = ?, changed_files = ?,
		unchanged_files = ?, missing_files = ?, error_message = ?, root_path = ?
		WHERE scan_id = ?`,
		status, now, run.Total, run.New, run.Changed, run.Unchanged, missing, errMsg, run.Scope, run.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.addStats(func(st *Stats) {
		st.Runs++
		st.Total += int64(run.Total)
		st.New += int64(run.New)
		st.Changed += int64(run.Changed)
		st.Unchanged += int64(run.Unchanged)
		st.Retried += int64(run.Retried)
		st.Missing += int64(missing)
	})
	suffix := ""
	if errMsg != "" {
		suffix = " error=" + strings.ReplaceAll(errMsg, "\n", " ")
	}
	log.Printf("[ScanCache] scan %s scan_id=%s storage=%s total=%d new=%d changed=%d unchanged=%d retried=%d missing=%d%s",
		status, run.ID, run.StorageID, run.Total, run.New, run.Changed, run.Unchanged, run.Retried, missing, suffix)
	return nil
}

// InScope 判断存储内相对路径是否位于扫描范围前缀内（scope 为空表示整个存储）。
func InScope(p, scope string) bool {
	scope = fp.NormalizePath(scope)
	if scope == "" {
		return true
	}
	p = fp.NormalizePath(p)
	return p == scope || strings.HasPrefix(p, scope+"/")
}
