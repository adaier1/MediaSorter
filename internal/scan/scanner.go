// Package scan 实现视频文件扫描：递归遍历存储后端，识别视频扩展名，
// 并维护「解析结果索引」用于跨目录重名检测。
package scan

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/store"
)

// VideoFile 扫描到的一个视频文件及其解析结果。
type VideoFile struct {
	StorageID string       `json:"storage_id"`
	Path      string       `json:"path"`
	Name      string       `json:"name"`
	Size      int64        `json:"size"`
	ModTime   time.Time    `json:"mod_time"`
	Info      ai.MediaInfo `json:"info"`
}

// Key 返回用于重名判定的键：规范化标题 + 季/集（电影用标题+年份）。
func (v VideoFile) Key() string {
	t := strings.ToLower(strings.TrimSpace(v.Info.Title))
	if t == "" {
		t = strings.ToLower(strings.TrimSuffix(v.Name, lastExt(v.Name)))
	}
	if v.Info.Type == "episode" {
		return t + "|S" + itoa(v.Info.Season) + "E" + itoa(v.Info.Episode)
	}
	if v.Info.Year > 0 {
		return t + "|Y" + itoa(v.Info.Year)
	}
	return t
}

func lastExt(name string) string {
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return name[i:]
	}
	return ""
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		b[pos] = '-'
	}
	return string(b[pos:])
}

// Index 维护 key -> []VideoFile 的索引，用于重名检测。
type Index struct {
	mu    sync.RWMutex
	byKey map[string][]VideoFile
}

func NewIndex() *Index {
	return &Index{byKey: map[string][]VideoFile{}}
}

// Add 添加一个文件到索引。
func (idx *Index) Add(v VideoFile) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.byKey[v.Key()] = append(idx.byKey[v.Key()], v)
}

// Groups 返回所有出现次数 > 1 的分组（重名组）。
func (idx *Index) Groups() map[string][]VideoFile {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	out := map[string][]VideoFile{}
	for k, vs := range idx.byKey {
		if len(vs) > 1 {
			out[k] = vs
		}
	}
	return out
}

// All 返回全部文件。
func (idx *Index) All() []VideoFile {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	var out []VideoFile
	for _, vs := range idx.byKey {
		out = append(out, vs...)
	}
	return out
}

// Reset 清空索引。
func (idx *Index) Reset() {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.byKey = map[string][]VideoFile{}
}

// Skip 记录一条被片名校验（如 TMDB 检索）跳过的文件。
type Skip struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
	// 以下为预览「重试」所需上下文：未通过校验的文件也要能在预览中展示并修改片名。
	Source string `json:"source,omitempty"` // "storageID:存储内路径"
	Title  string `json:"title,omitempty"`  // 查询 TMDB 时使用的片名
	Type   string `json:"type,omitempty"`   // movie / episode / unknown
	Year   int    `json:"year,omitempty"`
	Engine string `json:"engine,omitempty"` // onnx / regex
}

// Scanner 扫描器。
type Scanner struct {
	Index *Index
	// TitleResolver 在 AI/规则解析出片名后进一步校验并规范化片名。
	// 返回 false 表示未通过校验（例如 TMDB 搜不到），该文件不会进入整理索引。
	TitleResolver func(ctx context.Context, info *ai.MediaInfo) (bool, string)
	// DirTitleLevels 文件名缺少可用片名（空/乱码/纯序号）时，
	// 从文件所在目录向上读取目录名的最大层数；0 表示关闭。
	DirTitleLevels int
	// TitleOverrides 手动修改的片名：key 为 "storageID:存储内路径"，value 为手动片名。
	// 在自动解析与目录名补片名之后、TMDB 校验之前应用，作为后续校验与命名的首选片名。
	TitleOverrides map[string]string

	// Excluded 从本次整理中排除（预览中删除）的文件：key 为 "storageID:存储内路径"。
	// 命中的文件在扫描阶段直接跳过，不进入整理索引，也不会被移动或重命名；源文件保留在存储中。
	Excluded map[string]bool

	mu               sync.Mutex
	Skipped          []Skip
	dirTitleResolved int
	dirTitleSample   string
}

