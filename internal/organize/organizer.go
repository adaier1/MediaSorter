// Package organize 实现整理引擎：按规则匹配视频文件、计算目标路径、
// 处理重名（转移/跳过/覆盖），并记录操作日志。
package organize

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/scan"
	"github.com/mediasorter/mediasorter/internal/store"
)

// Action 一次整理动作的结果。
type Action struct {
	ID       string       `json:"id"`
	Time     time.Time    `json:"time"`
	Category string       `json:"category,omitempty"` // organize / system
	Status   string       `json:"status"`             // 整理: moved / skipped-duplicate / skipped-error / dry-run；系统: info / warning / error
	Kind     string       `json:"kind,omitempty"`     // move / rename：动作类型（用于统计「移 / 改」）
	Source   string       `json:"source"`             // storageID:path
	Target   string       `json:"target"`
	Reason   string       `json:"reason,omitempty"`
	RuleID   string       `json:"rule_id,omitempty"`
	Info     ai.MediaInfo `json:"info"`
}

const (
	maxLogEntries = 500
	logFileName   = "logs.jsonl"
	// ReasonRenameNoop 是原地重命名时文件名已符合规范（无需变更）的固定说明，
	// 扫描缓存据此把该文件视为本轮整理已完成。
	ReasonRenameNoop = "原地重命名：名称已符合规范，无需变更"
)

// Engine 整理引擎。
type Engine struct {
	mgr     *store.Manager
	cfgFunc func() config.Config
	mu      sync.Mutex
	logs    []Action
	maxLog  int
}

func NewEngine(mgr *store.Manager, cfgFunc func() config.Config) *Engine {
	e := &Engine{mgr: mgr, cfgFunc: cfgFunc, maxLog: maxLogEntries}
	e.loadLogs()
	return e
}

// Logs 返回日志（最新在前），最多保留最近 500 条。
func (e *Engine) Logs() []Action {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Action, len(e.logs))
	copy(out, e.logs)
	// 反转
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// AddSystemLog 追加一条系统日志（level: info / warning / error），超过 500 条时删除最旧记录。
func (e *Engine) AddSystemLog(level, message string) {
	if level == "" {
		level = "info"
	}
	e.record(Action{
		ID:       newID(),
		Time:     time.Now(),
		Category: "system",
		Status:   level,
		Reason:   message,
	})
}

func (e *Engine) record(a Action) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if a.Category == "" {
		a.Category = "organize"
	}
	e.logs = append(e.logs, a)
	trimmed := false
	if len(e.logs) > e.maxLog {
		e.logs = e.logs[len(e.logs)-e.maxLog:]
		trimmed = true
	}
	if trimmed {
		// 超出上限：用最近 500 条重写日志文件，旧记录从内存与磁盘一并删除。
		_ = e.writeLogsLocked(e.logs)
	} else {
		_ = e.appendLogLocked(a)
	}
}

func (e *Engine) logFilePath() string {
	if e.cfgFunc == nil {
		return ""
	}
	dataDir := strings.TrimSpace(e.cfgFunc().DataDir)
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, logFileName)
}

func (e *Engine) loadLogs() {
	path := e.logFilePath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var entries []Action
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var a Action
		if err := json.Unmarshal([]byte(line), &a); err != nil {
			continue
		}
		if a.Category == "" {
			a.Category = "organize"
		}
		entries = append(entries, a)
	}
	if len(entries) > e.maxLog {
		entries = entries[len(entries)-e.maxLog:]
		_ = osWriteLogs(path, entries)
	}
	e.logs = entries
}

