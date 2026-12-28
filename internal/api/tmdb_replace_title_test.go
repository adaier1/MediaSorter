package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/scheduler"
	"github.com/mediasorter/mediasorter/internal/store"
)

func TestTMDBReplaceTitleSwitchAPI(t *testing.T) {
	mockTMDBServer(t)
	env := newAPITestEnv(t, nil, nil)
	h := env.srv.Handler()

	rec := doJSON(t, h, "PUT", "/api/tmdb", map[string]any{
		"enabled":       true,
		"replace_title": false,
		"api_key":       "v3key",
		"language":      "zh-CN",
	})
	if rec.Code != 200 {
		t.Fatalf("PUT /api/tmdb = %d: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if view["enabled"] != true || view["replace_title"] != false {
		t.Fatalf("view after disabling replace_title = %+v", view)
	}
	if env.cfgStore.Get().TMDB.ReplaceTitle {
		t.Fatal("replace_title should be false in config")
	}

	// 省略 replace_title 时保留原值，不因局部更新被重置
	rec = doJSON(t, h, "PUT", "/api/tmdb", map[string]any{"enabled": false})
	if rec.Code != 200 {
		t.Fatalf("PUT partial = %d: %s", rec.Code, rec.Body.String())
	}
	after := env.cfgStore.Get().TMDB
	if after.Enabled || after.ReplaceTitle {
		t.Fatalf("partial update should keep replace_title=false and set enabled=false, got %+v", after)
	}

	rec = doJSON(t, h, "PUT", "/api/tmdb", map[string]any{"replace_title": true})
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if view["replace_title"] != true {
		t.Fatalf("view after enabling replace_title = %+v", view)
	}
}

func TestTMDBDefaultReplaceTitleForLegacyConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"tmdb":{"enabled":true,"api_key":"v3key","language":"zh-CN"}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgStore, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfgStore.Get().TMDB.ReplaceTitle {
		t.Fatal("legacy config missing replace_title should default to true")
	}
}

func TestTMDBVerificationWithoutTitleReplacement(t *testing.T) {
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
			{
				ID: "r1", Name: "仅校验不替换", Enabled: true,
				SourceDir:    "local:/1",
				MoveTo:       "local:/2",
				DirTemplate:  "{{title}}({{year}})[{{tmdb_id}}]",
				NameTemplate: "{{title}}({{year}}).mkv",
			},
		},
		TMDB:    config.TMDBConfig{Enabled: true, ReplaceTitle: false, APIKey: "v3key", Language: "zh-CN"},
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

	// 命中仍写入 TMDB ID 并归档，但片名保留英文原文
	want := filepath.Join(root, "2", "Inception(2010)[27205]", "Inception(2010).mkv")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected original title with TMDB ID at %q: %v", want, err)
	}
	// 未命中仍被校验跳过
	if _, err := os.Stat(filepath.Join(srcDir, "ZZZ Unknown Video.mkv")); err != nil {
		t.Fatalf("unmatched file should stay untouched: %v", err)
	}
}
