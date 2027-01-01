package ai

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// MediaInfo 是从文件名解析出的结构化影视信息。
type MediaInfo struct {
	Title         string `json:"title"`                    // 片名（清洗后；TMDB 校验启用时可为中文译名）
	OriginalTitle string `json:"original_title,omitempty"` // 原始标题段
	ManualTitle   bool   `json:"manual_title,omitempty"`   // 片名是否来自用户手动修改（预览中修改识别片名）
	TMDBID        int    `json:"tmdb_id,omitempty"`        // TMDB 校验命中的作品 ID（0=未校验/未命中）
	Year          int    `json:"year,omitempty"`
	Season        int    `json:"season,omitempty"`
	Episode       int    `json:"episode,omitempty"`
	EpisodeTitle  string `json:"episode_title,omitempty"`
	Resolution    string `json:"resolution,omitempty"` // 如 1080p / 2160p
	VideoCodec    string `json:"video_codec,omitempty"`
	AudioCodec    string `json:"audio_codec,omitempty"`
	Source        string `json:"source,omitempty"` // BluRay / WEB-DL / HDTV ...
	ReleaseGroup  string `json:"release_group,omitempty"`
	Language      string `json:"language,omitempty"`
	Container     string `json:"container,omitempty"`
	Type          string `json:"type"`   // movie / episode / unknown
	AI            bool   `json:"ai"`     // 是否由 AI 模型解析
	Engine        string `json:"engine"` // onnx / regex
}

// Parse 解析文件名：优先使用 AI 模型，失败/未加载时降级规则解析。
func Parse(filename string) MediaInfo {
	return ParseWithEngine(ActiveEngine(), filename)
}

// ActiveEngine 返回当前实际可用的解析引擎：模型与词表就绪时为 onnx，否则为 regex。
func ActiveEngine() string {
	if Ready() {
		return "onnx"
	}
	return "regex"
}

// ParseWithEngine 用指定引擎解析文件名。engine=onnx 但模型不可用或推理失败时回退规则解析；
// 返回结果的 Engine 字段始终表示实际产出结果的引擎。
func ParseWithEngine(engine, filename string) MediaInfo {
	if engine == "onnx" && Ready() {
		if info, ok := parseWithAI(filename); ok {
			info.AI = true
			info.Engine = "onnx"
			return info
		}
	}
	info := parseWithRegex(filename)
	info.Engine = "regex"
	return info
}

// ---------------------------------------------------------------------------
// 规则解析器（降级路径）
// ---------------------------------------------------------------------------

var (
	reYear        = regexp.MustCompile(`(?:^|[^\d])((?:19|20)\d{2})(?:[^\d]|$)`)
	reSeason      = regexp.MustCompile(`(?i)\bS(\d{1,2})\b`)
	reEpisode     = regexp.MustCompile(`(?i)\bE(\d{1,3})\b`)
	reSE          = regexp.MustCompile(`(?i)\bS(\d{1,2})[.\s_-]?E?(\d{1,3})\b`)
	reSeasonCN    = regexp.MustCompile(`第\s*([0-9一二两三四五六七八九十百零〇]+)\s*季`)
	reSeasonOrd   = regexp.MustCompile(`(?i)\b(\d{1,2})\s*(?:st|nd|rd|th)\s*season\b`)
	reSeasonWord  = regexp.MustCompile(`(?i)\bseason\s*(\d{1,2})\b`)
	reEpisodeDash = regexp.MustCompile(`\s+[-–—]\s*(\d{1,3})(\s+|\.|\[|\(|（|【|$)`)
	reEpisodeCN   = regexp.MustCompile(`第\s*(\d{1,3})\s*[集话話]`)
	reEpisodeEP   = regexp.MustCompile(`(?i)\bEP?\s*[._-]?\s*(\d{1,3})\b`)
	reResPair     = regexp.MustCompile(`(?i)\b\d{3,4}\s*[x×]\s*\d{3,4}\b`)
	reX           = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	reRes         = regexp.MustCompile(`(?i)\b(480|576|720|1080|2160|4320)[ip]\b|\b(480|720|1080|2160)p\b`)
	reVideoCod    = regexp.MustCompile(`(?i)\b(x264|x265|h\.?264|h\.?265|hevc|avc|av1|vc-?1|xvid|divx|mpeg-?2|vp9|prores)\b`)
	reAudioCod    = regexp.MustCompile(`(?i)\b(ddp?5?\.?1|e-?ac-?3|ac-?3|dts(-hd)?|truehd|flac|aac|mp3|opus|atmos|mlp)\b`)
	reSource      = regexp.MustCompile(`(?i)\b(blu-?ray|blu|bdremux|remux|web-?dl|webrip|hdtv|dvdrip|dvd|hd-?dvd|hdrip|tvrip|ppvrip|hdcode|uhd|bdmv)\b`)
	reGroup       = regexp.MustCompile(`\-([A-Za-z0-9_&'+.\[\]]{2,})$`)
	reContainer   = regexp.MustCompile(`(?i)\.(mkv|mp4|avi|ts|m2ts|mov|wmv|flv|webm|m4v|mpg|mpeg|iso|rmvb|strm)$`)
)

