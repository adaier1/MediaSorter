package organize

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/scan"
	"github.com/mediasorter/mediasorter/internal/store"
)

func sampleEpisode() ai.MediaInfo {
	return ai.MediaInfo{
		Title:      "杀手旅店",
		Season:     2,
		Episode:    23,
		Resolution: "1080p",
		Type:       "episode",
	}
}

func TestRenderDirTemplateAdjacentVars(t *testing.T) {
	vf := scan.VideoFile{Name: "input.mp4", Info: sampleEpisode()}
	cases := []struct {
		tpl  string
		want string
	}{
		// 只有显式 / 才分层；相邻变量拼在同一层，不自动建子目录
		{"{{title}}{{season}}", "杀手旅店02"},
		{"{{title}}/Season {{season}}", "杀手旅店/Season 02"},
		{"{{title}}/Season {{season}}/", "杀手旅店/Season 02"},
		{"{{title}}/{{season}}", "杀手旅店/Season 02"},
		{"{{title}}{{year}}{{season}}", "杀手旅店02"},
		{"{{title}}/{{year}}/{{season}}", "杀手旅店/Season 02"},
	}
	for _, tc := range cases {
		got, err := renderDirTemplate(vf, tc.tpl)
		if err != nil {
			t.Errorf("renderDirTemplate(%q) error: %v", tc.tpl, err)
			continue
		}
		if got != tc.want {
			t.Errorf("renderDirTemplate(%q) = %q, want %q", tc.tpl, got, tc.want)
		}
	}

	movie := scan.VideoFile{Name: "The Matrix 1999.mkv", Info: ai.MediaInfo{
		Title: "The Matrix", Year: 1999, Type: "movie",
	}}
	got, err := renderDirTemplate(movie, "{{title}}{{season}}")
	if err != nil {
		t.Fatalf("movie renderDirTemplate error: %v", err)
	}
	if got != "The Matrix" {
		t.Errorf("movie renderDirTemplate = %q, want %q", got, "The Matrix")
	}
}

func TestNameFromFileTemplateBendi(t *testing.T) {
	vf := scan.VideoFile{Name: "input.mp4", Info: sampleEpisode()}
	cases := []struct {
		tpl  string
		want string
	}{
		{"{{title}}{{season}}{{episode}}", "杀手旅店S02E23.mp4"},
		{"{{title}} - S{{season}}E{{episode}}", "杀手旅店 - S02E23.mp4"},
		{"{{title}} - {{episode}}", "杀手旅店 - 23.mp4"},
		// 文件名模板中的斜杠一律忽略，不会生成子目录
		{"{{title}}/{{season}}{{episode}}", "杀手旅店S02E23.mp4"},
		{"{{title}}/Season {{season}}/{{episode}}", "杀手旅店Season 0223.mp4"},
	}
	for _, tc := range cases {
		if got := nameFromFileTemplate(vf, tc.tpl); got != tc.want {
			t.Errorf("nameFromFileTemplate(%q) = %q, want %q", tc.tpl, got, tc.want)
		}
	}
}

