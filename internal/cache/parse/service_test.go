package parsecache_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mediasorter/mediasorter/internal/ai"
	cachepkg "github.com/mediasorter/mediasorter/internal/cache"
	parsecache "github.com/mediasorter/mediasorter/internal/cache/parse"
	"github.com/mediasorter/mediasorter/internal/config"
)

func newParseService(t *testing.T, mutate func(*config.AIParseCacheConfig)) (*sql.DB, *parsecache.Service) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	cfg := config.DefaultCacheConfig().AIParse
	if mutate != nil {
		mutate(&cfg)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, parsecache.New(db, cfg)
}

func regexReq(filename, contextFP string) parsecache.Request {
	return parsecache.Request{
		ParserVersion: "mediasorter-regex-parser-v1", Engine: "regex",
		ModelFingerprint: "regex-fp", Filename: filename,
		ContextFingerprint: contextFP, ConfigFingerprint: "cfg-fp",
	}
}

func TestFirstParseMissThenHit(t *testing.T) {
	db, svc := newParseService(t, nil)
	ctx := context.Background()
	calls := 0
	compute := func() ai.MediaInfo {
		calls++
		return ai.MediaInfo{Title: "一斩苍穹", Year: 2026, Season: 1, Episode: 22, Resolution: "4K", Source: "GB", ReleaseGroup: "GM-Team", Type: "episode", Engine: "regex", AI: false}
	}
	req := regexReq("一斩苍穹.S01E22.4K.GB.GM-Team.mkv", "ctx-a")
	// 首次：未命中并推理
	r1 := svc.GetOrCompute(ctx, req, compute)
	if calls != 1 || r1.Title != "一斩苍穹" || r1.Episode != 22 || r1.Engine != "regex" {
		t.Fatalf("first parse unexpected: calls=%d result=%+v", calls, r1)
	}
	st1 := svc.Snapshot()
	if st1.Miss != 1 || st1.Inference != 1 || st1.Hit != 0 {
		t.Fatalf("first stats: %+v", st1)
	}
	var parserVersion, engine, modelFP, ctxFP, cfgFP, filename, resultJSON string
	var hitCount int
	if err := db.QueryRow(`SELECT filename, parser_version, engine_type, model_fingerprint, context_fingerprint, config_fingerprint, result_json, hit_count FROM ai_parse_cache`).
		Scan(&filename, &parserVersion, &engine, &modelFP, &ctxFP, &cfgFP, &resultJSON, &hitCount); err != nil {
		t.Fatal(err)
	}
	if filename != req.Filename || parserVersion != req.ParserVersion || engine != "regex" || modelFP != req.ModelFingerprint || ctxFP != req.ContextFingerprint || cfgFP != req.ConfigFingerprint {
		t.Fatalf("stored key fields mismatch: filename=%q parser=%q engine=%q model=%q ctx=%q cfg=%q", filename, parserVersion, engine, modelFP, ctxFP, cfgFP)
	}
	if hitCount != 0 || resultJSON == "" {
		t.Fatalf("new row hit_count=%d json=%q", hitCount, resultJSON)
	}
	// 再次相同输入：直接命中，不重复推理
	r2 := svc.GetOrCompute(ctx, req, func() ai.MediaInfo {
		calls++
		t.Fatal("cache hit must not call compute")
		return ai.MediaInfo{}
	})
	if calls != 1 || r2.Title != r1.Title || r2.Episode != r1.Episode || r2.ReleaseGroup != r1.ReleaseGroup || r2.Resolution != r1.Resolution {
		t.Fatalf("hit result mismatch: %+v vs %+v", r2, r1)
	}
	st2 := svc.Snapshot()
	if st2.Hit != 1 || st2.Miss != 1 || st2.Inference != 1 {
		t.Fatalf("second stats: %+v", st2)
	}
	var newHit int
	db.QueryRow(`SELECT hit_count FROM ai_parse_cache`).Scan(&newHit)
	if newHit != 1 {
		t.Fatalf("hit_count=%d want 1", newHit)
	}
}

