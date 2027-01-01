package scancache_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	cachepkg "github.com/mediasorter/mediasorter/internal/cache"
	scancache "github.com/mediasorter/mediasorter/internal/cache/scan"
	"github.com/mediasorter/mediasorter/internal/config"
)

const testOrgFP = "org-fp-v1"

func newScanService(t *testing.T, mutate func(*config.FileScanCacheConfig)) (*sql.DB, *scancache.Service, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	cfg := config.DefaultCacheConfig().FileScan
	if mutate != nil {
		mutate(&cfg)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, scancache.New(db, cfg), dbPath
}

func genFiles(n int) []scancache.FileMeta {
	out := make([]scancache.FileMeta, n)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("inbox/film_%04d.mkv", i)
		out[i] = scancache.FileMeta{Path: name, Name: fmt.Sprintf("film_%04d.mkv", i), Size: int64(1000 + i), ModTime: int64(i+1) * 1_000_000_000}
	}
	return out
}

// completeScan 执行一次“扫描→全部成功完成”的完整批次，返回批次与判定。
func completeScan(t *testing.T, svc *scancache.Service, storageID, root, scope, orgFP string, files []scancache.FileMeta, force bool) (*scancache.Run, []scancache.Verdict) {
	t.Helper()
	ctx := context.Background()
	run, err := svc.BeginRun(ctx, storageID, root, orgFP, force)
	if err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	run.Scope = scope
	verdicts, err := svc.Classify(ctx, run, files)
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	var outs []scancache.Outcome
	for i, f := range files {
		if verdicts[i].Skip {
			continue
		}
		outs = append(outs, scancache.Outcome{
			Path: f.Path, Status: "completed",
			InfoJSON: fmt.Sprintf(`{"title":"Film%d","year":2020,"type":"movie","engine":"regex","ai":false}`, i),
		})
	}
	if err := svc.FinishRun(ctx, run, outs, true, false, ""); err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	return run, verdicts
}