func (e *Engine) appendLogLocked(a Action) error {
	path := e.logFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	line, err := json.Marshal(a)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

func (e *Engine) writeLogsLocked(entries []Action) error {
	path := e.logFilePath()
	if path == "" {
		return nil
	}
	return osWriteLogs(path, entries)
}

func osWriteLogs(path string, entries []Action) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b strings.Builder
	for _, a := range entries {
		line, err := json.Marshal(a)
		if err != nil {
			continue
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Run 对扫描索引执行整理：
// 1. 对每个文件匹配第一条启用规则；
// 2. 计算目标路径（模板渲染 + 重名检测）；
// 3. 按 duplicate_action 处理重名；
// 4. 执行移动或记录。
func (e *Engine) Run(ctx context.Context, idx *scan.Index, dryRunGlobal bool) ([]Action, error) {
	return e.RunRules(ctx, idx, dryRunGlobal, e.cfgFunc().Rules)
}

// RunRules 与 Run 相同，但只应用给定的规则列表（用于单独执行某条规则）。
func (e *Engine) RunRules(ctx context.Context, idx *scan.Index, dryRunGlobal bool, rules []config.Rule) ([]Action, error) {
	return e.runRules(ctx, idx, dryRunGlobal, rules, true)
}

// PreviewRules 计算规则的执行计划，但完全只读：不写操作日志、不创建目录、不移动文件。
func (e *Engine) PreviewRules(ctx context.Context, idx *scan.Index, rules []config.Rule) ([]Action, error) {
	return e.runRules(ctx, idx, true, rules, false)
}

func (e *Engine) runRules(ctx context.Context, idx *scan.Index, dryRunGlobal bool, rules []config.Rule, recordLogs bool) ([]Action, error) {
	cfg := e.cfgFunc()
	cfg.Rules = rules
	var actions []Action

	groups := idx.Groups()
	// 记录已处理的源（storageID:path），避免重复移动
	handled := map[string]bool{}

	// 第一遍：处理重名组。每组按修改时间倒序，最新的视为「正本」保留在原位，
	// 其余重复文件按规则转移到 duplicate 目标。
	for key, files := range groups {
		sorted := make([]scan.VideoFile, len(files))
		copy(sorted, files)
		sort.SliceStable(sorted, func(i, j int) bool {
			return sorted[i].ModTime.After(sorted[j].ModTime)
		})
		for _, dup := range sorted[1:] {
			// 扫描缓存命中的已完成文件仅作为重名检测的参照（keeper），不再重复处理。
			if dup.KeeperOnly {
				continue
			}
			// 只处理命中当前规则集合的文件；单规则预览/执行时避免把其他规则的重名项算进来。
			if matchRule(cfg.Rules, dup) == nil {
				continue
			}
			act, err := e.handleDuplicate(ctx, cfg, key, sorted[0], dup, dryRunGlobal)
			if err != nil {
				actions = append(actions, Action{
					ID: newID(), Time: time.Now(), Status: "skipped-error",
					Source: dup.StorageID + ":" + dup.Path,
					Reason: err.Error(),
					Info:   dup.Info,
				})
				continue
			}
			if act != nil {
				handled[act.Source] = true
				actions = append(actions, *act)
			}
		}
	}

	// 第二遍：按规则归档其余文件（未被重名处理移动过的）
	for _, vf := range idx.All() {
		if ctx.Err() != nil {
			return actions, ctx.Err()
		}
		if handled[vf.StorageID+":"+vf.Path] {
			continue
		}
		// 扫描缓存命中（未变化且上次已完成）的文件只参与第一遍重名参照，不重复执行归档。
		if vf.KeeperOnly {
			continue
		}
		rule := matchRule(cfg.Rules, vf)
		if rule == nil {
			continue
		}
		act, err := e.organizeOne(ctx, cfg, rule, vf, dryRunGlobal)
		if err != nil {
			actions = append(actions, Action{
				ID: newID(), Time: time.Now(), Status: "skipped-error",
				Source: vf.StorageID + ":" + vf.Path,
				Reason: err.Error(), RuleID: rule.ID, Info: vf.Info,
			})
			continue
		}
		if act != nil {
			actions = append(actions, *act)
		}
	}

	if recordLogs {
		for _, a := range actions {
			e.record(a)
		}
	}
	return actions, nil
}

func matchRule(rules []config.Rule, vf scan.VideoFile) *config.Rule {
	for i := range rules {
		r := rules[i]
		if !r.Enabled {
			continue
		}
		if r.TitlePattern != "" {
			title := strings.ToLower(vf.Info.Title)
			pat := strings.ToLower(r.TitlePattern)
			if !strings.Contains(title, pat) {
				continue
			}
		}
		if r.YearMin > 0 && vf.Info.Year > 0 && vf.Info.Year < r.YearMin {
			continue
		}
		if r.YearMax > 0 && vf.Info.Year > 0 && vf.Info.Year > r.YearMax {
			continue
		}
		if r.MinResolution != "" && resRank(vf.Info.Resolution) < resRank(r.MinResolution) {
			continue
		}
		// 源目录过滤：限制规则只作用于指定存储/目录下的文件
		if !sourceDirMatch(r.SourceDir, vf) {
			continue
		}
		// 扩展名过滤：只整理选定格式的文件
		if !extensionMatch(r.Extensions, vf.Name) {
			continue
		}
		// 类型筛选：仅当规则显式指定 media_type 时按 AI 识别结果过滤，
		// 留空表示自动识别（电影/剧集均可命中，由识别结果决定命名与分流）。
		if !mediaTypeMatch(r.MediaType, vf.Info) {
			continue
		}
		return &r
	}
	return nil
}

// mediaTypeMatch 判断规则的类型筛选是否与 AI 识别出的文件类型一致。
// 不再根据规则 ID/名称里的 movie/episode 字样硬性猜测类型。
func mediaTypeMatch(want string, info ai.MediaInfo) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" || want == "auto" || want == "all" {
		return true
	}
	fileType := strings.ToLower(strings.TrimSpace(info.Type))
	switch want {
	case "movie", "电影":
		return fileType == "movie"
	case "episode", "tv", "剧集":
		return fileType == "episode"
	}
	return true
}

// mediaTypeVars 返回识别类型对应的模板变量值：type（英文）与 media_type（中文）。
func mediaTypeVars(info ai.MediaInfo) (string, string) {
	switch strings.ToLower(strings.TrimSpace(info.Type)) {
	case "movie":
		return "movie", "电影"
	case "episode":
		return "episode", "剧集"
	default:
		return "unknown", "其他"
	}
}

// sourceDirMatch 判断文件是否位于规则的源目录下。
// sourceDir 支持 "storageID:路径" 或纯路径；纯路径只比较路径前缀，不限定存储。
// 源目录为空表示不限制。
func sourceDirMatch(sourceDir string, vf scan.VideoFile) bool {
	sourceDir = strings.TrimSpace(sourceDir)
	if sourceDir == "" {
		return true
	}
	sid, dir, found := splitStoragePrefix(sourceDir)
	if !found {
		sid, dir = "", sourceDir
	}
	if sid != "" && sid != vf.StorageID {
		return false
	}
	// 存储内路径统一去掉前导斜杠比较（LocalBackend.rel 返回不带前导斜杠的相对路径）
	dir = strings.Trim(store.CleanPath(dir), "/")
	if dir == "" {
		return true
	}
	p := strings.Trim(store.CleanPath(vf.Path), "/")
	return strings.HasPrefix(p, dir+"/") || p == dir
}

// extensionMatch 判断文件名扩展名是否在允许列表中（大小写不敏感）。
// 列表为空表示不限制。列表项可带或不带前导点。
func extensionMatch(exts []string, name string) bool {
	if len(exts) == 0 {
		return true
	}
	ext := strings.ToLower(path.Ext(name))
	for _, e := range exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if ext == e {
			return true
		}
	}
	return false
}

