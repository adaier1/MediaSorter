// Package config 管理应用配置（存储、AI、扫描规则、定时任务）。
// 配置持久化为 JSON 文件，支持热加载。
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// StorageType 存储后端类型。
type StorageType string

const (
	StorageLocal  StorageType = "local"
	StorageWebDAV StorageType = "webdav"
	StorageSMB    StorageType = "smb"
)

// Storage 一个存储后端配置（可用作扫描源或转移目标）。
type Storage struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Type    StorageType `json:"type"`
	Enabled bool        `json:"enabled"`
	// local
	Path string `json:"path,omitempty"`
	// webdav
	URL      string `json:"url,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"` // 敏感：API 返回时脱敏
	Token    string `json:"token,omitempty"`    // WebDAV Bearer 令牌（OpenList API 令牌），敏感：API 返回时脱敏；非空时优先于账号密码
	// smb
	Host     string `json:"host,omitempty"`
	Share    string `json:"share,omitempty"`
	SubDir   string `json:"sub_dir,omitempty"`
	Domain   string `json:"domain,omitempty"`
	User     string `json:"user,omitempty"`
	Pass     string `json:"pass,omitempty"` // 敏感
	Insecure bool   `json:"insecure_tls,omitempty"`
}

// MaskedPassword 返回脱敏后的密码字段。
func (s *Storage) MaskedPassword() string {
	if s.Password != "" {
		return "******"
	}
	if s.Pass != "" {
		return "******"
	}
	return ""
}

// Rule 一条整理规则：命中条件 + 目标路径模板。
type Rule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// 匹配条件（全部满足才命中；空条件视为通配）
	TitlePattern  string `json:"title_pattern"` // 标题子串/正则（简单包含匹配）
	YearMin       int    `json:"year_min"`
	YearMax       int    `json:"year_max"`
	MinResolution string `json:"min_resolution"` // 如 1080p
	MediaType     string `json:"media_type"`     // 媒体类型筛选：""=自动识别(不限) / movie / episode
	// 源目录与文件过滤（新增）
	SourceDir  string   `json:"source_dir"` // 源文件所在目录（storageID:路径 或纯路径）；为空表示不限
	Extensions []string `json:"extensions"` // 参与整理的文件扩展名（如 .mp4 .mkv）；为空表示全部
	// 动作
	Action              string `json:"action"`                          // move / rename_in_place：移动 / 原地重命名
	MoveTo              string `json:"move_to"`                         // 目标存储 ID + 相对路径模板，支持 {{title}} {{year}} {{season}} {{episode}} {{resolution}} {{ext}} {{type}} {{media_type}} {{tmdb_id}}
	DirTemplate         string `json:"dir_template,omitempty"`          // 通用目录模板（兼容旧配置；电影/剧集专用模板未设置时回退到此）
	DirTemplateMovie    string `json:"dir_template_movie,omitempty"`    // 电影专用目录模板：在目标目录下自动创建子文件夹层级（如 {{title}} ({{year}})），留空则直接放入目标目录
	DirTemplateEpisode  string `json:"dir_template_episode,omitempty"`  // 剧集专用目录模板：在目标目录下自动创建子文件夹层级（如 {{title}}/Season {{season}}），留空则直接放入目标目录
	NameTemplate        string `json:"name_template"`                   // 通用文件名模板（兼容旧配置；电影/剧集专用模板未设置时回退到此），为空时用默认规范化命名
	NameTemplateMovie   string `json:"name_template_movie,omitempty"`   // 电影专用文件名模板（如 "{{title}} ({{year}})"），留空时回退通用模板/默认命名
	NameTemplateEpisode string `json:"name_template_episode,omitempty"` // 剧集专用文件名模板（如 "{{title}} - S{{season}}E{{episode}}"），留空时回退通用模板/默认命名
	DryRun              bool   `json:"dry_run"`                         // 只报告不移动
	RenameMode          string `json:"rename_mode"`                     // none / standard：是否按模板重命名
	// 重名处理
	DuplicateAction string `json:"duplicate_action"` // skip / move / overwrite
	DuplicateTo     string `json:"duplicate_to"`     // 重名文件转移目标（存储ID:相对路径模板）
}

