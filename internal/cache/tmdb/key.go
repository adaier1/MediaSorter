// Package tmdbcache 持久化 TMDB 查询结果：按片名与年份线索缓存命中的 TMDB 年份和 ID，
// 相同名称再次整理时直接复用，并通过 singleflight 合并并发查询，避免重复调用 TMDB API。
package tmdbcache

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// Request 是一次 TMDB 查询参与缓存键的全部维度。
// 同名但年份线索、媒体类型或语言不同的查询互不复用，避免把翻拍作品或不同译名的结果混用。
type Request struct {
	Title     string // 整理时用于搜索的片名（来自原始文件名解析结果）
	MediaType string // 解析出的媒体类型：movie / episode / unknown / ""（自动）
	YearHint  int    // 文件名解析出的年份线索，0 表示没有
	Language  string // 目标标题语言（如 zh-CN）
}

// displayTitle 只压缩首尾与多余空白，保留原始大小写用于界面展示。
func displayTitle(title string) string {
	return strings.Join(strings.Fields(title), " ")
}

// normalizeTitle 使同一片名的不同大小写与多余空白共用一条缓存。
// TMDB 搜索本身不区分大小写，缓存键也按小写归一化。
func normalizeTitle(title string) string {
	return strings.ToLower(displayTitle(title))
}

// NormalizeMediaType 把解析结果中的媒体类型归一到缓存维度：movie / tv / ""（自动）。
func NormalizeMediaType(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "episode", "tv", "show":
		return "tv"
	case "movie", "film":
		return "movie"
	default:
		return ""
	}
}

func normalizeLanguage(language string) string {
	l := strings.ToLower(strings.TrimSpace(language))
	if l == "" {
		return "zh-cn"
	}
	return l
}

// BuildKey 计算缓存键：SHA256(小写片名 + 归一媒体类型 + 年份线索 + 语言)，各字段以 NUL 分隔。
func BuildKey(req Request) string {
	parts := []string{
		normalizeTitle(req.Title),
		NormalizeMediaType(req.MediaType),
		strconv.Itoa(max(req.YearHint, 0)),
		normalizeLanguage(req.Language),
	}
	h := sha256.New()
	for _, part := range parts {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// shortKey 返回缓存键前 12 位用于日志。
func shortKey(key string) string {
	if len(key) > 12 {
		return key[:12]
	}
	return key
}
