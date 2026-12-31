package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func newMockTMDB(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, calls
}

func writeJSONResp(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func TestLookupEnglishTitleReplacedByChinese(t *testing.T) {
	var detailCalls atomic.Int32
	srv, calls := newMockTMDB(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/3/search/movie") {
			if got := r.URL.Query().Get("api_key"); got != "v3key" {
				t.Errorf("api_key = %q, want v3key", got)
			}
			if got := r.URL.Query().Get("language"); got != "zh-CN" {
				t.Errorf("language = %q, want zh-CN", got)
			}
			if got := r.URL.Query().Get("query"); got != "Inception" {
				t.Errorf("query = %q, want Inception", got)
			}
			writeJSONResp(w, map[string]any{"results": []map[string]any{
				{"id": 27205, "title": "Inception", "original_title": "Inception", "release_date": "2010-07-15"},
			}})
			return
		}
		if r.URL.Path == "/3/movie/27205" {
			detailCalls.Add(1)
			if r.URL.Query().Get("append_to_response") != "translations" {
				t.Errorf("detail missing translations: %s", r.URL.RawQuery)
			}
			writeJSONResp(w, map[string]any{"translations": map[string]any{"translations": []map[string]any{
				{"iso_639_1": "zh", "iso_3166_1": "CN", "data": map[string]any{"title": "盗梦空间"}},
				{"iso_639_1": "zh", "iso_3166_1": "TW", "data": map[string]any{"title": "全面啟動"}},
			}}})
			return
		}
		http.NotFound(w, r)
	})
	c := NewClient(Config{APIKey: "v3key", BaseURL: srv.URL + "/3"})
	res, err := c.Lookup(context.Background(), "Inception", "movie", 2010)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if !res.Found || res.Title != "盗梦空间" || !res.Replaced || !res.Chinese {
		t.Fatalf("result = %+v, want 盗梦空间 replaced", res)
	}
	if res.OriginalTitle != "Inception" || res.TMDBID != 27205 || res.Year != 2010 || res.MediaType != "movie" {
		t.Fatalf("result metadata = %+v", res)
	}
	if detailCalls.Load() != 1 {
		t.Errorf("detail calls = %d, want 1", detailCalls.Load())
	}
	// 缓存命中不应再发起请求
	before := calls.Load()
	if _, err := c.Lookup(context.Background(), "Inception", "movie", 2010); err != nil {
		t.Fatalf("cached Lookup: %v", err)
	}
	if got := calls.Load(); got != before {
		t.Errorf("requests after cache = %d, want %d", got, before)
	}
}

func TestLookupChineseTitleDirectHit(t *testing.T) {
	srv, calls := newMockTMDB(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/3/search/tv") {
			writeJSONResp(w, map[string]any{"results": []map[string]any{
				{"id": 12345, "name": "沧元图", "original_name": "沧元图", "first_air_date": "2023-06-22"},
			}})
			return
		}
		http.NotFound(w, r)
	})
	c := NewClient(Config{APIKey: "v3key", BaseURL: srv.URL + "/3"})
	res, err := c.Lookup(context.Background(), "沧元图", "episode", 0)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if !res.Found || res.Title != "沧元图" || res.Replaced || !res.Chinese || res.MediaType != "tv" {
		t.Fatalf("result = %+v, want direct Chinese hit", res)
	}
	if calls.Load() != 1 {
		t.Errorf("requests = %d, want 1 (no detail lookup needed)", calls.Load())
	}
}

func TestLookupNotFoundAndUnrelatedResults(t *testing.T) {
	srv, _ := newMockTMDB(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSONResp(w, map[string]any{"results": []map[string]any{
			{"id": 1, "title": "完全不相关的电影", "original_title": "Totally Different Movie"},
		}})
	})
	c := NewClient(Config{APIKey: "v3key", BaseURL: srv.URL + "/3"})
	res, err := c.Lookup(context.Background(), "ZZZ Unknown Video", "movie", 0)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if res.Found {
		t.Fatalf("expected not found for unrelated fuzzy match, got %+v", res)
	}
	if res.Reason == "" {
		t.Error("reason is empty")
	}
}