// 模板默认值：规则未设置或模板留空时自动回退使用。
const (
	DefaultDirTemplateMovie         = "{{title}}({{year}}){{{tmdb_id}}}"
	DefaultDirTemplateEpisode       = "{{title}}({{year}}){{{tmdb_id}}}/season {{season}}"
	DefaultDirTemplateMovieNoTMDB   = "{{title}}({{year}})"
	DefaultDirTemplateEpisodeNoTMDB = "{{title}}({{year}})/season {{season}}"
	DefaultNameTemplateMovie        = "{{title}}({{year}})"
	DefaultNameTemplateEpisode      = "{{title}}.S{{season}}E{{episode}}"
)

const (
	ScheduleTriggerDaily    = "daily"    // 每天定时触发
	ScheduleTriggerInterval = "interval" // 每隔 N 分钟触发
	ScheduleTriggerCron     = "cron"     // 旧版自定义 Cron（仅兼容历史配置）
)

// Schedule 一条定时任务：一条定时任务只绑定一条整理规则。
type Schedule struct {
	ID              string `json:"id"`
	Name            string `json:"name,omitempty"`             // 自定义任务名称（留空显示关联规则名）
	RuleID          string `json:"rule_id"`                    // 关联的整理规则 ID
	Enabled         bool   `json:"enabled"`                    // 是否启用
	TriggerType     string `json:"trigger_type"`               // daily / interval / cron（兼容旧配置）
	DailyTime       string `json:"daily_time,omitempty"`       // daily 模式：每天执行时间 HH:MM
	IntervalMinutes int    `json:"interval_minutes,omitempty"` // interval 模式：间隔分钟数
	Cron            string `json:"cron,omitempty"`             // daily 派生 cron；旧版 cron 任务保留原始表达式
	LastRun         string `json:"last_run,omitempty"`
}

// LegacySchedule 旧版全局定时任务配置，仅用于加载旧配置时迁移。
type LegacySchedule struct {
	Enabled bool   `json:"enabled"`
	Cron    string `json:"cron"`
	ScanAll bool   `json:"scan_all_enabled_storages,omitempty"`
	LastRun string `json:"last_run,omitempty"`
	NextRun string `json:"next_run,omitempty"`
}

// AIConfig AI 识别配置。
type AIConfig struct {
	Enabled      bool   `json:"enabled"`
	ModelPath    string `json:"model_path"` // 容器内路径，如 /models/anime_filename_parser.onnx
	VocabPath    string `json:"vocab_path"` // 可选 vocab.json
	Threads      int    `json:"threads"`    // CPU 推理线程数，0=自动
	AutoDownload bool   `json:"auto_download"`
}

// TMDBConfig TMDB 检索与片名中文化配置。
// 启用校验后，提取片名会先在 TMDB 搜索：搜不到则跳过该文件，搜到才继续整理；
// ReplaceTitle 独立控制命中后是否把识别片名替换为 TMDB 译名。
type TMDBConfig struct {
	Enabled      bool   `json:"enabled"`       // 是否启用 TMDB 片名校验（未命中跳过，命中记录 TMDB ID）
	ReplaceTitle bool   `json:"replace_title"` // 命中后是否用 TMDB 译名替换识别出的片名
	APIKey       string `json:"api_key"`       // 敏感：TMDB v3 API Key 或 v4 Read Access Token，API 返回时脱敏
	Language     string `json:"language"`      // 优先中文标题语言，默认 zh-CN
}

// Effective 返回 TMDB 校验是否实际生效：启用且已填写 API Key。
func (t *TMDBConfig) Effective() bool {
	return t.Enabled && strings.TrimSpace(t.APIKey) != ""
}

// MaskedAPIKey 返回脱敏后的 API Key。
func (t *TMDBConfig) MaskedAPIKey() string {
	if t.APIKey != "" {
		return "******"
	}
	return ""
}

// AuthConfig Web 登录账号配置。密码仅以 bcrypt 哈希保存；哈希为空表示仍使用默认密码 admin123。
type AuthConfig struct {
	Username     string `json:"username,omitempty"`
	PasswordHash string `json:"password_hash,omitempty"`
}

// TitleFallbackConfig 文件名缺少可用片名时，从上级文件夹名补全片名的规则。
type TitleFallbackConfig struct {
	Enabled   *bool `json:"enabled,omitempty"`    // nil 表示默认启用；显式 false 关闭
	MaxLevels int   `json:"max_levels,omitempty"` // 向上读取目录层数，默认 3，最多 3
}