func resRank(res string) int {
	switch strings.ToLower(res) {
	case "4320p":
		return 5
	case "2160p":
		return 4
	case "1080p":
		return 3
	case "720p":
		return 2
	case "576p", "480p":
		return 1
	default:
		return 0
	}
}

// handleDuplicate 处理一个重名文件：按 keeper 命中规则的 duplicate 配置转移。
func (e *Engine) handleDuplicate(ctx context.Context, cfg config.Config, key string, keeper, dup scan.VideoFile, dryRunGlobal bool) (*Action, error) {
	rule := matchRule(cfg.Rules, keeper)
	if rule == nil {
		// 没有命中规则时，用 keeper 的规则兜底；都没有则用默认 duplicates 目标。
		rule = matchRule(cfg.Rules, dup)
	}
	if rule == nil {
		rule = &config.Rule{ID: "duplicates"}
	}
	action := "move"
	destTpl := ""
	if rule != nil {
		if rule.DuplicateAction != "" {
			action = rule.DuplicateAction
		}
		destTpl = rule.DuplicateTo
	}
	if destTpl == "" {
		// 默认转移到 data_dir/duplicates（不写 local: 前缀，避免在无 local 存储的环境报错；
		// renderTarget 对纯路径默认使用 local 存储，且会在 local 缺失时回退到可用存储）
		destTpl = "{{data_dir}}/duplicates"
	}
	switch action {
	case "skip":
		return &Action{
			ID: newID(), Time: time.Now(), Status: "skipped-duplicate",
			Source: dup.StorageID + ":" + dup.Path,
			Reason: "重名，按规则跳过: " + key,
			Info:   dup.Info,
		}, nil
	case "overwrite":
		// 覆盖：把 dup 移动到 keeper 位置（替换）
		return e.moveFile(ctx, cfg, dup, keeper.StorageID, keeper.Path, rule, dryRunGlobal)
	default: // move
		target, err := e.renderTarget(destTpl, dup.Info, dup.Name, cfg)
		if err != nil {
			return nil, err
		}
		dstBackend, ok := e.mgr.Get(target.StorageID)
		if !ok {
			return nil, fmt.Errorf("目标存储不存在: %s", target.StorageID)
		}
		// 目标是已存在目录，或模板含结构化目录标记 → 放入目录
		isExistingDir := false
		if isDir, err := dstBackend.IsDir(ctx, target.Path); err == nil && isDir {
			isExistingDir = true
		}
		if isExistingDir || looksLikeDir(target.Path) {
			if !isExistingDir && !dryRunGlobal {
				if err := dstBackend.MkdirAll(ctx, target.Path); err != nil {
					return nil, err
				}
			}
			return e.moveIntoDir(ctx, cfg, dstBackend, target.StorageID, target.Path, dup, rule, dryRunGlobal)
		}
		// 目标是文件路径：模板未带扩展名时补上源文件扩展名
		filePath := target.Path
		if ext := videoExtOf(dup.Name); ext != "" && !strings.EqualFold(path.Ext(filePath), ext) {
			filePath += ext
		}
		// 避免与正本同路径
		if target.StorageID == keeper.StorageID && filePath == keeper.Path {
			filePath = e.uniquePath(ctx, target.StorageID, filePath)
		}
		return e.moveFile(ctx, cfg, dup, target.StorageID, filePath, rule, dryRunGlobal)
	}
}

// uniquePathInDir 在目录内为文件名追加序号避免冲突。
func (e *Engine) uniquePathInDir(ctx context.Context, storageID, p string) string {
	dir := path.Dir(p)
	ext := path.Ext(p)
	base := strings.TrimSuffix(path.Base(p), ext)
	b, ok := e.mgr.Get(storageID)
	if !ok {
		return p
	}
	for i := 2; i < 1000; i++ {
		cand := path.Join(dir, fmt.Sprintf("%s_dup%d%s", base, i, ext))
		exists, err := b.Exists(ctx, cand)
		if err != nil || !exists {
			return cand
		}
	}
	return p
}

