package scan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mediasorter/mediasorter/internal/ai"
	cachepkg "github.com/mediasorter/mediasorter/internal/cache"
	parsecache "github.com/mediasorter/mediasorter/internal/cache/parse"
	scancache "github.com/mediasorter/mediasorter/internal/cache/scan"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/store"
)

type failingBackend struct {
	store.Backend
	id    string
	files []store.Entry
	err   error
}

func (b *failingBackend) ID() string   { return b.id }
func (b *failingBackend) Name() string { return b.id }
func (b *failingBackend) Type() string { return "local" }
func (b *failingBackend) Walk(ctx context.Context, dir string, fn func(store.Entry) error) error {
	for _, f := range b.files {
		if err := fn(f); err != nil {
			return err
		}
	}
	return b.err
}

func newCachedScanner(scanSvc *scancache.Service, parseSvc *parsecache.Service, orgFP string) *Scanner {
	sc := NewScanner()
	sc.DirTitleLevels = 3
	sc.ScanCache = scanSvc
	sc.ParseCache = parseSvc
	sc.SetCacheContext(orgFP, false)
	return sc
}

func completeIndex(sc *Scanner) map[string]string {
	out := map[string]string{}
	for _, vf := range sc.Index.All() {
		if vf.KeeperOnly {
			continue
		}
		out[vf.StorageID+":"+vf.Path] = "completed"
	}
	return out
}

