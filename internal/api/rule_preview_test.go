package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mediasorter/mediasorter/internal/config"
)

func TestRulePreviewPlanReadOnly(t *testing.T) {
	mockTMDBServer(t)
	env := newAPITestEnv(t, nil, nil)
	src := filepath.Join(env.root, "Inception.2010.1080p.mkv")
	if err := os.WriteFile(src, []byte("fake-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	rule := config.Rule{
		ID:           "r-preview",
		Name:         "电影整理",
		Enabled:      true,
		Action:       "move",
		MoveTo:       "local:/归档/{{title}}",
		NameTemplate: "{{title}} ({{year}}) [{{tmdb_id}}]",
	}
	if err := env.cfgStore.Update(func(c *config.Config) {
		c.Rules = []config.Rule{rule}
		c.TMDB = config.TMDBConfig{Enabled: true, ReplaceTitle: true, APIKey: "v3key", Language: "zh-CN"}
	}); err != nil {
		t.Fatal(err)
	}
	h := env.srv.Handler()
	logsBefore := len(env.srv.engine.Logs())

	rec := doJSON(t, h, "POST", "/api/rules/preview", map[string]any{"rule_id": rule.ID})
	if rec.Code != 200 {
		t.Fatalf("POST /api/rules/preview = %d: %s", rec.Code, rec.Body.String())
	}
	var res rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Items) != 1 {
		t.Fatalf("preview total = %d items = %d, want 1: %+v", res.Total, len(res.Items), res)
	}
	it := res.Items[0]
	if it.SourceName != "Inception.2010.1080p.mkv" {
		t.Errorf("source_name = %q", it.SourceName)
	}
	if it.TargetName != "盗梦空间 (2010) [27205].mkv" {
		t.Errorf("target_name = %q, want 盗梦空间 (2010) [27205].mkv", it.TargetName)
	}
	if it.Group != "盗梦空间" || it.TMDBID != 27205 || it.TypeLabel != "电影" {
		t.Errorf("group/tmdb/type = %q/%d/%q", it.Group, it.TMDBID, it.TypeLabel)
	}
	if it.Action != "移动并重命名" {
		t.Errorf("action = %q", it.Action)
	}

	// 必须完全只读：源文件仍在、目标目录未创建、操作日志未增加
	if _, err := os.Stat(src); err != nil {
		t.Errorf("source file removed by preview: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.root, "归档")); !os.IsNotExist(err) {
		t.Errorf("preview created target dir: %v", err)
	}
	if got := len(env.srv.engine.Logs()); got != logsBefore {
		t.Errorf("preview wrote %d log entries (before=%d)", got-logsBefore, logsBefore)
	}

	// 草稿规则（未保存的模板改动）也能预览
	draft := rule
	draft.NameTemplate = "{{title}} - 草稿.mkv"
	rec = doJSON(t, h, "POST", "/api/rules/preview", map[string]any{"rule_id": rule.ID, "rule": draft})
	if rec.Code != 200 {
		t.Fatalf("draft preview = %d: %s", rec.Code, rec.Body.String())
	}
	var draftRes rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &draftRes); err != nil {
		t.Fatal(err)
	}
	if len(draftRes.Items) != 1 || draftRes.Items[0].TargetName != "盗梦空间 - 草稿.mkv" {
		t.Fatalf("draft target = %+v", draftRes.Items)
	}
}