func parseWithRegex(filename string) MediaInfo {
	base := filename
	if m := reContainer.FindStringSubmatchIndex(filename); m != nil {
		base = filename[:m[0]]
	}
	base = strings.TrimSuffix(base, ".")

	info := MediaInfo{Type: "unknown"}
	if m := reContainer.FindStringSubmatch(filename); m != nil {
		info.Container = strings.ToLower(m[1])
	}

	work := base

	// SxxExx / xxExx / Sxx / NxM，以及「第二季 / 2nd Season / Season 2」
	if m := reSE.FindStringSubmatch(work); m != nil {
		info.Season, _ = strconv.Atoi(m[1])
		info.Episode, _ = strconv.Atoi(m[2])
		info.Type = "episode"
		work = strings.Replace(work, m[0], " ", 1)
	} else if m := reX.FindStringSubmatch(work); m != nil {
		info.Season, _ = strconv.Atoi(m[1])
		info.Episode, _ = strconv.Atoi(m[2])
		info.Type = "episode"
		work = strings.Replace(work, m[0], " ", 1)
	} else if m := reSeason.FindStringSubmatch(work); m != nil {
		info.Season, _ = strconv.Atoi(m[1])
		info.Type = "episode"
		work = strings.Replace(work, m[0], " ", 1)
		if m2 := reEpisode.FindStringSubmatch(work); m2 != nil {
			info.Episode, _ = strconv.Atoi(m2[1])
			work = strings.Replace(work, m2[0], " ", 1)
		}
	} else if s := parseSeasonFromName(work); s > 0 {
		info.Season = s
		info.Type = "episode"
	}
	// 季名只用于提取季号，不能残留进标题；中英混写的文件名里
	// 「第二季」和「2nd Season」可能同时出现，需要全部剔除。
	if info.Type == "episode" {
		work = stripSeasonMarkers(work)
	}

	// 分辨率：先剔除 1920x1080 这类宽高组合，避免被年份正则误判为 1920 年
	if m := reResPair.FindString(work); m != "" {
		if parts := regexp.MustCompile(`\d{3,4}`).FindAllString(m, 2); len(parts) == 2 {
			// 取标准分辨率（常见竖屏/横屏取能匹配标准高度的一边）
			for _, p := range parts {
				switch p {
				case "4320", "2160", "1440", "1080", "720", "576", "480":
					if info.Resolution == "" {
						info.Resolution = p + "p"
					}
				}
			}
		}
		// 可能有多组宽高标签，全部剔除，避免后面某一组再次被当成「年份」。
		work = reResPair.ReplaceAllString(work, " ")
	}

	// 年份
	if m := reYear.FindStringSubmatchIndex(work); m != nil {
		y, _ := strconv.Atoi(work[m[2]:m[3]])
		if y >= 1900 && y <= 2100 {
			info.Year = y
			work = work[:m[2]] + " " + work[m[3]:]
		}
	}

	// 分辨率 / 编码 / 来源
	if m := reRes.FindString(work); m != "" {
		info.Resolution = strings.ToLower(normalizeRes(m))
		work = strings.Replace(work, m, " ", 1)
	}
	if m := reVideoCod.FindString(work); m != "" {
		info.VideoCodec = strings.ToLower(m)
		work = strings.Replace(work, m, " ", 1)
	}
	if m := reAudioCod.FindString(work); m != "" {
		info.AudioCodec = strings.ToLower(m)
		work = strings.Replace(work, m, " ", 1)
	}
	if m := reSource.FindString(work); m != "" {
		info.Source = strings.ToLower(strings.ReplaceAll(m, "-", ""))
		work = strings.Replace(work, m, " ", 1)
	}

	// 已确认是剧集但季名后面没有 SxxExx 时，补识别「- 23」「第23集」「EP23」
	// 这类常见集号写法。只认 1~3 位数字，避免把 1080p / 2024 等当成集号。
	if info.Type == "episode" && info.Episode == 0 {
		if m := reEpisodeDash.FindStringSubmatch(work); m != nil {
			info.Episode, _ = strconv.Atoi(m[1])
			work = strings.Replace(work, m[0], " "+m[2], 1)
		} else if m := reEpisodeCN.FindStringSubmatch(work); m != nil {
			info.Episode, _ = strconv.Atoi(m[1])
			work = strings.Replace(work, m[0], " ", 1)
		} else if m := reEpisodeEP.FindStringSubmatch(work); m != nil {
			info.Episode, _ = strconv.Atoi(m[1])
			work = strings.Replace(work, m[0], " ", 1)
		}
	}

	// 标题：取剩余部分中第一个连续片段（按空格/点/括号分割，取最长英文或中文段）
	info.Title = extractTitle(work)
	if info.Type == "unknown" && info.Title != "" {
		info.Type = "movie"
	}

	// 发布组：末尾 -GROUP
	if m := reGroup.FindStringSubmatch(base); m != nil {
		g := strings.TrimSpace(m[1])
		if g != "" && !isNoise(g) {
			info.ReleaseGroup = g
		}
	}
	return info
}