func NewScanner() *Scanner {
	return &Scanner{Index: NewIndex()}
}

// Reset 清空索引、跳过记录与目录名补片名统计。
func (s *Scanner) Reset() {
	s.Index.Reset()
	s.mu.Lock()
	s.Skipped = nil
	s.dirTitleResolved = 0
	s.dirTitleSample = ""
	s.TitleOverrides = nil
	s.Excluded = nil
	s.mu.Unlock()
}

// DirTitleSnapshot 返回本次扫描通过上级目录名补全片名的文件数与示例。
func (s *Scanner) DirTitleSnapshot() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirTitleResolved, s.dirTitleSample
}

func (s *Scanner) addDirTitleResolved(name string, level int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirTitleResolved++
	if s.dirTitleSample == "" {
		s.dirTitleSample = fmt.Sprintf("%s（向上第 %d 层目录）", name, level)
	}
}

// SkippedSnapshot 返回本次扫描被跳过的文件副本。
func (s *Scanner) SkippedSnapshot() []Skip {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Skip, len(s.Skipped))
	copy(out, s.Skipped)
	return out
}

func (s *Scanner) addSkip(name, source, reason string, info ai.MediaInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Skipped = append(s.Skipped, Skip{
		Name: name, Reason: reason, Source: source,
		Title: info.Title, Type: info.Type, Year: info.Year, Engine: info.Engine,
	})
}

// ScanStorage 扫描一个存储后端中的所有视频文件。
// onProgress 可选，用于上报进度。
func (s *Scanner) ScanStorage(ctx context.Context, b store.Backend, root string, onProgress func(done, total int, cur store.Entry)) error {
	// 先收集所有视频文件路径（两遍：先列目录树太慢，直接 Walk）
	var files []store.Entry
	err := b.Walk(ctx, root, func(e store.Entry) error {
		if store.IsVideoExt(e.Name) {
			files = append(files, e)
		}
		return nil
	})
	if err != nil {
		return err
	}
	total := len(files)
	for i, f := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// 预览中删除的文件：从本次整理排除（非破坏性，源文件保留在存储中）。
		if len(s.Excluded) > 0 && s.Excluded[b.ID()+":"+f.Path] {
			continue
		}
		info := ai.Parse(f.Name)
		// 文件名没有片名、乱码或只有序号时，从文件所在目录向上最多读取 DirTitleLevels 层目录名补全。
		// 放在 TMDB 校验之前，使后续中文名替换、TMDB ID 与重名判定都使用补全后的片名。
		if s.DirTitleLevels > 0 && ai.NeedsTitleFromDir(info, f.Name) {
			dirs := ai.ParentDirNames(f.Path, s.DirTitleLevels)
			if merged, level, ok := ai.ResolveTitleFromDirs(info, dirs, s.DirTitleLevels); ok {
				info = merged
				s.addDirTitleResolved(f.Name, level)
			}
		}
		// 手动修改的片名优先级最高：覆盖自动识别/目录补全得到的片名，并在 TMDB 校验中优先使用。
		if len(s.TitleOverrides) > 0 {
			if custom := strings.TrimSpace(s.TitleOverrides[b.ID()+":"+f.Path]); custom != "" {
				if info.OriginalTitle == "" {
					info.OriginalTitle = info.Title
				}
				info.Title = custom
				info.ManualTitle = true
			}
		}
		if s.TitleResolver != nil {
			ok, reason := s.TitleResolver(ctx, &info)
			if !ok {
				s.addSkip(f.Name, b.ID()+":"+f.Path, reason, info)
				continue
			}
		}
		vf := VideoFile{
			StorageID: b.ID(),
			Path:      f.Path,
			Name:      f.Name,
			Size:      f.Size,
			ModTime:   f.ModTime,
			Info:      info,
		}
		s.Index.Add(vf)
		if onProgress != nil {
			onProgress(i+1, total, f)
		}
	}
	return nil
}