func TestContextAndFilenameIsolation(t *testing.T) {
	_, svc := newParseService(t, nil)
	ctx := context.Background()
	calls := 0
	compute := func() ai.MediaInfo {
		calls++
		return ai.MediaInfo{Title: "X", Engine: "regex"}
	}
	a := regexReq("01.mkv", "ctx-A")
	b := regexReq("01.mkv", "ctx-B") // 同文件名、不同目录上下文
	c := regexReq("02.mkv", "ctx-A") // 同上下文、不同文件名
	svc.GetOrCompute(ctx, a, compute)
	svc.GetOrCompute(ctx, b, compute)
	svc.GetOrCompute(ctx, c, compute)
	if calls != 3 {
		t.Fatalf("different context/filename must not share result, calls=%d", calls)
	}
	if a.ContextFingerprint == b.ContextFingerprint || parsecache.BuildKey(a) == parsecache.BuildKey(b) {
		t.Fatal("context must participate in cache key")
	}
	// 相同输入再次命中
	svc.GetOrCompute(ctx, b, compute)
	if calls != 3 {
		t.Fatalf("same context should hit, calls=%d", calls)
	}
	if st := svc.Snapshot(); st.Miss != 3 || st.Hit != 1 || st.Inference != 3 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestEngineAndModelFingerprintIsolation(t *testing.T) {
	db, svc := newParseService(t, nil)
	ctx := context.Background()
	regex := regexReq("Movie.2024.mkv", "ctx")
	onnx := regex
	onnx.Engine = "onnx"
	onnx.ParserVersion = "mediasorter-onnx-parser-v1"
	onnx.ModelFingerprint = "model-fp-1"

	calls := map[string]int{}
	computeFor := func(engine string) func() ai.MediaInfo {
		return func() ai.MediaInfo {
			calls[engine]++
			return ai.MediaInfo{Title: engine + "-title", Engine: engine}
		}
	}
	svc.GetOrCompute(ctx, regex, computeFor("regex"))
	svc.GetOrCompute(ctx, onnx, computeFor("onnx")) // 引擎隔离：不得命中 regex 结果
	if calls["regex"] != 1 || calls["onnx"] != 1 {
		t.Fatalf("engine isolation failed: %+v", calls)
	}
	n, _ := svc.Count(ctx)
	if n != 2 {
		t.Fatalf("expected 2 rows, got %d", n)
	}
	var kind string
	db.QueryRow(`SELECT engine_type FROM ai_parse_cache WHERE cache_key=?`, parsecache.BuildKey(onnx)).Scan(&kind)
	if kind != "onnx" {
		t.Fatalf("engine_type=%q", kind)
	}
	// 同一 onnx 请求再次命中
	r := svc.GetOrCompute(ctx, onnx, computeFor("onnx"))
	if calls["onnx"] != 1 || r.Title != "onnx-title" {
		t.Fatalf("onnx cache should hit: %+v calls=%+v", r, calls)
	}
	// 模型指纹变化（模型/tokenizer/labels 升级）→ 新键，不命中旧模型结果
	onnx2 := onnx
	onnx2.ModelFingerprint = "model-fp-2"
	r2 := svc.GetOrCompute(ctx, onnx2, computeFor("onnx"))
	if calls["onnx"] != 2 || r2.Title != "onnx-title" {
		t.Fatalf("model change must miss old cache: calls=%+v", calls)
	}
	// 旧模型请求仍命中旧缓存
	svc.GetOrCompute(ctx, onnx, computeFor("onnx"))
	if calls["onnx"] != 2 {
		t.Fatalf("old model cache should remain valid for old key: calls=%+v", calls)
	}
	// 解析器版本 / 配置指纹变化 → 新键
	onnx3 := onnx
	onnx3.ParserVersion = "mediasorter-onnx-parser-v2"
	svc.GetOrCompute(ctx, onnx3, computeFor("onnx"))
	onnx4 := onnx
	onnx4.ConfigFingerprint = "cfg-fp-v2"
	svc.GetOrCompute(ctx, onnx4, computeFor("onnx"))
	if calls["onnx"] != 4 {
		t.Fatalf("parser/config fingerprint changes must miss: calls=%+v", calls)
	}
}

func TestEngineFallbackResultNotStoredUnderWrongEngine(t *testing.T) {
	_, svc := newParseService(t, nil)
	ctx := context.Background()
	req := regexReq("Movie.mkv", "ctx")
	req.Engine = "onnx"
	req.ParserVersion = "mediasorter-onnx-parser-v1"
	req.ModelFingerprint = "onnx-fp"
	calls := 0
	compute := func() ai.MediaInfo {
		calls++
		// 模拟 ONNX 推理失败/空结果回退到正则
		return ai.MediaInfo{Title: "Movie", Engine: "regex"}
	}
	svc.GetOrCompute(ctx, req, compute)
	n, _ := svc.Count(ctx)
	if n != 0 {
		t.Fatalf("fallback result must not be stored under onnx key, rows=%d", n)
	}
	svc.GetOrCompute(ctx, req, compute)
	if calls != 2 {
		t.Fatalf("fallback result should be recomputed, calls=%d", calls)
	}
	if st := svc.Snapshot(); st.Miss != 2 || st.Inference != 2 || st.WriteError != 0 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestSingleflightConcurrentSameKey(t *testing.T) {
	_, svc := newParseService(t, nil)
	ctx := context.Background()
	req := regexReq("Concurrent.2024.mkv", "ctx")
	var calls int32
	compute := func() ai.MediaInfo {
		atomic.AddInt32(&calls, 1)
		time.Sleep(60 * time.Millisecond)
		return ai.MediaInfo{Title: "Concurrent", Year: 2024, Engine: "regex", Type: "movie"}
	}
	const workers = 16
	var wg sync.WaitGroup
	results := make([]ai.MediaInfo, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = svc.GetOrCompute(ctx, req, compute)
		}(i)
	}
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("same cache key must be merged by singleflight, compute calls=%d", got)
	}
	for i, r := range results {
		if r.Title != "Concurrent" || r.Year != 2024 {
			t.Fatalf("worker %d got wrong result: %+v", i, r)
		}
	}
	st := svc.Snapshot()
	if st.Inference != 1 || st.Miss != 1 {
		t.Fatalf("stats should count one inference: %+v", st)
	}
	if n, _ := svc.Count(ctx); n != 1 {
		t.Fatalf("rows=%d want 1", n)
	}
}