func normalizeRes(s string) string {
	s = strings.ToLower(s)
	if strings.HasSuffix(s, "p") {
		return s
	}
	return s + "p"
}

// stripSeasonMarkers 删除文件名里的季名标记（中文季名、2nd Season、Season 2）。
// 调用前已确认能从这些标记中解析出季号，因此删除不会误伤普通标题。
func stripSeasonMarkers(s string) string {
	for _, re := range []*regexp.Regexp{reSeasonCN, reSeasonOrd, reSeasonWord} {
		s = re.ReplaceAllString(s, " ")
	}
	return s
}

// parseSeasonFromName 从文件名文本中提取季号：
// 支持「第二季 / 第2季」「2nd Season」「Season 2」以及 Sxx（须为独立词）。
func parseSeasonFromName(name string) int {
	if m := reSeasonCN.FindStringSubmatch(name); m != nil {
		return chineseNum(m[1])
	}
	if m := reSeasonOrd.FindStringSubmatch(name); m != nil {
		if v, err := strconv.Atoi(m[1]); err == nil {
			return v
		}
	}
	if m := reSeasonWord.FindStringSubmatch(name); m != nil {
		if v, err := strconv.Atoi(m[1]); err == nil {
			return v
		}
	}
	if m := reSeason.FindStringSubmatch(name); m != nil {
		if v, err := strconv.Atoi(m[1]); err == nil {
			return v
		}
	}
	return 0
}

