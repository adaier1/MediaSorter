package tmdbcache_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cachepkg "github.com/mediasorter/mediasorter/internal/cache"
	tmdbcache "github.com/mediasorter/mediasorter/internal/cache/tmdb"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/tmdb"
)

func newTMDBService(t *testing.T, mutate func(*config.TMDBCacheConfig)) (*sql.DB, *tmdbcache.Service) {
	t.Helper()
	db, _, err := cachepkg.OpenDatabase(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	cfg := config.DefaultCacheConfig().TMDB
	if mutate != nil {
		mutate(&cfg)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, tmdbcache.New(db, cfg)
}

func tmdbReq(title, mediaType string, year int) tmdbcache.Request {
	return tmdbcache.Request{Title: title, MediaType: mediaType, YearHint: year, Language: "zh-CN"}
}

func foundResult(title string, id, year int) tmdb.Result {
	return tmdb.Result{Found: true, Title: title, OriginalTitle: title, TMDBID: id, Year: year, MediaType: "movie", Chinese: true, Replaced: title != "Inception"}
}

func TestLookupHitReusesPersistedResult(t *testing.T) {
	db, svc := newTMDBService(t, nil)
	ctx := context.Background()
	req := tmdbReq("Inception", "movie", 2010)
	calls := 0
	compute := func() (tmdb.Result, error) {
		calls++
		return foundResult("盗梦空间", 27205, 2010), nil
	}
	r1, err := svc.Lookup(ctx, req, compute)
	if err != nil || !r1.Found || calls != 1 {
		t.Fatalf("first lookup: calls=%d res=%+v err=%v", calls, r1, err)
	}
	if st := svc.Snapshot(); st.Miss != 1 || st.Store != 1 || st.Hit != 0 {
		t.Fatalf("stats after first lookup: %+v", st)
	}
	var title, resolved, raw, language string
	var year, tmdbID, hitCount, createdAt, lastUsed int64
	if err := db.QueryRow(`SELECT title, resolved_title, year, tmdb_id, language, result_json, hit_count, created_at, last_used_at FROM tmdb_cache`).
		Scan(&title, &resolved, &year, &tmdbID, &language, &raw, &hitCount, &createdAt, &lastUsed); err != nil {
		t.Fatal(err)
	}
	if title != "Inception" || resolved != "盗梦空间" || year != 2010 || tmdbID != 27205 || language != "zh-cn" || hitCount != 0 || createdAt <= 0 || createdAt != lastUsed {
		t.Fatalf("stored row mismatch: title=%q resolved=%q year=%d id=%d lang=%q hits=%d created=%d used=%d", title, resolved, year, tmdbID, language, hitCount, createdAt, lastUsed)
	}
	var stored tmdb.Result
	if err := json.Unmarshal([]byte(raw), &stored); err != nil || stored.TMDBID != 27205 || stored.Title != "盗梦空间" || !stored.Chinese {
		t.Fatalf("stored result_json mismatch: %s err=%v", raw, err)
	}
	// 缓存命中：compute 不应执行，片名、年份与 ID 来自持久化结果。
	if _, err := db.Exec(`UPDATE tmdb_cache SET last_used_at = 1`); err != nil {
		t.Fatal(err)
	}
	r2, err := svc.Lookup(ctx, req, func() (tmdb.Result, error) {
		t.Fatal("cache hit must not call compute")
		return tmdb.Result{}, nil
	})
	if err != nil || calls != 1 || r2.TMDBID != 27205 || r2.Title != "盗梦空间" || r2.Year != 2010 {
		t.Fatalf("hit mismatch: calls=%d res=%+v err=%v", calls, r2, err)
	}
	if st := svc.Snapshot(); st.Hit != 1 || st.Miss != 1 || st.Store != 1 {
		t.Fatalf("stats after hit: %+v", st)
	}
	db.QueryRow(`SELECT hit_count, created_at, last_used_at FROM tmdb_cache`).Scan(&hitCount, &createdAt, &lastUsed)
	if hitCount != 1 || lastUsed <= 1 {
		t.Fatalf("cache hit should touch usage only: hits=%d created=%d used=%d", hitCount, createdAt, lastUsed)
	}
}

func TestReopenDatabaseStillHits(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cache.db")
	db, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultCacheConfig().TMDB
	svc := tmdbcache.New(db, cfg)
	ctx := context.Background()
	req := tmdbReq("Interstellar", "movie", 2014)
	if _, err := svc.Lookup(ctx, req, func() (tmdb.Result, error) { return foundResult("星际穿越", 157336, 2014), nil }); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// 先用缓存只读接口：即使没有 API Key、没有 compute，也能在新启动的服务复用。
	db2, _, err := cachepkg.OpenDatabase(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	svc2 := tmdbcache.New(db2, cfg)
	got, ok := svc2.Get(ctx, req)
	if !ok || got.TMDBID != 157336 || got.Title != "星际穿越" || got.Year != 2014 {
		t.Fatalf("persisted cache not reused after restart: ok=%v res=%+v", ok, got)
	}
	if _, err := svc2.Lookup(ctx, req, func() (tmdb.Result, error) {
		t.Fatal("persisted hit must not call compute after restart")
		return tmdb.Result{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, ok := svc.Get(ctx, req); ok {
		t.Fatalf("old service using closed DB must not hit: %+v", got)
	}
}

func TestNotFoundAndErrorsAreNotCached(t *testing.T) {
	_, svc := newTMDBService(t, nil)
	ctx := context.Background()
	calls := 0
	// 未找到不写缓存：每次都需要重新查询。
	notFound := tmdb.Result{Found: false, OriginalTitle: "Nope", Reason: "TMDB 未找到匹配的影视条目"}
	for i := 0; i < 2; i++ {
		res, err := svc.Lookup(ctx, tmdbReq("Nope", "movie", 0), func() (tmdb.Result, error) {
			calls++
			return notFound, nil
		})
		if err != nil || res.Found || calls != i+1 {
			t.Fatalf("not-found iteration %d: calls=%d res=%+v err=%v", i, calls, res, err)
		}
		if _, ok := svc.Get(ctx, tmdbReq("Nope", "movie", 0)); ok {
			t.Fatal("not-found result must not be cached")
		}
	}
	// 网络/API 错误不写缓存且向上返回错误。
	sentinel := context.DeadlineExceeded
	_, err := svc.Lookup(ctx, tmdbReq("Network Error", "movie", 0), func() (tmdb.Result, error) {
		calls++
		return tmdb.Result{}, sentinel
	})
	if err != sentinel || calls != 3 {
		t.Fatalf("compute error must be returned: calls=%d err=%v", calls, err)
	}
	if _, ok := svc.Get(ctx, tmdbReq("Network Error", "movie", 0)); ok {
		t.Fatal("error result must not be cached")
	}
	// 每次 Get/Lookup 都各自记录一次未命中（6 次），但从未写入缓存。
	if st := svc.Snapshot(); st.Store != 0 || st.Miss != 6 {
		t.Fatalf("stats=%+v", st)
	}
}

func TestConcurrentLookupSingleflightAndIsolation(t *testing.T) {
	_, svc := newTMDBService(t, nil)
	ctx := context.Background()
	req := tmdbReq("Dune", "movie", 2021)
	var calls int32
	release := make(chan struct{})
	compute := func() (tmdb.Result, error) {
		atomic.AddInt32(&calls, 1)
		<-release
		return foundResult("沙丘", 438631, 2021), nil
	}
	const n = 12
	var wg sync.WaitGroup
	results := make([]tmdb.Result, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = svc.Lookup(ctx, req, compute)
		}(i)
	}
	// 让所有查询在 compute 完成前汇聚到同一个 singleflight。
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("concurrent requests must share one compute, calls=%d", got)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil || results[i].TMDBID != 438631 {
			t.Fatalf("result %d: %+v err=%v", i, results[i], errs[i])
		}
	}
	// 同名的不同年份线索、不同类型使用独立缓存。
	for _, r := range []tmdbcache.Request{tmdbReq("Dune", "movie", 1984), tmdbReq("Dune", "episode", 2021)} {
		if _, err := svc.Lookup(ctx, r, func() (tmdb.Result, error) {
			atomic.AddInt32(&calls, 1)
			return foundResult("不同的沙丘", 999, 1984), nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if atomic.LoadInt32(&calls) != 3 {
		t.Fatalf("different request dims must not share cache, calls=%d", calls)
	}
	// 并发等待同一 singleflight 的请求合并为一次未命中与一次写入，不重复计入命中。
	if st := svc.Snapshot(); st.Store != 3 || st.Hit != 0 || st.Miss != 3 {
		t.Fatalf("stats after concurrency=%+v", st)
	}
}

func TestCorruptCacheFallsBackAndRepairs(t *testing.T) {
	db, svc := newTMDBService(t, nil)
	ctx := context.Background()
	req := tmdbReq("Arrival", "movie", 2016)
	if _, err := svc.Lookup(ctx, req, func() (tmdb.Result, error) { return foundResult("降临", 329865, 2016), nil }); err != nil {
		t.Fatal(err)
	}
	for i, corrupt := range []string{"{not json", `{"found":false,"tmdb_id":329865}`, `{"found":true,"tmdb_id":329865,"title":"降临"}`, `{"found":true,"tmdb_id":999,"title":"错配"}`} {
		if _, err := db.Exec(`UPDATE tmdb_cache SET result_json=?`, corrupt); err != nil {
			t.Fatal(err)
		}
		// 单条结果字段与列不一致或不是 Found=true 时视为未命中，重新计算并修复。
		calls := 0
		res, err := svc.Lookup(ctx, req, func() (tmdb.Result, error) {
			calls++
			return foundResult("降临", 329865, 2016), nil
		})
		if err != nil || calls != 1 || res.TMDBID != 329865 {
			t.Fatalf("corrupt case %d: calls=%d res=%+v err=%v", i, calls, res, err)
		}
		if _, ok := svc.Get(ctx, req); !ok {
			t.Fatalf("corrupt case %d should be repaired", i)
		}
	}
}

func TestDisabledConfigBypassesCache(t *testing.T) {
	db, svc := newTMDBService(t, nil)
	ctx := context.Background()
	req := tmdbReq("Heat", "movie", 1995)
	if _, err := svc.Lookup(ctx, req, func() (tmdb.Result, error) { return foundResult("盗火线", 949, 1995), nil }); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*config.TMDBCacheConfig){
		func(c *config.TMDBCacheConfig) { c.Enabled = false },
		func(c *config.TMDBCacheConfig) { c.Persist = false },
	} {
		cfg := config.DefaultCacheConfig().TMDB
		mutate(&cfg)
		svc.UpdateConfig(cfg) // 热更新立即生效
		if svc.Enabled() {
			t.Fatal("disabled config must report not enabled")
		}
		if _, ok := svc.Get(ctx, req); ok {
			t.Fatal("disabled config must not read cached results")
		}
		calls := 0
		if _, err := svc.Lookup(ctx, req, func() (tmdb.Result, error) {
			calls++
			return foundResult("heat", 949, 1995), nil
		}); err != nil || calls != 1 {
			t.Fatalf("disabled config must bypass cache: calls=%d err=%v", calls, err)
		}
		var n int
		db.QueryRow(`SELECT COUNT(*) FROM tmdb_cache`).Scan(&n)
		if n != 1 {
			t.Fatalf("disabled config must not write rows, rows=%d", n)
		}
	}
	// 关闭后重新开启仍能命中之前持久化的结果。
	svc.UpdateConfig(config.DefaultCacheConfig().TMDB)
	if res, ok := svc.Get(ctx, req); !ok || res.TMDBID != 949 {
		t.Fatalf("re-enabled cache should hit persisted result: ok=%v res=%+v", ok, res)
	}
}

func TestCacheWriteFailureDoesNotBlockLookup(t *testing.T) {
	db, svc := newTMDBService(t, nil)
	ctx := context.Background()
	req := tmdbReq("Tenet", "movie", 2020)
	if _, err := db.Exec(`DROP TABLE tmdb_cache`); err != nil {
		t.Fatal(err)
	}
	// 读库报错（缺表）→ 回退查询，结果照常返回；写库失败只计指标。
	res, err := svc.Lookup(ctx, req, func() (tmdb.Result, error) { return foundResult("信条", 577922, 2020), nil })
	if err != nil || !res.Found || res.TMDBID != 577922 {
		t.Fatalf("lookup should return API result when cache unavailable: res=%+v err=%v", res, err)
	}
	if st := svc.Snapshot(); st.WriteError != 1 || st.Store != 0 {
		t.Fatalf("write failure stats=%+v", st)
	}
}