func statusOf(t *testing.T, db *sql.DB, storageID, path string) string {
	t.Helper()
	var st string
	if err := db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE storage_id=? AND file_path=?`, storageID, path).Scan(&st); err != nil {
		t.Fatalf("status of %s/%s: %v", storageID, path, err)
	}
	return st
}

// 验收场景：首次扫描 1000 个文件全部建索引；第二次无变化全部跳过；新增 10 个只处理新增；
// 修改 5 个只重新处理这 5 个；删除 5 个在完整扫描成功后标记 missing。
func TestIncrementalLifecycle1000(t *testing.T) {
	db, svc, _ := newScanService(t, nil)
	base := genFiles(1000)

	run1, v1 := completeScan(t, svc, "local", "/media", "", testOrgFP, base, false)
	if run1.New != 1000 || run1.Changed != 0 || run1.Unchanged != 0 || run1.Missing != 0 {
		t.Fatalf("first scan stats unexpected: %+v", run1)
	}
	for i, v := range v1 {
		if v.Skip || v.Status != "discovered" {
			t.Fatalf("file %d should be discovered, got %+v", i, v)
		}
	}
	var completed int
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status='completed'`).Scan(&completed)
	if completed != 1000 {
		t.Fatalf("completed rows=%d", completed)
	}
	var orgFP, parsed string
	db.QueryRow(`SELECT organize_fingerprint, parsed_result_json FROM file_scan_cache WHERE file_path=?`, base[0].Path).Scan(&orgFP, &parsed)
	if orgFP != testOrgFP || parsed == "" {
		t.Fatalf("completed row should persist organize fp and parsed result: org=%q parsed=%q", orgFP, parsed)
	}
	if run1.ID == "" || !regexp.MustCompile(`^scan_\d{8}_\d{3}$`).MatchString(run1.ID) {
		t.Fatalf("unexpected scan id: %q", run1.ID)
	}

	// 第二次扫描：全部未变化，不进入后续处理
	run2, v2 := completeScan(t, svc, "local", "/media", "", testOrgFP, base, false)
	if run2.ID == run1.ID {
		t.Fatal("scan ids must be unique per run")
	}
	if run2.Unchanged != 1000 || run2.New != 0 || run2.Changed != 0 || run2.Missing != 0 {
		t.Fatalf("second scan stats unexpected: %+v", run2)
	}
	for i, v := range v2 {
		if !v.Skip || v.Status != "unchanged" || v.OrganizeInfo == "" {
			t.Fatalf("file %d should be skipped unchanged with cached organize info, got %+v", i, v)
		}
	}

	// 第三次：删除前 5 个(index 0-4)、修改 index 10-14、新增 10 个
	var third []scancache.FileMeta
	for i := 5; i < 1000; i++ {
		f := base[i]
		if i >= 10 && i < 15 {
			f.Size++ // 模拟文件变化
		}
		third = append(third, f)
	}
	for i := 0; i < 10; i++ {
		third = append(third, scancache.FileMeta{Path: fmt.Sprintf("inbox/new_%04d.mkv", i), Name: fmt.Sprintf("new_%04d.mkv", i), Size: 500, ModTime: 9_000_000_000_000})
	}
	run3, v3 := completeScan(t, svc, "local", "/media", "", testOrgFP, third, false)
	if run3.Total != 1005 || run3.New != 10 || run3.Changed != 5 || run3.Unchanged != 990 || run3.Missing != 5 {
		t.Fatalf("third scan stats unexpected: %+v", run3)
	}
	changedSeen, skipSeen := 0, 0
	for _, v := range v3 {
		switch v.Status {
		case "changed":
			changedSeen++
		case "unchanged":
			skipSeen++
		}
	}
	if changedSeen != 5 || skipSeen != 990 {
		t.Fatalf("verdict changed=%d unchanged=%d", changedSeen, skipSeen)
	}
	for i := 0; i < 5; i++ {
		if st := statusOf(t, db, "local", base[i].Path); st != "missing" {
			t.Fatalf("deleted file %d status=%q, want missing", i, st)
		}
	}
	for i := 10; i < 15; i++ {
		if st := statusOf(t, db, "local", base[i].Path); st != "completed" {
			t.Fatalf("modified file %d status=%q, want completed", i, st)
		}
	}
	for i := 0; i < 10; i++ {
		if st := statusOf(t, db, "local", fmt.Sprintf("inbox/new_%04d.mkv", i)); st != "completed" {
			t.Fatalf("new file %d status=%q, want completed", i, st)
		}
	}
	var status string
	var total, newN, changedN, unchangedN, missingN int
	var finished sql.NullInt64
	var errMsg, rootPath string
	if err := db.QueryRow(`SELECT status, finished_at, total_files, new_files, changed_files, unchanged_files, missing_files, error_message, root_path FROM scan_runs WHERE scan_id=?`, run3.ID).
		Scan(&status, &finished, &total, &newN, &changedN, &unchangedN, &missingN, &errMsg, &rootPath); err != nil {
		t.Fatal(err)
	}
	if status != "completed" || !finished.Valid || total != 1005 || newN != 10 || changedN != 5 || unchangedN != 990 || missingN != 5 || errMsg != "" || rootPath != "" {
		t.Fatalf("scan_runs row unexpected: status=%s finished=%v total=%d new=%d changed=%d unchanged=%d missing=%d err=%q root=%q",
			status, finished.Valid, total, newN, changedN, unchangedN, missingN, errMsg, rootPath)
	}

	// 第四次：稳定状态，无任何处理与缺失变化
	run4, _ := completeScan(t, svc, "local", "/media", "", testOrgFP, third, false)
	if run4.Unchanged != 1005 || run4.New != 0 || run4.Changed != 0 || run4.Missing != 0 {
		t.Fatalf("fourth scan stats unexpected: %+v", run4)
	}
	// 同秒内再次创建批次，scan_id 也不应冲突
	run5, _ := completeScan(t, svc, "local", "/media", "", testOrgFP, third, false)
	if run5.ID == run4.ID {
		t.Fatalf("scan id collision: %s", run5.ID)
	}
}

