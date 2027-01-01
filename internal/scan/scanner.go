// Package scan 实现视频文件扫描：递归遍历存储后端，识别视频扩展名，
// 并维护「解析结果索引」用于跨目录重名检测。
package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/cache/fp"
	parsecache "github.com/mediasorter/mediasorter/internal/cache/parse"
	scancache "github.com/mediasorter/mediasorter/internal/cache/scan"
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
	// KeeperOnly 为 true 时表示该文件来自扫描缓存（未变化且上次已完成整理）：
	// 仅参与重名检测作为参照，不再重复执行归档/重命名。
	KeeperOnly bool `json:"-"`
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

// pendingScanFile 是本次扫描中进入处理流程的文件，整理完成后由 FinalizeCache 回写状态。
type pendingScanFile struct {
	run      *scancache.Run
	source   string
	path     string
	status   string // pending / failed（completed 由整理结果回写）
	infoJSON string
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

	// ScanCache / ParseCache 为可选的持久化缓存服务；为 nil 时完整回退原有流程。
	// 规则预览不设置缓存服务，保证只读。
	ScanCache  *scancache.Service
	ParseCache *parsecache.Service

	cacheOrgFP      string
	cacheForceRepro bool
	cacheRuns       []*scancache.Run
	cachePending    map[string]*pendingScanFile

	mu               sync.Mutex
	Skipped          []Skip
	dirTitleResolved int
	dirTitleSample   string
}

func NewScanner() *Scanner {
	return &Scanner{Index: NewIndex()}
}

// Reset 清空索引、跳过记录与目录名补片名统计，并解除缓存服务（由调用方重新配置）。
func (s *Scanner) Reset() {
	s.Index.Reset()
	s.mu.Lock()
	s.Skipped = nil
	s.dirTitleResolved = 0
	s.dirTitleSample = ""
	s.TitleOverrides = nil
	s.Excluded = nil
	s.mu.Unlock()
	s.ScanCache = nil
	s.ParseCache = nil
	s.ClearCacheState()
}

// SetCacheContext 设置本次扫描的整理上下文指纹与是否强制重新处理（如人工片名修正）。
func (s *Scanner) SetCacheContext(organizeFingerprint string, forceReprocess bool) {
	s.cacheOrgFP = organizeFingerprint
	s.cacheForceRepro = forceReprocess
}

// ClearCacheState 清空本次扫描的批次与待回写文件（不关闭缓存数据库）。
func (s *Scanner) ClearCacheState() {
	s.cacheRuns = nil
	s.cachePending = nil
	s.cacheOrgFP = ""
	s.cacheForceRepro = false
}