func TestCacheFailureFallsBackToParser(t *testing.T) {
	db, svc := newParseService(t, nil)
	ctx := context.Background()
	// 模拟缓存数据库不可用：关闭连接后读写都会失败
	_ = db.Close()
	calls := 0
	r := svc.GetOrCompute(ctx, regexReq("Fallback.mkv", "ctx"), func() ai.MediaInfo {
		calls++
		return ai.MediaInfo{Title: "Fallback", Engine: "regex", Type: "movie"}
	})
	if calls != 1 || r.Title != "Fallback" {
		t.Fatalf("parser result must be returned even when cache is unavailable: calls=%d result=%+v", calls, r)
	}
	st := svc.Snapshot()
	if st.WriteError == 0 || st.Inference != 1 {
		t.Fatalf("write_error should be counted, stats=%+v", st)
	}
}

func TestMaxEntriesPrunesOldestAndRebuilds(t *testing.T) {
	_, svc := newParseService(t, func(c *config.AIParseCacheConfig) { c.MaxEntries = 3 })
	ctx := context.Background()
	calls := 0
	compute := func() ai.MediaInfo {
		calls++
		return ai.MediaInfo{Title: "T", Engine: "regex"}
	}
	for i := 0; i < 5; i++ {
		req := regexReq("file-"+string(rune('a'+i))+".mkv", "ctx")
		svc.GetOrCompute(ctx, req, compute)
	}
	if calls != 5 {
		t.Fatalf("calls=%d", calls)
	}
	n, _ := svc.Count(ctx)
	if n != 3 {
		t.Fatalf("max_entries=3 should limit rows, got %d", n)
	}
	// 最早的 file-a 已被淘汰 → 再次解析重新计算并写入
	svc.GetOrCompute(ctx, regexReq("file-a.mkv", "ctx"), compute)
	if calls != 6 {
		t.Fatalf("evicted entry should be recomputed, calls=%d", calls)
	}
	n, _ = svc.Count(ctx)
	if n != 3 {
		t.Fatalf("rows after rebuild=%d", n)
	}
}

