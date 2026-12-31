// 片名匹配用的日文假名→罗马音转写。
//
// 场景：文件名解析得到的是罗马音（如 "Ao no Hako"），而 TMDB 条目的
// original_name/original_title 存的是日文原文（「アオのハコ」）。
// compact() 只保留 a-z/0-9/汉字，假名会被整段丢弃，导致本地相似度得 0 分、
// 明明已在 TMDB 搜到的条目被 minMatchScore 判为「未找到」。
// 这里先把假名转写成拉丁字母，再统一做长音/异体字折叠，让两种写法对齐比较。
package tmdb

import "strings"

// kanaRomaji 假名（平假名 + 片假名）→ 罗马音。
// 键为 1~2 个 rune 的假名序列，匹配时先试双字符（拗音/拨音组合）再试单字符。
// 转写一律折叠到清音基础行（が→ka、ぱ→ha、ざ→sa、だ→ta、ば→ha、ず→su…），
// 让带浊点的条目同时兼容「带送气写法」和「丢送气写法」两种文件名输入；
// は行统一转 h、を转 wo，与常见罗马音文件名对齐（アオのハコ → aonohako）。
// 半角片假名极罕见，此处不收录（未匹配到的假名由 compact 丢弃，与旧行为一致）。
var kanaRomaji = map[string]string{
	// --- 单字符：清音 ---
	"あ": "a", "い": "i", "う": "u", "え": "e", "お": "o",
	"か": "ka", "き": "ki", "く": "ku", "け": "ke", "こ": "ko",
	"さ": "sa", "し": "shi", "す": "su", "せ": "se", "そ": "so",
	"た": "ta", "ち": "chi", "つ": "tsu", "て": "te", "と": "to",
	"な": "na", "に": "ni", "ぬ": "nu", "ね": "ne", "の": "no",
	"は": "ha", "ひ": "hi", "ふ": "fu", "へ": "he", "ほ": "ho",
	"ま": "ma", "み": "mi", "む": "mu", "め": "me", "も": "mo",
	"や": "ya", "ゆ": "yu", "よ": "yo",
	"ら": "ra", "り": "ri", "る": "ru", "れ": "re", "ろ": "ro",
	"わ": "wa", "を": "wo", "ん": "n",
	"ゐ": "wi", "ゑ": "we",
	"ア": "a", "イ": "i", "ウ": "u", "エ": "e", "オ": "o",
	"カ": "ka", "キ": "ki", "ク": "ku", "ケ": "ke", "コ": "ko",
	"サ": "sa", "シ": "shi", "ス": "su", "セ": "se", "ソ": "so",
	"タ": "ta", "チ": "chi", "ツ": "tsu", "テ": "te", "ト": "to",
	"ナ": "na", "ニ": "ni", "ヌ": "nu", "ネ": "ne", "ノ": "no",
	"ハ": "ha", "ヒ": "hi", "フ": "fu", "ヘ": "he", "ホ": "ho",
	"マ": "ma", "ミ": "mi", "ム": "mu", "メ": "me", "モ": "mo",
	"ヤ": "ya", "ユ": "yu", "ヨ": "yo",
	"ラ": "ra", "リ": "ri", "ル": "ru", "レ": "re", "ロ": "ro",
	"ワ": "wa", "ヲ": "wo", "ン": "n",
	"ヶ": "ka",
	// 小型假名（外来音，单字符）
	"ぁ": "a", "ぃ": "i", "ぅ": "u", "ぇ": "e", "ぉ": "o",
	"ゃ": "ya", "ゅ": "yu", "ょ": "yo",
	"ァ": "a", "ィ": "i", "ゥ": "u", "ェ": "e", "ォ": "o",
	"ャ": "ya", "ュ": "yu", "ョ": "yo",
	// --- 单字符：浊音 / 半浊音（折叠到清音基础行） ---
	"が": "ka", "ぎ": "ki", "ぐ": "ku", "げ": "ke", "ご": "ko",
	"ざ": "sa", "じ": "si", "ず": "su", "ぜ": "se", "ぞ": "so",
	"だ": "ta", "ぢ": "ti", "づ": "tu", "で": "te", "ど": "to",
	"ば": "ha", "び": "hi", "ぶ": "hu", "べ": "he", "ぼ": "ho",
	"ぱ": "ha", "ぴ": "hi", "ぷ": "hu", "ぺ": "he", "ぽ": "ho",
	"ガ": "ka", "ギ": "ki", "グ": "ku", "ゲ": "ke", "ゴ": "ko",
	"ザ": "sa", "ジ": "si", "ズ": "su", "ゼ": "se", "ゾ": "so",
	"ダ": "ta", "ヂ": "ti", "ヅ": "tu", "デ": "te", "ド": "to",
	"バ": "ha", "ビ": "hi", "ブ": "hu", "ベ": "he", "ボ": "ho",
	"パ": "ha", "ピ": "hi", "プ": "hu", "ペ": "he", "ポ": "ho",
	"ヷ": "wa", "ヸ": "wi", "ヹ": "we", "ヺ": "wo",
	// --- 双字符：促音 + 拗音 ---
	"っ": "xtu", "ッ": "xtu",
	"きゃ": "kya", "きゅ": "kyu", "きょ": "kyo",
	"しゃ": "sha", "しゅ": "shu", "しょ": "sho",
	"ちゃ": "cha", "ちゅ": "chu", "ちょ": "cho",
	"にゃ": "nya", "にゅ": "nyu", "にょ": "nyo",
	"ひゃ": "hya", "ひゅ": "hyu", "ひょ": "hyo",
	"みゃ": "mya", "みゅ": "myu", "みょ": "myo",
	"りゃ": "rya", "りゅ": "ryu", "りょ": "ryo",
	"ぎゃ": "ka", "ぎゅ": "ku", "ぎょ": "ko",
	"じゃ": "sa", "じゅ": "su", "じょ": "so",
	"びゃ": "ha", "びゅ": "hu", "びょ": "ho",
	"ぴゃ": "ha", "ぴゅ": "hu", "ぴょ": "ho",
	"キャ": "kya", "キュ": "kyu", "キョ": "kyo",
	"シャ": "sha", "シュ": "shu", "ショ": "sho",
	"チャ": "cha", "チュ": "chu", "チョ": "cho",
	"ニャ": "nya", "ニュ": "nyu", "ニョ": "nyo",
	"ヒャ": "hya", "ヒュ": "hyu", "ヒョ": "hyo",
	"ミャ": "mya", "ミュ": "myu", "ミョ": "myo",
	"リャ": "rya", "リュ": "ryu", "リョ": "ryo",
	"ギャ": "ka", "ギュ": "ku", "ギョ": "ko",
	"ジャ": "sa", "ジュ": "su", "ジョ": "so",
	"ビャ": "ha", "ビュ": "hu", "ビョ": "ho",
	"ピャ": "ha", "ピュ": "hu", "ピョ": "ho",
}