// uniquePath 在文件名后追加序号避免与已有路径冲突。
// 通过引擎的管理器尽力检查目标是否存在。
func (e *Engine) uniquePath(ctx context.Context, storageID, p string) string {
	ext := path.Ext(p)
	base := strings.TrimSuffix(p, ext)
	b, ok := e.mgr.Get(storageID)
	if !ok {
		return p
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s_dup%d%s", base, i, ext)
		exists, err := b.Exists(ctx, cand)
		if err != nil || !exists {
			return cand
		}
	}
	return p
}

// renameInPlace 在源文件所在目录内重命名文件，不改变其位置。
// 目标文件名由 standardName 生成（如 "标题 (年份).mkv" / "标题 - S01E02.mkv"）。
func (e *Engine) renameInPlace(ctx context.Context, cfg config.Config, rule *config.Rule, vf scan.VideoFile, dryRunGlobal bool) (*Action, error) {
	newName := nameFromFileTemplate(vf, nameTemplateFor(rule, vf.Info.Type))
	if newName == "" {
		newName = vf.Name
	}
	srcDir := path.Dir(store.CleanPath(vf.Path))
	dstPath := store.Join(srcDir, newName)
	// 名称未变化：无需操作
	if store.CleanPath(vf.Path) == dstPath {
		return &Action{
			ID: newID(), Time: time.Now(), Status: "skipped-error", Kind: "rename",
			Source: vf.StorageID + ":" + vf.Path,
			Reason: ReasonRenameNoop,
			RuleID: rule.ID, Info: vf.Info,
		}, nil
	}
	// 目标已存在：在目录内生成唯一名，避免覆盖
	b, ok := e.mgr.Get(vf.StorageID)
	if ok {
		exists, err := b.Exists(ctx, dstPath)
		if err == nil && exists {
			dstPath = e.uniquePathInDir(ctx, vf.StorageID, dstPath)
		}
	}
	return e.moveFile(ctx, cfg, vf, vf.StorageID, dstPath, rule, dryRunGlobal)
}

// organizeOne 按规则把文件移动到目标位置。
func (e *Engine) organizeOne(ctx context.Context, cfg config.Config, rule *config.Rule, vf scan.VideoFile, dryRunGlobal bool) (*Action, error) {
	// 原地重命名：不移动文件，只在源文件所在目录内用规范化名称重命名
	if rule.Action == "rename_in_place" {
		return e.renameInPlace(ctx, cfg, rule, vf, dryRunGlobal)
	}
	target, err := e.renderTarget(rule.MoveTo, vf.Info, vf.Name, cfg)
	if err != nil {
		return nil, err
	}
	// 目录模板：按媒体类型选用电影/剧集专用模板，在目标目录下自动创建子文件夹层级。
	// 拼接后统一走下方逻辑：已存在同名文件夹则复用，不存在则创建。
	if tpl := dirTemplateFor(rule, vf.Info.Type, cfg.TMDB.Effective()); tpl != "" {
		sub, err := renderDirTemplate(vf, tpl)
		if err != nil {
			return nil, err
		}
		target.Path = path.Join(target.Path, sub)
	}
	dstBackend, ok := e.mgr.Get(target.StorageID)
	if !ok {
		return nil, fmt.Errorf("目标存储不存在: %s", target.StorageID)
	}
	// 目标是已存在目录 → 把文件放进该目录（用规范化的目标文件名）
	if isDir, err := dstBackend.IsDir(ctx, target.Path); err == nil && isDir {
		return e.moveIntoDir(ctx, cfg, dstBackend, target.StorageID, target.Path, vf, rule, dryRunGlobal)
	}
	// 目标不存在且模板含结构化目录标记（季/年/分辨率等）→ 视为目录，创建后放入
	if looksLikeDir(target.Path) {
		if !dryRunGlobal {
			if err := dstBackend.MkdirAll(ctx, target.Path); err != nil {
				return nil, err
			}
		}
		return e.moveIntoDir(ctx, cfg, dstBackend, target.StorageID, target.Path, vf, rule, dryRunGlobal)
	}
	// 目标是文件路径：模板未带扩展名时补上源文件扩展名
	filePath := target.Path
	if ext := videoExtOf(vf.Name); ext != "" && !strings.EqualFold(path.Ext(filePath), ext) {
		filePath += ext
	}
	exists, err := dstBackend.Exists(ctx, filePath)
	if err != nil {
		return nil, err
	}
	if exists {
		// 目标已存在：视为重名，把当前文件转移走（dup=当前文件，keeper=目标占位）
		placeholder := scan.VideoFile{StorageID: target.StorageID, Path: filePath, Info: vf.Info}
		return e.handleDuplicate(ctx, cfg, vf.Key(), placeholder, vf, dryRunGlobal)
	}
	return e.moveFile(ctx, cfg, vf, target.StorageID, filePath, rule, dryRunGlobal)
}

