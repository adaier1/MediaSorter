// Package tmdb 对接 The Movie Database (TMDB) API：
// 在整理前校验提取出的片名是否存在于 TMDB，并将英文片名替换为中文译名。
package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultBaseURL TMDB API v3 根地址。
const DefaultBaseURL = "https://api.themoviedb.org/3"

// ErrNoAPIKey 未配置 TMDB API Key。
var ErrNoAPIKey = errors.New("未配置 TMDB API Key")

// Config TMDB 客户端配置。
type Config struct {
	APIKey   string        // v3 API Key（32 位十六进制）或 v4 Read Access Token
	Language string        // 优先中文标题语言，默认 zh-CN
	BaseURL  string        // 测试可覆盖，默认 DefaultBaseURL
	Timeout  time.Duration // 单次请求超时，默认 12 秒
	CacheTTL time.Duration // 结果缓存时长，默认 6 小时
}

// Result 一次片名查询的结果。
type Result struct {
	Found         bool   `json:"found"`
	Title         string `json:"title"`          // 最终用于归档的片名（中文优先）
	OriginalTitle string `json:"original_title"` // 提取时的原始片名
	TMDBTitle     string `json:"tmdb_title"`     // TMDB 按目标语言返回的标题
	TMDBID        int    `json:"tmdb_id"`
	MediaType     string `json:"media_type"` // movie / tv
	Year          int    `json:"year,omitempty"`
	Chinese       bool   `json:"chinese"`  // 最终片名是否含中文
	Replaced      bool   `json:"replaced"` // 是否把原始片名替换成了中文名
	Reason        string `json:"reason,omitempty"`
}

type cacheEntry struct {
	result  Result
	expires time.Time
}

// Client 带缓存与限流保护的 TMDB 客户端。
type Client struct {
	cfg   Config
	http  *http.Client
	mu    sync.Mutex
	cache map[string]cacheEntry
	order []string
}

// NewClient 构造 TMDB 客户端。
func NewClient(cfg Config) *Client {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if cfg.Language == "" {
		cfg.Language = "zh-CN"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 12 * time.Second
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 6 * time.Hour
	}
	return &Client{
		cfg:   cfg,
		http:  &http.Client{Timeout: cfg.Timeout},
		cache: map[string]cacheEntry{},
	}
}

// Config 返回当前客户端配置副本。
func (c *Client) Config() Config { return c.cfg }

// Lookup 在 TMDB 中搜索片名，返回是否找到及最终应使用的片名。
// mediaType 支持 movie / episode / tv / ""（自动识别电影与剧集）。
// 未找到时返回 Found=false 且 Reason 说明原因（不返回 error）。
func (c *Client) Lookup(ctx context.Context, title, mediaType string, yearHint int) (Result, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Result{Found: false, OriginalTitle: title, Reason: "文件名为空，无法搜索 TMDB"}, nil
	}
	if strings.TrimSpace(c.cfg.APIKey) == "" {
		return Result{}, ErrNoAPIKey
	}

	cacheKey := fmt.Sprintf("%s|%s|%s|%d", mediaType, c.cfg.Language, title, yearHint)
	if hit, ok := c.get(cacheKey); ok {
		return hit, nil
	}
	res, err := c.lookupUncached(ctx, title, mediaType, yearHint)
	if err != nil {
		return Result{}, err
	}
	c.put(cacheKey, res)
	return res, nil
}

func (c *Client) lookupUncached(ctx context.Context, title, mediaType string, yearHint int) (Result, error) {
	types := searchTypes(mediaType)
	var best *searchItem
	bestScore := 0.0

	for _, typ := range types {
		items, err := c.search(ctx, title, typ)
		if err != nil {
			return Result{}, err
		}
		for i := range items {
			item := &items[i]
			score := matchScore(title, item, yearHint)
			if score > bestScore {
				bestScore = score
				best = item
			}
		}
		// 主类型已有高置信度命中时无需再查第二类（减少 API 调用）
		if best != nil && bestScore >= 0.95 {
			break
		}
	}
	if best == nil || bestScore < minMatchScore {
		return Result{
			Found:         false,
			OriginalTitle: title,
			Reason:        "TMDB 未找到匹配的影视条目",
		}, nil
	}

	// 已用 language=zh-CN 搜索；结果标题仍是英文时，再查 translations 拿中文译名。
	localized := best.localizedTitle()
	zhTitle := ""
	if hasCJK(localized) {
		zhTitle = localized
	} else {
		zhTitle = c.chineseTitleFromTranslations(ctx, best)
	}

	finalTitle := title
	if zhTitle != "" {
		finalTitle = zhTitle
	}
	year := best.Year()
	if year == 0 {
		year = yearHint
	}
	return Result{
		Found:         true,
		Title:         finalTitle,
		OriginalTitle: title,
		TMDBTitle:     localized,
		TMDBID:        best.ID,
		MediaType:     best.MediaType,
		Year:          year,
		Chinese:       hasCJK(finalTitle),
		Replaced:      finalTitle != title,
	}, nil
}

