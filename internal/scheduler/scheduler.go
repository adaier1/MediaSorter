// Package scheduler 定时任务调度：支持每天定时触发与间隔触发，每条任务只执行绑定的整理规则。
package scheduler

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
)

// RuleJob 定时任务执行函数：taskID 是定时任务 ID，ruleID 是该任务绑定的整理规则 ID。
type RuleJob func(ctx context.Context, taskID, ruleID string)

// TypedJob 定时任务执行函数（含任务类型 organize / prescan）。
type TypedJob func(ctx context.Context, taskID, ruleID, taskType string)

// TaskSpec 一条定时任务配置。
type TaskSpec struct {
	ID              string
	RuleID          string
	TaskType        string // organize（默认）/ prescan
	TriggerType     string // daily / interval / cron（兼容旧版自定义 cron）
	Cron            string // daily 派生 cron；cron 类型的原始表达式
	IntervalMinutes int    // interval 类型的间隔分钟数
	Enabled         bool
}

// TaskStatus 一条定时任务的运行状态。
type TaskStatus struct {
	Enabled bool
	Running bool
	NextRun time.Time
	LastRun time.Time
}

type taskState struct {
	id              string
	ruleID          string
	taskType        string
	triggerType     string
	cronExpr        string
	intervalMinutes int
	enabled         bool
	entryID         cron.EntryID
	stop            chan struct{}
	nextRun         time.Time
	lastRun         time.Time
	running         bool
}

// Scheduler 支持多条定时任务：daily/cron 交给 cron，interval 使用独立计时器按间隔触发。
type Scheduler struct {
	mu       sync.Mutex
	c        *cron.Cron
	tasks    map[string]*taskState
	typedJob TypedJob
	started  bool
}

func New() *Scheduler {
	return &Scheduler{c: cron.New(), tasks: map[string]*taskState{}}
}

// ValidateCron 校验标准 5 段 cron 表达式（分 时 日 月 周）。
func ValidateCron(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return fmt.Errorf("cron 表达式不能为空")
	}
	if _, err := cron.ParseStandard(expr); err != nil {
		return err
	}
	return nil
}

// Sync 按给定任务列表整体同步调度器。
// 每条任务独立触发，并只把自身 ID 和绑定的规则 ID 交给 job。
func (s *Scheduler) Sync(specs []TaskSpec, job RuleJob) error {
	return s.SyncTyped(specs, func(ctx context.Context, taskID, ruleID, _ string) {
		if job != nil {
			job(ctx, taskID, ruleID)
		}
	})
}

