package tmdb

import (
	"context"
	"os"
	"testing"
)

// TestLookupIntegrationJapaneseRealAPI 用真实 TMDB 验证「罗马音查询命中日文原文条目」。
// 仅当设置了 TMDB_IT_KEY 环境变量时运行（默认跳过，不进 CI、不落密钥）。
// 运行：  $env:TMDB_IT_KEY=...; go test ./internal/tmdb -run Integration -v
func TestLookupIntegrationJapaneseRealAPI(t *testing.T) {
	key := os.Getenv("TMDB_IT_KEY")
	if key == "" {
		t.Skip("TMDB_IT_KEY 未设置，跳过真实 API 集成测试")
	}
	c := NewClient(Config{APIKey: key, Language: "zh-CN"})
	for _, mt := range []string{"tv", ""} {
		res, err := c.Lookup(context.Background(), "Ao no Hako", mt, 0)
		if err != nil {
			t.Fatalf("Lookup(mediaType=%q): %v", mt, err)
		}
		if !res.Found {
			t.Fatalf("Lookup(mediaType=%q) 未命中: reason=%q", mt, res.Reason)
		}
		t.Logf("mediaType=%q → found id=%d title=%q tmdbTitle=%q media=%s year=%d replaced=%v",
			mt, res.TMDBID, res.Title, res.TMDBTitle, res.MediaType, res.Year, res.Replaced)
	}
}