func TestBendiRuleMovesFileIntoLayeredDirectory(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{
		DataDir: root,
		Storages: []config.Storage{
			{ID: "local", Name: "bendi", Type: config.StorageLocal, Enabled: true, Path: root},
		},
		Rules: []config.Rule{
			{
				ID:              "default-movie",
				Name:            "bendi",
				Enabled:         true,
				MediaType:       "episode",
				SourceDir:       "local:/1",
				Action:          "move",
				MoveTo:          "local:/2",
				DirTemplate:     "{{title}}/{{season}}",
				NameTemplate:    "{{title}}{{season}}{{episode}}",
				DuplicateAction: "move",
				DuplicateTo:     "{{data_dir}}/duplicates",
			},
		},
	}
	mgr := store.NewManager()
	if err := mgr.SyncAll(cfg.Storages); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	eng := NewEngine(mgr, func() config.Config { return cfg })

	const origName = "杀手旅店 第二季、Hotel Inhumans 2nd Season - 23 [1920x1080].mp4"
	srcRel := "1/" + origName
	srcAbs := filepath.Join(root, "1", origName)
	if err := os.MkdirAll(filepath.Dir(srcAbs), 0o755); err != nil {
		t.Fatalf("mkdir source: %v", err)
	}
	if err := os.WriteFile(srcAbs, []byte("fake video"), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}

	idx := scan.NewIndex()
	idx.Add(scan.VideoFile{
		StorageID: "local",
		Path:      srcRel,
		Name:      origName,
		Size:      10,
		Info:      sampleEpisode(),
	})

	actions, err := eng.RunRules(context.Background(), idx, false, cfg.Rules)
	if err != nil {
		t.Fatalf("RunRules: %v", err)
	}
	if len(actions) != 1 {
		t.Fatalf("actions count = %d, want 1: %+v", len(actions), actions)
	}
	if actions[0].Status != "moved" {
		t.Fatalf("action status = %q, want moved (reason=%q)", actions[0].Status, actions[0].Reason)
	}

	const wantRel = "2/杀手旅店/Season 02/杀手旅店S02E23.mp4"
	if actions[0].Target != "local:"+wantRel {
		t.Errorf("action target = %q, want %q", actions[0].Target, "local:"+wantRel)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(wantRel))); err != nil {
		t.Errorf("expected target file missing: %v", err)
	}
	if _, err := os.Stat(srcAbs); !os.IsNotExist(err) {
		t.Errorf("source file still present (err=%v)", err)
	}

	// 旧错误产物：单层目录「杀手旅店01」和丢失 S/E 信息的文件名都不应出现。
	for _, unwanted := range []string{
		"2/杀手旅店01",
		"2/杀手旅店0123.mp4",
		"2/杀手旅店/杀手旅店0123.mp4",
		"2/杀手旅店/Season 02/杀手旅店0123.mp4",
	} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(unwanted))); !os.IsNotExist(err) {
			t.Errorf("unexpected old artifact exists: %s (err=%v)", unwanted, err)
		}
	}
}

func TestEngineKeepsLatest500LogsAndPersists(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{DataDir: root}
	cfgFunc := func() config.Config { return cfg }
	eng := NewEngine(nil, cfgFunc)
	for i := 0; i < 520; i++ {
		eng.AddSystemLog("info", fmt.Sprintf("system-log-%03d", i))
	}
	logs := eng.Logs()
	if len(logs) != maxLogEntries {
		t.Fatalf("logs len = %d, want %d", len(logs), maxLogEntries)
	}
	if logs[0].Reason != "system-log-519" || logs[len(logs)-1].Reason != "system-log-020" {
		t.Errorf("logs bounds = first:%q last:%q, want system-log-519..system-log-020", logs[0].Reason, logs[len(logs)-1].Reason)
	}
	if logs[0].Category != "system" || logs[0].Status != "info" {
		t.Errorf("system log metadata = category:%q status:%q", logs[0].Category, logs[0].Status)
	}

	logPath := filepath.Join(root, logFileName)
	readLines := func() []string {
		t.Helper()
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log file: %v", err)
		}
		var lines []string
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.TrimSpace(line) != "" {
				lines = append(lines, line)
			}
		}
		return lines
	}
	lines := readLines()
	if len(lines) != maxLogEntries {
		t.Fatalf("persisted log lines = %d, want %d", len(lines), maxLogEntries)
	}
	raw, _ := os.ReadFile(logPath)
	if strings.Contains(string(raw), "system-log-019") || strings.Contains(string(raw), "system-log-000") {
		t.Errorf("expired system logs were not removed from disk")
	}

	// 重启后从磁盘恢复最近 500 条。
	reloaded := NewEngine(nil, cfgFunc)
	logs = reloaded.Logs()
	if len(logs) != maxLogEntries || logs[0].Reason != "system-log-519" || logs[len(logs)-1].Reason != "system-log-020" {
		t.Fatalf("reloaded logs bounds mismatch: len=%d first=%q last=%q", len(logs), logs[0].Reason, logs[len(logs)-1].Reason)
	}
	reloaded.AddSystemLog("warning", "system-log-520")
	logs = reloaded.Logs()
	if len(logs) != maxLogEntries || logs[0].Reason != "system-log-520" || logs[0].Status != "warning" || logs[len(logs)-1].Reason != "system-log-021" {
		t.Errorf("after overflow: len=%d first=%q/%q last=%q", len(logs), logs[0].Reason, logs[0].Status, logs[len(logs)-1].Reason)
	}
	lines = readLines()
	if len(lines) != maxLogEntries {
		t.Errorf("persisted lines after overflow = %d, want %d", len(lines), maxLogEntries)
	}
	raw, _ = os.ReadFile(logPath)
	if strings.Contains(string(raw), "system-log-020") {
		t.Errorf("oldest log system-log-020 still persisted after overflow")
	}
}