func searchTypes(mediaType string) []string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "episode", "tv", "show":
		return []string{"tv", "movie"}
	case "movie", "film":
		return []string{"movie", "tv"}
	default:
		return []string{"movie", "tv"}
	}
}

// minMatchScore 相关性阈值：TMDB 搜索是模糊匹配，需过滤明显不相关的结果，
// 否则任意乱字符串都可能被判为「找到」而继续整理。
const minMatchScore = 0.55

type searchItem struct {
	ID            int     `json:"id"`
	Title         string  `json:"title"`
	Name          string  `json:"name"`
	OriginalTitle string  `json:"original_title"`
	OriginalName  string  `json:"original_name"`
	Overview      string  `json:"overview"`
	ReleaseDate   string  `json:"release_date"`
	FirstAirDate  string  `json:"first_air_date"`
	MediaType     string  `json:"media_type"`
	Popularity    float64 `json:"popularity"`
}

func (s *searchItem) localizedTitle() string {
	if s.Title != "" {
		return s.Title
	}
	return s.Name
}

func (s *searchItem) originalTitle() string {
	if s.OriginalTitle != "" {
		return s.OriginalTitle
	}
	return s.OriginalName
}

func (s *searchItem) Year() int {
	date := s.ReleaseDate
	if date == "" {
		date = s.FirstAirDate
	}
	if len(date) >= 4 {
		if y, err := strconv.Atoi(date[:4]); err == nil && y >= 1888 && y <= 2100 {
			return y
		}
	}
	return 0
}

// matchScore 计算查询片名与 TMDB 结果的相似度（取本地化标题与原标题的较高分）。
func matchScore(query string, item *searchItem, yearHint int) float64 {
	a := matchKey(query)
	if a == "" {
		return 0
	}
	score := 0.0
	for _, cand := range []string{item.localizedTitle(), item.originalTitle()} {
		b := matchKey(cand)
		if b == "" {
			continue
		}
		score = max(score, similarity(a, b))
	}
	if score == 0 {
		return 0
	}
	// 年份一致时给小幅加分，帮助区分同名不同年份的作品
	if yearHint > 0 && item.Year() == yearHint {
		score = min(1.0, score+0.08)
	}
	return score
}

// similarity 基于归一化字符串与二元组 Dice 系数，兼顾英文与中文片名。
func similarity(a, b string) float64 {
	if a == b {
		return 1.0
	}
	if len(a) < 2 || len(b) < 2 {
		return 0
	}
	// 包含关系（如 «Inception» 与 «InceptionInterstellar» 需谨慎，设最低长度 4）
	if len(a) >= 4 && len(b) >= 4 && (strings.Contains(a, b) || strings.Contains(b, a)) {
		short, long := a, b
		if len(a) > len(b) {
			short, long = b, a
		}
		if float64(len(short))/float64(len(long)) >= 0.6 {
			return 0.88
		}
	}
	ga := bigrams(a)
	gb := bigrams(b)
	common := 0
	for g := range ga {
		if _, ok := gb[g]; ok {
			common++
		}
	}
	return float64(2*common) / float64(len(ga)+len(gb))
}

func bigrams(s string) map[string]struct{} {
	runes := []rune(s)
	out := make(map[string]struct{}, len(runes))
	for i := 0; i+1 < len(runes); i++ {
		out[string(runes[i:i+2])] = struct{}{}
	}
	return out
}

// compact 仅保留字母、数字与汉字，并转小写。
func compact(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || isCJK(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x20000 && r <= 0x2A6DF)
}