func TestPurgeRebuildsCache(t *testing.T) {
	_, svc := newParseService(t, nil)
	ctx := context.Background()
	calls := 0
	compute := func() ai.MediaInfo {
		calls++
		return ai.MediaInfo{Title: "T", Engine: "regex"}
	}
	req := regexReq("Purge.mkv", "ctx")
	svc.GetOrCompute(ctx, req, compute)
	svc.GetOrCompute(ctx, req, compute)
	if calls != 1 {
		t.Fatalf("expected hit after first parse, calls=%d", calls)
	}
	if err := svc.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := svc.Count(ctx); n != 0 {
		t.Fatalf("after purge rows=%d", n)
	}
	svc.GetOrCompute(ctx, req, compute)
	if calls != 2 {
		t.Fatalf("after purge should recompute, calls=%d", calls)
	}
}

func TestEngineCacheFlags(t *testing.T) {
	_, svc := newParseService(t, func(c *config.AIParseCacheConfig) {
		c.CacheRuleParser = false
		c.CacheONNXParser = true
	})
	ctx := context.Background()
	calls := 0
	compute := func() ai.MediaInfo {
		calls++
		return ai.MediaInfo{Title: "T", Engine: "regex"}
	}
	req := regexReq("RuleOff.mkv", "ctx")
	svc.GetOrCompute(ctx, req, compute)
	svc.GetOrCompute(ctx, req, compute)
	if calls != 2 {
		t.Fatalf("cache_rule_parser=false must bypass rule parser cache, calls=%d", calls)
	}
	if n, _ := svc.Count(ctx); n != 0 {
		t.Fatalf("rows=%d want 0", n)
	}
	if st := svc.Snapshot(); st.Inference != 2 || st.Hit != 0 {
		t.Fatalf("stats=%+v", st)
	}
}

func TestNormalizeFilenameAndBuildKey(t *testing.T) {
	a := regexReq("  Movie.mkv  ", "ctx")
	b := regexReq("Movie.mkv", "ctx")
	if parsecache.NormalizeFilename(a.Filename) != "Movie.mkv" {
		t.Fatalf("normalize failed: %q", parsecache.NormalizeFilename(a.Filename))
	}
	if parsecache.BuildKey(a) != parsecache.BuildKey(b) {
		t.Fatal("surrounding spaces in filename should normalize to same key")
	}
	// 大小写敏感（模型输入区分大小写），不得小写化
	if parsecache.BuildKey(regexReq("movie.mkv", "ctx")) == parsecache.BuildKey(b) {
		t.Fatal("filename normalization must preserve case")
	}
	// 任一维度变化都必须改变 key
	base := regexReq("Movie.mkv", "ctx")
	variants := []parsecache.Request{}
	for _, mut := range []func(*parsecache.Request){
		func(r *parsecache.Request) { r.ParserVersion += "-v2" },
		func(r *parsecache.Request) { r.Engine = "onnx" },
		func(r *parsecache.Request) { r.ModelFingerprint += "-v2" },
		func(r *parsecache.Request) { r.Filename += ".mp4" },
		func(r *parsecache.Request) { r.ContextFingerprint += "-v2" },
		func(r *parsecache.Request) { r.ConfigFingerprint += "-v2" },
	} {
		v := base
		mut(&v)
		variants = append(variants, v)
	}
	for i, v := range variants {
		if parsecache.BuildKey(v) == parsecache.BuildKey(base) {
			t.Fatalf("variant %d should change cache key", i)
		}
	}
}

