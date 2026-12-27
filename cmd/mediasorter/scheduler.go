package main

import "github.com/mediasorter/mediasorter/internal/scheduler"

func newScheduler() *scheduler.Scheduler {
	return scheduler.New()
}