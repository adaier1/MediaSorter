package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfigFile(t *testing.T, raw string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadMigratesEnabledLegacySchedulePerRule(t *testing.T) {
	path := writeConfigFile(t, `{
		"rules": [
			{"id": "rule-a", "name": "规则A"},
			{"id": "rule-b", "name": "规则B"}
		],
		"schedule": {"enabled": true, "cron": "30 2 * * *", "scan_all_enabled_storages": true}
	}`)
	store, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg := store.Get()
	if cfg.LegacySchedule != nil {
		t.Errorf("legacy schedule not cleared after migration")
	}
	if len(cfg.Schedules) != 2 {
		t.Fatalf("schedules = %d, want 2 (one per legacy rule)", len(cfg.Schedules))
	}
	for i, wantRule := range []string{"rule-a", "rule-b"} {
		got := cfg.Schedules[i]
		if got.RuleID != wantRule || !got.Enabled || got.Cron != "30 2 * * *" || got.ID == "" {
			t.Errorf("migrated schedule[%d] = %+v, want rule %s enabled with legacy cron and generated id", i, got, wantRule)
		}
	}
	if err := store.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved: %v", err)
	}
	if strings.Contains(string(raw), `"schedule":`) {
		t.Errorf("saved config still contains legacy schedule key: %s", raw)
	}
	if !strings.Contains(string(raw), `"schedules":`) {
		t.Errorf("saved config missing schedules key: %s", raw)
	}
}

func TestLoadLegacyDisabledScheduleCreatesNoTask(t *testing.T) {
	path := writeConfigFile(t, `{
		"rules": [{"id": "rule-a", "name": "规则A"}],
		"schedule": {"enabled": false, "cron": "0 3 * * *"}
	}`)
	store, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg := store.Get()
	if len(cfg.Schedules) != 0 {
		t.Fatalf("schedules = %+v, want none for disabled legacy schedule", cfg.Schedules)
	}
	if cfg.LegacySchedule != nil {
		t.Errorf("legacy schedule not cleared")
	}
}

func TestLoadDropsOrphanSchedulesAndNormalizesFields(t *testing.T) {
	path := writeConfigFile(t, `{
		"rules": [{"id": "rule-a", "name": "规则A"}],
		"schedules": [
			{"id": "task-a", "rule_id": "rule-a", "enabled": true, "cron": " 15 4 * * * "},
			{"id": "orphan", "rule_id": "missing-rule", "enabled": true, "cron": "0 3 * * *"},
			{"id": "", "rule_id": "rule-a", "enabled": false, "cron": ""}
		]
	}`)
	store, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	schedules := store.Get().Schedules
	if len(schedules) != 2 {
		t.Fatalf("schedules = %+v, want 2 (orphan dropped)", schedules)
	}
	if schedules[0].ID != "task-a" || schedules[0].Cron != "15 4 * * *" {
		t.Errorf("schedule[0] not normalized: %+v", schedules[0])
	}
	if schedules[1].ID == "" || schedules[1].Cron != "0 3 * * *" {
		t.Errorf("schedule[1] missing generated id/default cron: %+v", schedules[1])
	}
}

func TestNormalizeScheduleTriggerDaily(t *testing.T) {
	s := Schedule{TriggerType: ScheduleTriggerDaily, DailyTime: "3:05"}
	if err := NormalizeScheduleTrigger(&s); err != nil {
		t.Fatalf("daily normalize: %v", err)
	}
	if s.DailyTime != "03:05" || s.Cron != "5 3 * * *" || s.IntervalMinutes != 0 {
		t.Errorf("daily normalized = %+v, want daily_time 03:05 cron '5 3 * * *' no interval", s)
	}
	for _, bad := range []string{"24:00", "12:60", "abc", "12:3:4", ""} {
		if bad == "" {
			continue // 空值在规范化中按默认 03:00 处理
		}
		s := Schedule{TriggerType: ScheduleTriggerDaily, DailyTime: bad}
		if err := NormalizeScheduleTrigger(&s); err == nil {
			t.Errorf("DailyTime %q accepted, want error", bad)
		}
	}
}

func TestNormalizeScheduleTriggerInterval(t *testing.T) {
	s := Schedule{TriggerType: ScheduleTriggerInterval, IntervalMinutes: 90}
	if err := NormalizeScheduleTrigger(&s); err != nil {
		t.Fatalf("interval normalize: %v", err)
	}
	if s.IntervalMinutes != 90 || s.DailyTime != "" || s.Cron != "" {
		t.Errorf("interval normalized = %+v, want 90 minutes without daily_time/cron", s)
	}
	for _, bad := range []int{0, -5, 7*24*60 + 1} {
		s := Schedule{TriggerType: ScheduleTriggerInterval, IntervalMinutes: bad}
		if err := NormalizeScheduleTrigger(&s); err == nil {
			t.Errorf("IntervalMinutes %d accepted, want error", bad)
		}
	}
}