// TestVideoExtOfIgnoresDomainTail 同步 TinyMediaParser formatter v1.1 规则：
// 站点域名尾巴（.Co]、.Net 等）不是文件扩展名，不得进入规范文件名。
func TestVideoExtOfIgnoresDomainTail(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"密室逃生2.1080p.BD中英双字[66影视www.66Ys.Co]", ""},
		{"流浪地球.2019.1080p.x264.DTS www.Xxx.Net", ""},
		{"movie.a.b.MP4", ".MP4"},
		{"movie.rmvb", ".rmvb"},
		{"noext", ""},
	}
	for _, tc := range cases {
		if got := videoExtOf(tc.name); got != tc.want {
			t.Errorf("videoExtOf(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestStandardNameDomainTailNotExtension(t *testing.T) {
	movie := ai.MediaInfo{Title: "密室逃生2", Type: "movie"}
	// 无真实扩展名时回退 .mkv，而不是把 ".Co]" 当扩展名拼进文件名
	vf := scan.VideoFile{Name: "密室逃生2.1080p.BD中英双字[66影视www.66Ys.Co]", Info: movie}
	if got := standardName(vf); got != "密室逃生2.mkv" {
		t.Errorf("standardName = %q, want 密室逃生2.mkv", got)
	}
	vf.Name = "密室逃生2.1080p.BD中英双字[66影视www.66Ys.Co].mp4"
	if got := standardName(vf); got != "密室逃生2.mp4" {
		t.Errorf("standardName = %q, want 密室逃生2.mp4", got)
	}
	// 模板变量 {{name}} 不应被 ".Co]" 截断
	vars := templateVars(scan.VideoFile{Name: "密室逃生2.1080p.BD中英双字[66影视www.66Ys.Co]", Info: movie})
	if vars["name"] != "密室逃生2.1080p.BD中英双字[66影视www.66Ys.Co]" {
		t.Errorf("templateVars name = %v, want 完整原始名", vars["name"])
	}
	if vars["ext"] != "mkv" {
		t.Errorf("templateVars ext = %v, want mkv", vars["ext"])
	}
}

func TestTMDBIDTemplateVar(t *testing.T) {
	info := sampleEpisode()
	info.TMDBID = 27205
	vf := scan.VideoFile{Name: "input.mp4", Info: info}

	if got, err := renderDirTemplate(vf, "{{title}} [tmdb={{tmdb_id}}]/Season {{season}}"); err != nil || got != "杀手旅店 [tmdb=27205]/Season 02" {
		t.Errorf("dir template = %q, err=%v", got, err)
	}
	if got := nameFromFileTemplate(vf, "{{title}} - S{{season}}E{{episode}} [{{tmdb_id}}]"); got != "杀手旅店 - S02E23 [27205].mp4" {
		t.Errorf("name template = %q", got)
	}
	eng := NewEngine(store.NewManager(), func() config.Config { return config.Config{DataDir: "/data"} })
	ref, err := eng.renderTarget("local:/2/{{title}}_{{tmdb_id}}", info, "input.mp4", config.Config{DataDir: "/data"})
	if err != nil || ref.Path != "2/杀手旅店_27205" {
		t.Errorf("renderTarget = %+v, err=%v", ref, err)
	}

	// 未命中/未启用 TMDB 时变量为空，不残留占位符、不生成空目录层
	vf.Info.TMDBID = 0
	if got, err := renderDirTemplate(vf, "{{title}}{{tmdb_id}}"); err != nil || got != "杀手旅店" {
		t.Errorf("dir template without TMDB ID = %q, err=%v", got, err)
	}
	if got := nameFromFileTemplate(vf, "{{title}} {{tmdb_id}}"); got != "杀手旅店.mp4" {
		t.Errorf("name template without TMDB ID = %q, want 杀手旅店.mp4", got)
	}
	if got := templateVars(vf)["tmdb_id"]; got != "" {
		t.Errorf("tmdb_id var without ID = %v, want empty", got)
	}
}

func TestDirTemplateForMovieAndEpisode(t *testing.T) {
	rule := config.Rule{
		DirTemplate:        "{{title}}",
		DirTemplateMovie:   "{{title}} ({{year}})",
		DirTemplateEpisode: "{{title}}/Season {{season}}",
	}
	if got := dirTemplateFor(&rule, "movie", true); got != "{{title}} ({{year}})" {
		t.Errorf("movie template = %q", got)
	}
	if got := dirTemplateFor(&rule, "episode", true); got != "{{title}}/Season {{season}}" {
		t.Errorf("episode template = %q", got)
	}
	// 专用模板留空时回退通用模板（兼容旧配置）
	rule.DirTemplateMovie = ""
	if got := dirTemplateFor(&rule, "movie", true); got != "{{title}}" {
		t.Errorf("movie fallback = %q", got)
	}
	// 两者都空时使用内置默认模板
	rule.DirTemplate = ""
	rule.DirTemplateEpisode = ""
	if got := dirTemplateFor(&rule, "episode", true); got != config.DefaultDirTemplateEpisode {
		t.Errorf("episode default = %q, want %q", got, config.DefaultDirTemplateEpisode)
	}
	if got := dirTemplateFor(nil, "movie", true); got != config.DefaultDirTemplateMovie {
		t.Errorf("nil rule default = %q, want %q", got, config.DefaultDirTemplateMovie)
	}
	// TMDB 未启用时使用不带 tmdb_id 的默认模板
	if got := dirTemplateFor(nil, "movie", false); got != config.DefaultDirTemplateMovieNoTMDB {
		t.Errorf("no-tmdb movie default = %q, want %q", got, config.DefaultDirTemplateMovieNoTMDB)
	}
	if got := dirTemplateFor(nil, "episode", false); got != config.DefaultDirTemplateEpisodeNoTMDB {
		t.Errorf("no-tmdb episode default = %q, want %q", got, config.DefaultDirTemplateEpisodeNoTMDB)
	}
}

func TestRenderTemplateOptionalBraces(t *testing.T) {
	info := ai.MediaInfo{Title: "密室逃生2", Year: 2021, Type: "movie"}
	vf := scan.VideoFile{Name: "input.mkv", Info: info}
	// 空值时 {{{tmdb_id}}} 整段删除，不残留 {}
	if got, err := renderDirTemplate(vf, "{{title}}({{year}}){{{tmdb_id}}}"); err != nil || got != "密室逃生2(2021)" {
		t.Errorf("empty optional section = %q, err=%v", got, err)
	}
	// 有值时保持 {id} 形式，与既有部署行为一致
	vf.Info.TMDBID = 27205
	if got, err := renderDirTemplate(vf, "{{title}}({{year}}){{{tmdb_id}}}"); err != nil || got != "密室逃生2(2021){27205}" {
		t.Errorf("filled optional section = %q, err=%v", got, err)
	}
}

func TestNameTemplateForMovieAndEpisode(t *testing.T) {
	rule := config.Rule{
		NameTemplate:        "{{title}} - 通用",
		NameTemplateMovie:   "{{title}} ({{year}})",
		NameTemplateEpisode: "{{title}} - S{{season}}E{{episode}}",
	}
	if got := nameTemplateFor(&rule, "movie"); got != "{{title}} ({{year}})" {
		t.Errorf("movie name template = %q", got)
	}
	if got := nameTemplateFor(&rule, "episode"); got != "{{title}} - S{{season}}E{{episode}}" {
		t.Errorf("episode name template = %q", got)
	}
	// 专用模板留空时回退通用模板（兼容旧配置）
	rule.NameTemplateMovie = ""
	if got := nameTemplateFor(&rule, "movie"); got != "{{title}} - 通用" {
		t.Errorf("movie fallback = %q", got)
	}
	// 都为空时使用内置默认模板
	rule.NameTemplate = ""
	rule.NameTemplateEpisode = ""
	if got := nameTemplateFor(&rule, "episode"); got != config.DefaultNameTemplateEpisode {
		t.Errorf("episode default = %q, want %q", got, config.DefaultNameTemplateEpisode)
	}
	if got := nameTemplateFor(nil, "movie"); got != config.DefaultNameTemplateMovie {
		t.Errorf("nil rule default = %q, want %q", got, config.DefaultNameTemplateMovie)
	}
}