// 只有完整成功的批次才能标记 missing：失败、取消、partial 均不得改动历史记录。
func TestIncompleteScansNeverMarkMissing(t *testing.T) {
	db, svc, _ := newScanService(t, nil)
	ctx := context.Background()
	base := genFiles(3)
	completeScan(t, svc, "local", "/media", "", testOrgFP, base, false)
	subset := base[:2]
	check := func(label string) {
		if st := statusOf(t, db, "local", base[2].Path); st != "completed" {
			t.Fatalf("%s: missing record was modified to %q", label, st)
		}
	}
	runScan := func(complete, cancelled bool, errMsg string) *scancache.Run {
		run, err := svc.BeginRun(ctx, "local", "/media", testOrgFP, false)
		if err != nil {
			t.Fatal(err)
		}
		run.Scope = ""
		vs, err := svc.Classify(ctx, run, subset)
		if err != nil {
			t.Fatal(err)
		}
		var outs []scancache.Outcome
		for i, f := range subset {
			if !vs[i].Skip {
				outs = append(outs, scancache.Outcome{Path: f.Path, Status: "completed", InfoJSON: `{"title":"T","engine":"regex"}`})
			}
		}
		if err := svc.FinishRun(ctx, run, outs, complete, cancelled, errMsg); err != nil {
			t.Fatal(err)
		}
		return run
	}

	r1 := runScan(false, false, "walk failed: connection reset by peer")
	check("failed run")
	if r1.Missing != 0 {
		t.Fatalf("failed run marked %d missing", r1.Missing)
	}
	r2 := runScan(true, true, "")
	check("cancelled run")
	if r2.Missing != 0 {
		t.Fatalf("cancelled run marked %d missing", r2.Missing)
	}
	r3 := runScan(true, false, "partial: some attributes unavailable")
	check("partial run")
	if r3.Missing != 0 {
		t.Fatalf("partial run marked %d missing", r3.Missing)
	}
	// 对应批次状态与错误信息落库
	assertRun := func(id, wantStatus, wantErrSubstr string) {
		t.Helper()
		var st, msg string
		if err := db.QueryRow(`SELECT status, error_message FROM scan_runs WHERE scan_id=?`, id).Scan(&st, &msg); err != nil {
			t.Fatal(err)
		}
		if st != wantStatus || (wantErrSubstr != "" && !contains(msg, wantErrSubstr)) {
			t.Fatalf("scan_run %s: status=%q msg=%q, want %q containing %q", id, st, msg, wantStatus, wantErrSubstr)
		}
	}
	assertRun(r1.ID, "failed", "connection reset")
	assertRun(r2.ID, "cancelled", "")
	assertRun(r3.ID, "partial", "attributes unavailable")

	// 完整成功后，未出现的文件才标记 missing
	r4 := runScan(true, false, "")
	if r4.Missing != 1 {
		t.Fatalf("completed run should mark 1 missing, got %d", r4.Missing)
	}
	if st := statusOf(t, db, "local", base[2].Path); st != "missing" {
		t.Fatalf("after complete run status=%q, want missing", st)
	}
	assertRun(r4.ID, "completed", "")
}

func TestScopeAndStorageIsolation(t *testing.T) {
	db, svc, _ := newScanService(t, nil)
	ctx := context.Background()
	// 同一存储的 inbox 与 other，以及另一个存储 nas
	completeScan(t, svc, "local", "/media", "inbox", testOrgFP, []scancache.FileMeta{
		{Path: "inbox/a.mkv", Name: "a.mkv", Size: 1, ModTime: 1},
	}, false)
	completeScan(t, svc, "local", "/media", "other", testOrgFP, []scancache.FileMeta{
		{Path: "other/b.mkv", Name: "b.mkv", Size: 1, ModTime: 1},
	}, false)
	completeScan(t, svc, "nas", "/media", "inbox", testOrgFP, []scancache.FileMeta{
		{Path: "inbox/a.mkv", Name: "a.mkv", Size: 1, ModTime: 1},
	}, false)
	// 仅扫描 local 的 inbox，且只发现一个新文件 c
	run, err := svc.BeginRun(ctx, "local", "/media", testOrgFP, false)
	if err != nil {
		t.Fatal(err)
	}
	run.Scope = "inbox"
	files := []scancache.FileMeta{{Path: "inbox/c.mkv", Name: "c.mkv", Size: 1, ModTime: 1}}
	vs, err := svc.Classify(ctx, run, files)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishRun(ctx, run, []scancache.Outcome{{Path: "inbox/c.mkv", Status: "completed", InfoJSON: `{"title":"C","engine":"regex"}`}}, true, false, ""); err != nil {
		t.Fatal(err)
	}
	if run.Missing != 1 {
		t.Fatalf("expected only inbox/a missing, got %d", run.Missing)
	}
	if st := statusOf(t, db, "local", "inbox/a.mkv"); st != "missing" {
		t.Fatalf("local inbox/a=%q, want missing", st)
	}
	if st := statusOf(t, db, "local", "other/b.mkv"); st != "completed" {
		t.Fatalf("local other/b=%q, must be untouched", st)
	}
	if st := statusOf(t, db, "nas", "inbox/a.mkv"); st != "completed" {
		t.Fatalf("nas inbox/a=%q, must be untouched", st)
	}
	if st := statusOf(t, db, "local", "inbox/c.mkv"); st != "completed" {
		t.Fatalf("new file c=%q, want completed", st)
	}
	_ = vs

	// scope 为 inbox 的空目录扫描 → 仅把 inbox/c 标记 missing
	emptyRun, err := svc.BeginRun(ctx, "local", "/media", testOrgFP, false)
	if err != nil {
		t.Fatal(err)
	}
	emptyRun.Scope = "inbox"
	if _, err := svc.Classify(ctx, emptyRun, nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishRun(ctx, emptyRun, nil, true, false, ""); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, db, "local", "inbox/c.mkv"); st != "missing" {
		t.Fatalf("inbox/c=%q, want missing", st)
	}
	if st := statusOf(t, db, "local", "other/b.mkv"); st != "completed" {
		t.Fatalf("other/b=%q, must still be untouched", st)
	}
}

