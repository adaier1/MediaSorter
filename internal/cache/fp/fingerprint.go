// Package fp 汇总缓存系统使用的指纹算法：文件指纹、解析上下文/配置指纹、模型指纹与整理上下文指纹。
package fp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/config"
)

const (
	fileFingerprintVersion = "file-fp-v1"
	contextFingerprintVer  = "context-fp-v1"
	parseConfigVersion     = "parse-config-v1"
	organizeFingerprintVer = "organize-fp-v1"
)

func sha256Parts(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		io.WriteString(h, p)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// NormalizePath 规范化存储内相对路径：统一斜杠、去除首尾斜杠与多余片段。
func NormalizePath(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	p = path.Clean(p)
	p = strings.Trim(p, "/")
	if p == "." {
		return ""
	}
	return p
}

// FileFingerprint 计算文件扫描指纹：
// SHA256(storage_id + normalized_relative_path + file_size + mod_time + etag)。
// 不对文件内容做大文件 SHA256；ETag 缺失时使用空值。
func FileFingerprint(storageID, normPath string, size, modTime int64, etag string) string {
	return sha256Parts(fileFingerprintVersion, storageID, normPath,
		strconv.FormatInt(size, 10), strconv.FormatInt(modTime, 10), etag)
}

// ContextFingerprint 计算目录上下文指纹。
// 目录名补片名启用时，取文件所在目录向上 levels 层的目录名（从近到远）；未启用时为固定值，
// 因为此时同一文件名在不同目录的解析结果完全相同。
func ContextFingerprint(filePath string, fallbackEnabled bool, levels int) string {
	if !fallbackEnabled || levels <= 0 {
		return sha256Parts(contextFingerprintVer, "fallback-disabled")
	}
	p := NormalizePath(filePath)
	dir := path.Dir(p)
	var dirs []string
	for i := 0; i < levels; i++ {
		if dir == "." || dir == "" || dir == "/" || dir == ".." {
			break
		}
		dirs = append(dirs, dir)
		next := path.Dir(dir)
		if next == dir {
			break
		}
		dir = next
	}
	return sha256Parts(contextFingerprintVer, "fallback-enabled", strconv.Itoa(levels), strings.Join(dirs, "/"))
}

// ParseConfigFingerprint 计算影响解析结果的配置指纹（仅目录补片名开关与层数）。
// TMDB API Key/语言、归档规则等不参与，避免这些变化导致解析缓存整体失效。
func ParseConfigFingerprint(fallbackEnabled bool, levels int) string {
	if !fallbackEnabled || levels <= 0 {
		return sha256Parts(parseConfigVersion, "title_fallback=off", "levels=0")
	}
	return sha256Parts(parseConfigVersion, "title_fallback=on", "levels="+strconv.Itoa(levels))
}

// OrganizeFingerprint 计算“整理上下文”指纹：其中的任何变化都会让已完成文件重新进入整理
// （AI 解析缓存仍可命中，除非模型/解析器本身变化）。TMDB API Key 的实际值不参与计算。
func OrganizeFingerprint(cfg config.Config) string {
	rulesJSON, err := json.Marshal(cfg.Rules)
	if err != nil {
		rulesJSON = []byte(fmt.Sprintf("%#v", cfg.Rules))
	}
	engine := ai.ActiveEngine()
	fbEnabled := cfg.TitleFallback.IsEnabled()
	parts := []string{
		organizeFingerprintVer,
		"rules=" + string(rulesJSON),
		fmt.Sprintf("tmdb=enabled:%t,effective:%t,replace:%t,language:%s",
			cfg.TMDB.Enabled, cfg.TMDB.Effective(), cfg.TMDB.ReplaceTitle, cfg.TMDB.Language),
		fmt.Sprintf("title_fallback=enabled:%t,levels:%d", fbEnabled, cfg.TitleFallback.Levels()),
		"data_dir=" + cfg.DataDir,
		"max_move_mb=" + strconv.FormatInt(cfg.MaxMoveMB, 10),
		"engine=" + engine,
		"parser_version=" + ai.ParserVersionFor(engine),
		"model_fingerprint=" + ai.ModelFingerprint(engine),
	}
	return sha256Parts(parts...)
}