// 保存时间（retention_days）与最大记录数支持运行时热更新，并按最后使用时间清理；关闭规则缓存立即生效。
func TestRetentionMaxEntriesLiveUpdate(t *testing.T) {
	db, svc := newParseService(t, func(c *config.AIParseCacheConfig) {
		c.MaxEntries = 0
		c.RetentionDays = 0
		c.CacheRuleParser = true
	})
	ctx := context.Background()
	calls := 0
	compute := func() ai.MediaInfo {
		calls++
		return ai.MediaInfo{Title: "T", Engine: "regex"}
	}
	old := time.Now().AddDate(0, 0, -10).Unix()
	reqA := regexReq("Old.mkv", "ctx")
	svc.GetOrCompute(ctx, reqA, compute)
	if _, err := db.Exec(`UPDATE ai_parse_cache SET last_used_at = ?`, old); err != nil {
		t.Fatal(err)
	}
	// 保存 retention_days=7 后立即清理超期记录
	cfg := config.DefaultCacheConfig().AIParse
	cfg.MaxEntries = 0
	cfg.RetentionDays = 7
	svc.UpdateConfig(cfg)
	if err := svc.EnforceLimits(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := svc.Count(ctx); n != 0 {
		t.Fatalf("expired parse cache should be pruned immediately on config update, rows=%d", n)
	}
	// 再次写入后把时间改为过期，再解析新文件名时写入路径也会自动清理旧记录
	svc.GetOrCompute(ctx, reqA, compute)
	if _, err := db.Exec(`UPDATE ai_parse_cache SET last_used_at = ?`, old); err != nil {
		t.Fatal(err)
	}
	reqB := regexReq("New.mkv", "ctx")
	svc.GetOrCompute(ctx, reqB, compute)
	// A 被清理后重新计算（第 2 次），B 新算（第 3 次）；写入 B 时顺带清掉已过期的 A，仅剩 B 一条。
	if n, _ := svc.Count(ctx); n != 1 {
		t.Fatalf("retention prune on write should leave only fresh entry, rows=%d", n)
	}
	if calls != 3 {
		t.Fatalf("calls=%d want 3", calls)
	}
	// 最大记录数热更新：立即只保留最近使用的 1 条
	svc.GetOrCompute(ctx, regexReq("Third.mkv", "ctx"), compute)
	cfg2 := cfg
	cfg2.MaxEntries = 1
	cfg2.RetentionDays = 0
	svc.UpdateConfig(cfg2)
	if err := svc.EnforceLimits(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := svc.Count(ctx); n != 1 {
		t.Fatalf("max_entries=1 should leave 1 row, got %d", n)
	}
	// 热关闭规则解析缓存：不再读取/写入缓存，每次直接解析
	cfg3 := cfg2
	cfg3.CacheRuleParser = false
	svc.UpdateConfig(cfg3)
	before := calls
	svc.GetOrCompute(ctx, regexReq("Uncached.mkv", "ctx"), compute)
	svc.GetOrCompute(ctx, regexReq("Uncached.mkv", "ctx"), compute)
	if calls-before != 2 {
		t.Fatalf("cache_rule_parser=false should bypass cache immediately, calls delta=%d", calls-before)
	}
	if n, _ := svc.Count(ctx); n != 1 {
		t.Fatalf("disabled parser cache must not write new rows, rows=%d", n)
	}
}