func TestFingerprintChangesForceReprocess(t *testing.T) {
	db, svc, _ := newScanService(t, nil)
	ctx := context.Background()
	files := []scancache.FileMeta{{Path: "inbox/a.mkv", Name: "a.mkv", Size: 100, ModTime: 5_000_000_000, ETag: "e1"}}
	completeScan(t, svc, "local", "/media", "inbox", testOrgFP, files, false)

	// ETag 变化（大小/时间相同）必须重新处理
	f2 := []scancache.FileMeta{{Path: "inbox/a.mkv", Name: "a.mkv", Size: 100, ModTime: 5_000_000_000, ETag: "e2"}}
	run, vs := completeScan(t, svc, "local", "/media", "inbox", testOrgFP, f2, false)
	if vs[0].Skip || vs[0].Status != "changed" || run.Changed != 1 || run.Unchanged != 0 {
		t.Fatalf("etag change should mark changed: verdict=%+v run=%+v", vs[0], run)
	}
	// 相同属性再次扫描 → 跳过
	run, vs = completeScan(t, svc, "local", "/media", "inbox", testOrgFP, f2, false)
	if !vs[0].Skip || run.Unchanged != 1 {
		t.Fatalf("unchanged etag scan should skip: %+v", run)
	}
	// 整理上下文指纹变化（如规则/TMDB语言/模型变化）→ 重新处理（pending），不丢历史记录
	run, vs = completeScan(t, svc, "local", "/media", "inbox", "org-fp-v2", f2, false)
	if vs[0].Skip || vs[0].Status != "pending" || run.Retried != 1 || run.Changed != 0 || run.Missing != 0 {
		t.Fatalf("org fingerprint change should requeue without dropping: verdict=%+v run=%+v", vs[0], run)
	}
	// 强制重新处理（人工修正）
	run, vs = completeScan(t, svc, "local", "/media", "inbox", "org-fp-v2", f2, true)
	if vs[0].Skip || vs[0].Status != "pending" || run.Retried != 1 {
		t.Fatalf("force reprocess should requeue: verdict=%+v run=%+v", vs[0], run)
	}

	// 上次 failed / pending 必须重试（同指纹不跳过）
	runA, err := svc.BeginRun(ctx, "local", "/media", "org-fp-v3", false)
	if err != nil {
		t.Fatal(err)
	}
	runA.Scope = "inbox"
	vs, err = svc.Classify(ctx, runA, f2)
	if err != nil || vs[0].Skip {
		t.Fatalf("pending record must not skip: %+v err=%v", vs, err)
	}
	if err := svc.FinishRun(ctx, runA, []scancache.Outcome{{Path: "inbox/a.mkv", Status: "failed"}}, true, false, ""); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, db, "local", "inbox/a.mkv"); st != "failed" {
		t.Fatalf("status=%q want failed", st)
	}
	runB, err := svc.BeginRun(ctx, "local", "/media", "org-fp-v3", false)
	if err != nil {
		t.Fatal(err)
	}
	runB.Scope = "inbox"
	vs, err = svc.Classify(ctx, runB, f2)
	if err != nil || vs[0].Skip || vs[0].Status != "pending" {
		t.Fatalf("failed record must retry: %+v err=%v", vs, err)
	}
	if err := svc.FinishRun(ctx, runB, []scancache.Outcome{{Path: "inbox/a.mkv", Status: "completed", InfoJSON: `{"title":"A","engine":"regex"}`}}, true, false, ""); err != nil {
		t.Fatal(err)
	}
}

