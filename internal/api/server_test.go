package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/organize"
	"github.com/mediasorter/mediasorter/internal/scheduler"
	"github.com/mediasorter/mediasorter/internal/store"
)

// 测试统一使用的已登录会话令牌（由 newAPITestEnv 注册到会话表）。
const testSessionToken = "test-session-token"

type apiTestEnv struct {
	srv      *Server
	cfgStore *config.ConfigStore
	cfgPath  string
	root     string
}

func newAPITestEnv(t *testing.T, rules []config.Rule, schedules []config.Schedule) *apiTestEnv {
	t.Helper()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.json")
	cfg := config.Config{
		Listen: ":0",
		Storages: []config.Storage{
			{ID: "local", Name: "本地", Type: config.StorageLocal, Enabled: true, Path: root},
		},
		Rules:     rules,
		Schedules: schedules,
		DataDir:   root,
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfgStore, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	mgr := store.NewManager()
	if err := mgr.SyncAll(cfgStore.Get().Storages); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	sch := scheduler.New()
	srv := NewServer(cfgStore, mgr, sch, "")
	srv.sessions.add(testSessionToken)
	if err := srv.StartScheduler(); err != nil {
		t.Fatalf("StartScheduler: %v", err)
	}
	t.Cleanup(sch.Stop)
	return &apiTestEnv{srv: srv, cfgStore: cfgStore, cfgPath: cfgPath, root: root}
}

func testRule(id, name string) config.Rule {
	return config.Rule{
		ID:              id,
		Name:            name,
		Enabled:         true,
		Action:          "move",
		MoveTo:          "local:/2",
		DuplicateAction: "move",
		DuplicateTo:     "{{data_dir}}/duplicates",
	}
}

func (e *apiTestEnv) request(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: testSessionToken})
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (e *apiTestEnv) schedules(t *testing.T) []scheduleView {
	t.Helper()
	code, body := e.request(t, http.MethodGet, "/api/schedules", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/schedules = %d body=%s", code, body)
	}
	var views []scheduleView
	if err := json.Unmarshal(body, &views); err != nil {
		t.Fatalf("decode schedules: %v body=%s", err, body)
	}
	return views
}

