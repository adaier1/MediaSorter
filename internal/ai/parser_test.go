package ai

import "testing"

// 回归：原始文件名同时带中文「第二季」和英文「2nd Season」，
// 以及 1920x1080 分辨率；规则解析器必须得到 S02E23，且不能把 1920 当年份。
func TestParseRegexBendiFilename(t *testing.T) {
	cases := []struct {
		name       string
		filename   string
		title      string
		season     int
		episode    int
		year       int
		resolution string
	}{
		{
			name:       "中英双语季名 + 1920x1080 分辨率",
			filename:   "杀手旅店 第二季、Hotel Inhumans 2nd Season - 23 [1920x1080].mp4",
			title:      "杀手旅店",
			season:     2,
			episode:    23,
			year:       0,
			resolution: "1080p",
		},
		{
			name:       "带多个技术标签",
			filename:   "杀手旅店 第二季、Hotel Inhumans 2nd Season - 23 [1080P][1920x1080][x264].mp4",
			title:      "杀手旅店",
			season:     2,
			episode:    23,
			year:       0,
			resolution: "1080p",
		},
		{
			name:       "真正年份必须保留",
			filename:   "杀手旅店 第二季、Hotel Inhumans 2nd Season - 23 [2024][1920x1080].mp4",
			title:      "杀手旅店",
			season:     2,
			episode:    23,
			year:       2024,
			resolution: "1080p",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseWithRegex(tc.filename)
			if got.Title != tc.title {
				t.Errorf("Title = %q, want %q", got.Title, tc.title)
			}
			if got.Season != tc.season {
				t.Errorf("Season = %d, want %d", got.Season, tc.season)
			}
			if got.Episode != tc.episode {
				t.Errorf("Episode = %d, want %d", got.Episode, tc.episode)
			}
			if got.Year != tc.year {
				t.Errorf("Year = %d, want %d", got.Year, tc.year)
			}
			if got.Resolution != tc.resolution {
				t.Errorf("Resolution = %q, want %q", got.Resolution, tc.resolution)
			}
			if got.Type != "episode" {
				t.Errorf("Type = %q, want episode", got.Type)
			}
		})
	}
}

func TestParseRegexSeasonAndEpisodeVariants(t *testing.T) {
	cases := []struct {
		filename string
		season   int
		episode  int
	}{
		{"杀手旅店 第二季 - 23 [1920x1080].mp4", 2, 23},
		{"杀手旅店 第2季 - 23 [1920x1080].mp4", 2, 23},
		{"杀手旅店 第十二季 - 05 [1920x1080].mp4", 12, 5},
		{"Hotel Inhumans 2nd Season - 23 [1920x1080].mp4", 2, 23},
		{"Hotel Inhumans Season 2 - 23 1920x1080.mp4", 2, 23},
		{"Hotel Inhumans S02E23 1080p.mp4", 2, 23},
	}
	for _, tc := range cases {
		got := parseWithRegex(tc.filename)
		if got.Season != tc.season || got.Episode != tc.episode {
			t.Errorf("parseWithRegex(%q): Season=%d Episode=%d, want %d/%d", tc.filename, got.Season, got.Episode, tc.season, tc.episode)
		}
	}
}

func TestParseRegexYearIgnoresResolutionDimensions(t *testing.T) {
	cases := []struct {
		filename   string
		year       int
		resolution string
	}{
		{"Movie 1920x1080.mp4", 0, "1080p"},
		{"Movie [1920X1080].mp4", 0, "1080p"},
		{"Movie [1920×1080].mp4", 0, "1080p"},
		{"Movie.1920x1080.1080p.mkv", 0, "1080p"},
		{"The Matrix 1999 1920x1080.mkv", 1999, "1080p"},
		{"The Matrix (1999) [1920x1080].mkv", 1999, "1080p"},
	}
	for _, tc := range cases {
		got := parseWithRegex(tc.filename)
		if got.Year != tc.year {
			t.Errorf("parseWithRegex(%q): Year=%d, want %d", tc.filename, got.Year, tc.year)
		}
		if got.Resolution != tc.resolution {
			t.Errorf("parseWithRegex(%q): Resolution=%q, want %q", tc.filename, got.Resolution, tc.resolution)
		}
	}
}