func TestIncrementalOffAndVerifyInterval(t *testing.T) {
	// incremental=false：记录状态但仍全量重处理
	db, svc, _ := newScanService(t, func(c *config.FileScanCacheConfig) { c.Incremental = false })
	files := []scancache.FileMeta{{Path: "inbox/a.mkv", Name: "a.mkv", Size: 1, ModTime: 1}}
	completeScan(t, svc, "local", "/media", "inbox", testOrgFP, files, false)
	run, vs := completeScan(t, svc, "local", "/media", "inbox", testOrgFP, files, false)
	if vs[0].Skip || run.Unchanged != 0 || run.Retried != 1 {
		t.Fatalf("incremental=false should reprocess: %+v %+v", vs[0], run)
	}
	_ = db

	// verify_interval：到达间隔后强制完整核对（全部重新处理）
	db2, svc2, _ := newScanService(t, func(c *config.FileScanCacheConfig) { c.VerifyInterval = 60 })
	completeScan(t, svc2, "local", "/media", "inbox", testOrgFP, files, false)
	// 未到间隔 → 仍跳过
	run, vs = completeScan(t, svc2, "local", "/media", "inbox", testOrgFP, files, false)
	if !vs[0].Skip {
		t.Fatalf("before verify interval should still skip: %+v", run)
	}
	// 模拟上次完成时间在 120 秒前
	if _, err := db2.Exec(`UPDATE scan_runs SET finished_at = finished_at - 120 WHERE status='completed'`); err != nil {
		t.Fatal(err)
	}
	run, vs = completeScan(t, svc2, "local", "/media", "inbox", testOrgFP, files, false)
	if vs[0].Skip || run.Retried != 1 {
		t.Fatalf("after verify interval should force full check: %+v %+v", vs[0], run)
	}
}

func TestDetectMissingDisabled(t *testing.T) {
	db, svc, _ := newScanService(t, func(c *config.FileScanCacheConfig) { c.DetectMissing = false })
	base := genFiles(2)
	completeScan(t, svc, "local", "/media", "", testOrgFP, base, false)
	run, _ := completeScan(t, svc, "local", "/media", "", testOrgFP, base[:1], false)
	if run.Missing != 0 {
		t.Fatalf("missing should be disabled, got %d", run.Missing)
	}
	if st := statusOf(t, db, "local", base[1].Path); st != "completed" {
		t.Fatalf("record should stay completed, got %q", st)
	}
}

func TestUnreliableAttributesNeverUnchanged(t *testing.T) {
	db, svc, _ := newScanService(t, nil)
	// 大小、修改时间、ETag 全部缺失：不得视为 unchanged
	files := []scancache.FileMeta{{Path: "inbox/x.mkv", Name: "x.mkv"}}
	completeScan(t, svc, "local", "/media", "inbox", testOrgFP, files, false)
	run, vs := completeScan(t, svc, "local", "/media", "inbox", testOrgFP, files, false)
	if vs[0].Skip || run.Unchanged != 0 {
		t.Fatalf("unreliable attributes must never skip: %+v %+v", vs[0], run)
	}
	if st := statusOf(t, db, "local", "inbox/x.mkv"); st != "completed" {
		t.Fatalf("after completion status=%q", st)
	}
}

func TestPersistenceAcrossReopen(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultCacheConfig().FileScan
	svc := scancache.New(db, cfg)
	files := []scancache.FileMeta{{Path: "inbox/a.mkv", Name: "a.mkv", Size: 10, ModTime: 7}}
	completeScan(t, svc, "local", "/media", "inbox", testOrgFP, files, false)
	_ = db.Close()

	db2, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	svc2 := scancache.New(db2, cfg)
	run, vs := completeScan(t, svc2, "local", "/media", "inbox", testOrgFP, files, false)
	if !vs[0].Skip || run.Unchanged != 1 || vs[0].OrganizeInfo == "" {
		t.Fatalf("after reopen, unchanged file should be skipped using persisted cache: verdict=%+v run=%+v", vs[0], run)
	}
}

