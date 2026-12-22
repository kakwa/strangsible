// Package housekeeping holds the master's periodic background passes: run
// retention and stale-host cleanup. Both use the PostgreSQL store directly.
package housekeeping

import (
	"context"
	"time"
)

// Task runs a maintenance pass once at startup and then on an interval until
// ctx is done. A nil Task is a no-op, so callers need no enabled check.
type Task struct {
	interval time.Duration
	pass     func(context.Context)
}

func newTask(interval time.Duration, enabled bool, pass func(context.Context)) *Task {
	if !enabled {
		return nil
	}
	if interval <= 0 {
		interval = time.Hour
	}
	return &Task{interval: interval, pass: pass}
}

// Run performs one pass immediately, then one per interval until ctx ends.
func (t *Task) Run(ctx context.Context) {
	if t == nil {
		return
	}
	t.Once(ctx)
	ticker := time.NewTicker(t.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.Once(ctx)
		}
	}
}

// Once performs a single pass.
func (t *Task) Once(ctx context.Context) {
	if t == nil {
		return
	}
	t.pass(ctx)
}

// Start runs task in the background and returns a channel closed when it
// exits. A nil task yields an already-closed channel.
func Start(ctx context.Context, task *Task) <-chan struct{} {
	if task == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	return startBackground(func() { task.Run(ctx) })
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
