package scheduler

import (
	"context"
	"testing"
	"time"
)

func TestValidateCron(t *testing.T) {
	for _, expr := range []string{"0 3 * * *", "*/30 * * * *", "15 4 * * 1-5"} {
		if err := ValidateCron(expr); err != nil {
			t.Errorf("ValidateCron(%q) unexpected error: %v", expr, err)
		}
	}
	for _, expr := range []string{"", "   ", "bad", "61 * * * *", "* * *"} {
		if err := ValidateCron(expr); err == nil {
			t.Errorf("ValidateCron(%q) = nil, want error", expr)
		}
	}
}

func TestSyncRegistersIndependentTasksAndStatuses(t *testing.T) {
	sch := New()
	defer sch.Stop()

	type call struct{ taskID, ruleID string }
	called := make(chan call, 4)
	job := func(_ context.Context, taskID, ruleID string) {
		called <- call{taskID, ruleID}
	}
	specs := []TaskSpec{
		{ID: "task-a", RuleID: "rule-a", Cron: "0 3 * * *", Enabled: true},
		{ID: "task-b", RuleID: "rule-b", Cron: "0 4 * * *", Enabled: false},
		{ID: "task-c", RuleID: "rule-c", Cron: "15 3 * * *", Enabled: true},
	}
	if err := sch.Sync(specs, job); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	statuses := sch.TaskStatuses()
	if len(statuses) != 3 {
		t.Fatalf("statuses len = %d, want 3", len(statuses))
	}
	if st := statuses["task-a"]; !st.Enabled || st.NextRun.IsZero() || !st.LastRun.IsZero() {
		t.Errorf("task-a status = %+v, want enabled with next run and no last run", st)
	}
	if st := statuses["task-b"]; st.Enabled || !st.NextRun.IsZero() {
		t.Errorf("task-b status = %+v, want disabled without next run", st)
	}
	if st := statuses["task-a"]; !statuses["task-c"].NextRun.After(st.NextRun) {
		t.Errorf("task-c next run %v should be later than task-a next run %v", statuses["task-c"].NextRun, st.NextRun)
	}

	enabled, next, last := sch.Status()
	if !enabled || next.IsZero() || !last.IsZero() {
		t.Errorf("Status() = enabled=%v next=%v last=%v, want enabled, next set, no last", enabled, next, last)
	}

	// 直接执行 cron 注册的回调，确认每条任务只携带自己绑定的规则 ID。
	entries := sch.c.Entries()
	for _, tc := range []struct {
		taskID string
		ruleID string
	}{
		{"task-a", "rule-a"},
		{"task-c", "rule-c"},
	} {
		st := sch.tasks[tc.taskID]
		found := false
		for _, e := range entries {
			if e.ID == st.entryID {
				found = true
				e.Job.Run()
				break
			}
		}
		if !found {
			t.Fatalf("cron entry for %s not found", tc.taskID)
		}
		select {
		case got := <-called:
			if got.taskID != tc.taskID || got.ruleID != tc.ruleID {
				t.Errorf("job called with %+v, want task=%s rule=%s", got, tc.taskID, tc.ruleID)
			}
		case <-time.After(time.Second):
			t.Fatalf("job for %s was not invoked", tc.taskID)
		}
	}
	statuses = sch.TaskStatuses()
	if statuses["task-a"].LastRun.IsZero() || statuses["task-a"].Running {
		t.Errorf("task-a after run status = %+v, want last run recorded and not running", statuses["task-a"])
	}
	if !statuses["task-b"].LastRun.IsZero() {
		t.Errorf("disabled task-b should not have run: %+v", statuses["task-b"])
	}
}

func TestSyncInvalidCronKeepsPreviousTasks(t *testing.T) {
	sch := New()
	defer sch.Stop()
	job := func(context.Context, string, string) {}
	if err := sch.Sync([]TaskSpec{{ID: "task-a", RuleID: "rule-a", Cron: "0 3 * * *", Enabled: true}}, job); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}
	err := sch.Sync([]TaskSpec{{ID: "task-b", RuleID: "rule-b", Cron: "not-a-cron", Enabled: true}}, job)
	if err == nil {
		t.Fatalf("Sync with invalid cron returned nil")
	}
	statuses := sch.TaskStatuses()
	if len(statuses) != 1 {
		t.Fatalf("statuses after rejected Sync = %+v, want previous task retained", statuses)
	}
	if _, ok := statuses["task-a"]; !ok {
		t.Errorf("previous task-a was removed after invalid Sync")
	}
}

