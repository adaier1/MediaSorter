package ai

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNeedsTitleFromDir(t *testing.T) {
	cases := []struct {
		name     string
		info     MediaInfo
		filename string
		want     bool
	}{
		{"空片名", MediaInfo{Title: ""}, "[1080p][x264].mkv", true},
		{"纯数字序号", MediaInfo{Title: "001", Type: "movie"}, "001.mkv", true},
		{"带编号前缀", MediaInfo{Title: "EP05", Type: "movie"}, "EP05.mp4", true},
		{"数字区间", MediaInfo{Title: "01-02", Type: "movie"}, "01-02.mp4", true},
		{"井号序号", MediaInfo{Title: "#7", Type: "movie"}, "#7.mkv", true},
		{"乱码 mojibake", MediaInfo{Title: "å¤±æ¢¦ç©ºé—´", Type: "movie"}, "å¤±æ¢¦ç©ºé—´.mkv", true},
		{"替换符", MediaInfo{Title: "\uFFFD\uFFFD\uFFFD.mkv", Type: "movie"}, "\uFFFD\uFFFD\uFFFD.mkv", true},
		{"锟斤拷", MediaInfo{Title: "锟斤拷", Type: "movie"}, "锟斤拷.avi", true},
		{"非法 UTF8", MediaInfo{Title: string([]byte{0xC4, 0xE3, 0xBA, 0xC3})}, "bad.mkv", true},
		{"通用目录词", MediaInfo{Title: "Movies", Type: "movie"}, "Movies.mkv", true},
		{"正常中文片名", MediaInfo{Title: "盗梦空间", Type: "movie"}, "盗梦空间.2010.mkv", false},
		{"正常英文片名", MediaInfo{Title: "Inception", Type: "movie"}, "Inception.2010.mkv", false},
		// 纯数字按序号处理，会优先从文件夹名取片名；若文件夹也无片名再由 TMDB 校正
		{"纯数字片名也视为序号", MediaInfo{Title: "1917", Type: "movie"}, "1917.2019.mkv", true},
	}
	for _, tc := range cases {
		got := NeedsTitleFromDir(tc.info, tc.filename)
		if got != tc.want {
			t.Errorf("%s: NeedsTitleFromDir(%q) = %v, want %v", tc.name, tc.info.Title, got, tc.want)
		}
	}
}

func TestParentDirNames(t *testing.T) {
	got := ParentDirNames("盗梦空间 (2010)/Season 02/001.mkv", 3)
	want := []string{"Season 02", "盗梦空间 (2010)"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("ParentDirNames = %v, want %v", got, want)
	}
	got = ParentDirNames("A/B/C/D/01.mkv", 3)
	want = []string{"D", "C", "B"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("ParentDirNames(limit 3) = %v, want %v", got, want)
	}
	if got := ParentDirNames("001.mkv", 3); len(got) != 0 {
		t.Errorf("ParentDirNames(no dir) = %v, want empty", got)
	}
}

func TestResolveTitleFromDirs(t *testing.T) {
	dirs := ParentDirNames(filepath.ToSlash(filepath.Join("Movies", "盗梦空间 (2010)", "Season 02", "001.mkv")), 3)
	// 第 1 层 "Season 02" 不是片名；第 2 层 "盗梦空间 (2010)" 命中。
	info, level, ok := ResolveTitleFromDirs(MediaInfo{Title: "001", Type: "movie"}, dirs, 3)
	if !ok || level != 2 || info.Title != "盗梦空间" || info.Year != 2010 || info.Season != 2 || info.Type != "episode" {
		t.Fatalf("ResolveTitleFromDirs = %+v, level=%d, ok=%v", info, level, ok)
	}

	// 超过 3 层不读取
	deep := ParentDirNames("绝命毒师/A/B/C/001.mkv", 3)
	if _, _, ok := ResolveTitleFromDirs(MediaInfo{Title: "001"}, deep, 3); ok {
		t.Fatal("should not resolve title beyond 3 parent levels")
	}

	// 文件自身季集优先保留
	dirs = ParentDirNames("杀手旅店/01 - 23.mkv", 3)
	info, level, ok = ResolveTitleFromDirs(MediaInfo{Title: "01 - 23", Season: 2, Episode: 23, Type: "episode"}, dirs, 3)
	if !ok || level != 1 || info.Title != "杀手旅店" || info.Season != 2 || info.Episode != 23 {
		t.Fatalf("file season/episode should win: %+v, level=%d, ok=%v", info, level, ok)
	}
}
