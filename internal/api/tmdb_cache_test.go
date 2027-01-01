package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mediasorter/mediasorter/internal/ai"
	tmdbcache "github.com/mediasorter/mediasorter/internal/cache/tmdb"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/tmdb"
)

// mockTMDBCountingServer 与 mockTMDBServer 响应一致，并统计所有到达 TMDB 的 HTTP 请求数。
func mockTMDBCountingServer(t *testing.T) *int32 {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/3/search/movie":
			if r.URL.Query().Get("query") == "Inception" {
				_, _ = w.Write([]byte(`{"results":[{"id":27205,"title":"Inception","original_title":"Inception","release_date":"2010-07-15"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"results":[]}`))
			}
		case r.URL.Path == "/3/search/tv":
			_, _ = w.Write([]byte(`{"results":[]}`))
		case r.URL.Path == "/3/movie/27205":
			_, _ = w.Write([]byte(`{"translations":{"translations":[{"iso_639_1":"zh","iso_3166_1":"CN","data":{"title":"盗梦空间"}}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("TMDB_BASE_URL", srv.URL+"/3")
	return &calls
}

func enableTMDBInEnv(t *testing.T, env *cacheTestEnv, apiKey string) {
	t.Helper()
	if err := env.cfgStore.Update(func(c *config.Config) {
		c.TMDB = config.TMDBConfig{Enabled: true, ReplaceTitle: true, APIKey: apiKey, Language: "zh-CN"}
	}); err != nil {
		t.Fatalf("enable TMDB: %v", err)
	}
}

func resolveInception(t *testing.T, env *cacheTestEnv) *ai.MediaInfo {
	t.Helper()
	cfg := env.cfgStore.Get()
	resolver := env.srv.titleResolverFor(cfg, false)
	if resolver == nil {
		t.Fatal("title resolver is nil")
	}
	info := &ai.MediaInfo{Title: "Inception", Type: "movie", Year: 2010}
	ok, reason := resolver(context.Background(), info)
	if !ok {
		t.Fatalf("resolve Inception failed: %s", reason)
	}
	return info
}

// 同一片名第二次解析：命中持久化缓存，不调用 TMDB API；重启服务后仍可复用名称、年份、ID。
func TestTMDBCacheReusedAcrossScansAndRestart(t *testing.T) {
	calls := mockTMDBCountingServer(t)
	env := newCacheTestEnv(t, nil, nil)
	enableTMDBInEnv(t, env, "v3key")

	first := resolveInception(t, env)
	if first.Title != "盗梦空间" || first.OriginalTitle != "Inception" || first.TMDBID != 27205 || first.Year != 2010 {
		t.Fatalf("first TMDB resolution = %+v", first)
	}
	afterFirst := atomic.LoadInt32(calls)
	if afterFirst == 0 {
		t.Fatal("first resolution should call TMDB API")
	}
	// 同一进程第二次：不会请求 API。
	second := resolveInception(t, env)
	if second.TMDBID != 27205 || second.Title != "盗梦空间" || atomic.LoadInt32(calls) != afterFirst {
		t.Fatalf("second resolution must reuse cache without API: info=%+v calls=%d want %d", second, atomic.LoadInt32(calls), afterFirst)
	}
	if got := env.srv.cacheMgr.TMDB().Snapshot(); got.Hit != 1 || got.Miss != 1 || got.Store != 1 {
		t.Fatalf("cache stats after two resolutions = %+v", got)
	}
	// 模拟重启：关闭旧服务缓存连接，读取同一配置和数据库创建新 Server（无内存缓存）。
	env.srv.Close()
	restarted := startCacheTestEnv(t, env.root, env.mediaRoot, env.cfgPath, env.cachePath)
	third := resolveInception(t, restarted)
	if third.Title != "盗梦空间" || third.TMDBID != 27205 || third.Year != 2010 || third.OriginalTitle != "Inception" {
		t.Fatalf("resolution after restart = %+v", third)
	}
	if atomic.LoadInt32(calls) != afterFirst {
		t.Fatalf("restart resolution must reuse persisted cache: calls=%d want %d", atomic.LoadInt32(calls), afterFirst)
	}
	if got := restarted.srv.cacheMgr.TMDB().Snapshot(); got.Hit != 1 || got.Miss != 0 || got.Store != 0 {
		t.Fatalf("cache stats after restart = %+v", got)
	}
	var n int
	if err := restarted.srv.cacheMgr.DB().QueryRow(`SELECT COUNT(*) FROM tmdb_cache`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("expected exactly one persisted row, n=%d err=%v", n, err)
	}
}

// 关闭缓存开关或持久化开关后回退到 TMDB API；关闭片名替换仍复用缓存中的 ID 与年份，且保留原片名。
func TestTMDBCacheDisabledFallsBackAndReplaceSwitch(t *testing.T) {
	calls := mockTMDBCountingServer(t)
	env := newCacheTestEnv(t, nil, nil)
	enableTMDBInEnv(t, env, "v3key")
	if resolveInception(t, env) == nil || atomic.LoadInt32(calls) == 0 {
		t.Fatal("initial resolution should call TMDB API")
	}
	before := atomic.LoadInt32(calls)
	// 关闭 TMDB 持久化缓存：同一进程即使客户端有内存缓存，也至少要走服务外的缓存旁路逻辑；
	// 用新 Server 更可靠地验证没有持久缓存命中。
	env.srv.Close()
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.TMDB.Enabled = false
		c.TMDB.Persist = true
	}); rec.Code != 200 {
		t.Fatalf("disable TMDB cache: %d %s", rec.Code, rec.Body.String())
	}
	if env.srv.cacheMgr.TMDB() != nil {
		t.Fatal("disabled TMDB cache should return nil service")
	}
	off := startCacheTestEnv(t, env.root, env.mediaRoot, env.cfgPath, env.cachePath)
	if resolveInception(t, off) == nil || atomic.LoadInt32(calls) <= before {
		t.Fatal("disabled persistent cache should fall back to TMDB API")
	}
	// 关闭持久化开关同样回退 API。
	before = atomic.LoadInt32(calls)
	off.srv.Close()
	if rec := putCacheSettings(t, off, func(c *config.CacheConfig) {
		c.TMDB.Enabled = true
		c.TMDB.Persist = false
	}); rec.Code != 200 {
		t.Fatalf("disable TMDB persist: %d %s", rec.Code, rec.Body.String())
	}
	if off.srv.cacheMgr.TMDB() != nil {
		t.Fatal("persist=false should return nil TMDB cache service")
	}
	noPersist := startCacheTestEnv(t, env.root, env.mediaRoot, env.cfgPath, env.cachePath)
	if resolveInception(t, noPersist) == nil || atomic.LoadInt32(calls) <= before {
		t.Fatal("persist=false should fall back to TMDB API")
	}
	// 重新启用缓存，但关闭片名替换：命中缓存时标题不被替换，TMDB ID 与年份仍应用。
	before = atomic.LoadInt32(calls)
	noPersist.srv.Close()
	if rec := putCacheSettings(t, noPersist, func(c *config.CacheConfig) {
		c.TMDB.Enabled = true
		c.TMDB.Persist = true
	}); rec.Code != 200 {
		t.Fatalf("re-enable TMDB cache: %d %s", rec.Code, rec.Body.String())
	}
	if err := noPersist.cfgStore.Update(func(c *config.Config) { c.TMDB.ReplaceTitle = false }); err != nil {
		t.Fatal(err)
	}
	keep := startCacheTestEnv(t, env.root, env.mediaRoot, env.cfgPath, env.cachePath)
	info := resolveInception(t, keep)
	if info.Title != "Inception" || info.OriginalTitle != "" || info.TMDBID != 27205 || info.Year != 2010 {
		t.Fatalf("replace_title=false should keep original title but apply ID: %+v", info)
	}
	if atomic.LoadInt32(calls) != before {
		t.Fatalf("re-enabled cache should serve hit without API: calls=%d want %d", atomic.LoadInt32(calls), before)
	}
	// 手动片名不因缓存结果被覆盖，但仍应用 TMDB ID。
	cfg := keep.cfgStore.Get()
	cfg.TMDB.ReplaceTitle = true
	resolver := keep.srv.titleResolverFor(cfg, false)
	manual := &ai.MediaInfo{Title: "Inception", Type: "movie", Year: 2010, ManualTitle: true}
	if ok, reason := resolver(context.Background(), manual); !ok {
		t.Fatalf("manual title resolution failed: %s", reason)
	}
	if manual.Title != "Inception" || manual.TMDBID != 27205 {
		t.Fatalf("manual title must not be replaced by cached title: %+v", manual)
	}
}

// 没有 API Key 时：已有缓存仍可复用；未命中保持跳过 TMDB 校验的旧行为，不误跳文件。
func TestTMDBCacheReusableWithoutAPIKey(t *testing.T) {
	calls := mockTMDBCountingServer(t)
	env := newCacheTestEnv(t, nil, nil)
	enableTMDBInEnv(t, env, "v3key")
	if resolveInception(t, env) == nil || atomic.LoadInt32(calls) == 0 {
		t.Fatal("seed resolution should call TMDB API")
	}
	before := atomic.LoadInt32(calls)
	env.srv.Close()
	if err := env.cfgStore.Update(func(c *config.Config) {
		c.TMDB.APIKey = ""
		c.TMDB.ReplaceTitle = true
	}); err != nil {
		t.Fatal(err)
	}
	noKey := startCacheTestEnv(t, env.root, env.mediaRoot, env.cfgPath, env.cachePath)
	resolver := noKey.srv.titleResolverFor(noKey.cfgStore.Get(), false)
	if resolver == nil {
		t.Fatal("with persistent cache available, resolver should still be created for cache hits without an API key")
	}
	cached := &ai.MediaInfo{Title: "Inception", Type: "movie", Year: 2010}
	if ok, reason := resolver(context.Background(), cached); !ok {
		t.Fatalf("cached resolution without key failed: %s", reason)
	}
	if cached.Title != "盗梦空间" || cached.TMDBID != 27205 || cached.Year != 2010 {
		t.Fatalf("cached data should be applied without API key: %+v", cached)
	}
	if atomic.LoadInt32(calls) != before {
		t.Fatalf("cache-only resolution must not call API without key: calls=%d want %d", atomic.LoadInt32(calls), before)
	}
	// 未命中：保持旧行为不拦截（返回 true），不调用 API，不伪造 TMDB ID。
	miss := &ai.MediaInfo{Title: "Completely Unknown Title", Type: "movie", Year: 0}
	if ok, reason := resolver(context.Background(), miss); !ok {
		t.Fatalf("uncached file without key should skip TMDB validation instead of failing: %s", reason)
	}
	if miss.TMDBID != 0 || miss.Title != "Completely Unknown Title" || atomic.LoadInt32(calls) != before {
		t.Fatalf("uncached resolution without key must be untouched: info=%+v calls=%d", miss, atomic.LoadInt32(calls))
	}
	// 完全没有缓存服务且无 API Key：仍返回 nil（旧行为）。
	noKey.srv.Close()
	if err := env.cfgStore.Update(func(c *config.Config) { c.Cache.Enabled = false }); err != nil {
		t.Fatal(err)
	}
	noCache := startCacheTestEnv(t, env.root, env.mediaRoot, env.cfgPath, env.cachePath)
	if got := noCache.srv.titleResolverFor(noCache.cfgStore.Get(), false); got != nil {
		t.Fatal("without cache and API key resolver should remain nil")
	}
}

// 列表 API：鉴权、三列表所需字段、搜索与分页；清理接口支持 tmdb 范围。
func TestTMDBCacheListAndClearAPI(t *testing.T) {
	mockTMDBCountingServer(t)
	env := newCacheTestEnv(t, nil, nil)
	enableTMDBInEnv(t, env, "v3key")
	_ = resolveInception(t, env)
	// 再写入一条通过服务直接产生的缓存，用于验证分页。
	svc := env.srv.cacheMgr.TMDB()
	if svc == nil {
		t.Fatal("TMDB cache service unavailable")
	}
	if _, err := svc.Lookup(context.Background(), tmdbcache.Request{Title: "Dune", MediaType: "movie", YearHint: 2021, Language: "zh-CN"}, func() (tmdb.Result, error) {
		return tmdb.Result{Found: true, Title: "沙丘", OriginalTitle: "Dune", TMDBID: 438631, Year: 2021, MediaType: "movie", Chinese: true, Replaced: true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// 未登录被拒绝。
	rec := doAPI(t, env.srv, http.MethodGet, "/api/cache/tmdb", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized GET cache/tmdb = %d want 401", rec.Code)
	}
	cookie := loginTestSession(t, env.srv)
	rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/tmdb", nil)
	if rec.Code != 200 {
		t.Fatalf("GET cache/tmdb = %d: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Total int             `json:"total"`
		Items []tmdbCacheItem `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v body=%s", err, rec.Body.String())
	}
	if list.Total != 2 || len(list.Items) != 2 {
		t.Fatalf("list total=%d items=%d, body=%s", list.Total, len(list.Items), rec.Body.String())
	}
	seen := map[string]bool{}
	for _, it := range list.Items {
		seen[it.Title] = true
		switch it.Title {
		case "Inception":
			if it.ResolvedTitle != "盗梦空间" || it.Year != 2010 || it.TMDBID != 27205 {
				t.Fatalf("Inception item mismatch: %+v", it)
			}
		case "Dune":
			if it.ResolvedTitle != "沙丘" || it.Year != 2021 || it.TMDBID != 438631 {
				t.Fatalf("Dune item mismatch: %+v", it)
			}
		default:
			t.Fatalf("unexpected item: %+v", it)
		}
	}
	if !seen["Inception"] || !seen["Dune"] {
		t.Fatalf("list missing expected rows: %+v", list.Items)
	}
	// 搜索片名或 TMDB 解析名。
	rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/tmdb?q=%E7%9B%97%E6%A2%A6", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].Title != "Inception" {
		t.Fatalf("search resolved title failed: %s", rec.Body.String())
	}
	rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/tmdb?q=zzz-no-match", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 0 || len(list.Items) != 0 || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("empty search should return empty array: %s", rec.Body.String())
	}
	// 分页：limit=1 的页数覆盖全部两行。
	rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/tmdb?limit=1&offset=0", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 2 || len(list.Items) != 1 {
		t.Fatalf("page 1 total=%d len=%d body=%s", list.Total, len(list.Items), rec.Body.String())
	}
	firstPage := list.Items[0]
	rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/tmdb?limit=1&offset=1", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 2 || len(list.Items) != 1 || list.Items[0].Title == firstPage.Title {
		t.Fatalf("page 2 should return the other row: %s", rec.Body.String())
	}
	// 统计中包含 TMDB 缓存计数。
	rec = authedCall(t, env.srv, cookie, http.MethodGet, "/api/cache/stats", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"tmdb":{"enabled":true,"entries":2`) {
		t.Fatalf("cache stats should include TMDB entries: %s", rec.Body.String())
	}
	// 清理 tmdb 范围：仅删除 TMDB 缓存。
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/cache/clear", map[string]any{"scope": "tmdb"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "TMDB 缓存") {
		t.Fatalf("clear tmdb scope = %d: %s", rec.Code, rec.Body.String())
	}
	var n int
	env.srv.cacheMgr.DB().QueryRow(`SELECT COUNT(*) FROM tmdb_cache`).Scan(&n)
	if n != 0 {
		t.Fatalf("tmdb cache rows after clear = %d", n)
	}
	rec = authedCall(t, env.srv, cookie, http.MethodPost, "/api/cache/clear", map[string]any{"scope": "bogus"})
	if rec.Code != 400 {
		t.Fatalf("invalid clear scope = %d: %s", rec.Code, rec.Body.String())
	}
	// 设置接口保存 tmdb 两个开关，并立即反映到管理器。
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.TMDB.Enabled = false
		c.TMDB.Persist = false
	}); rec.Code != 200 {
		t.Fatalf("save tmdb settings: %d %s", rec.Code, rec.Body.String())
	}
	got := env.cfgStore.Get().Cache.TMDB
	if got.Enabled || got.Persist {
		t.Fatalf("tmdb settings not persisted: %+v", got)
	}
	if env.srv.cacheMgr.Config().TMDB != got || env.srv.cacheMgr.TMDB() != nil {
		t.Fatalf("tmdb settings not hot-applied: cfg=%+v svc=%v", env.srv.cacheMgr.Config().TMDB, env.srv.cacheMgr.TMDB())
	}
	if rec := putCacheSettings(t, env, func(c *config.CacheConfig) {
		c.TMDB.Enabled = true
		c.TMDB.Persist = true
	}); rec.Code != 200 {
		t.Fatalf("re-enable tmdb settings: %d %s", rec.Code, rec.Body.String())
	}
	if env.srv.cacheMgr.TMDB() == nil {
		t.Fatal("re-enabled tmdb cache should be available")
	}
}
