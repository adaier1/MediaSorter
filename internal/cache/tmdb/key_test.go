package tmdbcache

import "testing"

func TestBuildKeyNormalizationAndIsolation(t *testing.T) {
	base := Request{Title: "Inception", MediaType: "movie", YearHint: 2010, Language: "zh-CN"}
	key := BuildKey(base)
	// 大小写与多余空白的差异共用同一结果。
	for _, title := range []string{"inception", "  Inception  ", "INCEPTION"} {
		r := base
		r.Title = title
		if got := BuildKey(r); got != key {
			t.Errorf("title %q should normalize to same key", title)
		}
	}
	// 解析类型别名归一到 movie / tv；未知类型归一为自动搜索。
	for typ, want := range map[string]string{"movie": "movie", "film": "movie", "episode": "tv", "tv": "tv", "show": "tv", "": "", "unknown": ""} {
		r := base
		r.MediaType = typ
		if got := NormalizeMediaType(typ); got != want {
			t.Errorf("NormalizeMediaType(%q)=%q want %q", typ, got, want)
		}
	}
	episode := base
	episode.MediaType = "episode"
	tv := base
	tv.MediaType = "tv"
	if BuildKey(episode) != BuildKey(tv) {
		t.Error("episode must share key with tv")
	}
	if BuildKey(episode) == key {
		t.Error("movie and tv must be isolated")
	}
	// 任一年份线索、语言或片名变化都必须换键，避免错配重拍片与译名。
	for name, mut := range map[string]func(*Request){
		"片名":   func(r *Request) { r.Title = "Interstellar" },
		"年份":   func(r *Request) { r.YearHint = 2011 },
		"没有年份": func(r *Request) { r.YearHint = 0 },
		"语言":   func(r *Request) { r.Language = "en-US" },
		"类型":   func(r *Request) { r.MediaType = "episode" },
	} {
		r := base
		mut(&r)
		if BuildKey(r) == key {
			t.Errorf("%s change should invalidate cache key", name)
		}
	}
	// 空语言与默认语言一致；负年份线索按 0 处理。
	a := base
	a.Language = ""
	b := base
	b.Language = "zh-cn"
	if BuildKey(a) != BuildKey(b) {
		t.Error("empty language should default to zh-CN")
	}
	neg := base
	neg.YearHint = -3
	zero := base
	zero.YearHint = 0
	if BuildKey(neg) != BuildKey(zero) {
		t.Error("negative year hint should normalize to 0")
	}
}
