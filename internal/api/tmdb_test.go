package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/scheduler"
	"github.com/mediasorter/mediasorter/internal/store"
)

func mockTMDBServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/3/account":
			if r.URL.Query().Get("api_key") != "v3key" {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte(`{"username":"adaier"}`))
		case r.URL.Path == "/3/search/movie":
			q := r.URL.Query().Get("query")
			if q == "Inception" {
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
	return srv
}

func doJSON(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: testSessionToken})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTMDBSettingsAPIAndMasking(t *testing.T) {
	mockTMDBServer(t)
	env := newAPITestEnv(t, nil, nil)
	h := env.srv.Handler()

	rec := doJSON(t, h, "PUT", "/api/tmdb", map[string]any{
		"enabled":  true,
		"api_key":  "v3key",
		"language": "zh-CN",
	})
	if rec.Code != 200 {
		t.Fatalf("PUT /api/tmdb = %d: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if view["api_key"] != maskedSecret || view["api_key_set"] != true || view["enabled"] != true {
		t.Fatalf("GET view after save = %+v", view)
	}
	// 掩码回传不应清空已保存的 API Key
	rec = doJSON(t, h, "PUT", "/api/tmdb", map[string]any{
		"enabled":  true,
		"api_key":  maskedSecret,
		"language": "zh-TW",
	})
	if rec.Code != 200 {
		t.Fatalf("PUT masked key = %d: %s", rec.Code, rec.Body.String())
	}
	if got := env.cfgStore.Get().TMDB.APIKey; got != "v3key" {
		t.Fatalf("API key lost on masked update: %q", got)
	}
	// /api/config 也必须脱敏
	rec = doJSON(t, h, "GET", "/api/config", nil)
	var full map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &full)
	tmdbMap := full["tmdb"].(map[string]any)
	if tmdbMap["api_key"] != maskedSecret {
		t.Fatalf("/api/config TMDB api_key = %v, want masked", tmdbMap["api_key"])
	}
	if got := env.cfgStore.Get().TMDB.APIKey; got != "v3key" {
		t.Fatalf("/api/config GET cleared real API key: %q", got)
	}

	// 测试连接 + 搜索预览
	rec = doJSON(t, h, "POST", "/api/tmdb/test", map[string]any{})
	if !strings.Contains(rec.Body.String(), `"ok":true`) || !strings.Contains(rec.Body.String(), "adaier") {
		t.Fatalf("POST /api/tmdb/test = %d: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, "POST", "/api/tmdb/search", map[string]any{"title": "Inception", "media_type": "movie"})
	var res struct {
		Found    bool   `json:"found"`
		Title    string `json:"title"`
		Replaced bool   `json:"replaced"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if !res.Found || res.Title != "盗梦空间" || !res.Replaced {
		t.Fatalf("POST /api/tmdb/search = %+v (%s)", res, rec.Body.String())
	}
}

func TestTMDBVerificationDuringScan(t *testing.T) {
	mockTMDBServer(t)
	root := t.TempDir()
	srcDir := filepath.Join(root, "1")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Inception (2010).mkv", "ZZZ Unknown Video.mkv"} {
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath := filepath.Join(root, "config.json")
	cfg := config.Config{
		Listen: ":0",
		Storages: []config.Storage{
			{ID: "local", Name: "本地", Type: config.StorageLocal, Enabled: true, Path: root},
		},
		Rules: []config.Rule{
			{ID: "r1", Name: "测试规则", Enabled: true, SourceDir: "local:/1", MoveTo: "local:/2", DuplicateAction: "move"},
		},
		TMDB:    config.TMDBConfig{Enabled: true, ReplaceTitle: true, APIKey: "v3key", Language: "zh-CN"},
		DataDir: root,
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgStore, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	mgr := store.NewManager()
	if err := mgr.SyncAll(cfgStore.Get().Storages); err != nil {
		t.Fatal(err)
	}
	sch := scheduler.New()
	t.Cleanup(sch.Stop)
	srv := NewServer(cfgStore, mgr, sch, "")
	srv.scanAndOrganize(context.Background(), false, "")

	if _, err := os.Stat(filepath.Join(root, "2", "盗梦空间(2010){27205}", "盗梦空间(2010).mkv")); err != nil {
		t.Fatalf("expected Chinese-named file in target dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "ZZZ Unknown Video.mkv")); err != nil {
		t.Fatalf("unmatched file should stay untouched in source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "2", "ZZZ Unknown Video.mkv")); err == nil {
		t.Fatal("unmatched file should NOT be moved")
	}
	foundWarning := false
	for _, a := range srv.engine.Logs() {
		if a.Category == "system" && strings.Contains(a.Reason, "TMDB 校验：跳过 1 个") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatal("expected system log for TMDB skipped files")
	}
}

func TestTMDBIDInRenameAndDirTemplate(t *testing.T) {
	mockTMDBServer(t)
	root := t.TempDir()
	srcDir := filepath.Join(root, "1")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Inception (2010).mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "config.json")
	cfg := config.Config{
		Listen: ":0",
		Storages: []config.Storage{
			{ID: "local", Name: "本地", Type: config.StorageLocal, Enabled: true, Path: root},
		},
		Rules: []config.Rule{
			{
				ID: "r1", Name: "带 TMDB ID 命名", Enabled: true,
				SourceDir: "local:/1", MoveTo: "local:/2",
				DirTemplate:  "{{title}} [tmdb={{tmdb_id}}]",
				NameTemplate: "{{title}} ({{tmdb_id}})",
			},
		},
		TMDB:    config.TMDBConfig{Enabled: true, ReplaceTitle: true, APIKey: "v3key", Language: "zh-CN"},
		DataDir: root,
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgStore, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	mgr := store.NewManager()
	if err := mgr.SyncAll(cfgStore.Get().Storages); err != nil {
		t.Fatal(err)
	}
	sch := scheduler.New()
	t.Cleanup(sch.Stop)
	srv := NewServer(cfgStore, mgr, sch, "")
	srv.scanAndOrganize(context.Background(), false, "")

	want := filepath.Join(root, "2", "盗梦空间 [tmdb=27205]", "盗梦空间 (27205).mkv")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected TMDB ID in dir and file name %q: %v", want, err)
	}
}

func TestScanAppliesManualTitleOverride(t *testing.T) {
	mockTMDBServer(t)
	root := t.TempDir()
	srcDir := filepath.Join(root, "1")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Wrong.2010.1080p.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "config.json")
	cfg := config.Config{
		Listen: ":0",
		Storages: []config.Storage{
			{ID: "local", Name: "本地", Type: config.StorageLocal, Enabled: true, Path: root},
		},
		Rules: []config.Rule{
			{
				ID: "r-override", Name: "手动片名整理", Enabled: true,
				SourceDir: "local:/1", MoveTo: "local:/2",
				DirTemplateMovie:  "{{title}} ({{year}})",
				NameTemplateMovie: "{{title}}.mkv",
			},
		},
		TMDB:    config.TMDBConfig{Enabled: true, ReplaceTitle: true, APIKey: "v3key", Language: "zh-CN"},
		DataDir: root,
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgStore, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	mgr := store.NewManager()
	if err := mgr.SyncAll(cfgStore.Get().Storages); err != nil {
		t.Fatal(err)
	}
	sch := scheduler.New()
	t.Cleanup(sch.Stop)
	srv := NewServer(cfgStore, mgr, sch, "")
	srv.scanAndOrganizeWithOverrides(context.Background(), false, "", map[string]string{
		"local:1/Wrong.2010.1080p.mkv": "Inception",
	})

	// 手动片名 "Inception" 优先，不被 TMDB 中文译名覆盖；目录与文件名均使用手动片名
	want := filepath.Join(root, "2", "Inception (2010)", "Inception.mkv")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected file named by manual title %q: %v", want, err)
	}
}