func TestSchedulesRequireExistingRuleAndValidCron(t *testing.T) {
	env := newAPITestEnv(t, []config.Rule{testRule("rule-a", "规则A"), testRule("rule-b", "规则B")}, nil)

	if views := env.schedules(t); len(views) != 0 {
		t.Fatalf("initial schedules = %+v, want empty", views)
	}

	invalid := []struct {
		name string
		body map[string]any
	}{
		{"missing rule", map[string]any{"rule_id": "", "cron": "0 3 * * *", "enabled": true}},
		{"unknown rule", map[string]any{"rule_id": "no-such-rule", "cron": "0 3 * * *", "enabled": true}},
		{"invalid cron", map[string]any{"rule_id": "rule-a", "cron": "not-a-cron", "enabled": true}},
		{"empty cron", map[string]any{"rule_id": "rule-a", "cron": "", "enabled": true}},
	}
	for _, tc := range invalid {
		code, body := env.request(t, http.MethodPost, "/api/schedules", tc.body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: POST /api/schedules = %d body=%s, want 400", tc.name, code, body)
		}
	}
	if got := len(env.cfgStore.Get().Schedules); got != 0 {
		t.Fatalf("invalid requests persisted %d schedules, want 0", got)
	}

	code, body := env.request(t, http.MethodPost, "/api/schedules", map[string]any{
		"rule_id": "rule-a", "cron": "0 3 * * *", "enabled": true,
	})
	if code != http.StatusOK {
		t.Fatalf("create valid schedule = %d body=%s", code, body)
	}
	var created struct {
		OK bool   `json:"ok"`
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || !created.OK || created.ID == "" {
		t.Fatalf("decode create response: %+v err=%v body=%s", created, err, body)
	}
	code, body = env.request(t, http.MethodPost, "/api/schedules", map[string]any{
		"rule_id": "rule-b", "cron": "0 4 * * *", "enabled": false,
	})
	if code != http.StatusOK {
		t.Fatalf("create disabled schedule = %d body=%s", code, body)
	}

	views := env.schedules(t)
	if len(views) != 2 {
		t.Fatalf("schedules after create = %+v, want 2", views)
	}
	if views[0].ID != created.ID || views[0].RuleID != "rule-a" || views[0].RuleName != "规则A" || !views[0].Enabled {
		t.Errorf("first schedule view = %+v, want bound to rule-a/规则A enabled", views[0])
	}
	if views[0].NextRun == "" {
		t.Errorf("enabled schedule has no next_run: %+v", views[0])
	}
	if views[1].RuleName != "规则B" || views[1].Enabled || views[1].NextRun != "" {
		t.Errorf("disabled schedule view = %+v, want bound to 规则B disabled without next_run", views[1])
	}
	enabled, next, _ := env.srv.scheduler.Status()
	if !enabled || next.IsZero() {
		t.Errorf("scheduler status after create = enabled:%v next:%v, want enabled with next run", enabled, next)
	}
}

func TestScheduleUpdateDeleteAndRuleCascade(t *testing.T) {
	env := newAPITestEnv(t, []config.Rule{testRule("rule-a", "规则A"), testRule("rule-b", "规则B")}, nil)

	code, body := env.request(t, http.MethodPost, "/api/schedules", map[string]any{
		"rule_id": "rule-a", "cron": "0 3 * * *", "enabled": true,
	})
	if code != http.StatusOK {
		t.Fatalf("create schedule = %d body=%s", code, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &created)
	taskPath := "/api/schedules/" + created.ID

	code, body = env.request(t, http.MethodPut, taskPath, map[string]any{
		"rule_id": "missing", "cron": "15 4 * * *", "enabled": false,
	})
	if code != http.StatusBadRequest {
		t.Fatalf("PUT with missing rule = %d body=%s, want 400", code, body)
	}
	if got := env.cfgStore.Get().Schedules[0]; got.RuleID != "rule-a" || got.Cron != "0 3 * * *" || !got.Enabled {
		t.Errorf("failed PUT changed persisted schedule: %+v", got)
	}

	code, body = env.request(t, http.MethodPut, taskPath, map[string]any{
		"rule_id": "rule-b", "cron": "15 4 * * *", "enabled": false,
	})
	if code != http.StatusOK {
		t.Fatalf("PUT valid schedule = %d body=%s", code, body)
	}
	got := env.cfgStore.Get().Schedules[0]
	if got.RuleID != "rule-b" || got.Cron != "15 4 * * *" || got.Enabled {
		t.Errorf("updated schedule = %+v, want bound rule-b disabled at 15 4 * * *", got)
	}
	if enabled, _, _ := env.srv.scheduler.Status(); enabled {
		t.Errorf("scheduler still enabled after disabling only task")
	}

	// 删除绑定的整理规则时，关联定时任务必须一并移除。
	code, body = env.request(t, http.MethodDelete, "/api/rules/rule-b", nil)
	if code != http.StatusOK {
		t.Fatalf("DELETE rule-b = %d body=%s", code, body)
	}
	if cfg := env.cfgStore.Get(); len(cfg.Rules) != 1 || len(cfg.Schedules) != 0 {
		t.Errorf("after deleting rule-b: rules=%+v schedules=%+v, want rule-a only and no schedule", cfg.Rules, cfg.Schedules)
	}
	if views := env.schedules(t); len(views) != 0 {
		t.Errorf("GET schedules after rule cascade = %+v, want empty", views)
	}
	if enabled, _, _ := env.srv.scheduler.Status(); enabled {
		t.Errorf("scheduler still enabled after cascade delete")
	}

	// 正常删除定时任务本身。
	code, body = env.request(t, http.MethodPost, "/api/schedules", map[string]any{
		"rule_id": "rule-a", "cron": "0 3 * * *", "enabled": true,
	})
	if code != http.StatusOK {
		t.Fatalf("create second schedule = %d body=%s", code, body)
	}
	_ = json.Unmarshal(body, &created)
	code, body = env.request(t, http.MethodDelete, "/api/schedules/"+created.ID, nil)
	if code != http.StatusOK {
		t.Fatalf("DELETE schedule = %d body=%s", code, body)
	}
	if got := len(env.cfgStore.Get().Schedules); got != 0 {
		t.Errorf("schedules persisted = %d after delete, want 0", got)
	}
	code, _ = env.request(t, http.MethodDelete, "/api/schedules/"+created.ID, nil)
	if code != http.StatusNotFound {
		t.Errorf("DELETE missing schedule = %d, want 404", code)
	}
}

func TestScheduleTriggerModes(t *testing.T) {
	env := newAPITestEnv(t, []config.Rule{testRule("rule-a", "规则A"), testRule("rule-b", "规则B")}, nil)

	code, body := env.request(t, http.MethodPost, "/api/schedules", map[string]any{
		"rule_id": "rule-a", "trigger_type": "daily", "daily_time": "21:45", "enabled": true,
	})
	if code != http.StatusOK {
		t.Fatalf("create daily schedule = %d body=%s", code, body)
	}
	code, body = env.request(t, http.MethodPost, "/api/schedules", map[string]any{
		"rule_id": "rule-b", "trigger_type": "interval", "interval_minutes": 90, "enabled": true,
	})
	if code != http.StatusOK {
		t.Fatalf("create interval schedule = %d body=%s", code, body)
	}

	views := env.schedules(t)
	if len(views) != 2 {
		t.Fatalf("schedules = %+v, want 2", views)
	}
	daily := views[0]
	if daily.TriggerType != config.ScheduleTriggerDaily || daily.DailyTime != "21:45" || daily.Cron != "45 21 * * *" || daily.IntervalMinutes != 0 {
		t.Errorf("daily view = %+v, want daily 21:45 with derived cron 45 21 * * *", daily)
	}
	if daily.NextRun == "" {
		t.Errorf("daily task missing next_run")
	}
	interval := views[1]
	if interval.TriggerType != config.ScheduleTriggerInterval || interval.IntervalMinutes != 90 || interval.DailyTime != "" || interval.Cron != "" {
		t.Errorf("interval view = %+v, want 90-minute interval without daily_time/cron", interval)
	}
	next, err := time.Parse(time.RFC3339, interval.NextRun)
	if err != nil {
		t.Fatalf("parse interval next_run %q: %v", interval.NextRun, err)
	}
	if d := time.Until(next); d < 89*time.Minute || d > 91*time.Minute {
		t.Errorf("interval next_run in %v, want about 90m", d)
	}

	invalid := []struct {
		name string
		body map[string]any
	}{
		{"daily invalid hour", map[string]any{"rule_id": "rule-a", "trigger_type": "daily", "daily_time": "24:00", "enabled": true}},
		{"interval zero", map[string]any{"rule_id": "rule-a", "trigger_type": "interval", "interval_minutes": 0, "enabled": true}},
		{"interval negative", map[string]any{"rule_id": "rule-a", "trigger_type": "interval", "interval_minutes": -1, "enabled": true}},
		{"interval too large", map[string]any{"rule_id": "rule-a", "trigger_type": "interval", "interval_minutes": 7*24*60 + 1, "enabled": true}},
		{"unknown trigger", map[string]any{"rule_id": "rule-a", "trigger_type": "weekly", "enabled": true}},
	}
	for _, tc := range invalid {
		code, body := env.request(t, http.MethodPost, "/api/schedules", tc.body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s, want 400", tc.name, code, body)
		}
	}
	if got := len(env.cfgStore.Get().Schedules); got != 2 {
		t.Fatalf("invalid trigger requests changed persisted schedules to %d", got)
	}

	// 兼容上一版只提交 cron 的调用：*/15 自动识别为 15 分钟间隔。
	code, body = env.request(t, http.MethodPost, "/api/schedules", map[string]any{
		"rule_id": "rule-a", "cron": "*/15 * * * *", "enabled": false,
	})
	if code != http.StatusOK {
		t.Fatalf("create legacy cron schedule = %d body=%s", code, body)
	}
	views = env.schedules(t)
	legacy := views[2]
	if legacy.TriggerType != config.ScheduleTriggerInterval || legacy.IntervalMinutes != 15 || legacy.Enabled {
		t.Errorf("legacy */15 cron view = %+v, want disabled 15-minute interval", legacy)
	}

	// 编辑：把每天 21:45 改为每 30 分钟间隔。
	code, body = env.request(t, http.MethodPut, "/api/schedules/"+daily.ID, map[string]any{
		"rule_id": "rule-a", "trigger_type": "interval", "interval_minutes": 30, "enabled": true,
	})
	if code != http.StatusOK {
		t.Fatalf("update to interval = %d body=%s", code, body)
	}
	views = env.schedules(t)
	updated := views[0]
	if updated.TriggerType != config.ScheduleTriggerInterval || updated.IntervalMinutes != 30 || updated.DailyTime != "" || updated.Cron != "" || updated.NextRun == "" {
		t.Errorf("updated view = %+v, want enabled 30-minute interval with next_run", updated)
	}
}

func TestAIModelsEndpointReadsDirectoryAndMarksUsableModels(t *testing.T) {
	env := newAPITestEnv(t, nil, nil)
	dir := t.TempDir()
	modelA := filepath.Join(dir, "model-a.onnx")
	modelB := filepath.Join(dir, "model-b.onnx")
	if err := os.WriteFile(modelA, []byte("fake-onnx-model"), 0o644); err != nil {
		t.Fatalf("write model-a: %v", err)
	}
	if err := os.WriteFile(modelB, nil, 0o644); err != nil {
		t.Fatalf("write model-b: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tokenizer.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatalf("write tokenizer: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "labels.json"), []byte(`{"labels":["O"]}`), 0o644); err != nil {
		t.Fatalf("write labels: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a model"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir.onnx"), 0o755); err != nil {
		t.Fatalf("mkdir subdir.onnx: %v", err)
	}
	if err := env.cfgStore.Update(func(c *config.Config) {
		c.AI.ModelPath = modelA
		c.AI.Threads = 2
	}); err != nil {
		t.Fatalf("update config: %v", err)
	}

	code, body := env.request(t, http.MethodGet, "/api/ai/models", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/ai/models = %d body=%s", code, body)
	}
	var list aiModelList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode models response: %v body=%s", err, body)
	}
	if list.Dir != dir || list.Error != "" || !list.VocabReady || list.UsableCount != 1 {
		t.Fatalf("models response = %+v, want dir=%s vocab_ready usable_count=1", list, dir)
	}
	if len(list.Models) != 2 {
		t.Fatalf("models = %+v, want only two .onnx files", list.Models)
	}
	if got := list.Models[0]; got.Name != "model-a.onnx" || got.Path != modelA || !got.Usable || !got.Selected || got.Reason != "" || got.SizeText == "" || got.ModTime == "" {
		t.Errorf("model-a option = %+v, want usable+selected with metadata", got)
	}
	if got := list.Models[1]; got.Name != "model-b.onnx" || got.Usable || got.Selected || !strings.Contains(got.Reason, "为空") {
		t.Errorf("model-b option = %+v, want unusable empty file not selected", got)
	}

	// 缺少词表资产时，所有模型都不可用。
	if err := os.Remove(filepath.Join(dir, "tokenizer.json")); err != nil {
		t.Fatalf("remove tokenizer: %v", err)
	}
	code, body = env.request(t, http.MethodGet, "/api/ai/models", nil)
	if code != http.StatusOK {
		t.Fatalf("second GET /api/ai/models = %d body=%s", code, body)
	}
	list = aiModelList{}
	_ = json.Unmarshal(body, &list)
	if list.VocabReady || list.UsableCount != 0 {
		t.Errorf("without tokenizer: vocab_ready=%v usable_count=%d, want false/0", list.VocabReady, list.UsableCount)
	}
	for _, m := range list.Models {
		if m.Usable {
			t.Errorf("model %s without tokenizer = %+v, want unusable", m.Name, m)
		}
		if m.Name == "model-a.onnx" && !strings.Contains(m.Reason, "缺少词表") {
			t.Errorf("non-empty model without tokenizer reason = %q, want missing vocab", m.Reason)
		}
		if m.Name == "model-b.onnx" && !strings.Contains(m.Reason, "为空") {
			t.Errorf("empty model reason = %q, want empty file", m.Reason)
		}
	}

	code, _ = env.request(t, http.MethodPost, "/api/ai/models", map[string]any{})
	if code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/ai/models = %d, want 405", code)
	}
}

func TestBrowseLocalStorageTreatsPathsAsStorageRelative(t *testing.T) {
	env := newAPITestEnv(t, nil, nil)
	if err := os.MkdirAll(filepath.Join(env.root, "2", "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(env.root, "1"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	cases := []struct {
		path string
		want string
	}{
		{"/", "1"},
		{"/", "2"},
		{"/2", "sub"},
	}
	for _, tc := range cases {
		apiURL := "/api/browse?storage=local&path=" + url.QueryEscape(tc.path)
		code, body := env.request(t, http.MethodGet, apiURL, nil)
		if code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s", apiURL, code, body)
		}
		var entries []store.Entry
		if err := json.Unmarshal(body, &entries); err != nil {
			t.Fatalf("decode browse response: %v body=%s", err, body)
		}
		found := false
		for _, entry := range entries {
			if entry.IsDir && entry.Name == tc.want {
				found = true
			}
		}
		if !found {
			t.Errorf("GET %s entries = %+v, want directory %q (browse paths must be relative to storage root)", apiURL, entries, tc.want)
		}
	}
}

func TestStorageTestUsesSavedWebDAVCredentials(t *testing.T) {
	var hitUnauthorized int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorized := r.Header.Get("Authorization") == "Bearer saved-token"
		if !authorized {
			u, p, ok := r.BasicAuth()
			if !ok {
				// gowebdav 的自动认证会先做一次无凭据探测，再按 401 的 WWW-Authenticate 重试 Basic。
				w.Header().Set("WWW-Authenticate", `Basic realm="openlist"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if u != "adaier" || p != "saved-secret" {
				atomic.AddInt32(&hitUnauthorized, 1)
				w.Header().Set("WWW-Authenticate", `Basic realm="openlist"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		switch r.Method {
		case http.MethodOptions:
			w.Header().Set("DAV", "1")
			w.WriteHeader(http.StatusOK)
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<D:multistatus xmlns:D="DAV:"><D:response><D:href>/dav/</D:href><D:propstat><D:prop>
<D:displayname>dav</D:displayname><D:resourcetype><D:collection/></D:resourcetype>
<D:getlastmodified>Wed, 23 Dec 2026 12:00:00 GMT</D:getlastmodified>
</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	env := newAPITestEnv(t, nil, nil)
	if err := env.cfgStore.Update(func(c *config.Config) {
		c.Storages = append(c.Storages,
			config.Storage{ID: "dav-saved", Name: "aliyun", Type: config.StorageWebDAV, Enabled: true, URL: srv.URL, Username: "adaier", Password: "saved-secret", Path: "/"},
			config.Storage{ID: "dav-no-pass", Name: "no-pass", Type: config.StorageWebDAV, Enabled: true, URL: srv.URL, Username: "adaier", Password: "", Path: "/"},
			config.Storage{ID: "dav-token", Name: "token-dav", Type: config.StorageWebDAV, Enabled: true, URL: srv.URL, Token: "saved-token", Path: "/"},
		)
	}); err != nil {
		t.Fatalf("update config: %v", err)
	}

	// 卡片“测试连接”只回传脱敏后的存储对象（不带 password），后端必须按 ID 补回已保存密码。
	code, body := env.request(t, http.MethodPost, "/api/storages/test", map[string]any{
		"id": "dav-saved", "name": "aliyun", "type": "webdav", "enabled": true, "url": srv.URL, "username": "adaier", "path": "/",
	})
	if code != http.StatusOK {
		t.Fatalf("POST /api/storages/test saved = %d body=%s", code, body)
	}
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("decode test response: %v body=%s", err, body)
	}
	if !res.OK || res.Error != "" {
		t.Errorf("saved-credential WebDAV test = %+v, want ok=true (body=%s)", res, body)
	}
	if hitUnauthorized != 0 {
		t.Errorf("saved-credential test hit 401 %d times, password was not merged", hitUnauthorized)
	}

	// 保存的 API 令牌同样不能通过 API 返回；卡片测试连接不传 token，后端按 ID 补回后走 Bearer 预认证。
	code, storagesBody := env.request(t, http.MethodGet, "/api/storages", nil)
	if code != http.StatusOK || strings.Contains(string(storagesBody), "saved-token") || strings.Contains(string(storagesBody), "saved-secret") {
		t.Errorf("GET /api/storages leaked stored secrets or failed: code=%d body=%s", code, storagesBody)
	}
	code, cfgBody := env.request(t, http.MethodGet, "/api/config", nil)
	if code != http.StatusOK || strings.Contains(string(cfgBody), "saved-token") || strings.Contains(string(cfgBody), "saved-secret") {
		t.Errorf("GET /api/config leaked stored secrets or failed: code=%d", code)
	}
	code, body = env.request(t, http.MethodPost, "/api/storages/test", map[string]any{
		"id": "dav-token", "name": "token-dav", "type": "webdav", "enabled": true, "url": srv.URL, "path": "/",
	})
	if code != http.StatusOK {
		t.Fatalf("POST /api/storages/test token = %d body=%s", code, body)
	}
	res = struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}{}
	_ = json.Unmarshal(body, &res)
	if !res.OK || res.Error != "" {
		t.Errorf("saved-token WebDAV test = %+v, want ok=true", res)
	}
	if hitUnauthorized != 0 {
		t.Errorf("token test hit credential 401 %d times, want 0 (Bearer should be preemptive)", hitUnauthorized)
	}

	// 确实没有保存密码时，返回明确的 401 提示且不重试。
	code, body = env.request(t, http.MethodPost, "/api/storages/test", map[string]any{
		"id": "dav-no-pass", "name": "no-pass", "type": "webdav", "enabled": true, "url": srv.URL, "username": "adaier", "path": "/",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("POST /api/storages/test no-pass = %d body=%s, want 400 with friendly hint", code, body)
	}
	var errResp struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &errResp)
	if !strings.Contains(errResp.Error, "401") || !strings.Contains(errResp.Error, "未配置密码") {
		t.Errorf("missing-password WebDAV test error = %q, want 401 missing-password hint", errResp.Error)
	}
}

func TestLogsEndpointStoresLatest500SystemLogs(t *testing.T) {
	env := newAPITestEnv(t, nil, nil)

	code, body := env.request(t, http.MethodGet, "/api/logs", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/logs = %d body=%s", code, body)
	}
	var initial []organize.Action
	if err := json.Unmarshal(body, &initial); err != nil {
		t.Fatalf("decode logs: %v body=%s", err, body)
	}
	foundStartup := false
	for _, a := range initial {
		if a.Category == "system" && strings.Contains(a.Reason, "服务启动") {
			foundStartup = true
		}
	}
	if !foundStartup {
		t.Errorf("startup system log not found in %+v", initial)
	}

	for i := 0; i < 510; i++ {
		env.srv.engine.AddSystemLog("info", fmt.Sprintf("sys-log-%03d", i))
	}
	code, body = env.request(t, http.MethodGet, "/api/logs", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/logs after writes = %d body=%s", code, body)
	}
	var logs []organize.Action
	if err := json.Unmarshal(body, &logs); err != nil {
		t.Fatalf("decode logs after writes: %v", err)
	}
	if len(logs) != 500 {
		t.Fatalf("logs len = %d, want 500 (latest only)", len(logs))
	}
	if logs[0].Reason != "sys-log-509" || logs[0].Category != "system" {
		t.Errorf("newest log = %+v, want sys-log-509 system", logs[0])
	}
	if logs[499].Reason != "sys-log-010" {
		t.Errorf("oldest retained log = %q, want sys-log-010", logs[499].Reason)
	}
	for _, a := range logs {
		if a.Reason == "sys-log-009" || strings.Contains(a.Reason, "服务启动") {
			t.Errorf("expired log still returned: %+v", a)
		}
	}
}

func TestScheduledRunExecutesOnlyBoundRule(t *testing.T) {
	ruleA := config.Rule{
		ID: "rule-a", Name: "规则A", Enabled: true, Action: "move",
		SourceDir: "local:/1", MoveTo: "local:/2/alpha",
		DuplicateAction: "move", DuplicateTo: "{{data_dir}}/duplicates",
	}
	ruleB := config.Rule{
		ID: "rule-b", Name: "规则B", Enabled: true, Action: "move",
		SourceDir: "local:/3", MoveTo: "local:/4/beta",
		DuplicateAction: "move", DuplicateTo: "{{data_dir}}/duplicates",
	}
	env := newAPITestEnv(t, []config.Rule{ruleA, ruleB}, nil)

	mustWrite := func(rel, data string) {
		t.Helper()
		abs := filepath.Join(env.root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(abs, []byte(data), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	mustWrite("1/Alpha - S01E01.mp4", "alpha-video")
	mustWrite("3/Beta - S01E01.mp4", "beta-video")

	code, body := env.request(t, http.MethodPost, "/api/schedules", map[string]any{
		"rule_id": "rule-a", "cron": "0 0 1 1 *", "enabled": true,
	})
	if code != http.StatusOK {
		t.Fatalf("create schedule = %d body=%s", code, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &created)

	// 模拟调度器触发该任务：只允许执行 task 绑定的 rule-a。
	env.srv.runScheduledTask(context.Background(), created.ID, "rule-a")

	movedA := filepath.Join(env.root, "2", "alpha", "Alpha()", "season 01", "Alpha.S01E01.mp4")
	if _, err := os.Stat(movedA); err != nil {
		t.Errorf("rule-a output missing at %s: %v", movedA, err)
	}
	if _, err := os.Stat(filepath.Join(env.root, "1", "Alpha - S01E01.mp4")); !os.IsNotExist(err) {
		t.Errorf("rule-a source still exists (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(env.root, "3", "Beta - S01E01.mp4")); err != nil {
		t.Errorf("rule-b source was touched by rule-a schedule: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.root, "4", "beta", "Beta - S01E01.mp4")); !os.IsNotExist(err) {
		t.Errorf("rule-b output exists unexpectedly (err=%v)", err)
	}
	if got := env.cfgStore.Get().Schedules[0].LastRun; strings.TrimSpace(got) == "" {
		t.Errorf("schedule last_run not persisted after scheduled run")
	}

	code, body = env.request(t, http.MethodGet, "/api/logs", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/logs after scheduled run = %d body=%s", code, body)
	}
	var logs []organize.Action
	if err := json.Unmarshal(body, &logs); err != nil {
		t.Fatalf("decode logs: %v", err)
	}
	var hasAction, hasTrigger, hasStart, hasFinish bool
	for _, a := range logs {
		if a.Category == "organize" && a.Status == "moved" && a.RuleID == "rule-a" && a.Source == "local:1/Alpha - S01E01.mp4" {
			hasAction = true
		}
		if a.Category == "system" && strings.Contains(a.Reason, "定时任务触发：执行整理规则「规则A」") {
			hasTrigger = true
		}
		if a.Category == "system" && strings.Contains(a.Reason, "开始执行整理规则「规则A」") {
			hasStart = true
		}
		if a.Category == "system" && strings.Contains(a.Reason, "整理规则「规则A」执行完成：共处理 1 项") {
			hasFinish = true
		}
	}
	if !hasAction || !hasTrigger || !hasStart || !hasFinish {
		t.Errorf("logs missing expected entries: action=%v trigger=%v start=%v finish=%v logs=%+v", hasAction, hasTrigger, hasStart, hasFinish, logs)
	}
}
