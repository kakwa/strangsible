// Package queue starts playbook runs on their schedules and executes them
// through a postgres-backed River job queue.
//
// Schedules use robfig/cron v3's standard format. A job with an explicit
// schedule fires on that schedule; a job without one uses server.yml's
// fallback schedule. Jobs with neither are manual-only. The live project list is
// reconciled periodically, so a git sync can add, remove or reschedule jobs
// without a restart.
package jobqueue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kakwa/strangsible/utils/logging"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"
)

// Job is one scheduled (project, playbook) pair. An empty Schedule means the
// server-level fallback schedule applies.
type Job struct {
	Project  string
	Playbook string
	Schedule string
}

// JobProvider returns the live list of jobs. It is called on every reconcile
// tick so git-backed projects can change their schedules at runtime.
type JobProvider func() []Job

// RunFunc starts one playbook run by enqueueing a River job.
type RunFunc func(ctx context.Context, project, playbook string) error

// Scheduler owns one timer per job.
type Scheduler struct {
	fallback          string
	provider          JobProvider
	run               RunFunc
	logger            *zap.SugaredLogger
	reconcileInterval time.Duration

	mu      sync.Mutex
	entries map[string]*entry
}

type entry struct {
	spec   string
	cancel context.CancelFunc
}

// New returns a Scheduler. fallback is server.yml's robfig/cron schedule for
// jobs that do not define their own.
func New(fallback string, provider JobProvider, run RunFunc, logger *zap.Logger) *Scheduler {
	if provider == nil {
		provider = func() []Job { return nil }
	}
	if run == nil {
		run = func(context.Context, string, string) error { return errors.New("no scheduled run function configured") }
	}
	return &Scheduler{
		fallback:          fallback,
		provider:          provider,
		run:               run,
		logger:            logging.WithComponent(logger, logging.ComponentRiverQueue),
		reconcileInterval: 10 * time.Second,
		entries:           map[string]*entry{},
	}
}

// Run starts the initial set of jobs and keeps it in sync until ctx is
// canceled.
func (s *Scheduler) Run(ctx context.Context) {
	s.reconcile(ctx)
	interval := s.reconcileInterval
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.stopAll()
			return
		case <-ticker.C:
			s.reconcile(ctx)
		}
	}
}

// reconcile starts new jobs, stops removed ones, and restarts jobs whose
// schedule changed. It is safe to call repeatedly.
func (s *Scheduler) reconcile(ctx context.Context) {
	if err := ctx.Err(); err != nil {
		return
	}
	desired := make(map[string]Job)
	for _, job := range s.provider() {
		key := jobKey(job)
		if _, duplicate := desired[key]; duplicate {
			s.logger.Warnw("duplicate scheduled job ignored",
				"project", job.Project, "playbook", job.Playbook)
			continue
		}
		desired[key] = job
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for key, e := range s.entries {
		job, stillWanted := desired[key]
		if !stillWanted || job.Schedule != e.spec {
			e.cancel()
			delete(s.entries, key)
		}
	}
	for key, job := range desired {
		if _, running := s.entries[key]; running {
			continue
		}
		sch, err := s.resolve(job.Schedule)
		if err != nil {
			s.logger.Warnw("invalid job schedule",
				"project", job.Project,
				"playbook", job.Playbook,
				"schedule", job.Schedule,
				"error", err)
			continue
		}
		if sch == nil {
			continue // no schedule and no fallback: manual runs only
		}
		jobCtx, cancel := context.WithCancel(ctx)
		s.entries[key] = &entry{spec: job.Schedule, cancel: cancel}
		go s.runJob(jobCtx, job, sch)
	}
}

// resolve turns a job's schedule string into a cron schedule. An empty job
// schedule uses the server fallback; if that is empty too the job is manual-only.
func (s *Scheduler) resolve(spec string) (cron.Schedule, error) {
	if strings.TrimSpace(spec) == "" {
		spec = s.fallback
	}
	if strings.TrimSpace(spec) == "" {
		return nil, nil
	}
	parsed, err := cron.ParseStandard(spec)
	if err != nil {
		return nil, fmt.Errorf("invalid schedule %q: %w", spec, err)
	}
	if parsed.Next(time.Now()).IsZero() {
		return nil, fmt.Errorf("schedule %q has no upcoming occurrence", spec)
	}
	return parsed, nil
}

func (s *Scheduler) runJob(ctx context.Context, job Job, sch cron.Schedule) {
	next := sch.Next(time.Now())
	if next.IsZero() {
		return
	}
	for {
		wait := time.Until(next)
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		s.execute(ctx, job)
		next = sch.Next(time.Now())
		if next.IsZero() {
			return
		}
	}
}

func (s *Scheduler) execute(ctx context.Context, job Job) {
	if err := ctx.Err(); err != nil {
		return
	}
	started := time.Now()
	s.logger.Infow("scheduled run started",
		"project", job.Project,
		"playbook", job.Playbook,
		"schedule", scheduleLabel(job.Schedule))
	err := s.run(ctx, job.Project, job.Playbook)
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		s.logger.Errorw("scheduled run failed",
			"project", job.Project,
			"playbook", job.Playbook,
			"error", err)
	}
	s.logger.Infow("scheduled run finished",
		"project", job.Project,
		"playbook", job.Playbook,
		"duration", time.Since(started).Round(time.Millisecond))
}

func (s *Scheduler) stopAll() {
	s.mu.Lock()
	entries := s.entries
	s.entries = map[string]*entry{}
	s.mu.Unlock()
	for _, e := range entries {
		e.cancel()
	}
}

func jobKey(job Job) string { return job.Project + "/" + job.Playbook }

func scheduleLabel(spec string) string {
	if spec == "" {
		return "default"
	}
	return spec
}