// longVowels 长音符「ー」按前一假名元音展开时的映射（含常见外来长音写法）。
var lastKanaVowel = map[rune]byte{
	'あ': 'a', 'い': 'i', 'う': 'u', 'え': 'e', 'お': 'o',
	'ア': 'a', 'イ': 'i', 'ウ': 'u', 'エ': 'e', 'オ': 'o',
	'ァ': 'a', 'ィ': 'i', 'ゥ': 'u', 'ェ': 'e', 'ォ': 'o',
	'ぁ': 'a', 'ぃ': 'i', 'ぅ': 'u', 'ぇ': 'e', 'ぉ': 'o',
}

// containsKana 报告字符串是否含平/片假名或长音符（决定是否值得做转写）。
func containsKana(s string) bool {
	for _, r := range s {
		if isKana(r) {
			return true
		}
	}
	return false
}

// isKana 判定平假名 / 片假名 / 长音符 / 叠字符。
func isKana(r rune) bool {
	switch {
	case r >= 0x3041 && r <= 0x3096: // 平假名
		return true
	case r >= 0x309D && r <= 0x30FF: // 平假名叠字、片假名（含 0x30FC ー）
		return true
	case r == 0x30FC: // 长音符（含于上区间，显式列出便于阅读）
		return true
	default:
		return false
	}
}