func TestNormalizeScheduleTriggerInfersFromLegacyCron(t *testing.T) {
	cases := []struct {
		cron     string
		trigger  string
		daily    string
		interval int
	}{
		{"0 3 * * *", ScheduleTriggerDaily, "03:00", 0},
		{"15 4 * * *", ScheduleTriggerDaily, "04:15", 0},
		{"*/30 * * * *", ScheduleTriggerInterval, "", 30},
		{"*/15 * * * *", ScheduleTriggerInterval, "", 15},
		{"0 */2 * * *", ScheduleTriggerInterval, "", 120},
		{"15 4 * * 1-5", ScheduleTriggerCron, "", 0},
	}
	for _, tc := range cases {
		s := Schedule{TriggerType: "", Cron: tc.cron}
		if err := NormalizeScheduleTrigger(&s); err != nil {
			t.Errorf("cron %q normalize: %v", tc.cron, err)
			continue
		}
		if s.TriggerType != tc.trigger || s.DailyTime != tc.daily || s.IntervalMinutes != tc.interval {
			t.Errorf("cron %q normalized = %+v, want trigger=%s daily=%q interval=%d", tc.cron, s, tc.trigger, tc.daily, tc.interval)
		}
		if tc.trigger == ScheduleTriggerCron && s.Cron != tc.cron {
			t.Errorf("legacy cron %q changed to %q", tc.cron, s.Cron)
		}
	}
}

func TestEnsureAutoLocalMediaAddsDefaultStorage(t *testing.T) {
	mediaDir := t.TempDir()
	cfg := &Config{Storages: []Storage{}}
	if !EnsureAutoLocalMedia(cfg, mediaDir) {
		t.Fatal("EnsureAutoLocalMedia returned false for existing directory, want auto-added")
	}
	if len(cfg.Storages) != 1 {
		t.Fatalf("storages len = %d, want 1", len(cfg.Storages))
	}
	st := cfg.Storages[0]
	if st.ID != "local-media" || st.Name != "本地媒体" || st.Type != StorageLocal || !st.Enabled || filepath.Clean(st.Path) != filepath.Clean(mediaDir) {
		t.Errorf("auto storage = %+v, want local-media/本地媒体 enabled local path %s", st, mediaDir)
	}
	// 再次检测不会重复添加。
	if EnsureAutoLocalMedia(cfg, mediaDir) {
		t.Errorf("EnsureAutoLocalMedia added duplicate storage for same directory")
	}
	if len(cfg.Storages) != 1 {
		t.Errorf("storages len after second ensure = %d, want 1", len(cfg.Storages))
	}
}

func TestEnsureAutoLocalMediaKeepsExistingStorageForSamePath(t *testing.T) {
	mediaDir := t.TempDir()
	cfg := &Config{Storages: []Storage{
		{ID: "st-522033", Name: "bendi", Type: StorageLocal, Enabled: true, Path: filepath.Clean(mediaDir) + string(os.PathSeparator)},
	}}
	if EnsureAutoLocalMedia(cfg, mediaDir) {
		t.Errorf("EnsureAutoLocalMedia duplicated existing local storage pointing to same media directory")
	}
	if len(cfg.Storages) != 1 || cfg.Storages[0].ID != "st-522033" {
		t.Errorf("existing storage changed: %+v", cfg.Storages)
	}
}

func TestEnsureAutoLocalMediaSkipsMissingDirectory(t *testing.T) {
	cfg := &Config{Storages: []Storage{}}
	if EnsureAutoLocalMedia(cfg, filepath.Join(t.TempDir(), "does-not-exist")) {
		t.Errorf("EnsureAutoLocalMedia added storage for non-existent media directory")
	}
	if len(cfg.Storages) != 0 {
		t.Errorf("storages len = %d, want 0", len(cfg.Storages))
	}
}

func TestEnsureAutoLocalMediaUsesUniqueIDWhenDefaultIDTaken(t *testing.T) {
	mediaDir := t.TempDir()
	cfg := &Config{Storages: []Storage{
		{ID: "local-media", Name: "其他存储", Type: StorageWebDAV, Enabled: true, URL: "http://example.invalid", Path: "/"},
	}}
	if !EnsureAutoLocalMedia(cfg, mediaDir) {
		t.Fatal("EnsureAutoLocalMedia did not add storage")
	}
	if len(cfg.Storages) != 2 || cfg.Storages[1].ID != "local-media-2" || cfg.Storages[1].Type != StorageLocal {
		t.Errorf("auto storage with conflicting id = %+v", cfg.Storages)
	}
}