func TestRulePreviewWithDuplicateGroup(t *testing.T) {
	mockTMDBServer(t)
	env := newAPITestEnv(t, nil, nil)
	for _, name := range []string{"Inception.2010.1080p.mkv", "Inception.2010.720p.mkv"} {
		if err := os.WriteFile(filepath.Join(env.root, name), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rule := config.Rule{
		ID:              "r-dup",
		Name:            "仅 1080p",
		Enabled:         true,
		Action:          "move",
		MoveTo:          "local:/归档",
		NameTemplate:    "{{title}} ({{year}}).mkv",
		MinResolution:   "1080p",
		DuplicateAction: "move",
	}
	if err := env.cfgStore.Update(func(c *config.Config) {
		c.Rules = []config.Rule{rule}
		c.TMDB = config.TMDBConfig{Enabled: true, ReplaceTitle: true, APIKey: "v3key", Language: "zh-CN"}
	}); err != nil {
		t.Fatal(err)
	}
	h := env.srv.Handler()
	rec := doJSON(t, h, "POST", "/api/rules/preview", map[string]any{"rule_id": rule.ID})
	if rec.Code != 200 {
		t.Fatalf("preview with duplicate group = %d: %s", rec.Code, rec.Body.String())
	}
	var res rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Items) != 1 {
		t.Fatalf("single-rule preview total = %d, want 1: %+v", res.Total, res.Items)
	}
}

func TestRulePreviewSplitDirTemplates(t *testing.T) {
	env := newAPITestEnv(t, nil, nil)
	for _, name := range []string{"Inception.2010.1080p.mkv", "杀手旅店.S02E23.1080p.mkv"} {
		if err := os.WriteFile(filepath.Join(env.root, name), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rule := config.Rule{
		ID:                 "r-split",
		Name:               "分类型目录",
		Enabled:            true,
		Action:             "move",
		MoveTo:             "local:/归档",
		DirTemplateMovie:   "{{title}} ({{year}})",
		DirTemplateEpisode: "{{title}}/Season {{season}}",
		NameTemplate:       "{{title}}.mkv",
	}
	if err := env.cfgStore.Update(func(c *config.Config) { c.Rules = []config.Rule{rule} }); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, env.srv.Handler(), "POST", "/api/rules/preview", map[string]any{"rule_id": rule.ID})
	if rec.Code != 200 {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var res rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range res.Items {
		got[it.SourceName] = it.Target
	}
	if v := got["Inception.2010.1080p.mkv"]; v != "local:归档/Inception (2010)/Inception.mkv" {
		t.Errorf("movie target = %q", v)
	}
	if v := got["杀手旅店.S02E23.1080p.mkv"]; v != "local:归档/杀手旅店/Season 02/杀手旅店.mkv" {
		t.Errorf("episode target = %q", v)
	}
}

func TestRulePreviewSplitNameTemplates(t *testing.T) {
	env := newAPITestEnv(t, nil, nil)
	for _, name := range []string{"Inception.2010.1080p.mkv", "杀手旅店.S02E23.1080p.mkv"} {
		if err := os.WriteFile(filepath.Join(env.root, name), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rule := config.Rule{
		ID:                  "r-split-name",
		Name:                "分类型文件名",
		Enabled:             true,
		Action:              "move",
		MoveTo:              "local:/归档",
		NameTemplateMovie:   "{{title}} ({{year}})",
		NameTemplateEpisode: "{{title}}{{season}}{{episode}}",
	}
	if err := env.cfgStore.Update(func(c *config.Config) { c.Rules = []config.Rule{rule} }); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, env.srv.Handler(), "POST", "/api/rules/preview", map[string]any{"rule_id": rule.ID})
	if rec.Code != 200 {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var res rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range res.Items {
		got[it.SourceName] = it.Target
	}
	// 目录模板留空时自动使用默认目录模板
	if v := got["Inception.2010.1080p.mkv"]; v != "local:归档/Inception(2010)/Inception (2010).mkv" {
		t.Errorf("movie target = %q", v)
	}
	if v := got["杀手旅店.S02E23.1080p.mkv"]; v != "local:归档/杀手旅店()/season 02/杀手旅店S02E23.mkv" {
		t.Errorf("episode target = %q", v)
	}
}

func TestRulePreviewUsesDefaultTemplatesWhenEmpty(t *testing.T) {
	env := newAPITestEnv(t, nil, nil)
	for _, name := range []string{"Inception.2010.1080p.mkv", "杀手旅店.S02E23.1080p.mkv"} {
		if err := os.WriteFile(filepath.Join(env.root, name), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 四个模板字段全部留空：应自动套用内置默认模板
	rule := config.Rule{
		ID:      "r-defaults",
		Name:    "默认模板",
		Enabled: true,
		Action:  "move",
		MoveTo:  "local:/归档",
	}
	if err := env.cfgStore.Update(func(c *config.Config) { c.Rules = []config.Rule{rule} }); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, env.srv.Handler(), "POST", "/api/rules/preview", map[string]any{"rule_id": rule.ID})
	if rec.Code != 200 {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var res rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range res.Items {
		got[it.SourceName] = it.Target
	}
	if v := got["Inception.2010.1080p.mkv"]; v != "local:归档/Inception(2010)/Inception(2010).mkv" {
		t.Errorf("movie default target = %q", v)
	}
	if v := got["杀手旅店.S02E23.1080p.mkv"]; v != "local:归档/杀手旅店()/season 02/杀手旅店.S02E23.mkv" {
		t.Errorf("episode default target = %q", v)
	}
}

func TestRulePreviewTitleOverride(t *testing.T) {
	mockTMDBServer(t)
	env := newAPITestEnv(t, nil, nil)
	if err := os.WriteFile(filepath.Join(env.root, "Wrong.2010.1080p.mkv"), []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	rule := config.Rule{
		ID:                "r-title-override",
		Name:              "手动片名预览",
		Enabled:           true,
		Action:            "move",
		MoveTo:            "local:/归档",
		DirTemplateMovie:  "{{title}} ({{year}})",
		NameTemplateMovie: "{{title}}.mkv",
	}
	if err := env.cfgStore.Update(func(c *config.Config) {
		c.Rules = []config.Rule{rule}
		c.TMDB = config.TMDBConfig{Enabled: true, ReplaceTitle: true, APIKey: "v3key", Language: "zh-CN"}
	}); err != nil {
		t.Fatal(err)
	}
	h := env.srv.Handler()

	// 未修改片名时 TMDB 查不到，预览应跳过
	rec := doJSON(t, h, "POST", "/api/rules/preview", map[string]any{"rule_id": rule.ID})
	if rec.Code != 200 {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var before rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &before); err != nil {
		t.Fatal(err)
	}
	if before.Total != 0 || before.SkippedCount != 1 {
		t.Fatalf("preview without override = total %d skipped %d, want 0/1", before.Total, before.SkippedCount)
	}
	// TMDB 未命中的文件也要出现在预览条目中（status=skipped-tmdb），供前端展示并「重试」修改片名
	if len(before.Items) != 1 {
		t.Fatalf("preview without override items = %d, want 1 (skipped item surfaced): %+v", len(before.Items), before.Items)
	}
	missed := before.Items[0]
	if missed.Status != "skipped-tmdb" || missed.Source != "local:Wrong.2010.1080p.mkv" {
		t.Errorf("missed item = status %q source %q, want skipped-tmdb/local:Wrong.2010.1080p.mkv", missed.Status, missed.Source)
	}
	if missed.Reason == "" || missed.Group == "" {
		t.Errorf("missed item missing reason/group: %+v", missed)
	}

	// 手动修改片名后：以手动片名查询 TMDB、保留手动片名，并按目录模板生成文件夹路径
	rec = doJSON(t, h, "POST", "/api/rules/preview", map[string]any{
		"rule_id": rule.ID,
		"title_overrides": map[string]string{
			"local:Wrong.2010.1080p.mkv": "Inception",
		},
	})
	if rec.Code != 200 {
		t.Fatalf("preview with override = %d: %s", rec.Code, rec.Body.String())
	}
	var res rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Items) != 1 {
		t.Fatalf("preview with override = total %d items %+v", res.Total, res.Items)
	}
	it := res.Items[0]
	if it.Status == "skipped-tmdb" {
		t.Errorf("retry with corrected title should hit TMDB, still skipped: %+v", it)
	}
	if it.Title != "Inception" || !it.ManualTitle {
		t.Errorf("manual title = %q manual=%v, want Inception/manual", it.Title, it.ManualTitle)
	}
	if it.TMDBID != 27205 {
		t.Errorf("TMDBID = %d, want 27205", it.TMDBID)
	}
	if it.Target != "local:归档/Inception (2010)/Inception.mkv" {
		t.Errorf("target = %q", it.Target)
	}
	if !strings.Contains(it.TargetPath, "归档/Inception (2010)/Inception.mkv") {
		t.Errorf("target_path = %q, want folder path included", it.TargetPath)
	}
}

// TestRulePreviewExcludeSources 覆盖预览弹窗「删除」按钮的语义：
// 被删除的文件从整理计划中移除（预览与执行都排除），但源文件保留在存储中。
func TestRulePreviewExcludeSources(t *testing.T) {
	env := newAPITestEnv(t, nil, nil)
	for _, name := range []string{"Inception.2010.1080p.mkv", "Interstellar.2014.1080p.mkv"} {
		if err := os.WriteFile(filepath.Join(env.root, name), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rule := config.Rule{
		ID:           "r-exclude",
		Name:         "排除测试",
		Enabled:      true,
		Action:       "move",
		MoveTo:       "local:/归档",
		NameTemplate: "{{title}}",
	}
	if err := env.cfgStore.Update(func(c *config.Config) { c.Rules = []config.Rule{rule} }); err != nil {
		t.Fatal(err)
	}
	h := env.srv.Handler()

	// 基线：两个文件都进入整理计划
	rec := doJSON(t, h, "POST", "/api/rules/preview", map[string]any{"rule_id": rule.ID})
	if rec.Code != 200 {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var all rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil {
		t.Fatal(err)
	}
	if all.Total != 2 || all.Excluded != 0 {
		t.Fatalf("baseline preview total/excluded = %d/%d, want 2/0", all.Total, all.Excluded)
	}

	// 删除其中一个：计划中只剩另一项，excluded_count = 1
	rec = doJSON(t, h, "POST", "/api/rules/preview", map[string]any{
		"rule_id":         rule.ID,
		"exclude_sources": []string{"local:Interstellar.2014.1080p.mkv"},
	})
	if rec.Code != 200 {
		t.Fatalf("preview with exclude = %d: %s", rec.Code, rec.Body.String())
	}
	var res rulePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Items) != 1 || res.Excluded != 1 {
		t.Fatalf("preview with exclude total/items/excluded = %d/%d/%d, want 1/1/1",
			res.Total, len(res.Items), res.Excluded)
	}
	if res.Items[0].SourceName != "Inception.2010.1080p.mkv" {
		t.Errorf("remaining source = %q, want Inception.2010.1080p.mkv", res.Items[0].SourceName)
	}

	// 执行时同样排除：被排除的文件留在原位，未排除的文件已离开原位（被移动）。
	env.srv.scanAndOrganizeFull(context.Background(), false, rule.ID, nil,
		normalizeExcludes([]string{"local:Interstellar.2014.1080p.mkv"}))
	if _, err := os.Stat(filepath.Join(env.root, "Interstellar.2014.1080p.mkv")); err != nil {
		t.Errorf("excluded file should stay in place: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.root, "Inception.2010.1080p.mkv")); !os.IsNotExist(err) {
		t.Errorf("non-excluded file should have been moved from source (stat err=%v)", err)
	}
}