// kanaToRomaji 将假名转写为罗马音，非假名字符原样保留。
func kanaToRomaji(s string) string {
	if !containsKana(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	prevVowel := byte(0)
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 'ー' || r == '〜' || r == '々' {
			// 长音符重复前一元音；叠字符此处按丢弃处理
			if r == 'ー' && prevVowel != 0 {
				b.WriteByte(prevVowel)
			}
			continue
		}
		// 先试双字符（拗音/促音），再试单字符
		matched := false
		if i+1 < len(runes) {
			if rom, ok := kanaRomaji[string(runes[i:i+2])]; ok {
				b.WriteString(rom)
				prevVowel = lastVowel(rom)
				i++
				matched = true
			}
		}
		if matched {
			continue
		}
		if rom, ok := kanaRomaji[string(r)]; ok {
			b.WriteString(rom)
			if v, ok := lastKanaVowel[r]; ok {
				prevVowel = v
			} else {
				prevVowel = lastVowel(rom)
			}
			continue
		}
		prevVowel = 0
		b.WriteRune(r)
	}
	return b.String()
}

// lastVowel 返回罗马音片段的最后一个元音（供长音符展开）。
func lastVowel(rom string) byte {
	for i := len(rom) - 1; i >= 0; i-- {
		switch rom[i] {
		case 'a', 'i', 'u', 'e', 'o':
			return rom[i]
		}
	}
	return 0
}

// matchKey 生成用于相似度比较的归一化串：
// 小写 → 假名转罗马音 → 长音/双写折叠 → 中日异体字归一 → compact。
// 关键设计是「折叠」而非精确转写：TMDB 搜索本身是模糊匹配，只要把
// 罗马音文件名与日文原文收敛到同一形态即可越过 minMatchScore，
// 无需还原每一种官方罗马音拼法。
func matchKey(s string) string {
	s = strings.ToLower(s)
	if containsKana(s) {
		s = kanaToRomaji(s)
	}
	s = collapseLongLatin(s)
	s = foldVariants(s)
	return compact(s)
}

// collapseLongLatin 把拉丁写法里的长音冗余削平：连续相同元音去重、
// ou/uu→o、ei→e、连续相同辅音去重。使 "Sailor Moon"（→sailormon）
// 与「セーラームーン」（→seeraamoon→seramon）落到同一形态。
func collapseLongLatin(s string) string {
	if len(s) < 3 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if isVowel(r) {
			// 相同元音重复（ー展开产生）折叠为单个
			if i+1 < len(runes) && runes[i+1] == r {
				continue
			}
			// 长音习惯写法 ou/uu/ei 折叠掉前一个
			if i+1 < len(runes) && isVowel(runes[i+1]) && diphthongCollapses(r, runes[i+1]) {
				continue
			}
			b.WriteRune(r)
			continue
		}
		// 连续相同辅音折叠（促音展开、Attacking 之类英文名）
		if r != 'n' && r != 'm' && i+1 < len(runes) && runes[i+1] == r {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isVowel(r rune) bool {
	switch r {
	case 'a', 'i', 'u', 'e', 'o':
		return true
	default:
		return false
	}
}

// diphthongCollapses 报告两字母连写是否视作长音、应折叠掉前一个。
func diphthongCollapses(a, b rune) bool {
	return (a == 'o' && b == 'u') || (a == 'u' && b == 'u') || (a == 'e' && b == 'i')
}

// cjkVariants 把繁体/日文新字体汉字折叠为简体，使 TMDB 中文名与文件名中文写法对齐。
// 仅收录高频异体；未收录的汉字按原样参与 bigram 比较。
var cjkVariants = map[rune]rune{
	'藍': '蓝', '灣': '湾', '邊': '边', '龍': '龙', '狼': '狼',
	'書': '书', '電': '电', '話': '话', '語': '语', '靈': '灵', '愛': '爱',
	'歸': '归', '開': '开', '門': '门', '風': '风', '雲': '云', '夢': '梦',
	'島': '岛', '戰': '战', '鬥': '斗', '惡': '恶', '羅': '罗', '聖': '圣',
	'剣': '剑', '検': '检', '発': '发', '経': '经', '過': '过', '違': '违',
	'沢': '泽', '曽': '曾', '聡': '聪', '樹': '树', '義': '义', '応': '应',
	'栄': '荣', '収': '收', '録': '录', '涼': '凉', '暦': '历', '歴': '历',
	'捜': '搜', '涙': '泪', '滝': '泷', '鉄': '铁', '偵': '侦', '盗': '盗',
}

func foldVariants(s string) string {
	return strings.Map(func(r rune) rune {
		if v, ok := cjkVariants[r]; ok {
			return v
		}
		return r
	}, s)
}
