// Package queue runs playbook jobs on their schedules through a postgres-backed River queue: explicit schedules
// (robfig/cron v3) or server.yml's fallback, spread across a jitter window; the project list is reconciled periodically
// into River's leader-elected PeriodicJobBundle.
package queue

import (
	"context"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"github.com/kakwa/strangsible/utils/logging"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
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

// Scheduler reconciles the live list of scheduled playbooks into a River
// client's periodic job bundle. Only the River leader fires periodic jobs;
// every server runs Scheduler so leadership failover preserves all schedules.
type Scheduler struct {
	client            *Client
	fallback          string
	provider          JobProvider
	logger            *zap.SugaredLogger
	reconcileInterval time.Duration

	mu      sync.Mutex
	entries map[string]*entry
}

type entry struct {
	spec   string
	jitter time.Duration
	handle rivertype.PeriodicJobHandle
}

// New returns a Scheduler that registers periodic playbook jobs on client.
// fallback is server.yml's robfig/cron schedule for jobs that do not define
// their own.
func New(client *Client, fallback string, provider JobProvider, logger *zap.Logger) *Scheduler {
	if provider == nil {
		provider = func() []Job { return nil }
	}
	return &Scheduler{
		client:            client,
		fallback:          fallback,
		provider:          provider,
		logger:            logging.WithComponent(logger, logging.ComponentRiverQueue),
		reconcileInterval: 10 * time.Second,
		entries:           map[string]*entry{},
	}
}

// Run registers the initial set of periodic jobs and keeps them in sync until
// ctx is canceled.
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

// reconcile registers new periodic jobs, unregisters removed ones, and
// re-registers jobs whose schedule or jitter changed. It is safe to call repeatedly.
func (s *Scheduler) reconcile(ctx context.Context) {
	if s.client == nil || ctx.Err() != nil {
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
			s.client.RemovePeriodicJob(e.handle)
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
		pj := river.NewPeriodicJob(sch, s.constructor(job), nil)
		handle, err := s.client.AddPeriodicJob(pj)
		if err != nil {
			s.logger.Warnw("failed to register periodic job",
				"project", job.Project,
				"playbook", job.Playbook,
				"error", err)
			continue
		}
		s.entries[key] = &entry{spec: job.Schedule, jitter: job.Jitter, handle: handle}
	}
}

// constructor returns the River PeriodicJobConstructor for job. Returning
// (nil, nil) skips the tick when the pair is in SSH backoff; active-run
// deduplication is enforced by River's UniqueOpts on insert.
func (s *Scheduler) constructor(job Job) river.PeriodicJobConstructor {
	return func() (river.JobArgs, *river.InsertOpts) {
		ctx, cancel := context.WithTimeout(context.Background(), backoffTimeout)
		defer cancel()
		if !s.client.ScheduledRunAllowed(ctx, job.Project, job.Playbook) {
			s.logger.Debugw("skipping scheduled run during ssh backoff",
				"project", job.Project, "playbook", job.Playbook)
			return nil, nil
		}
		s.logger.Infow("scheduled run enqueued",
			"project", job.Project,
			"playbook", job.Playbook,
			"schedule", scheduleLabel(job.Schedule))
		return PlaybookRunArgs{
			Project:  job.Project,
			Playbook: job.Playbook,
		}, playbookInsertOpts()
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

func (s *Scheduler) stopAll() {
	s.mu.Lock()
	entries := s.entries
	s.entries = map[string]*entry{}
	s.mu.Unlock()
	if s.client == nil {
		return
	}
	for _, e := range entries {
		s.client.RemovePeriodicJob(e.handle)
	}
}

func scheduleLabel(spec string) string {
	if spec == "" {
		return "default"
	}
	return spec
}
