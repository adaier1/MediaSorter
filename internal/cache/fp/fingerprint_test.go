package fp

import (
	"testing"

	"github.com/mediasorter/mediasorter/internal/config"
)

func TestNormalizePath(t *testing.T) {
	cases := map[string]string{
		`\inbox\sub//a.mkv`: "inbox/sub/a.mkv",
		"/inbox/a.mkv":      "inbox/a.mkv",
		"inbox/./a.mkv":     "inbox/a.mkv",
		"inbox/sub/../a":    "inbox/a",
		"  ":                "",
	}
	for in, want := range cases {
		if got := NormalizePath(in); got != want {
			t.Errorf("NormalizePath(%q)=%q want %q", in, got, want)
		}
	}
}

func TestFileFingerprintSensitivity(t *testing.T) {
	base := FileFingerprint("local", "inbox/a.mkv", 100, 1700000000000000000, "etag1")
	if base == "" || len(base) != 64 {
		t.Fatalf("unexpected fingerprint: %q", base)
	}
	if base != FileFingerprint("local", "inbox/a.mkv", 100, 1700000000000000000, "etag1") {
		t.Fatal("fingerprint not deterministic")
	}
	variants := []string{
		FileFingerprint("nas", "inbox/a.mkv", 100, 1700000000000000000, "etag1"),
		FileFingerprint("local", "inbox/b.mkv", 100, 1700000000000000000, "etag1"),
		FileFingerprint("local", "inbox/a.mkv", 101, 1700000000000000000, "etag1"),
		FileFingerprint("local", "inbox/a.mkv", 100, 1700000000000000001, "etag1"),
		FileFingerprint("local", "inbox/a.mkv", 100, 1700000000000000000, "etag2"),
		FileFingerprint("local", "inbox/a.mkv", 100, 1700000000000000000, ""),
	}
	for i, v := range variants {
		if v == base {
			t.Fatalf("variant %d should change fingerprint", i)
		}
	}
	// ETag 缺失等价于空串
	if FileFingerprint("local", "inbox/a.mkv", 100, 1700000000000000000, "") != FileFingerprint("local", "inbox/a.mkv", 100, 1700000000000000000, "") {
		t.Fatal("empty etag should be stable")
	}
}

func TestContextFingerprint(t *testing.T) {
	off1 := ContextFingerprint("drama/Show/01.mkv", false, 3)
	off2 := ContextFingerprint("anime/Other/01.mkv", false, 3)
	if off1 != off2 {
		t.Fatal("fallback disabled: context should not depend on directories")
	}
	onA := ContextFingerprint("drama/Show/01.mkv", true, 3)
	onB := ContextFingerprint("anime/Other/01.mkv", true, 3)
	if onA == onB {
		t.Fatal("fallback enabled: different directory contexts must produce different fingerprints")
	}
	if onA != ContextFingerprint("drama/Show/01.mkv", true, 3) {
		t.Fatal("context fingerprint must be deterministic")
	}
	if onA == ContextFingerprint("drama/Show/01.mkv", true, 2) {
		t.Fatal("different level count must change context fingerprint")
	}
	if onA == off1 {
		t.Fatal("enabled/disabled fallback must produce different context fingerprints")
	}
	// levels=1 时不同直接父目录必须区分
	if ContextFingerprint("x/Show/01.mkv", true, 1) == ContextFingerprint("x/Other/01.mkv", true, 1) {
		t.Fatal("levels=1 should distinguish different immediate parent directories")
	}
}

func TestParseConfigFingerprint(t *testing.T) {
	a := ParseConfigFingerprint(true, 3)
	if a != ParseConfigFingerprint(true, 3) {
		t.Fatal("not deterministic")
	}
	if a == ParseConfigFingerprint(true, 2) || a == ParseConfigFingerprint(false, 3) || a == ParseConfigFingerprint(false, 0) {
		t.Fatal("parse config fingerprint must reflect fallback flag/levels")
	}
	if ParseConfigFingerprint(false, 3) != ParseConfigFingerprint(false, 0) {
		t.Fatal("disabled fallback should ignore levels")
	}
}

func TestOrganizeFingerprint(t *testing.T) {
	base := config.Default()
	base.DataDir = "/data"
	fp0 := OrganizeFingerprint(*base)
	if fp0 != OrganizeFingerprint(*base) {
		t.Fatal("not deterministic")
	}

	// 缓存配置变化不应影响整理上下文
	c := *base
	c.Cache.DatabasePath = "/other/cache.db"
	c.Cache.AIParse.MaxEntries = 5
	if OrganizeFingerprint(c) != fp0 {
		t.Fatal("cache config changes must not alter organize fingerprint")
	}

	// 规则变化 → 重新整理
	r := *base
	r.Rules = append([]config.Rule(nil), base.Rules...)
	r.Rules[0] = base.Rules[0]
	r.Rules[0].NameTemplateEpisode = "{{title}} S{{season}}E{{episode}}"
	if OrganizeFingerprint(r) == fp0 {
		t.Fatal("rule template change must alter organize fingerprint")
	}

	// 目录补片名层数变化 → 重新整理
	f := *base
	lv := 2
	f.TitleFallback = config.TitleFallbackConfig{MaxLevels: lv}
	if OrganizeFingerprint(f) == fp0 {
		t.Fatal("title fallback change must alter organize fingerprint")
	}

	// 目标大小/数据目录变化 → 重新整理
	m := *base
	m.MaxMoveMB = 100
	if OrganizeFingerprint(m) == fp0 {
		t.Fatal("max_move_mb change must alter organize fingerprint")
	}
	d := *base
	d.DataDir = "/data2"
	if OrganizeFingerprint(d) == fp0 {
		t.Fatal("data_dir change must alter organize fingerprint")
	}

	// TMDB 语言变化 → 重新校验（上下文变化）；API Key 值变化（仍生效）→ 不变化
	t1 := *base
	t1.TMDB = config.TMDBConfig{Enabled: true, ReplaceTitle: true, APIKey: "key-1", Language: "zh-CN"}
	t2 := t1
	t2.TMDB.APIKey = "key-2"
	if OrganizeFingerprint(t1) != OrganizeFingerprint(t2) {
		t.Fatal("tmdb api key value change should not invalidate organize context")
	}
	t3 := t1
	t3.TMDB.Language = "zh-TW"
	if OrganizeFingerprint(t3) == OrganizeFingerprint(t1) {
		t.Fatal("tmdb language change must alter organize fingerprint")
	}
	t4 := *base
	if OrganizeFingerprint(t4) == OrganizeFingerprint(t1) {
		t.Fatal("enabling tmdb must alter organize fingerprint")
	}
	t5 := t1
	t5.TMDB.ReplaceTitle = false
	if OrganizeFingerprint(t5) == OrganizeFingerprint(t1) {
		t.Fatal("replace_title change must alter organize fingerprint")
	}
}