func TestLookupV4BearerToken(t *testing.T) {
	token := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.signaturepart"
	srv, _ := newMockTMDB(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q, want Bearer token", got)
		}
		if r.URL.Query().Has("api_key") {
			t.Errorf("v4 token should not send api_key query param: %s", r.URL.RawQuery)
		}
		writeJSONResp(w, map[string]any{"results": []map[string]any{
			{"id": 1396, "name": "绝命毒师", "original_name": "Breaking Bad"},
		}})
	})
	c := NewClient(Config{APIKey: token, BaseURL: srv.URL + "/3"})
	res, err := c.Lookup(context.Background(), "Breaking Bad", "episode", 0)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if !res.Found || res.Title != "绝命毒师" || res.MediaType != "tv" {
		t.Fatalf("result = %+v", res)
	}
}

func TestLookupNoAPIKey(t *testing.T) {
	c := NewClient(Config{})
	_, err := c.Lookup(context.Background(), "Inception", "movie", 0)
	if !errors.Is(err, ErrNoAPIKey) {
		t.Fatalf("error = %v, want ErrNoAPIKey", err)
	}
}

func TestLookupAPIErrors(t *testing.T) {
	for _, tc := range []struct {
		code int
		want string
	}{
		{401, "401"},
		{429, "429"},
	} {
		srv, _ := newMockTMDB(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.code)
			_, _ = fmt.Fprint(w, `{"status_message":"error"}`)
		})
		c := NewClient(Config{APIKey: "v3key", BaseURL: srv.URL + "/3"})
		_, err := c.Lookup(context.Background(), "Inception", "movie", 0)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("status %d: error = %v, want containing %q", tc.code, err, tc.want)
		}
	}
}

func TestTestKey(t *testing.T) {
	srv, _ := newMockTMDB(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/3/account" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("api_key") != "good" {
			w.WriteHeader(401)
			return
		}
		writeJSONResp(w, map[string]any{"username": "adaier"})
	})
	name, err := TestKey(context.Background(), "good", srv.URL+"/3")
	if err != nil || name != "adaier" {
		t.Fatalf("TestKey(good) = (%q, %v)", name, err)
	}
	_, err = TestKey(context.Background(), "bad", srv.URL+"/3")
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("TestKey(bad) error = %v, want 401", err)
	}
}

func TestMatchScore(t *testing.T) {
	cases := []struct {
		query string
		item  searchItem
		want  bool
	}{
		{"Breaking Bad", searchItem{OriginalName: "Breaking Bad", Name: "绝命毒师"}, true},
		{"Inception", searchItem{OriginalTitle: "Inception", Title: "Inception"}, true},
		{"沧元图", searchItem{OriginalName: "沧元图", Name: "沧元图"}, true},
		{"Some Nonsense Name", searchItem{OriginalTitle: "Inception", Title: "盗梦空间"}, false},
		// 日文原文条目 + 罗马音查询：假名须能对齐，否则 TMDB 已搜到仍判「未找到」。
		{"Ao no Hako", searchItem{OriginalName: "アオのハコ", Name: "青之箱"}, true},
		{"AonoHako", searchItem{OriginalName: "アオのハコ", Name: "青之箱"}, true},
		{"Blue Box", searchItem{OriginalName: "アオのハコ", Name: "青之箱"}, false},
	}
	for _, tc := range cases {
		got := matchScore(tc.query, &tc.item, 0) >= minMatchScore
		if got != tc.want {
			t.Errorf("matchScore(%q, %+v) = %v, want %v", tc.query, tc.item, got, tc.want)
		}
	}
}

func TestMatchKeyJapanese(t *testing.T) {
	// 假名转写应把罗马音与日文原文收敛到同一形态。
	if a, b := matchKey("Ao no Hako"), matchKey("アオのハコ"); a != b {
		t.Errorf("matchKey mismatch: %q vs %q", a, b)
	}
	// 纯英文/中文不受影响。
	if matchKey("Inception") != "inception" {
		t.Errorf("latin matchKey = %q", matchKey("Inception"))
	}
	if matchKey("沧元图") != "沧元图" {
		t.Errorf("cjk matchKey = %q", matchKey("沧元图"))
	}
}
