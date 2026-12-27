package ai

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// NeedsTitleFromDir 判断文件名解析结果是否缺少可用片名，
// 需要借助文件的上级文件夹名称补全：
//   - 片名为空或仅为扩展名/技术标签；
//   - 片名是乱码（非法 UTF-8、替换符、常见 mojibake 或不可读字符占比过高）；
//   - 片名只有序号（如 001、12-03、EP05、#7、第3集 等，不含文字）。
func NeedsTitleFromDir(info MediaInfo, filename string) bool {
	title := strings.TrimSpace(info.Title)
	if title == "" {
		return true
	}
	if isGarbled(title) || isGarbled(filename) {
		return true
	}
	if isSequentialOnly(title) || isGenericSegment(title) || wordCharCount(title) < 2 {
		return true
	}
	return false
}

func wordCharCount(s string) int {
	n := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.IsLetter(r) {
			n++
		}
	}
	return n
}

// isGarbled 识别常见文件名乱码。
func isGarbled(s string) bool {
	if s == "" {
		return false
	}
	if !utf8.ValidString(s) || strings.ContainsRune(s, '\uFFFD') {
		return true
	}
	for _, mark := range []string{"锟斤拷", "烫烫烫", "屯屯屯", "???"} {
		if strings.Contains(s, mark) {
			return true
		}
	}
	// UTF-8 被按 Latin-1/GBK 误解码后，常出现成片的 Latin-1 补充区字符，
	// 例如 "Ã©" / "â€œ" / "ä¸­" / "å¤±" / "ï¼ˆ"。
	latin1 := 0
	readable := 0
	total := 0
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		total++
		if r >= 0x00C0 && r <= 0x00FF {
			latin1++
		}
		if unicode.Is(unicode.Han, r) || unicode.IsLetter(r) || unicode.IsDigit(r) {
			readable++
		}
		if unicode.IsControl(r) {
			return true
		}
	}
	if total == 0 {
		return true
	}
	if latin1 >= 2 && float64(latin1)/float64(total) >= 0.2 {
		return true
	}
	if float64(readable)/float64(total) < 0.4 {
		return true
	}
	return false
}

// isSequentialOnly 判断字符串去掉编号标记后是否只剩数字和分隔符。
func isSequentialOnly(s string) bool {
	clean := strings.ToLower(strings.TrimSpace(s))
	// 去掉常见编号前后缀
	for _, prefix := range []string{"episode", "ep", "no", "num", "number", "vol", "volume", "cd", "disc", "disk", "part", "track"} {
		if strings.HasPrefix(clean, prefix) {
			clean = strings.TrimSpace(strings.TrimPrefix(clean, prefix))
		}
	}
	clean = strings.TrimLeft(clean, "#. -_[](){}【】")
	hasWord := false
	for _, r := range clean {
		if unicode.Is(unicode.Han, r) || unicode.IsLetter(r) {
			hasWord = true
			break
		}
	}
	return !hasWord
}

// isGenericSegment 过滤不含作品信息的通用目录/文件名词。
func isGenericSegment(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	t = strings.Trim(t, " ._-[](){}【】")
	if t == "" {
		return true
	}
	for _, word := range []string{
		"movie", "movies", "film", "films", "video", "videos", "tv", "tvshow", "series",
		"anime", "download", "downloads", "temp", "tmp", "new", "untitled",
		"season", "season 1", "season 2", "season 3", "season 4", "season 5",
		"未命名", "新建文件夹", "电影", "剧集", "电视剧", "动画", "视频", "下载",
	} {
		if t == word {
			return true
		}
	}
	return false
}

// ParentDirNames 返回文件路径从内到外最多 maxLevels 层的目录名（不含文件名）。
// 路径统一按正斜杠切分；传空或层数不足时返回可用部分。
func ParentDirNames(filePath string, maxLevels int) []string {
	if maxLevels <= 0 {
		return nil
	}
	p := strings.ReplaceAll(filePath, "\\", "/")
	segs := strings.Split(strings.Trim(p, "/"), "/")
	if len(segs) < 2 {
		return nil
	}
	dirs := segs[:len(segs)-1]
	out := make([]string, 0, minInt(maxLevels, len(dirs)))
	for i := len(dirs) - 1; i >= 0 && len(out) < maxLevels; i-- {
		if name := strings.TrimSpace(dirs[i]); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// ResolveTitleFromDirs 从内到外逐层解析目录名，返回第一个可用片名并合并到 info。
// 文件自身解析出的季/集/分辨率等技术字段优先保留，目录名仅补足片名及缺失的季/年份。
// level 从 1 开始（1 = 文件所在目录）。
func ResolveTitleFromDirs(info MediaInfo, dirs []string, maxLevels int) (MediaInfo, int, bool) {
	limit := minInt(maxLevels, len(dirs))
	// 即使某层目录没有片名（如 "Season 02"），也可从中补足季/集/年份等结构信息。
	var season, episode, year int
	for i := 0; i < limit; i++ {
		dir := dirs[i]
		dirInfo := Parse(dir)
		dirInfo.AI = false // 目录名解析结果不标记为 AI 文件名识别
		if info.Season == 0 && season == 0 {
			season = dirInfo.Season
		}
		if info.Episode == 0 && episode == 0 {
			episode = dirInfo.Episode
		}
		if info.Year == 0 && year == 0 {
			year = dirInfo.Year
		}
		if dirInfo.Title == "" || NeedsTitleFromDir(dirInfo, dir) {
			continue
		}
		merged := info
		if merged.OriginalTitle == "" {
			merged.OriginalTitle = info.Title
		}
		merged.Title = dirInfo.Title
		if merged.Year == 0 {
			merged.Year = year
		}
		if merged.Season == 0 {
			merged.Season = season
		}
		if merged.Episode == 0 {
			merged.Episode = episode
		}
		if merged.Resolution == "" {
			merged.Resolution = dirInfo.Resolution
		}
		if merged.Season > 0 || merged.Episode > 0 {
			merged.Type = "episode"
		} else if merged.Title != "" {
			merged.Type = "movie"
		}
		return merged, i + 1, true
	}
	return info, 0, false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