// moveIntoDir 把文件放入指定目录，文件名用规范化名称，冲突时追加序号。
// 注意：这里不再回调 handleDuplicate（避免与 handleDuplicate 的 move 分支形成无限递归），
// 目标重名时直接在目录内生成唯一文件名（_dup2、_dup3 ...）。
func (e *Engine) moveIntoDir(ctx context.Context, cfg config.Config, dstBackend store.Backend, storageID, dir string, vf scan.VideoFile, rule *config.Rule, dryRunGlobal bool) (*Action, error) {
	finalName := nameFromFileTemplate(vf, nameTemplateFor(rule, vf.Info.Type))
	if finalName == "" {
		finalName = vf.Name
	}
	destPath := path.Join(dir, finalName)
	exists, err := dstBackend.Exists(ctx, destPath)
	if err != nil {
		return nil, err
	}
	if exists {
		// 目标重名：在目录内追加序号，保证唯一
		destPath = e.uniquePathInDir(ctx, storageID, destPath)
	}
	return e.moveFile(ctx, cfg, vf, storageID, destPath, rule, dryRunGlobal)
}

// looksLikeDir 判断渲染后的目标路径是否应视为目录。
// 只有末段带视频扩展名时才视为明确的文件路径；其余（无扩展名、含模板变量、
// 纯目录名、年份等）一律视为目录，文件名由 name_template / standardName 生成。
// 这样即使用户填的目标目录不存在，也不会把末段（如 /2）误当成文件名（2.mp4），
// 从而保证 AI 识别出的 {{title}}{{season}}{{episode}} 等命名模板始终生效。
func looksLikeDir(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return ext == "" || !isVideoExt(ext)
}

func isVideoExt(ext string) bool {
	switch ext {
	case ".mkv", ".mp4", ".avi", ".ts", ".m2ts", ".mov", ".wmv", ".flv", ".webm", ".m4v", ".mpg", ".mpeg", ".rm", ".rmvb", ".strm", ".iso", ".vob", ".f4v", ".asf", ".ogv", ".3gp", ".3g2":
		return true
	}
	return false
}

