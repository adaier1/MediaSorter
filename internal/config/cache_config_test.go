package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCacheConfigDefaultsAndLegacyCompat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	// 旧版配置完全没有 cache 字段
	legacy := `{"listen":":8090","storages":[],"rules":[],"ai":{"enabled":true,"model_path":"/models/m.onnx","vocab_path":"","threads":0,"auto_download":false},"data_dir":"/data"}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c := store.Get()
	if !c.Cache.Enabled {
		t.Fatal("legacy config should default cache.enabled=true")
	}
	if c.Cache.DatabasePath != "/data/cache.db" {
		t.Fatalf("unexpected database_path: %q", c.Cache.DatabasePath)
	}
	fs := c.Cache.FileScan
	if !fs.Enabled || !fs.Incremental || !fs.Persist || fs.VerifyInterval != 0 || !fs.DetectMissing || fs.MissingRetentionDays != 0 {
		t.Fatalf("unexpected file_scan defaults: %+v", fs)
	}
	ap := c.Cache.AIParse
	if !ap.Enabled || !ap.Persist || !ap.CacheRuleParser || !ap.CacheONNXParser || !ap.InvalidateOnModelChange || ap.MaxEntries != 100000 || ap.RetentionDays != 0 {
		t.Fatalf("unexpected ai_parse defaults: %+v", ap)
	}
	md := c.Cache.Metadata
	if !md.Enabled || !md.Persist || md.TTLSeconds != 3600 {
		t.Fatalf("unexpected metadata defaults: %+v", md)
	}
	tm := c.Cache.TMDB
	if !tm.Enabled || !tm.Persist {
		t.Fatalf("unexpected TMDB cache defaults: %+v", tm)
	}
	// 保存后应写出完整 cache 段
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !containsAll(string(raw), `"cache"`, `"database_path": "/data/cache.db"`, `"cache_onnx_parser": true`, `"max_entries": 100000`, `"ttl_seconds": 3600`, `"tmdb": {`, `"persist": true`) {
		t.Fatalf("saved config missing cache section: %s", string(raw))
	}
}

func TestPrescanScheduleDefaultAndCompatibility(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	legacy := `{"rules":[{"id":"r1","name":"rule","enabled":true}],"schedules":[{"id":"s1","rule_id":"r1","enabled":true,"trigger_type":"daily","daily_time":"03:00"}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	sc := store.Get().Schedules[0]
	if sc.TaskType != ScheduleTaskOrganize {
		t.Fatalf("legacy schedule should default to organize, got %q", sc.TaskType)
	}
	// 预扫描任务不依赖规则，保存重载保持 task_type
	if err := store.Update(func(c *Config) {
		c.Schedules = append(c.Schedules, Schedule{
			ID: "s2", TaskType: ScheduleTaskPrescan, Enabled: true,
			TriggerType: ScheduleTriggerInterval, IntervalMinutes: 30,
		})
	}); err != nil {
		t.Fatal(err)
	}
	store2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	scheds := store2.Get().Schedules
	if len(scheds) != 2 || scheds[1].TaskType != ScheduleTaskPrescan || scheds[1].RuleID != "" {
		t.Fatalf("prescan schedule not persisted: %+v", scheds)
	}
}

func TestCacheConfigPartialOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	partial := `{"cache":{"enabled":false,"database_path":"/custom/c.db","file_scan":{"detect_missing":false,"missing_retention_days":7},"ai_parse":{"max_entries":12,"cache_rule_parser":false,"retention_days":30}}}`
	if err := os.WriteFile(path, []byte(partial), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c := store.Get()
	if c.Cache.Enabled || c.Cache.DatabasePath != "/custom/c.db" {
		t.Fatalf("override lost: %+v", c.Cache)
	}
	if c.Cache.FileScan.DetectMissing || !c.Cache.FileScan.Enabled || !c.Cache.FileScan.Incremental || c.Cache.FileScan.MissingRetentionDays != 7 {
		t.Fatalf("nested file_scan defaults should be preserved: %+v", c.Cache.FileScan)
	}
	if c.Cache.AIParse.MaxEntries != 12 || c.Cache.AIParse.CacheRuleParser || !c.Cache.AIParse.CacheONNXParser || !c.Cache.AIParse.Enabled || c.Cache.AIParse.RetentionDays != 30 {
		t.Fatalf("nested ai_parse defaults should be preserved: %+v", c.Cache.AIParse)
	}
}

func TestResolveDatabasePath(t *testing.T) {
	c := DefaultCacheConfig()
	if got := c.ResolveDatabasePath("/data"); got != filepath.Clean("/data/cache.db") {
		t.Fatalf("container data dir: %q", got)
	}
	custom := t.TempDir()
	got := c.ResolveDatabasePath(custom)
	if got != filepath.Join(custom, "cache.db") {
		t.Fatalf("default /data path should map to custom data dir, got %q", got)
	}
	c.DatabasePath = "sub/custom.db"
	if got := c.ResolveDatabasePath(custom); got != filepath.Join(custom, "sub", "custom.db") {
		t.Fatalf("relative path should resolve under data dir, got %q", got)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