func TestRenameNewPathAndOldMissing(t *testing.T) {
	db, svc, _ := newScanService(t, nil)
	old := []scancache.FileMeta{{Path: "inbox/old.mkv", Name: "old.mkv", Size: 8, ModTime: 3}}
	completeScan(t, svc, "local", "/media", "inbox", testOrgFP, old, false)
	renamed := []scancache.FileMeta{{Path: "inbox/new.mkv", Name: "new.mkv", Size: 8, ModTime: 3}}
	run, vs := completeScan(t, svc, "local", "/media", "inbox", testOrgFP, renamed, false)
	if vs[0].Status != "discovered" || run.New != 1 || run.Missing != 1 {
		t.Fatalf("renamed file should be discovered and old path missing: %+v %+v", vs[0], run)
	}
	if st := statusOf(t, db, "local", "inbox/old.mkv"); st != "missing" {
		t.Fatalf("old path=%q want missing", st)
	}
	if st := statusOf(t, db, "local", "inbox/new.mkv"); st != "completed" {
		t.Fatalf("new path=%q want completed", st)
	}
}

func TestNormalizedPathDedup(t *testing.T) {
	db, svc, _ := newScanService(t, nil)
	// 传入带反斜杠/前导斜杠/重复斜杠的路径，应规范化到同一条记录
	f := []scancache.FileMeta{{Path: `\inbox\sub//a.mkv`, Name: "a.mkv", Size: 5, ModTime: 9}}
	completeScan(t, svc, "local", "/media", "inbox", testOrgFP, f, false)
	var count int
	db.QueryRow(`SELECT COUNT(*), MIN(file_path) FROM file_scan_cache`).Scan(&count, new(string))
	var stored string
	db.QueryRow(`SELECT file_path FROM file_scan_cache`).Scan(&stored)
	if count != 1 || stored != "inbox/sub/a.mkv" {
		t.Fatalf("path normalization failed: count=%d path=%q", count, stored)
	}
	// 再次以不同写法提供同一路径 → 命中 unchanged
	f2 := []scancache.FileMeta{{Path: "inbox/sub/a.mkv", Name: "a.mkv", Size: 5, ModTime: 9}}
	run, vs := completeScan(t, svc, "local", "/media", "inbox", testOrgFP, f2, false)
	if !vs[0].Skip || run.Unchanged != 1 || run.New != 0 {
		t.Fatalf("normalized path should match existing record: %+v", run)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// missing 记录按保存天数清理；仍在使用的 completed 记录不受影响；写入结算路径同样会清理过期缺失记录。
func TestMissingRetentionPrune(t *testing.T) {
	db, svc, _ := newScanService(t, func(c *config.FileScanCacheConfig) { c.MissingRetentionDays = 7 })
	ctx := context.Background()
	base := genFiles(3)
	completeScan(t, svc, "local", "/media", "", testOrgFP, base, false)
	// 只发现第一个文件 → 其余两个标 missing
	run, _ := completeScan(t, svc, "local", "/media", "", testOrgFP, base[:1], false)
	if run.Missing != 2 {
		t.Fatalf("expected 2 missing, got %d", run.Missing)
	}
	old := time.Now().AddDate(0, 0, -10).Unix()
	if _, err := db.Exec(`UPDATE file_scan_cache SET updated_at = ?`, old); err != nil {
		t.Fatal(err)
	}
	n, err := svc.PruneExpired(ctx)
	if err != nil || n != 2 {
		t.Fatalf("PruneExpired n=%d err=%v", n, err)
	}
	// 仍在使用的记录（completed / unchanged）即使很旧也不能被保留时间清理
	var activeRows, missingRows int
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status IN ('completed','unchanged')`).Scan(&activeRows)
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status='missing'`).Scan(&missingRows)
	if activeRows != 1 || missingRows != 0 {
		t.Fatalf("after prune active=%d missing=%d", activeRows, missingRows)
	}
	// 重新引入缺失记录，并在 FinishRun 成功结算时清理
	completeScan(t, svc, "local", "/media", "", testOrgFP, base[:2], false)
	run2, _ := completeScan(t, svc, "local", "/media", "", testOrgFP, base[:1], false)
	if run2.Missing != 1 {
		t.Fatalf("expected one missing record before prune-on-finish, got %d", run2.Missing)
	}
	if _, err := db.Exec(`UPDATE file_scan_cache SET updated_at = ? WHERE scan_status='missing'`, old); err != nil {
		t.Fatal(err)
	}
	completeScan(t, svc, "local", "/media", "", testOrgFP, base[:1], false)
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status='missing'`).Scan(&missingRows)
	if missingRows != 0 {
		t.Fatalf("FinishRun should prune expired missing records, remaining=%d", missingRows)
	}
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status IN ('completed','unchanged')`).Scan(&activeRows)
	if activeRows != 1 {
		t.Fatalf("active record must remain, got %d", activeRows)
	}
}