// videoExtOf 返回文件名中真实可靠的媒体扩展名（保留原大小写）。
// path.Ext 只看最后一个点，会把站点域名尾巴（如 [66影视www.66Ys.Co] 的 ".Co]"）
// 误当成扩展名；此处只认 isVideoExt 白名单，非媒体尾巴返回空串。
// 与 TinyMediaParser formatter v1.1 的 get_extension 规则保持一致。
func videoExtOf(name string) string {
	ext := path.Ext(name)
	if isVideoExt(strings.ToLower(ext)) {
		return ext
	}
	return ""
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func parseIntSafe(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}

// standardName 生成规范化的目标文件名（含扩展名）。
// 电影：Title (Year).ext；剧集：Title - SxxExx - EpisodeTitle.ext。
func standardName(vf scan.VideoFile) string {
	info := vf.Info
	ext := videoExtOf(vf.Name)
	if ext == "" {
		ext = ".mkv"
	}
	title := sanitize(info.Title)
	if title == "" || title == "未知影片" {
		return ""
	}
	if info.Type == "episode" && (info.Season > 0 || info.Episode > 0) {
		name := fmt.Sprintf("%s - S%02dE%02d", title, info.Season, info.Episode)
		if info.EpisodeTitle != "" {
			name += " - " + sanitize(info.EpisodeTitle)
		}
		return name + ext
	}
	if info.Year > 0 {
		return fmt.Sprintf("%s (%d)%s", title, info.Year, ext)
	}
	return title + ext
}

// templateVars 构造文件名模板与目录模板共用的变量表。
// season/episode 统一为两位数字（如 01 / 87），与 Season 01 等媒体库目录命名惯例一致。
func templateVars(vf scan.VideoFile) map[string]any {
	info := vf.Info
	ext := videoExtOf(vf.Name)
	if ext == "" {
		ext = ".mkv"
	}
	season := ""
	episode := ""
	if info.Season > 0 {
		season = fmt.Sprintf("%02d", info.Season)
	}
	if info.Episode > 0 {
		episode = fmt.Sprintf("%02d", info.Episode)
	}
	typeEn, typeZh := mediaTypeVars(info)
	// 未知年份用空串表示，避免 {{year}} 被渲染成 "0" 或生成名为 0 的目录层。
	var year any = ""
	if info.Year > 0 {
		year = info.Year
	}
	return map[string]any{
		"title":      sanitize(info.Title),
		"year":       year,
		"season":     season,
		"episode":    episode,
		"resolution": info.Resolution,
		"group":      info.ReleaseGroup,
		"ext":        strings.TrimPrefix(ext, "."),
		"name":       strings.TrimSuffix(vf.Name, ext),
		"tmdb_id":    tmdbIDVar(info.TMDBID),
		"type":       typeEn,
		"media_type": typeZh,
	}
}

// tmdbIDVar 返回模板中使用的 TMDB ID 字符串；未启用 TMDB 或未命中时为空，
// 避免把 0 或原始占位符写进目录/文件名。
func tmdbIDVar(id int) string {
	if id <= 0 {
		return ""
	}
	return strconv.Itoa(id)
}

// dirTemplateFor 按媒体类型选择目录模板：电影/剧集专用模板优先，未设置时回退通用 dir_template（兼容旧配置）；
// 仍为空时使用内置默认模板，保证留空也有统一的默认目录结构。
// tmdbOn=false 时默认模板不带 {{{tmdb_id}}} 段，避免未启用 TMDB 时目录残留空标识。
func dirTemplateFor(rule *config.Rule, mediaType string, tmdbOn bool) string {
	if rule != nil {
		switch mediaType {
		case "movie":
			if rule.DirTemplateMovie != "" {
				return rule.DirTemplateMovie
			}
		case "episode":
			if rule.DirTemplateEpisode != "" {
				return rule.DirTemplateEpisode
			}
		}
		if rule.DirTemplate != "" {
			return rule.DirTemplate
		}
	}
	switch mediaType {
	case "movie":
		if tmdbOn {
			return config.DefaultDirTemplateMovie
		}
		return config.DefaultDirTemplateMovieNoTMDB
	case "episode":
		if tmdbOn {
			return config.DefaultDirTemplateEpisode
		}
		return config.DefaultDirTemplateEpisodeNoTMDB
	}
	return ""
}

// nameTemplateFor 按媒体类型选择文件名模板：电影/剧集专用模板优先，未设置时回退通用 name_template（兼容旧配置）；
// 仍为空时使用内置默认模板，保证留空也有统一的默认命名。
func nameTemplateFor(rule *config.Rule, mediaType string) string {
	if rule != nil {
		switch mediaType {
		case "movie":
			if rule.NameTemplateMovie != "" {
				return rule.NameTemplateMovie
			}
		case "episode":
			if rule.NameTemplateEpisode != "" {
				return rule.NameTemplateEpisode
			}
		}
		if rule.NameTemplate != "" {
			return rule.NameTemplate
		}
	}
	switch mediaType {
	case "movie":
		return config.DefaultNameTemplateMovie
	case "episode":
		return config.DefaultNameTemplateEpisode
	}
	return ""
}

// renderDirTemplate 渲染目录模板：在目标目录下自动创建的子文件夹层级。
// - 只有显式写 / 才会分层（如 {{title}}/Season {{season}}）；相邻变量拼在同一层（{{title}}{{year}} → 片名年份），不会自动拆目录；
// - 单独的 {{season}} 层渲染为 "Season 02"（媒体库习惯命名）；若该层已写 "Season {{season}}" 则不重复加前缀；
// - 变量为空（如电影没有季/集）时跳过纯季/集层，但同层仍包含其他内容（如片名）时保留该层。
func renderDirTemplate(vf scan.VideoFile, tpl string) (string, error) {
	tpl = strings.TrimSpace(tpl)
	if tpl == "" {
		return "", nil
	}
	vars := templateVars(vf)
	seasonEmpty := fmt.Sprint(vars["season"]) == ""
	episodeEmpty := fmt.Sprint(vars["episode"]) == ""
	var levels []string
	for _, seg := range strings.Split(tpl, "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if seg == "{{season}}" {
			if seasonEmpty {
				continue
			}
			levels = append(levels, "Season "+fmt.Sprint(vars["season"]))
			continue
		}
		rendered, err := renderTemplate(seg, vars)
		if err != nil {
			continue
		}
		rendered = strings.TrimSpace(rendered)
		if rendered == "" {
			continue
		}
		// 季/集为空时：像 "Season {{season}}" 这类纯季集层渲染后只剩固定词，跳过该层。
		if seasonEmpty && strings.Contains(seg, "{{season}}") && isSeasonEpisodePlaceholder(rendered) {
			continue
		}
		if episodeEmpty && strings.Contains(seg, "{{episode}}") && isSeasonEpisodePlaceholder(rendered) {
			continue
		}
		levels = append(levels, rendered)
	}
	if len(levels) == 0 {
		return "", fmt.Errorf("目录模板渲染结果为空")
	}
	return sanitizePath(strings.Join(levels, "/")), nil
}

// isSeasonEpisodePlaceholder 判断渲染结果是否只剩季/集层固定词（Season / Episode / S / E）。
func isSeasonEpisodePlaceholder(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "season", "episode", "s", "e", "se", "ep", "-", "_":
		return true
	}
	return false
}

// nameFromFileTemplate 按用户自定义模板生成文件名（含扩展名）。
// 模板为空或渲染失败时回退到 standardName。扩展名缺失时自动补上源文件扩展名。
func nameFromFileTemplate(vf scan.VideoFile, tpl string) string {
	tpl = strings.TrimSpace(tpl)
	if tpl == "" {
		return standardName(vf)
	}
	ext := videoExtOf(vf.Name)
	if ext == "" {
		ext = ".mkv"
	}
	// 相邻的 {{season}}{{episode}} 自动规范为 SxxExx（如 {{title}}{{season}}{{episode}} → 沧元图S01E87）
	// 已手写 S/E 前缀（如 S{{season}}E{{episode}}）的模板不受影响。
	tpl = strings.ReplaceAll(tpl, "{{season}}{{episode}}", "S{{season}}E{{episode}}")
	vars := templateVars(vf)
	rendered, err := renderTemplate(tpl, vars)
	if err != nil {
		return standardName(vf)
	}
	rendered = strings.TrimSpace(rendered)
	if rendered == "" {
		return standardName(vf)
	}
	// 文件名模板不支持目录层级：模板或变量中出现的 / 与 \ 一律忽略，避免意外生成子目录。
	rendered = strings.NewReplacer("/", "", "\\", "").Replace(rendered)
	if rendered == "" {
		return standardName(vf)
	}
	// 模板未带视频扩展名时补上（片名含点号时 path.Ext 会返回末段，不能只看是否为空）
	if e := strings.ToLower(path.Ext(rendered)); !isVideoExt(e) {
		rendered += ext
	}
	return sanitizePath(rendered)
}

