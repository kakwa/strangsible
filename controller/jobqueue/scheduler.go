// Package queue runs playbook jobs on their schedules through a postgres-backed River queue: explicit schedules
// (robfig/cron v3) or server.yml's fallback, spread across a jitter window; the project list is reconciled periodically.
package jobqueue

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"github.com/kakwa/strangsible/utils/logging"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"
)

// Job is one scheduled (project, playbook) pair; an empty Schedule means the server-level fallback applies. Jitter is
// the window runs sharing a schedule are spread over; zero disables jittering.
type Job struct {
	Project  string
	Playbook string
	Schedule string
	Jitter   time.Duration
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
	jitter time.Duration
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
		key := runKey(job.Project, job.Playbook)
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
		if !stillWanted || job.Schedule != e.spec || job.Jitter != e.jitter {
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
		sch = withJitter(sch, key, job.Jitter)
		jobCtx, cancel := context.WithCancel(ctx)
		s.entries[key] = &entry{spec: job.Schedule, jitter: job.Jitter, cancel: cancel}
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

// jitterMaxFraction caps the jitter window relative to the schedule period, so a shift never moves a run further than a
// fraction of its own cadence and a long window cannot look like missed runs.
const jitterMaxFraction = 4

// withJitter wraps inner so its occurrences fire spread across a window of at most jitter (capped to 1/jitterMaxFraction
// of the period); the per-job FNV-hash offset is stable across restarts. A non-positive jitter returns inner unchanged.
func withJitter(inner cron.Schedule, key string, jitter time.Duration) cron.Schedule {
	if jitter <= 0 {
		return inner
	}
	if period := schedulePeriod(inner); period > 0 && jitter > period/jitterMaxFraction {
		jitter = period / jitterMaxFraction
	}
	if jitter <= 0 {
		return inner
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	offset := time.Duration(h.Sum64() % uint64(jitter)) //nolint:gosec // G115: remainder is below jitter, a positive Duration
	return &jitterSchedule{inner: inner, offset: offset}
}

// schedulePeriod estimates the gap between two consecutive occurrences of
// sch. It returns 0 for a schedule that never fires again.
func schedulePeriod(sch cron.Schedule) time.Duration {
	first := sch.Next(time.Time{})
	if first.IsZero() {
		return 0
	}
	second := sch.Next(first)
	if second.IsZero() {
		return 0
	}
	return second.Sub(first)
}

// jitterSchedule shifts inner's occurrences by a fixed offset, so jobs sharing a schedule fire spread across the jitter
// window; the offset is stable for the lifetime of one job entry.
type jitterSchedule struct {
	inner cron.Schedule
	// offset shifts the first occurrence of a relative schedule.
	offset time.Duration
	// shifted reports whether the first occurrence of a relative schedule
	// has already been returned.
	shifted bool
}

func (j *jitterSchedule) Next(t time.Time) time.Time {
	if _, relative := j.inner.(cron.ConstantDelaySchedule); relative {
		// A relative schedule (@every) counts from the first query, so
		// every job with the same @every expression would otherwise fire
		// together. Shift only the first occurrence; inner keeps the period
		// afterwards, so the runs never drift.
		if !j.shifted {
			j.shifted = true
			return j.inner.Next(t).Add(j.offset)
		}
		return j.inner.Next(t)
	}
	// An absolute (cron) schedule fires at wall-clock times: shift every occurrence. Subtracting the offset from the
	// query time and adding it back keeps the sequence strictly increasing and period-preserving.
	return j.inner.Next(t.Add(-j.offset)).Add(j.offset)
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

func scheduleLabel(spec string) string {
	if spec == "" {
		return "default"
	}
	return spec
}