func hasCJK(s string) bool {
	for _, r := range s {
		if isCJK(r) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

func (c *Client) getJSON(ctx context.Context, endpoint string, params url.Values, out any) error {
	params.Set("language", c.cfg.Language)
	key := strings.TrimSpace(c.cfg.APIKey)
	if isV4Token(key) {
		params.Del("api_key")
	} else {
		params.Set("api_key", key)
	}
	u := strings.TrimRight(c.cfg.BaseURL, "/") + endpoint
	if params.Encode() != "" {
		u += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if isV4Token(key) {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("请求 TMDB 失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return errors.New("TMDB API Key 无效或已过期（401）")
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return errors.New("TMDB 请求过于频繁（429），请稍后重试")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 160 {
			msg = msg[:160]
		}
		return fmt.Errorf("TMDB 返回 HTTP %d: %s", resp.StatusCode, msg)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("解析 TMDB 响应失败: %w", err)
	}
	return nil
}

func isV4Token(key string) bool {
	return len(key) > 40 && (strings.Contains(key, ".") || strings.HasPrefix(key, "eyJ"))
}

func (c *Client) search(ctx context.Context, query, mediaType string) ([]searchItem, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("include_adult", "false")
	params.Set("page", "1")
	// 不附加年份过滤：文件名年份常有偏差，避免因此漏检；年份仅用于结果相关性加分。
	var payload struct {
		Results []searchItem `json:"results"`
	}
	if err := c.getJSON(ctx, "/search/"+mediaType, params, &payload); err != nil {
		return nil, err
	}
	if len(payload.Results) > 10 {
		payload.Results = payload.Results[:10]
	}
	for i := range payload.Results {
		if payload.Results[i].MediaType == "" {
			payload.Results[i].MediaType = mediaType
		}
	}
	return payload.Results, nil
}

type translationEntry struct {
	ISO6391 string `json:"iso_639_1"`
	ISO3166 string `json:"iso_3166_1"`
	Data    struct {
		Title string `json:"title"`
		Name  string `json:"name"`
	} `json:"data"`
}

// chineseTitleFromTranslations 当搜索结果标题不是中文时，读取条目的翻译列表取简体/繁体中文名。
func (c *Client) chineseTitleFromTranslations(ctx context.Context, item *searchItem) string {
	for _, typ := range []string{"movie", "tv"} {
		if item.MediaType != "" && item.MediaType != typ {
			continue
		}
		var payload struct {
			Translations struct {
				Translations []translationEntry `json:"translations"`
			} `json:"translations"`
		}
		err := c.getJSON(ctx, "/"+typ+"/"+strconv.Itoa(item.ID), url.Values{"append_to_response": {"translations"}}, &payload)
		if err != nil {
			continue // 详情获取失败时保留原片名，不影响已确认的命中
		}
		best := ""
		bestRank := 99
		for _, tr := range payload.Translations.Translations {
			lang := strings.ToLower(tr.ISO6391)
			region := strings.ToLower(tr.ISO3166)
			rank := 99
			switch {
			case lang == "zh" && region == "cn":
				rank = 0
			case lang == "zh" && region == "tw":
				rank = 1
			case lang == "zh" && region == "hk":
				rank = 2
			case lang == "zh" && region == "sg":
				rank = 3
			case lang == "zh":
				rank = 4
			case strings.HasPrefix(lang, "zh"):
				rank = 5
			default:
				continue
			}
			candidate := strings.TrimSpace(tr.Data.Title)
			if candidate == "" {
				candidate = strings.TrimSpace(tr.Data.Name)
			}
			if candidate == "" || !hasCJK(candidate) {
				continue
			}
			if rank < bestRank {
				bestRank = rank
				best = candidate
			}
		}
		if best != "" {
			return best
		}
	}
	return ""
}

// TestKey 使用 /account 验证 API Key / Token 是否有效，返回账号用户名。
func TestKey(ctx context.Context, apiKey, baseURL string) (string, error) {
	if strings.TrimSpace(apiKey) == "" {
		return "", ErrNoAPIKey
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	c := NewClient(Config{APIKey: apiKey, BaseURL: baseURL})
	var account struct {
		Username string `json:"username"`
	}
	if err := c.getJSON(ctx, "/account", url.Values{}, &account); err != nil {
		return "", err
	}
	return account.Username, nil
}

// ---------------------------------------------------------------------------
// 缓存（按条目数上限 + TTL 淘汰）
// ---------------------------------------------------------------------------

const maxCacheEntries = 2000

func (c *Client) get(key string) (Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[key]
	if !ok {
		return Result{}, false
	}
	if time.Now().After(e.expires) {
		delete(c.cache, key)
		return Result{}, false
	}
	return e.result, true
}

func (c *Client) put(key string, result Result) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.cache) >= maxCacheEntries {
		c.evictLocked(now)
	}
	if _, exists := c.cache[key]; !exists {
		c.order = append(c.order, key)
	}
	c.cache[key] = cacheEntry{result: result, expires: now.Add(c.cfg.CacheTTL)}
}

func (c *Client) evictLocked(now time.Time) {
	// 先清理过期项
	for k, e := range c.cache {
		if now.After(e.expires) {
			delete(c.cache, k)
		}
	}
	// 仍超限时按插入顺序淘汰四分之一
	if len(c.cache) < maxCacheEntries {
		c.order = c.keysLocked()
		return
	}
	drop := maxCacheEntries / 4
	keptOrder := make([]string, 0, len(c.order))
	for _, k := range c.order {
		if drop > 0 {
			delete(c.cache, k)
			drop--
			continue
		}
		if _, ok := c.cache[k]; ok {
			keptOrder = append(keptOrder, k)
		}
	}
	c.order = keptOrder
}

func (c *Client) keysLocked() []string {
	out := make([]string, 0, len(c.cache))
	for k := range c.cache {
		out = append(out, k)
	}
	return out
}
