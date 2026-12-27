package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/scheduler"
	"github.com/mediasorter/mediasorter/internal/store"
)

func TestDirTitleFallbackDuringScan(t *testing.T) {
	root := t.TempDir()
	files := []string{
		"1/盗梦空间 (2010)/Season 02/001.mkv", // 文件名纯序号，向上第 2 层命中片名、第 1 层补季号
		"1/绝命毒师 (2008)/å¤±æ¢¦ç©ºé—´.mkv",  // 文件名乱码，向上第 1 层命中片名
		"1/猫腻庆余年/A/B/C/002.mkv",           // 片名在第 4 层，超过 3 层上限，不应读取
	}
	for _, rel := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{
		Listen: ":0",
		Storages: []config.Storage{
			{ID: "local", Name: "本地", Type: config.StorageLocal, Enabled: true, Path: root},
		},
		Rules: []config.Rule{
			{ID: "r1", Name: "测试规则", Enabled: true, SourceDir: "local:/1", MoveTo: "local:/2"},
		},
		DataDir: root,
	}
	cfgPath := filepath.Join(root, "config.json")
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

	entries, err := os.ReadDir(filepath.Join(root, "2"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	joined := strings.Join(names, "|")
	if !strings.Contains(joined, "盗梦空间") {
		t.Fatalf("expected 盗梦空间 from parent dirs, got %v", names)
	}
	if !strings.Contains(joined, "绝命毒师") {
		t.Fatalf("expected 绝命毒师 from parent dir for garbled filename, got %v", names)
	}
	if strings.Contains(joined, "猫腻庆余年") {
		t.Fatalf("should not read title beyond 3 levels, got %v", names)
	}

	foundLog := false
	for _, a := range srv.engine.Logs() {
		if a.Category == "system" && strings.Contains(a.Reason, "目录名补片名：2 个") {
			foundLog = true
		}
	}
	if !foundLog {
		t.Fatal("expected system log for dir title fallback")
	}
}