func TestSyncRejectsDuplicateTaskID(t *testing.T) {
	sch := New()
	defer sch.Stop()
	err := sch.Sync([]TaskSpec{
		{ID: "dup", RuleID: "rule-a", Cron: "0 3 * * *", Enabled: true},
		{ID: "dup", RuleID: "rule-b", Cron: "0 4 * * *", Enabled: true},
	}, func(context.Context, string, string) {})
	if err == nil {
		t.Fatalf("Sync accepted duplicate task IDs")
	}
}

func TestSyncIntervalTaskHasNextRunAndRejectsInvalidInterval(t *testing.T) {
	sch := New()
	defer sch.Stop()
	if err := sch.Sync([]TaskSpec{
		{ID: "task-interval", RuleID: "rule-a", TriggerType: "interval", IntervalMinutes: 15, Enabled: true},
	}, func(context.Context, string, string) {}); err != nil {
		t.Fatalf("Sync interval: %v", err)
	}
	statuses := sch.TaskStatuses()
	st, ok := statuses["task-interval"]
	if !ok || !st.Enabled || st.NextRun.IsZero() {
		t.Fatalf("interval task status = %+v, want enabled with next run", st)
	}
	if d := time.Until(st.NextRun); d < 14*time.Minute || d > 16*time.Minute {
		t.Errorf("interval next run in %v, want about 15m", d)
	}
	if err := sch.Sync([]TaskSpec{
		{ID: "bad-interval", RuleID: "rule-a", TriggerType: "interval", IntervalMinutes: 0, Enabled: true},
	}, func(context.Context, string, string) {}); err == nil {
		t.Fatalf("Sync accepted interval with 0 minutes")
	}
	if _, ok := sch.TaskStatuses()["task-interval"]; !ok {
		t.Errorf("previous interval task lost after invalid Sync")
	}
}

func TestIntervalLoopTriggersRepeatedlyAndStops(t *testing.T) {
	sch := New()
	called := make(chan struct{ taskID, ruleID string }, 8)
	job := func(_ context.Context, taskID, ruleID string) {
		called <- struct{ taskID, ruleID string }{taskID, ruleID}
	}
	st := &taskState{id: "task-interval", ruleID: "rule-a", triggerType: "interval", intervalMinutes: 1, enabled: true}
	stop := make(chan struct{})
	st.stop = stop
	st.nextRun = time.Now().Add(10 * time.Millisecond)
	sch.tasks[st.id] = st
	go sch.runInterval(st, job, stop, 15*time.Millisecond)
	defer sch.Stop()

	for i := 0; i < 2; i++ {
		select {
		case got := <-called:
			if got.taskID != "task-interval" || got.ruleID != "rule-a" {
				t.Errorf("interval job called with %+v, want task-interval/rule-a", got)
			}
		case <-time.After(time.Second):
			t.Fatalf("interval job was not invoked (%d/2)", i+1)
		}
	}
	deadline := time.Now().Add(time.Second)
	for {
		statuses := sch.TaskStatuses()
		cur, ok := statuses["task-interval"]
		if ok && !cur.Running && !cur.LastRun.IsZero() {
			if cur.NextRun.IsZero() {
				t.Fatalf("interval task next run zero after completed run")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("interval task status not updated after runs: %+v", cur)
		}
		time.Sleep(5 * time.Millisecond)
	}
	sch.Stop()
	// Stop 后不应再有新触发。
	deadline = time.Now().Add(time.Second)
	for {
		sch.mu.Lock()
		running := st.running
		sch.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("interval task still running after Stop")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for len(called) > 0 {
		<-called
	}
	select {
	case got := <-called:
		t.Errorf("interval task fired after Stop: %+v", got)
	case <-time.After(60 * time.Millisecond):
	}
}