type targetRef struct {
	StorageID string
	Path      string
}

// renderTarget 渲染 "storageID:模板路径" 或纯模板路径形式。
// 纯路径默认落到 local 存储；相对路径拼接 data_dir，绝对路径直接使用。
// 模板变量：{{title}} {{year}} {{season}} {{episode}} {{resolution}} {{ext}} {{name}} {{data_dir}} {{type}} {{media_type}} {{tmdb_id}}
func (e *Engine) renderTarget(tpl string, info ai.MediaInfo, origName string, cfg config.Config) (targetRef, error) {
	tpl = strings.TrimSpace(tpl)
	if tpl == "" {
		return targetRef{}, fmt.Errorf("目标路径为空")
	}
	sid, rest, found := splitStoragePrefix(tpl)
	if !found {
		// 纯路径：默认 local 存储；若 local 不存在则回退到第一个可用存储
		sid = e.defaultStorageID()
		rest = tpl
	}
	typeEn, typeZh := mediaTypeVars(info)
	season := ""
	if info.Season > 0 {
		season = fmt.Sprintf("%02d", info.Season)
	}
	episode := ""
	if info.Episode > 0 {
		episode = fmt.Sprintf("%02d", info.Episode)
	}
	// 未知年份留空，模板里不会出现 "0" 年。
	var year any = ""
	if info.Year > 0 {
		year = info.Year
	}
	vars := map[string]any{
		"title":      sanitize(info.Title),
		"year":       year,
		"season":     season,
		"episode":    episode,
		"resolution": info.Resolution,
		"group":      info.ReleaseGroup,
		"ext":        videoExtOf(origName),
		"name":       strings.TrimSuffix(origName, videoExtOf(origName)),
		"tmdb_id":    tmdbIDVar(info.TMDBID),
		"data_dir":   cfg.DataDir,
		"type":       typeEn,
		"media_type": typeZh,
	}
	rendered, err := renderTemplate(rest, vars)
	if err != nil {
		return targetRef{}, err
	}
	rendered = filepath.ToSlash(rendered)
	if found {
		// 带 "storageID:" 前缀时，路径为存储内相对路径（与 source_dir 语义一致），
		// 去掉前导斜杠，避免 LocalBackend.abs 把它当作容器根绝对路径。
		rendered = strings.TrimPrefix(rendered, "/")
	} else if !isAbsPath(rendered) {
		// 纯相对路径拼接 data_dir；绝对路径（含 Windows 盘符）直接使用
		rendered = path.Join(cfg.DataDir, rendered)
	}
	// 注意：这里不补扩展名。目标是目录还是文件由调用方通过 IsDir 判断，
	// 目录场景用 standardName 生成规范文件名，文件场景由调用方决定是否补扩展名。
	return targetRef{StorageID: sid, Path: store.CleanPath(rendered)}, nil
}

// defaultStorageID 返回默认归档存储 ID：优先 local，缺失时回退到第一个可用存储。
func (e *Engine) defaultStorageID() string {
	if _, ok := e.mgr.Get("local"); ok {
		return "local"
	}
	for id := range e.mgr.All() {
		return id
	}
	return "local"
}

// splitStoragePrefix 解析 "storageID:路径" 前缀。
// 仅当冒号前是合法存储 ID（字母/数字/下划线/中划线，且非 Windows 盘符）时才视为前缀。
func splitStoragePrefix(tpl string) (sid, rest string, found bool) {
	idx := strings.IndexByte(tpl, ':')
	if idx <= 0 {
		return "", tpl, false
	}
	candidate := tpl[:idx]
	// Windows 盘符（单字母 + 冒号）不是存储前缀
	if len(candidate) == 1 && isLetter(candidate[0]) {
		return "", tpl, false
	}
	// 存储 ID 合法性：字母数字下划线中划线
	for _, r := range candidate {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return "", tpl, false
		}
	}
	return candidate, tpl[idx+1:], true
}

func isLetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// isAbsPath 判断是否为绝对路径（Unix / 或 Windows 盘符 X:\ 或 X:/）。
func isAbsPath(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	if len(p) >= 2 && isLetter(p[0]) && p[1] == ':' {
		return true
	}
	return false
}

func renderTemplate(tpl string, vars map[string]any) (string, error) {
	// 用 expr 做简单变量替换：{{key}} -> vars[key]
	out := tpl
	for k, v := range vars {
		var val string
		switch tv := v.(type) {
		case string:
			val = tv
		case int:
			val = fmt.Sprintf("%d", tv)
		default:
			val = fmt.Sprintf("%v", tv)
		}
		// 可选段 {{{key}}}：有值渲染为 {值}，为空整段删除，不残留 {}。
		if val != "" {
			out = strings.ReplaceAll(out, "{{{"+k+"}}}", "{"+val+"}")
		}
		out = strings.ReplaceAll(out, "{{{"+k+"}}}", "")
		placeholder := "{{" + k + "}}"
		out = strings.ReplaceAll(out, placeholder, val)
	}
	// 清理多余空格与非法字符
	out = strings.Join(strings.Fields(out), " ")
	out = sanitizePath(out)
	if out == "" {
		return "", fmt.Errorf("模板渲染结果为空")
	}
	return out, nil
}