// SyncTyped 按给定任务列表整体同步调度器，并把任务类型传给回调。
func (s *Scheduler) SyncTyped(specs []TaskSpec, job TypedJob) error {
	seen := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if strings.TrimSpace(spec.ID) == "" {
			return fmt.Errorf("定时任务 ID 不能为空")
		}
		if seen[spec.ID] {
			return fmt.Errorf("定时任务 ID 重复: %s", spec.ID)
		}
		seen[spec.ID] = true

		trigger := strings.ToLower(strings.TrimSpace(spec.TriggerType))
		if trigger == "" {
			// 旧调用方只传 Cron 时按 cron 任务兼容。
			trigger = "cron"
		}
		switch trigger {
		case "interval":
			if spec.IntervalMinutes < 1 || spec.IntervalMinutes > 7*24*60 {
				return fmt.Errorf("定时任务 %s 的间隔分钟数无效: %d", spec.ID, spec.IntervalMinutes)
			}
		case "daily", "cron":
			cronExpr := strings.TrimSpace(spec.Cron)
			if cronExpr == "" {
				return fmt.Errorf("定时任务 %s 缺少 cron 表达式", spec.ID)
			}
			if err := ValidateCron(cronExpr); err != nil {
				return fmt.Errorf("定时任务 %s 的 cron 表达式无效: %w", spec.ID, err)
			}
		default:
			return fmt.Errorf("定时任务 %s 的触发方式无效: %s", spec.ID, spec.TriggerType)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, st := range s.tasks {
		if st.entryID != 0 {
			s.c.Remove(st.entryID)
		}
		if st.stop != nil {
			close(st.stop)
			st.stop = nil
		}
	}
	old := s.tasks
	s.tasks = make(map[string]*taskState, len(specs))
	s.typedJob = job

	for _, spec := range specs {
		trigger := strings.ToLower(strings.TrimSpace(spec.TriggerType))
		if trigger == "" {
			trigger = "cron"
		}
		st := &taskState{
			id:              spec.ID,
			ruleID:          spec.RuleID,
			taskType:        spec.TaskType,
			triggerType:     trigger,
			cronExpr:        strings.TrimSpace(spec.Cron),
			intervalMinutes: spec.IntervalMinutes,
			enabled:         spec.Enabled,
		}
		if prev, ok := old[spec.ID]; ok {
			st.lastRun = prev.lastRun
		}
		s.tasks[spec.ID] = st
		if !spec.Enabled || job == nil {
			continue
		}

		if trigger == "interval" {
			interval := time.Duration(spec.IntervalMinutes) * time.Minute
			stop := make(chan struct{})
			st.stop = stop
			st.nextRun = time.Now().Add(interval)
			taskType := st.taskType
			taskJob := func(ctx context.Context, taskID, ruleID string) {
				job(ctx, taskID, ruleID, taskType)
			}
			go s.runInterval(st, taskJob, stop, interval)
			continue
		}

		// 每条任务只闭包自己的 state 与 job；闭包捕获当次循环创建的 st，互不串任务。
		taskType := st.taskType
		taskJob := func(ctx context.Context, taskID, ruleID string) {
			job(ctx, taskID, ruleID, taskType)
		}
		id, err := s.c.AddFunc(st.cronExpr, func() {
			s.runTask(st, taskJob)
		})
		if err != nil {
			return fmt.Errorf("注册定时任务 %s 失败: %w", spec.ID, err)
		}
		st.entryID = id
	}
	if !s.started && job != nil {
		s.c.Start()
		s.started = true
	}
	return nil
}

// runInterval 按固定间隔触发：上一轮完成后开始计时下一轮，避免同一任务重叠执行。
func (s *Scheduler) runInterval(st *taskState, job RuleJob, stop <-chan struct{}, interval time.Duration) {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-stop:
			return
		case <-timer.C:
		}
		select {
		case <-stop:
			return
		default:
		}
		s.mu.Lock()
		if st.stop == nil {
			s.mu.Unlock()
			return
		}
		st.nextRun = time.Time{}
		s.mu.Unlock()

		s.runTask(st, job)

		s.mu.Lock()
		if st.stop == nil {
			s.mu.Unlock()
			return
		}
		st.nextRun = time.Now().Add(interval)
		s.mu.Unlock()
		timer.Reset(interval)
	}
}

func (s *Scheduler) runTask(st *taskState, job RuleJob) {
	s.mu.Lock()
	if st.running {
		s.mu.Unlock()
		log.Printf("[scheduler] 定时任务 %s 上一轮仍在运行，跳过本次触发", st.id)
		return
	}
	st.running = true
	st.lastRun = time.Now()
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		st.running = false
		s.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Hour)
	defer cancel()
	job(ctx, st.id, st.ruleID)
}

func (s *Scheduler) entriesLocked() map[cron.EntryID]cron.Entry {
	entries := make(map[cron.EntryID]cron.Entry)
	for _, entry := range s.c.Entries() {
		entries[entry.ID] = entry
	}
	return entries
}

// TaskStatuses 返回所有定时任务的实时状态（含下次/上次运行时间）。
func (s *Scheduler) TaskStatuses() map[string]TaskStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.entriesLocked()
	out := make(map[string]TaskStatus, len(s.tasks))
	for id, st := range s.tasks {
		ts := TaskStatus{
			Enabled: st.enabled,
			Running: st.running,
			NextRun: st.nextRun,
			LastRun: st.lastRun,
		}
		if entry, ok := entries[st.entryID]; ok {
			ts.NextRun = entry.Next
		}
		out[id] = ts
	}
	return out
}

// Status 汇总所有启用任务的调度状态：是否启用、最近的下次运行、最近一次运行。
func (s *Scheduler) Status() (enabled bool, next, last time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.entriesLocked()
	for _, st := range s.tasks {
		if !st.enabled {
			continue
		}
		enabled = true
		candidate := st.nextRun
		if entry, ok := entries[st.entryID]; ok {
			candidate = entry.Next
		}
		if !candidate.IsZero() && (next.IsZero() || candidate.Before(next)) {
			next = candidate
		}
		if st.lastRun.After(last) {
			last = st.lastRun
		}
	}
	return enabled, next, last
}

// Stop 停止调度器。
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.tasks {
		if st.stop != nil {
			close(st.stop)
			st.stop = nil
		}
	}
	if s.started {
		s.c.Stop()
		s.started = false
	}
}