// IsEnabled 返回是否启用目录名补片名（旧配置未填写时默认启用）。
func (c TitleFallbackConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// Levels 返回实际向上读取的目录层数（0=默认 3，上限 3）。
func (c TitleFallbackConfig) Levels() int {
	if c.MaxLevels <= 0 {
		return 3
	}
	if c.MaxLevels > 3 {
		return 3
	}
	return c.MaxLevels
}

// Public 返回面向 API 的规范化表示。
func (c TitleFallbackConfig) Public() map[string]any {
	return map[string]any{
		"enabled":    c.IsEnabled(),
		"max_levels": c.Levels(),
	}
}

// MarshalJSON 输出规范化字段，保证缺省配置落盘后仍可直观编辑。
func (c TitleFallbackConfig) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.Public())
}

// Config 顶层配置（可安全按值复制，锁由 ConfigStore 持有）。
type Config struct {
	Listen         string              `json:"listen"`
	Storages       []Storage           `json:"storages"`
	Rules          []Rule              `json:"rules"`
	Schedules      []Schedule          `json:"schedules"`
	LegacySchedule *LegacySchedule     `json:"schedule,omitempty"` // 只读兼容旧配置，保存前会迁移并清空
	AI             AIConfig            `json:"ai"`
	TMDB           TMDBConfig          `json:"tmdb"`
	Auth           AuthConfig          `json:"auth,omitempty"`
	TitleFallback  TitleFallbackConfig `json:"title_fallback,omitempty"` // 无片名/乱码/纯序号时从上级目录补片名
	DataDir        string              `json:"data_dir"`
	MaxMoveMB      int64               `json:"max_move_mb"` // 单文件超过该大小则跳过（0=不限制）
}

// ConfigStore 持有配置与其互斥锁，提供并发安全的读写。
type ConfigStore struct {
	mu   sync.RWMutex
	cfg  Config
	path string
}

var defaultCron = "0 3 * * *" // 每天凌晨 3 点

// Default 返回带合理默认值的配置。
func Default() *Config {
	return &Config{
		Listen: ":8090",
		AI: AIConfig{
			Enabled:   true,
			ModelPath: "/models/anime_filename_parser.onnx",
			Threads:   0,
		},
		TMDB: TMDBConfig{
			Enabled:      false,
			ReplaceTitle: true, // 旧配置文件缺少该字段时保留原有中文名替换行为
			Language:     "zh-CN",
		},
		Auth: AuthConfig{
			Username: "admin",
		},
		Schedules: []Schedule{},
		DataDir:   "/data",
		Rules: []Rule{
			{
				ID: "default-episode", Name: "剧集默认归档", Enabled: true,
				TitlePattern: "", YearMin: 0, YearMax: 0, MinResolution: "",
				MediaType:       "episode",
				MoveTo:          "{{data_dir}}/library/tv/{{title}}/Season {{season}}",
				DuplicateAction: "move",
				DuplicateTo:     "{{data_dir}}/duplicates",
				RenameMode:      "standard",
			},
			{
				ID: "default-movie", Name: "电影默认归档", Enabled: true,
				TitlePattern: "", YearMin: 0, YearMax: 0, MinResolution: "",
				MediaType:       "movie",
				MoveTo:          "{{data_dir}}/library/movies/{{title}} ({{year}})",
				DuplicateAction: "move",
				DuplicateTo:     "{{data_dir}}/duplicates",
				RenameMode:      "standard",
			},
		},
	}
}

// Load 从文件加载配置；文件不存在时返回默认配置并落盘。
func Load(path string) (*ConfigStore, error) {
	cfg := *Default()
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			if err := json.Unmarshal(data, &cfg); err != nil {
				return nil, fmt.Errorf("解析配置文件失败: %w", err)
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		} else {
			if err := saveFile(path, &cfg); err != nil {
				return nil, err
			}
		}
	}
	normalizeConfig(&cfg)
	return &ConfigStore{cfg: cfg, path: path}, nil
}

