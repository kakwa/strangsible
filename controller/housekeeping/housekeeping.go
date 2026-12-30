// Package housekeeping holds the master's periodic background jobs: run pruning,
// stale-host pruning, and periodic git project syncing.
package housekeeping

import (
	"context"
	"time"

	"github.com/kakwa/strangsible/config"
)

// Job runs a housekeeping pass once at startup and then on an interval until
// ctx is done. A nil Job is a no-op, so callers need no enabled check.
type Job struct {
	interval time.Duration
	pass     func(context.Context)
}

func newJob(interval time.Duration, enabled bool, pass func(context.Context)) *Job {
	if !enabled {
		return nil
	}
	if interval <= 0 {
		interval = time.Hour
	}
	return &Job{interval: interval, pass: pass}
}

// newProjectJob builds a periodic job running pass for each project whenever
// the server default or any project enables it.
func newProjectJob(interval time.Duration, serverEnabled bool, projects func() []cfg.ProjectConfig, projectEnabled func(cfg.ProjectConfig) bool, pass func(context.Context, cfg.ProjectConfig)) *Job {
	enabled := serverEnabled
	for _, p := range projects() {
		if projectEnabled(p) {
			enabled = true
			break
		}
	}
	return newJob(interval, enabled, func(ctx context.Context) {
		for _, project := range projects() {
			pass(ctx, project)
		}
	})
}

// Run performs one pass immediately, then one per interval until ctx ends.
func (j *Job) Run(ctx context.Context) {
	if j == nil {
		return
	}
	j.Once(ctx)
	ticker := time.NewTicker(j.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			j.Once(ctx)
		}
	}
}

// Once performs a single pass.
func (j *Job) Once(ctx context.Context) {
	if j == nil {
		return
	}
	j.pass(ctx)
}

// Start runs the job in the background and returns a channel closed when it
// exits. A nil Job yields an already-closed channel.
func (j *Job) Start(ctx context.Context) <-chan struct{} {
	if j == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	return startBackground(func() { j.Run(ctx) })
}

// startBackground runs fn in the background and returns a channel closed
// when fn exits.
func startBackground(fn func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	return done
}