// chineseNum 把 1~99 的中文数字（含阿拉伯数字混写）转为整数。
func chineseNum(s string) int {
	if v, err := strconv.Atoi(s); err == nil {
		return v
	}
	digits := map[rune]int{'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}
	total, cur := 0, 0
	for _, r := range s {
		if r == '十' {
			if cur == 0 {
				cur = 1
			}
			total += cur * 10
			cur = 0
		} else if r == '百' {
			if cur == 0 {
				cur = 1
			}
			total += cur * 100
			cur = 0
		} else if d, ok := digits[r]; ok {
			cur = d
		}
	}
	return total + cur
}

func isNoise(s string) bool {
	lower := strings.ToLower(s)
	for _, n := range []string{"x264", "x265", "hevc", "avc", "dts", "aac", "mp3", "1080p", "720p", "2160p", "remux", "web", "bluray"} {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

func extractTitle(s string) string {
	// 中英双语标题常写作「中文名、English Name」，中文名在前，取「、」前一段作为主标题。
	if i := strings.Index(s, "、"); i > 0 {
		if primary := strings.TrimSpace(s[:i]); primary != "" {
			s = primary
		}
	}
	// 按分隔符切段
	segs := strings.FieldsFunc(s, func(r rune) bool {
		return r == '.' || r == ' ' || r == '_' || r == '-' || r == '[' || r == ']' || r == '(' || r == ')'
	})
	var best string
	for _, seg := range segs {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		// 跳过纯数字、纯标签
		if isAllDigits(seg) || isNoise(seg) {
			continue
		}
		if len([]rune(seg)) > len([]rune(best)) {
			best = seg
		}
	}
	return best
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return s != ""
}

// ---------------------------------------------------------------------------
// AI 模型解析（AniFileBERT：字符级 BERT token 分类）
// ---------------------------------------------------------------------------

// 模型约定（AniFileBERT 导出图，core_v2 标签集）：
//
//	input_ids      int64[1,128]
//	attention_mask int64[1,128]
//	logits         float32[1,128,13]
//
// 标签集（BIO，6 类 ×2 + O）：TITLE/YEAR/SEASON/EPISODE/GROUP/LANGUAGE
// 词表与标签在运行时从模型同目录的 tokenizer.json / vocab.json / labels.json 加载。
const seqLen = 128

// defaultAILabels 是 core_v2 标签集默认值（模型目录无 labels.json 时使用）。
var defaultAILabels = []string{
	"O",
	"B-TITLE", "I-TITLE",
	"B-YEAR", "I-YEAR",
	"B-SEASON", "I-SEASON",
	"B-EPISODE", "I-EPISODE",
	"B-GROUP", "I-GROUP",
	"B-LANGUAGE", "I-LANGUAGE",
}

var (
	aiLabels    = defaultAILabels
	aiNumLabels = len(aiLabels)

	charVocab   map[string]int64
	specialPAD  int64 = 0
	specialUNK  int64 = 1
	specialCLS  int64 = 2
	specialSEP  int64 = 3
	assetsReady bool

	// modelFingerprint 在 LoadModelAssets 成功加载实际启用的模型及其依赖后计算一次。
	modelFingerprint string
	// regexFingerprint 是规则解析器（模式与解析流程版本）的指纹，按需计算一次。
	regexFingerprint     string
	regexFingerprintOnce sync.Once
)

// LoadModelAssets 加载模型配套的词表与标签文件。
// 优先使用显式 vocabPath；否则在模型同目录自动查找
// tokenizer.json / vocab.json / tokenizer/tokenizer.json / vocab.txt，
// 标签查找 labels.json，缺失时使用 core_v2 默认标签集。
func LoadModelAssets(modelPath, vocabPath string) error {
	dir := filepath.Dir(modelPath)
	candidates := []string{}
	if vocabPath != "" {
		candidates = append(candidates, vocabPath)
	}
	candidates = append(candidates,
		filepath.Join(dir, "tokenizer.json"),
		filepath.Join(dir, "vocab.json"),
		filepath.Join(dir, "tokenizer", "tokenizer.json"),
		filepath.Join(dir, "vocab.txt"),
	)
	var vocab map[string]int64
	var err error
	chosenVocab := ""
	for _, p := range candidates {
		if _, statErr := os.Stat(p); statErr != nil {
			continue
		}
		vocab, err = parseVocabFile(p)
		if err == nil && len(vocab) > 0 {
			chosenVocab = p
			break
		}
	}
	if len(vocab) == 0 {
		if err != nil {
			return fmt.Errorf("加载词表失败: %w", err)
		}
		return fmt.Errorf("未找到词表文件（请在模型目录放置 tokenizer.json / vocab.json，或配置 ai.vocab_path）")
	}
	charVocab = vocab
	if v, ok := vocab["[PAD]"]; ok {
		specialPAD = v
	}
	if v, ok := vocab["[UNK]"]; ok {
		specialUNK = v
	}
	if v, ok := vocab["[CLS]"]; ok {
		specialCLS = v
	}
	if v, ok := vocab["[SEP]"]; ok {
		specialSEP = v
	}

	labels := defaultAILabels
	chosenLabels := ""
	for _, p := range []string{filepath.Join(dir, "labels.json"), filepath.Join(dir, "labels.txt")} {
		if _, statErr := os.Stat(p); statErr != nil {
			continue
		}
		labs, lerr := parseLabelsFile(p)
		if lerr == nil && len(labs) > 0 {
			labels = labs
			chosenLabels = p
			break
		}
	}
	fp, err := computeModelFingerprint(modelPath, chosenVocab, chosenLabels, labels)
	if err != nil {
		return fmt.Errorf("计算模型指纹失败: %w", err)
	}
	aiLabels = labels
	aiNumLabels = len(aiLabels)
	modelFingerprint = fp
	assetsReady = true
	return nil
}

// parseVocabFile 解析 tokenizer.json / vocab.json / vocab.txt。
// 支持：HF tokenizer.json 的 model.vocab、{"token": id} 映射、JSON 数组、每行一个 token 的文本。
func parseVocabFile(path string) (map[string]int64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(strings.ToLower(path), ".txt") {
		vocab := map[string]int64{}
		idx := int64(0)
		for _, line := range strings.Split(string(raw), "\n") {
			tok := strings.TrimRight(line, "\r")
			if tok == "" {
				continue
			}
			vocab[tok] = idx
			idx++
		}
		return vocab, nil
	}
	// HF tokenizer.json: {"model": {"vocab": {...}}}
	var hf struct {
		Model struct {
			Vocab map[string]int64 `json:"vocab"`
		} `json:"model"`
	}
	if err := json.Unmarshal(raw, &hf); err == nil && len(hf.Model.Vocab) > 0 {
		return hf.Model.Vocab, nil
	}
	// 纯映射 {"[PAD]": 0, ...}
	var m map[string]int64
	if err := json.Unmarshal(raw, &m); err == nil && len(m) > 0 {
		return m, nil
	}
	// JSON 数组 ["[PAD]", ...]
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
		vocab := make(map[string]int64, len(arr))
		for i, tok := range arr {
			vocab[tok] = int64(i)
		}
		return vocab, nil
	}
	return nil, fmt.Errorf("无法识别的词表格式: %s", path)
}

// parseLabelsFile 解析 labels.json：支持 {"labels": [...]} 或 ["O", ...]。
func parseLabelsFile(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(strings.ToLower(path), ".txt") {
		var out []string
		for _, line := range strings.Split(string(raw), "\n") {
			if s := strings.TrimSpace(line); s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	}
	var obj struct {
		Labels []string `json:"labels"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && len(obj.Labels) > 0 {
		return obj.Labels, nil
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
		return arr, nil
	}
	return nil, fmt.Errorf("无法识别的标签格式: %s", path)
}

// aiEntity 是 BIO 解码后的一个字符区间实体（下标为 rune 下标）。
type aiEntity struct {
	Type  string
	Start int
	End   int
}

var (
	reFourDigits = regexp.MustCompile(`\d{4}`)
	reDigits     = regexp.MustCompile(`\d+`)
)

// parseWithAI 用 ONNX 模型解析文件名，返回结构化信息。
// 与 TinyMediaParser core_v2 推理流程一致：
// 逐 token argmax → BIO 实体分组（宽容处理 I- 开头）→ 实体合并为字段；
// 分辨率/编码/来源等技术字段由规则解析器补齐。
func parseWithAI(filename string) (MediaInfo, bool) {
	ids, mask := tokenize(filename)
	logits, err := RunFloat32(ids, mask, seqLen)
	if err != nil || len(logits) != seqLen*aiNumLabels {
		return MediaInfo{}, false
	}

	rs := []rune(filename)
	valid := 0
	for _, m := range mask {
		if m == 1 {
			valid++
		}
	}
	if valid > seqLen {
		valid = seqLen
	}

	// 逐 token argmax + BIO 实体分组；token 0 为 [CLS]，token pos 对应 rune pos-1。
	// 为简化，直接遍历有效 token，跳过 [CLS] 与超出文件名长度的 [SEP]。
	var ents []aiEntity
	cur := -1
	flush := func() { cur = -1 }
	for pos := 1; pos < valid; pos++ {
		off := pos - 1
		if off >= len(rs) {
			break
		}
		best := 0
		base := pos * aiNumLabels
		for l := 1; l < aiNumLabels; l++ {
			if logits[base+l] > logits[base+best] {
				best = l
			}
		}
		label := "O"
		if best >= 0 && best < len(aiLabels) {
			label = aiLabels[best]
		}
		if label == "O" {
			flush()
			continue
		}
		sep := strings.IndexByte(label, '-')
		if sep <= 0 {
			flush()
			continue
		}
		prefix, etype := label[:sep], label[sep+1:]
		if prefix != "B" && prefix != "I" {
			flush()
			continue
		}
		if prefix == "B" || cur < 0 || ents[cur].Type != etype {
			flush()
			ents = append(ents, aiEntity{Type: etype, Start: off, End: off + 1})
			cur = len(ents) - 1
		} else {
			ents[cur].End = off + 1
		}
	}

	texts := func(etype string) []string {
		var out []string
		for _, e := range ents {
			if e.Type != etype {
				continue
			}
			if e.Start < 0 || e.End > len(rs) || e.Start >= e.End {
				continue
			}
			if t := strings.TrimSpace(string(rs[e.Start:e.End])); t != "" {
				out = append(out, t)
			}
		}
		return out
	}

	info := MediaInfo{Type: "unknown"}
	// 技术字段：规则解析器补齐
	baseInfo := parseWithRegex(filename)
	info.Container = baseInfo.Container
	info.Resolution = baseInfo.Resolution
	info.VideoCodec = baseInfo.VideoCodec
	info.AudioCodec = baseInfo.AudioCodec
	info.Source = baseInfo.Source

	// 核心字段：来自模型
	info.Title = strings.Join(texts("TITLE"), "")
	if ts := texts("YEAR"); len(ts) > 0 {
		if m := reFourDigits.FindString(ts[0]); m != "" {
			if y, err := strconv.Atoi(m); err == nil {
				info.Year = y
			}
		}
	}
	firstInt := func(ts []string) int {
		for _, t := range ts {
			if m := reDigits.FindString(t); m != "" {
				if v, err := strconv.Atoi(m); err == nil {
					return v
				}
			}
		}
		return 0
	}
	info.Season = firstInt(texts("SEASON"))
	info.Episode = firstInt(texts("EPISODE"))
	// AI 漏识别季/集或年份时，用规则解析器兜底，避免剧集被误判成电影
	if info.Season == 0 {
		info.Season = baseInfo.Season
	}
	if info.Episode == 0 {
		info.Episode = baseInfo.Episode
	}
	if info.Year == 0 && baseInfo.Year > 0 {
		info.Year = baseInfo.Year
	}
	if info.Episode > 0 && info.Season == 0 {
		info.Season = 1
	}
	if g := texts("GROUP"); len(g) > 0 {
		info.ReleaseGroup = strings.Join(g, " ")
	}
	if l := texts("LANGUAGE"); len(l) > 0 {
		info.Language = strings.Join(l, " ")
	}

	if info.Season > 0 || info.Episode > 0 {
		info.Type = "episode"
	} else if info.Title != "" {
		info.Type = "movie"
	}
	// 标题为空时回退规则解析
	if info.Title == "" {
		info.Title = baseInfo.Title
		if info.Year == 0 {
			info.Year = baseInfo.Year
		}
		if info.ReleaseGroup == "" {
			info.ReleaseGroup = baseInfo.ReleaseGroup
		}
	}
	return info, info.Title != "" || info.Episode > 0
}

// vocabID 将单个字符映射为词表 id；未知字符映射为 [UNK]。
func vocabID(ch string) int64 {
	if id, ok := charVocab[ch]; ok {
		return id
	}
	return specialUNK
}

// tokenize 字符级分词：[CLS] + 每个字符一个 token + [SEP]，
// 与 HF 字符级 tokenizer 一致：先拼接再截断到 seqLen（最长 128），不足补 [PAD]。
func tokenize(filename string) ([]int64, []int64) {
	ids := make([]int64, 0, seqLen)
	ids = append(ids, specialCLS)
	for _, r := range filename {
		if len(ids) >= seqLen {
			break
		}
		ids = append(ids, vocabID(string(r)))
	}
	if len(ids) < seqLen {
		ids = append(ids, specialSEP)
	}
	mask := make([]int64, len(ids))
	for i := range mask {
		mask[i] = 1
	}
	for len(ids) < seqLen {
		ids = append(ids, specialPAD)
		mask = append(mask, 0)
	}
	return ids, mask
}

// SortMediaInfo 用于展示排序（保留）。
func SortMediaInfo(infos []MediaInfo) {
	sort.SliceStable(infos, func(i, j int) bool {
		if infos[i].Title != infos[j].Title {
			return infos[i].Title < infos[j].Title
		}
		return infos[i].Episode < infos[j].Episode
	})
}