func writeVideo(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 存储断开/遍历失败：扫描批次 failed、错误落库、历史记录不被标 missing；恢复完整扫描后才确认缺失。
func TestScannerWalkErrorKeepsHistory(t *testing.T) {
	cfg := config.DefaultCacheConfig()
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	scanSvc := scancache.New(db, cfg.FileScan)
	parseSvc := parsecache.New(db, cfg.AIParse)

	root := t.TempDir()
	writeVideo(t, root, "FilmA (2020).mkv")
	writeVideo(t, root, "FilmB (2020).mkv")
	backend := store.NewLocal("local", "本地", root)
	ctx := context.Background()

	// 首次完整扫描并全部完成
	sc := newCachedScanner(scanSvc, parseSvc, "org-1")
	if err := sc.ScanStorage(ctx, backend, root, nil); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	if len(sc.Index.All()) != 2 {
		t.Fatalf("expected 2 indexed files, got %d", len(sc.Index.All()))
	}
	sc.FinalizeCache(completeIndex(sc), true, false, "")

	// 模拟 WebDAV 超时 / SMB 断开：遍历中途报错
	ents, err := backend.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var first store.Entry
	for _, e := range ents {
		if !e.IsDir && strings.HasSuffix(e.Name, ".mkv") {
			first = e
			break
		}
	}
	fail := &failingBackend{id: "local", files: []store.Entry{first}, err: errors.New("webdav timeout / smb disconnected")}
	sc2 := newCachedScanner(scanSvc, parseSvc, "org-1")
	if err := sc2.ScanStorage(ctx, fail, root, nil); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected walk error, got %v", err)
	}

	// 历史记录原样保留
	var statusA, statusB string
	db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path='FilmA (2020).mkv'`).Scan(&statusA)
	db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path='FilmB (2020).mkv'`).Scan(&statusB)
	if statusA != "completed" || statusB != "completed" {
		t.Fatalf("walk failure must not mark missing: A=%q B=%q", statusA, statusB)
	}
	var runStatus, errMsg string
	var missing int
	if err := db.QueryRow(`SELECT status, error_message, missing_files FROM scan_runs ORDER BY started_at DESC, scan_id DESC LIMIT 1`).Scan(&runStatus, &errMsg, &missing); err != nil {
		t.Fatal(err)
	}
	if runStatus != "failed" || !strings.Contains(errMsg, "webdav timeout") || missing != 0 {
		t.Fatalf("failed batch unexpected: status=%q err=%q missing=%d", runStatus, errMsg, missing)
	}

	// 断开恢复后，先确认两个文件都还在时完整扫描 → 仍全部 unchanged，不产生 missing
	sc3 := newCachedScanner(scanSvc, parseSvc, "org-1")
	if err := sc3.ScanStorage(ctx, backend, root, nil); err != nil {
		t.Fatal(err)
	}
	sc3.FinalizeCache(completeIndex(sc3), true, false, "")
	var midB string
	db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path='FilmB (2020).mkv'`).Scan(&midB)
	if midB != "unchanged" {
		t.Fatalf("FilmB should be unchanged after complete recovery scan, got %q", midB)
	}
	// 恢复连接后确认 FilmB 已被删除；下一次完整成功扫描才标记 missing
	_ = os.Remove(filepath.Join(root, "FilmB (2020).mkv"))
	sc4 := newCachedScanner(scanSvc, parseSvc, "org-1")
	// 恢复后目录中只剩 FilmA
	if err := sc4.ScanStorage(ctx, backend, root, nil); err != nil {
		t.Fatal(err)
	}
	sc4.FinalizeCache(completeIndex(sc4), true, false, "")
	var afterB string
	db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path='FilmB (2020).mkv'`).Scan(&afterB)
	if afterB != "missing" {
		t.Fatalf("after complete successful scan, FilmB=%q want missing", afterB)
	}
	var afterA string
	db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path='FilmA (2020).mkv'`).Scan(&afterA)
	if afterA != "unchanged" {
		t.Fatalf("FilmA should be skipped unchanged, got %q", afterA)
	}
}

// 扫描任务中途取消：批次 cancelled，未完成文件保持待处理，上次成功记录不被标缺失；下次扫描自动续跑。
func TestScannerCancelledMidwayKeepsHistoryAndResumes(t *testing.T) {
	cfg := config.DefaultCacheConfig()
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	scanSvc := scancache.New(db, cfg.FileScan)
	parseSvc := parsecache.New(db, cfg.AIParse)
	root := t.TempDir()
	writeVideo(t, root, "Alpha (2020).mkv")
	writeVideo(t, root, "Beta (2020).mkv")
	backend := store.NewLocal("local", "本地", root)
	ctx := context.Background()

	sc := newCachedScanner(scanSvc, parseSvc, "org-1")
	if err := sc.ScanStorage(ctx, backend, root, nil); err != nil {
		t.Fatal(err)
	}
	sc.FinalizeCache(completeIndex(sc), true, false, "")

	// 新增两个文件；处理第一个新文件时取消任务，第二个新文件尚未处理即遇到取消
	writeVideo(t, root, "Gamma (2020).mkv")
	writeVideo(t, root, "Delta (2020).mkv")
	cctx, cancel := context.WithCancel(ctx)
	sc2 := newCachedScanner(scanSvc, parseSvc, "org-1")
	resolverCalls := 0
	sc2.TitleResolver = func(ctx context.Context, info *ai.MediaInfo) (bool, string) {
		resolverCalls++
		cancel()
		return true, ""
	}
	if err := sc2.ScanStorage(cctx, backend, root, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if resolverCalls != 1 {
		t.Fatalf("only the new file should be processed, resolver calls=%d", resolverCalls)
	}
	// 模拟 Server 收到 ctx 错误后的收尾
	sc2.FinalizeCache(nil, false, true, context.Canceled.Error())

	for _, name := range []string{"Alpha (2020).mkv", "Beta (2020).mkv"} {
		var st string
		db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path=?`, name).Scan(&st)
		if st == "missing" || st == "failed" {
			t.Fatalf("previous completed record %s must stay intact, got %q", name, st)
		}
	}
	for _, name := range []string{"Gamma (2020).mkv", "Delta (2020).mkv"} {
		var st string
		db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path=?`, name).Scan(&st)
		if st == "completed" || st == "unchanged" || st == "missing" {
			t.Fatalf("interrupted file %s must stay pending/discovered for retry, got %q", name, st)
		}
	}
	var runStatus, errMsg string
	var missing int
	db.QueryRow(`SELECT status, error_message, missing_files FROM scan_runs ORDER BY started_at DESC, scan_id DESC LIMIT 1`).Scan(&runStatus, &errMsg, &missing)
	if runStatus != "cancelled" || missing != 0 || !strings.Contains(errMsg, "canceled") {
		t.Fatalf("cancelled batch unexpected: status=%q err=%q missing=%d", runStatus, errMsg, missing)
	}

	// 下次扫描：前两个跳过 unchanged，Gamma/Delta 重试并完成
	sc3 := newCachedScanner(scanSvc, parseSvc, "org-1")
	if err := sc3.ScanStorage(ctx, backend, root, nil); err != nil {
		t.Fatal(err)
	}
	sc3.FinalizeCache(completeIndex(sc3), true, false, "")
	for _, name := range []string{"Alpha (2020).mkv", "Beta (2020).mkv"} {
		var st string
		db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path=?`, name).Scan(&st)
		if st != "unchanged" {
			t.Fatalf("resumed scan should skip unchanged %s, got %q", name, st)
		}
	}
	for _, name := range []string{"Gamma (2020).mkv", "Delta (2020).mkv"} {
		var st string
		db.QueryRow(`SELECT scan_status FROM file_scan_cache WHERE file_path=?`, name).Scan(&st)
		if st != "completed" {
			t.Fatalf("%s should complete after retry, got %q", name, st)
		}
	}
	var missingAfter int
	db.QueryRow(`SELECT COUNT(*) FROM file_scan_cache WHERE scan_status='missing'`).Scan(&missingAfter)
	if missingAfter != 0 {
		t.Fatalf("no file should be missing after resumed scan, got %d", missingAfter)
	}
}