// normalizeConfig 规范化定时任务并迁移旧版全局 schedule 配置。
// 旧版开启的全局任务按规则拆成「一条任务绑定一条规则」；旧版关闭时不生成任务。
func normalizeConfig(cfg *Config) {
	if strings.TrimSpace(cfg.TMDB.Language) == "" {
		cfg.TMDB.Language = "zh-CN"
	}
	if strings.TrimSpace(cfg.Auth.Username) == "" {
		cfg.Auth.Username = "admin"
	}
	if cfg.Schedules == nil {
		cfg.Schedules = []Schedule{}
	}
	if cfg.LegacySchedule != nil {
		legacy := cfg.LegacySchedule
		if len(cfg.Schedules) == 0 && legacy.Enabled {
			cronExpr := strings.TrimSpace(legacy.Cron)
			if cronExpr == "" {
				cronExpr = defaultCron
			}
			for _, rule := range cfg.Rules {
				cfg.Schedules = append(cfg.Schedules, Schedule{
					ID:      "legacy-" + rule.ID,
					RuleID:  rule.ID,
					Enabled: true,
					Cron:    cronExpr,
				})
			}
		}
		cfg.LegacySchedule = nil
	}

	validRules := make(map[string]bool, len(cfg.Rules))
	for _, rule := range cfg.Rules {
		validRules[rule.ID] = true
	}
	seen := make(map[string]bool, len(cfg.Schedules))
	out := make([]Schedule, 0, len(cfg.Schedules))
	for _, sched := range cfg.Schedules {
		sched.RuleID = strings.TrimSpace(sched.RuleID)
		// 规则已被删除的孤儿定时任务不再保留，保证每条任务都对应一条有效规则。
		if !validRules[sched.RuleID] {
			continue
		}
		// 兼容上一版只保存 cron 的任务：能识别的自动迁移为「每天」或「间隔」，
		// 其他自定义 cron 保留为兼容类型。
		if err := NormalizeScheduleTrigger(&sched); err != nil {
			sched.TriggerType = ScheduleTriggerDaily
			sched.DailyTime = "03:00"
			sched.IntervalMinutes = 0
			sched.Cron = defaultCron
		}
		if sched.ID == "" || seen[sched.ID] {
			for n := time.Now().UnixNano(); ; n++ {
				cand := fmt.Sprintf("sch-%d", n)
				if !seen[cand] {
					sched.ID = cand
					break
				}
			}
		}
		seen[sched.ID] = true
		out = append(out, sched)
	}
	cfg.Schedules = out
}

// EnsureAutoLocalMedia 在容器内默认媒体挂载目录存在时，自动注册一个本地媒体存储。
// 已存在指向同一目录的本地存储（无论名称/ID）时不会重复添加，避免和现有规则引用的存储冲突。
func EnsureAutoLocalMedia(cfg *Config, mediaDir string) bool {
	mediaDir = strings.TrimSpace(mediaDir)
	if mediaDir == "" {
		return false
	}
	info, err := os.Stat(mediaDir)
	if err != nil || !info.IsDir() {
		return false
	}
	clean := filepath.Clean(mediaDir)
	for _, st := range cfg.Storages {
		if st.Type == StorageLocal && filepath.Clean(strings.TrimSpace(st.Path)) == clean {
			return false
		}
	}
	id := "local-media"
	exists := func(candidate string) bool {
		for _, st := range cfg.Storages {
			if st.ID == candidate {
				return true
			}
		}
		return false
	}
	for n := 2; exists(id); n++ {
		id = fmt.Sprintf("local-media-%d", n)
	}
	cfg.Storages = append(cfg.Storages, Storage{
		ID:      id,
		Name:    "本地媒体",
		Type:    StorageLocal,
		Enabled: true,
		Path:    clean,
	})
	return true
}

