// Package parsecache 实现 AI 解析结果缓存：以解析上下文相关的 cache_key 持久化结构化解析结果，
// 并通过 singleflight 合并相同 key 的并发推理请求。
package parsecache

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/mediasorter/mediasorter/internal/ai"
)

// Request 是一次解析请求参与缓存键的全部维度。
type Request struct {
	ParserVersion      string // 解析器版本（按引擎）
	Engine             string // onnx / regex
	ModelFingerprint   string // 模型/规则指纹
	Filename           string // 标准化后的原始文件名
	ContextFingerprint string // 目录上下文指纹
	ConfigFingerprint  string // 影响解析结果的配置指纹
}

// NormalizeFilename 标准化原始文件名：仅去除首尾空白，保留大小写与其余字符
// （模型对大小写与字符级 token 敏感，不能小写化）。
func NormalizeFilename(name string) string {
	return strings.TrimSpace(name)
}

// BuildKey 计算解析缓存键：
// SHA256(parser_version + engine_type + model_fingerprint + normalized_filename + parent_context_fingerprint + parse_config_fingerprint)，
// 各字段以 NUL 分隔避免拼接歧义。
func BuildKey(req Request) string {
	h := sha256.New()
	for _, part := range []string{
		req.ParserVersion,
		req.Engine,
		req.ModelFingerprint,
		NormalizeFilename(req.Filename),
		req.ContextFingerprint,
		req.ConfigFingerprint,
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// NewRequest 组装解析请求：解析器版本与模型指纹由 ai 包提供。
func NewRequest(engine, filename, contextFingerprint, configFingerprint string) Request {
	if engine == "" {
		engine = "regex"
	}
	return Request{
		ParserVersion:      ai.ParserVersionFor(engine),
		Engine:             engine,
		ModelFingerprint:   ai.ModelFingerprint(engine),
		Filename:           NormalizeFilename(filename),
		ContextFingerprint: contextFingerprint,
		ConfigFingerprint:  configFingerprint,
	}
}

// ShortKey 返回缓存键前 12 位用于日志。
func ShortKey(key string) string {
	if len(key) > 12 {
		return key[:12]
	}
	return key
}