func sanitize(s string) string {
	if s == "" {
		return "未知影片"
	}
	return strings.Join(strings.Fields(s), " ")
}

// illegalChars 替换文件名段中的非法字符（不含路径分隔符 / 与 \，
// 以免破坏绝对路径；Windows 盘符冒号在 renderTarget 中已单独处理）。
var illegalChars = strings.NewReplacer(
	"<", "＜", ">", "＞", "\"", "＂", "|", "｜", "?", "？", "*", "＊",
)

func sanitizePath(p string) string {
	// 分段清理每段（按 / 与 \ 分割，清理后统一用 / 连接）
	p = strings.ReplaceAll(p, "\\", "/")
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = strings.TrimRight(illegalChars.Replace(s), ". ")
	}
	return strings.Join(segs, "/")
}

// moveFile 执行实际移动。支持同后端内 rename 与跨后端复制+删除。
func (e *Engine) moveFile(ctx context.Context, cfg config.Config, vf scan.VideoFile, dstSID, dstPath string, rule *config.Rule, dryRunGlobal bool) (*Action, error) {
	srcBackend, ok := e.mgr.Get(vf.StorageID)
	if !ok {
		return nil, fmt.Errorf("源存储不存在: %s", vf.StorageID)
	}
	dstBackend, ok := e.mgr.Get(dstSID)
	if !ok {
		return nil, fmt.Errorf("目标存储不存在: %s", dstSID)
	}
	dry := dryRunGlobal || (rule != nil && rule.DryRun)
	kind := "move"
	if rule != nil && rule.Action == "rename_in_place" {
		kind = "rename"
	}
	if dry {
		return &Action{
			ID: newID(), Time: time.Now(), Status: "dry-run", Kind: kind,
			Source: vf.StorageID + ":" + vf.Path,
			Target: dstSID + ":" + dstPath,
			Reason: "dry-run 模式，未实际移动",
			RuleID: ruleID(rule), Info: vf.Info,
		}, nil
	}

	// 大小限制
	if cfg.MaxMoveMB > 0 && vf.Size > cfg.MaxMoveMB<<20 {
		return &Action{
			ID: newID(), Time: time.Now(), Status: "skipped-error", Kind: kind,
			Source: vf.StorageID + ":" + vf.Path,
			Reason: fmt.Sprintf("文件 %dMB 超过限制 %dMB", vf.Size>>20, cfg.MaxMoveMB),
			RuleID: ruleID(rule), Info: vf.Info,
		}, nil
	}

	if vf.StorageID == dstSID {
		// 同后端：优先 rename；若源与目标不在同一文件系统（如不同挂载点）
		// 或源只读导致 rename 失败，则回退为复制+删除。
		if err := dstBackend.MkdirAll(ctx, parentDir(dstPath)); err != nil {
			return nil, err
		}
		if err := srcBackend.Rename(ctx, vf.Path, dstPath); err != nil {
			if cerr := e.copyAndRemove(ctx, srcBackend, dstBackend, vf.Path, dstPath); cerr != nil {
				return nil, fmt.Errorf("rename 失败(%v) 且复制回退也失败(%v)", err, cerr)
			}
		}
	} else {
		// 跨后端：复制后删除源
		if err := e.copyAndRemove(ctx, srcBackend, dstBackend, vf.Path, dstPath); err != nil {
			return nil, err
		}
	}
	return &Action{
		ID: newID(), Time: time.Now(), Status: "moved", Kind: kind,
		Source: vf.StorageID + ":" + vf.Path,
		Target: dstSID + ":" + dstPath,
		RuleID: ruleID(rule), Info: vf.Info,
	}, nil
}

// copyAndRemove 复制源文件到目标并删除源（跨后端 / 跨文件系统 / 只读源移动）。
func (e *Engine) copyAndRemove(ctx context.Context, srcBackend, dstBackend store.Backend, srcPath, dstPath string) error {
	rc, size, err := srcBackend.Read(ctx, srcPath)
	if err != nil {
		return err
	}
	if err := dstBackend.MkdirAll(ctx, parentDir(dstPath)); err != nil {
		_ = rc.Close()
		return err
	}
	if err := dstBackend.Write(ctx, dstPath, rc, size); err != nil {
		_ = rc.Close()
		return err
	}
	_ = rc.Close()
	if err := srcBackend.Remove(ctx, srcPath); err != nil {
		return fmt.Errorf("目标写入成功但源删除失败: %w", err)
	}
	return nil
}

func ruleID(r *config.Rule) string {
	if r == nil {
		return ""
	}
	return r.ID
}

func parentDir(p string) string {
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return ""
}

var idCounter struct {
	mu sync.Mutex
	n  uint64
}

func newID() string {
	idCounter.mu.Lock()
	defer idCounter.mu.Unlock()
	idCounter.n++
	return fmt.Sprintf("a%d", idCounter.n)
}
