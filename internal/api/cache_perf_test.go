package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/config"
)

// TestCachePerformance1000 是验收用的 1000 文件首次扫描 / 第二次扫描对比（默认跳过，避免常规测试变慢）：
//
//	MEDIASORTER_PERF_TEST=1 go test ./internal/api -run TestCachePerformance1000 -v -count=1
//
// 设置 MEDIASORTER_PERF_ONNX=1 且 MEDIASORTER_PERF_MODEL=<模型路径> 时加载真实 ONNX 模型（需 ONNX Runtime 动态库），
// 否则使用内置规则解析器（同样走完整的解析缓存与 singleflight 路径）。
func TestCachePerformance1000(t *testing.T) {
	if os.Getenv("MEDIASORTER_PERF_TEST") == "" {
		t.Skip("set MEDIASORTER_PERF_TEST=1 to run the 1000-file cache performance comparison")
	}
	engineLabel := "regex（内置规则解析器）"
	if os.Getenv("MEDIASORTER_PERF_ONNX") != "" {
		model := os.Getenv("MEDIASORTER_PERF_MODEL")
		if model == "" {
			t.Fatal("MEDIASORTER_PERF_MODEL is required when MEDIASORTER_PERF_ONNX=1")
		}
		if err := ai.InitORT(model, 0, ""); err != nil {
			t.Fatalf("InitORT: %v", err)
		}
		if err := ai.LoadModelAssets(model, ""); err != nil {
			t.Fatalf("LoadModelAssets: %v", err)
		}
		if ai.ActiveEngine() != "onnx" {
			t.Fatalf("expected onnx engine, got %q", ai.ActiveEngine())
		}
		engineLabel = "onnx int8（MediaSorterV6A，单会话）"
		t.Logf("MODEL fingerprint=%s", ai.ModelFingerprint("onnx"))
	} else {
		t.Logf("MODEL fingerprint=%s", ai.ModelFingerprint("regex"))
	}

	env := newCacheTestEnv(t, []config.Rule{cacheTestFileNameRule("local:dups")}, nil)
	const total = 1000
	base := time.Now().Add(-24 * time.Hour)
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("Film%04d (2020).mkv", i)
		p := filepath.Join(env.mediaRoot, name)
		writeMediaFile(t, p, fmt.Sprintf("dummy-video-%04d", i))
		mt := base.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	scanSvc := env.srv.cacheMgr.Scan()
	parseSvc := env.srv.cacheMgr.Parse()
	if scanSvc == nil || parseSvc == nil {
		t.Fatal("cache services must be available")
	}

	// 第一次扫描：完整建立文件索引 + AI 解析缓存
	t0 := time.Now()
	env.srv.ScanAndOrganize(ctx, false)
	first := time.Since(t0)
	ss1, ps1 := scanSvc.Snapshot(), parseSvc.Snapshot()

	// 第二次扫描：同一批未变化文件
	t1 := time.Now()
	env.srv.ScanAndOrganize(ctx, false)
	second := time.Since(t1)
	ss2, ps2 := scanSvc.Snapshot(), parseSvc.Snapshot()

	cachedEntries, _ := parseSvc.Count(ctx)
	dbInfo, _ := os.Stat(env.cachePath)
	dbBytes := int64(0)
	if dbInfo != nil {
		dbBytes = dbInfo.Size()
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if fi, err := os.Stat(env.cachePath + suffix); err == nil {
			dbBytes += fi.Size()
		}
	}

	t.Logf("[PERF] engine=%s files=%d first=%s second=%s speedup=%.2fx scan_first=%+v scan_second_delta=%+v parse_first=%+v parse_second=%+v parse_cache_entries=%d cache_files_bytes=%d",
		engineLabel, total, first.Round(time.Millisecond), second.Round(time.Millisecond),
		float64(first)/float64(second), ss1,
		struct {
			Runs, Unchanged, New, Changed, Missing int64
		}{ss2.Runs - ss1.Runs, ss2.Unchanged - ss1.Unchanged, ss2.New - ss1.New, ss2.Changed - ss1.Changed, ss2.Missing - ss1.Missing},
		ps1, ps2, cachedEntries, dbBytes)
	t.Logf("[PERF-DELTA] parse_second_delta={Hit:%d Miss:%d Inference:%d WriteError:%d}",
		ps2.Hit-ps1.Hit, ps2.Miss-ps1.Miss, ps2.Inference-ps1.Inference, ps2.WriteError-ps1.WriteError)

	// 首次扫描准确性：1000 个文件全部建立索引、全部实际解析并写入缓存
	if ss1.Total != total || ss1.New != total || ss1.Changed != 0 || ss1.Unchanged != 0 || ss1.Missing != 0 {
		t.Fatalf("first scan stats unexpected: %+v", ss1)
	}
	if ps1.Inference != total || ps1.Miss != total || ps1.Hit != 0 || ps1.WriteError != 0 {
		t.Fatalf("first parse stats unexpected: %+v", ps1)
	}
	if cachedEntries != total {
		t.Fatalf("parse cache entries=%d want %d", cachedEntries, total)
	}
	// 第二次扫描：未变化文件全部跳过，不产生任何解析调用/推理
	if ss2.Runs-ss1.Runs != 1 || ss2.Unchanged-ss1.Unchanged != total || ss2.New != ss1.New || ss2.Changed != ss1.Changed || ss2.Missing != ss1.Missing {
		t.Fatalf("second scan delta unexpected: before=%+v after=%+v", ss1, ss2)
	}
	if ps2.Inference != ps1.Inference || ps2.Miss != ps1.Miss || ps2.Hit != ps1.Hit || ps2.WriteError != ps1.WriteError {
		t.Fatalf("second scan must not invoke parser: before=%+v after=%+v", ps1, ps2)
	}
	if second >= first {
		t.Fatalf("second scan (%s) should be faster than first (%s)", second, first)
	}
	// 文件仍然全部留在原位（已完成且名称规范 → 不重复处理）
	entries, err := os.ReadDir(env.mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	videos := 0
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".mkv" {
			videos++
		}
	}
	if videos != total {
		t.Fatalf("all %d files should remain in place after scans, got %d", total, videos)
	}
}