// NormalizeScheduleTrigger 规范化定时任务的触发方式与时间字段，并派生 daily 模式的 cron 表达式。
// 兼容旧版只提交 cron 的调用：可识别的每日/间隔 cron 会转换成新的结构化字段。
func NormalizeScheduleTrigger(s *Schedule) error {
	s.TriggerType = strings.ToLower(strings.TrimSpace(s.TriggerType))
	s.Cron = strings.TrimSpace(s.Cron)
	s.DailyTime = strings.TrimSpace(s.DailyTime)

	if s.TriggerType == "" {
		switch {
		case s.DailyTime != "":
			s.TriggerType = ScheduleTriggerDaily
		case s.IntervalMinutes > 0:
			s.TriggerType = ScheduleTriggerInterval
		case s.Cron != "":
			trigger, daily, minutes := inferScheduleFromCron(s.Cron)
			s.TriggerType = trigger
			if trigger == ScheduleTriggerDaily {
				s.DailyTime = daily
			}
			if trigger == ScheduleTriggerInterval {
				s.IntervalMinutes = minutes
			}
		default:
			s.TriggerType = ScheduleTriggerDaily
			s.DailyTime = "03:00"
		}
	}

	switch s.TriggerType {
	case ScheduleTriggerDaily:
		if s.DailyTime == "" {
			if trigger, daily, _ := inferScheduleFromCron(s.Cron); trigger == ScheduleTriggerDaily && daily != "" {
				s.DailyTime = daily
			} else {
				s.DailyTime = "03:00"
			}
		}
		hour, minute, err := ParseDailyTime(s.DailyTime)
		if err != nil {
			return err
		}
		s.DailyTime = fmt.Sprintf("%02d:%02d", hour, minute)
		s.IntervalMinutes = 0
		s.Cron = fmt.Sprintf("%d %d * * *", minute, hour)
	case ScheduleTriggerInterval:
		if s.IntervalMinutes == 0 {
			if trigger, _, minutes := inferScheduleFromCron(s.Cron); trigger == ScheduleTriggerInterval {
				s.IntervalMinutes = minutes
			} else {
				return fmt.Errorf("请设置间隔时间")
			}
		}
		if s.IntervalMinutes < 1 || s.IntervalMinutes > 7*24*60 {
			return fmt.Errorf("间隔时间需在 1 分钟到 7 天之间")
		}
		s.DailyTime = ""
		s.Cron = ""
	case ScheduleTriggerCron:
		if s.Cron == "" {
			return fmt.Errorf("Cron 表达式不能为空")
		}
		s.DailyTime = ""
		s.IntervalMinutes = 0
	default:
		return fmt.Errorf("不支持的触发方式: %s", s.TriggerType)
	}
	return nil
}

// ParseDailyTime 解析每天执行时间（HH:MM，24 小时制）。
func ParseDailyTime(v string) (hour, minute int, err error) {
	parts := strings.Split(strings.TrimSpace(v), ":")
	if len(parts) != 2 || len(parts[0]) == 0 || len(parts[0]) > 2 || len(parts[1]) == 0 || len(parts[1]) > 2 {
		return 0, 0, fmt.Errorf("时间格式应为 HH:MM")
	}
	h, errH := strconv.Atoi(parts[0])
	m, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("时间需在 00:00 到 23:59 之间")
	}
	return h, m, nil
}

func inferScheduleFromCron(expr string) (trigger, daily string, minutes int) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return ScheduleTriggerCron, "", 0
	}
	minField, hourField, dom, month, dow := fields[0], fields[1], fields[2], fields[3], fields[4]
	if dom != "*" || month != "*" || dow != "*" {
		return ScheduleTriggerCron, "", 0
	}
	if strings.HasPrefix(minField, "*/") {
		if n, err := strconv.Atoi(strings.TrimPrefix(minField, "*/")); err == nil && n > 0 && hourField == "*" {
			return ScheduleTriggerInterval, "", n
		}
	}
	if minField == "0" && strings.HasPrefix(hourField, "*/") {
		if n, err := strconv.Atoi(strings.TrimPrefix(hourField, "*/")); err == nil && n > 0 {
			return ScheduleTriggerInterval, "", n * 60
		}
	}
	minute, errMin := strconv.Atoi(minField)
	hour, errHour := strconv.Atoi(hourField)
	if errMin == nil && errHour == nil && minute >= 0 && minute < 60 && hour >= 0 && hour < 24 {
		return ScheduleTriggerDaily, fmt.Sprintf("%02d:%02d", hour, minute), 0
	}
	return ScheduleTriggerCron, "", 0
}

func saveFile(path string, cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Save 持久化配置。
func (s *ConfigStore) Save() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return saveFile(s.path, &s.cfg)
}

// Get 返回配置副本（供无锁读取）。
func (s *ConfigStore) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// Update 在锁内修改配置并保存。
func (s *ConfigStore) Update(fn func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg)
	return saveFile(s.path, &s.cfg)
}

// TouchSchedule 记录指定定时任务最近一次运行时间。
func (s *ConfigStore) TouchSchedule(id string, t time.Time) {
	_ = s.Update(func(cfg *Config) {
		for i := range cfg.Schedules {
			if cfg.Schedules[i].ID == id {
				cfg.Schedules[i].LastRun = t.Format(time.RFC3339)
				return
			}
		}
	})
}