// ClearCache 解除缓存服务并清空批次状态（扫描结束时调用）。
func (s *Scanner) ClearCache() {
	s.ScanCache = nil
	s.ParseCache = nil
	s.ClearCacheState()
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
//
// 缓存模式流程：创建 scan_runs 批次 → 遍历目录 → Classify 指纹判定 → 仅对新增/变化/待重试文件
// 执行解析与整理前置流程 → 整理完成后由 Server 调用 FinalizeCache 回写每个文件的结果并确认缺失。
// 任何缓存故障都只会降级为完整扫描，不会影响原有识别与整理逻辑。
func (s *Scanner) ScanStorage(ctx context.Context, b store.Backend, root string, onProgress func(done, total int, cur store.Entry)) error {
	// 先收集所有视频文件路径（两遍：先列目录树太慢，直接 Walk）
	var files []store.Entry
	walkErr := b.Walk(ctx, root, func(e store.Entry) error {
		if store.IsVideoExt(e.Name) {
			files = append(files, e)
		}
		return nil
	})

	if s.ScanCache == nil {
		if walkErr != nil {
			return walkErr
		}
		return s.processFiles(ctx, b, files, nil, nil, onProgress)
	}

	run, err := s.ScanCache.BeginRun(ctx, b.ID(), root, s.cacheOrgFP, s.cacheForceRepro)
	if err != nil {
		log.Printf("[ScanCache] 创建扫描批次失败，降级为完整扫描: %v", err)
		if walkErr != nil {
			return walkErr
		}
		return s.processFiles(ctx, b, files, nil, nil, onProgress)
	}
	if walkErr != nil {
		// 遍历失败/超时/取消：批次记为 failed 或 cancelled，未扫描到的历史记录保持原状态（绝不标记 missing）。
		cancelled := ctx.Err() != nil || errors.Is(walkErr, context.Canceled) || errors.Is(walkErr, context.DeadlineExceeded)
		if ferr := s.ScanCache.FinishRun(context.Background(), run, nil, false, cancelled, walkErr.Error()); ferr != nil {
			log.Printf("[ScanCache] 记录失败批次出错 scan_id=%s: %v", run.ID, ferr)
		}
		return walkErr
	}

	run.Scope = inferCacheScope(root, files)
	metas := make([]scancache.FileMeta, len(files))
	for i, f := range files {
		metas[i] = scancache.FileMeta{
			Path:    f.Path,
			Name:    f.Name,
			Size:    f.Size,
			ModTime: unixNanoOrZero(f.ModTime),
			ETag:    f.ETag,
		}
	}
	verdicts, err := s.ScanCache.Classify(ctx, run, metas)
	if err != nil {
		log.Printf("[ScanCache] 增量判定失败，降级为完整扫描: %v", err)
		if ferr := s.ScanCache.FinishRun(context.Background(), run, nil, false, false, "增量判定失败，已降级完整扫描: "+err.Error()); ferr != nil {
			log.Printf("[ScanCache] 记录降级批次出错 scan_id=%s: %v", run.ID, ferr)
		}
		return s.processFiles(ctx, b, files, nil, nil, onProgress)
	}
	s.cacheRuns = append(s.cacheRuns, run)
	if s.cachePending == nil {
		s.cachePending = map[string]*pendingScanFile{}
	}
	return s.processFiles(ctx, b, files, verdicts, run, onProgress)
}

// processFiles 对每个文件执行解析前置处理并加入整理索引。
// run == nil 时不做缓存读写（缓存关闭/降级/旧流程）；verdicts 提供每个文件的增量判定。
func (s *Scanner) processFiles(ctx context.Context, b store.Backend, files []store.Entry, verdicts []scancache.Verdict, run *scancache.Run, onProgress func(done, total int, cur store.Entry)) error {
	total := len(files)
	for i, f := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		source := b.ID() + ":" + f.Path
		if run != nil && i < len(verdicts) {
			verdict := verdicts[i]
			// 预览中删除的文件：从本次整理排除（非破坏性，源文件保留在存储中）。
			if len(s.Excluded) > 0 && s.Excluded[source] {
				s.recordPending(run, source, f.Path, "pending", "")
				continue
			}
			if verdict.Skip {
				// 未变化且上次已完成整理：不重复解析/推理，仅作为重名检测参照。
				var info ai.MediaInfo
				if verdict.OrganizeInfo != "" && json.Unmarshal([]byte(verdict.OrganizeInfo), &info) == nil {
					s.Index.Add(VideoFile{
						StorageID: b.ID(), Path: f.Path, Name: f.Name, Size: f.Size, ModTime: f.ModTime,
						Info: info, KeeperOnly: true,
					})
				}
				if onProgress != nil {
					onProgress(i+1, total, f)
				}
				continue
			}
			if err := s.ScanCache.MarkProcessing(ctx, run, f.Path); err != nil {
				log.Printf("[ScanCache] 更新 processing 状态失败 path=%s: %v（继续处理）", f.Path, err)
			}
		} else if len(s.Excluded) > 0 && s.Excluded[source] {
			// 无缓存时同样尊重预览排除。
			continue
		}

		info := s.parseWithCache(ctx, f)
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
		// 人工修正只作用于本次整理结果，不写回 AI 解析缓存，不覆盖原始 AI 结果。
		if len(s.TitleOverrides) > 0 {
			if custom := strings.TrimSpace(s.TitleOverrides[source]); custom != "" {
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
				s.addSkip(f.Name, source, reason, info)
				if run != nil {
					infoJSON, _ := json.Marshal(info)
					s.recordPending(run, source, f.Path, "failed", string(infoJSON))
				}
				if onProgress != nil {
					onProgress(i+1, total, f)
				}
				continue
			}
		}
		if run != nil {
			infoJSON, _ := json.Marshal(info)
			s.recordPending(run, source, f.Path, "pending", string(infoJSON))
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

// parseWithCache 在启用解析缓存时通过 singleflight 复用结构化解析结果；
// 缓存键包含解析器版本、引擎、模型指纹、标准化文件名、目录上下文指纹与解析配置指纹。
// 缓存不可用时直接回退 ai.Parse。
func (s *Scanner) parseWithCache(ctx context.Context, f store.Entry) ai.MediaInfo {
	engine := ai.ActiveEngine()
	if s.ParseCache == nil {
		return ai.Parse(f.Name)
	}
	fallbackEnabled := s.DirTitleLevels > 0
	levels := s.DirTitleLevels
	req := parsecache.NewRequest(
		engine, f.Name,
		fp.ContextFingerprint(f.Path, fallbackEnabled, levels),
		fp.ParseConfigFingerprint(fallbackEnabled, levels),
	)
	return s.ParseCache.GetOrCompute(ctx, req, func() ai.MediaInfo {
		return ai.ParseWithEngine(engine, f.Name)
	})
}

func (s *Scanner) recordPending(run *scancache.Run, source, filePath, status, infoJSON string) {
	if run == nil || s.cachePending == nil {
		return
	}
	s.cachePending[source] = &pendingScanFile{
		run: run, source: source, path: filePath, status: status, infoJSON: infoJSON,
	}
}

// FinalizeCache 由整理流程在 RunRules 结束后调用：
//   - outcomes 的 key 为 "storageID:存储内路径"，value 为 completed / failed / pending；
//   - 未出现在 outcomes 中的本次处理文件保持 pending（例如未命中任何规则、演练模式、被预览排除）；
//   - complete/cancelled/errMsg 描述本轮整体执行结果，只有完整成功（complete && !cancelled && errMsg == ""）
//     才能把本次未发现的历史记录标记为 missing。
func (s *Scanner) FinalizeCache(outcomes map[string]string, complete, cancelled bool, errMsg string) {
	if s.ScanCache == nil || len(s.cacheRuns) == 0 {
		s.cacheRuns = nil
		s.cachePending = nil
		return
	}
	for _, run := range s.cacheRuns {
		var outs []scancache.Outcome
		for _, pf := range s.cachePending {
			if pf.run != run {
				continue
			}
			st := pf.status
			if o := outcomes[pf.source]; o != "" {
				st = o
			}
			outs = append(outs, scancache.Outcome{Path: pf.path, Status: st, InfoJSON: pf.infoJSON})
		}
		if err := s.ScanCache.FinishRun(context.Background(), run, outs, complete, cancelled, errMsg); err != nil {
			log.Printf("[ScanCache] 完成批次失败 scan_id=%s: %v", run.ID, err)
		}
	}
	s.cacheRuns = nil
	s.cachePending = nil
}

func unixNanoOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

// inferCacheScope 推断本次遍历对应的“存储内路径前缀”（用于缺失确认只作用于本批次扫描范围）。
//   - 遍历结果全部带有 root/ 前缀（WebDAV/SMB 或本地相对根目录）→ scope=root；
//   - 遍历结果是后端根相对路径（本地绝对根目录）→ scope 为空（整个存储）；
//   - 空目录：绝对根目录视为整个存储，相对根目录视为该子目录。
func inferCacheScope(root string, files []store.Entry) string {
	rc := fp.NormalizePath(root)
	if rc == "" {
		return ""
	}
	if len(files) > 0 {
		pref := rc + "/"
		prefixed := 0
		for _, f := range files {
			if strings.HasPrefix(fp.NormalizePath(f.Path), pref) {
				prefixed++
			}
		}
		if prefixed == len(files) {
			return rc
		}
		return ""
	}
	if isAbsRoot(root) {
		return ""
	}
	return rc
}

func isAbsRoot(root string) bool {
	root = strings.ReplaceAll(strings.TrimSpace(root), "\\", "/")
	if strings.HasPrefix(root, "/") {
		return true
	}
	if len(root) >= 2 && root[1] == ':' {
		c := root[0]
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '/'
	}
	return false
}
