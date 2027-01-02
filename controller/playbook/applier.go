// Package playbook orchestrates playbook runs on the master and records their
// results: run metadata, per-host recap lines and per-task change traces.
package playbook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/worker/protocol"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// Result, TaskResult, TaskStart, StreamEvent and HostSummary alias the worker
// wire types so callers need not import worker/protocol directly.
type (
	Result      = protocol.Result
	TaskResult  = protocol.TaskOutcome
	TaskStart   = protocol.TaskStart
	StreamEvent = protocol.StreamEvent
	HostSummary = protocol.HostCounters
)

// Executor runs one playbook and reports its outcome: exit code, callback
// results and errors. onEvent, when non-nil, receives live task start and
// completion events. externalFacts injects stored host facts into the run.
type Executor interface {
	RunPlaybook(ctx context.Context, project, scope, workingDir string, env map[string]string, externalFacts bool, onEvent func(StreamEvent), args ...string) (Result, error)
}

type runIDKey struct{}

// WithRunID attaches the store run ID to a run's context so the applier can
// update the record created when the job was enqueued.
func WithRunID(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, runIDKey{}, id)
}

func runIDFrom(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(runIDKey{}).(uuid.UUID)
	return id
}

type jobIDKey struct{}

// WithJobID attaches the queue job ID to a run's context so the applier can
// link a scheduled run record to its River job.
func WithJobID(ctx context.Context, jobID string) context.Context {
	return context.WithValue(ctx, jobIDKey{}, jobID)
}

func jobIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(jobIDKey{}).(string)
	return id
}

type checkKey struct{}

// WithCheck marks one run as a check (dry) run. Scheduled runs never set it;
// API/UI callers can request it per run.
func WithCheck(ctx context.Context, check bool) context.Context {
	return context.WithValue(ctx, checkKey{}, check)
}

func checkFrom(ctx context.Context) bool {
	check, _ := ctx.Value(checkKey{}).(bool)
	return check
}

// Applier applies playbooks for every configured project by dispatching each
// run to a worker process and records the results in the store.
type Applier struct {
	mu       sync.RWMutex
	projects map[string]cfg.ProjectConfig
	maxForks int
	exec     Executor
	store    *store.DB
	logger   *zap.SugaredLogger
	dbLogger *zap.SugaredLogger
}

// New returns an Applier for the given projects. Runs are executed by
// the given executor (a pool of worker processes in production).
func New(projects []cfg.ProjectConfig, exec Executor, st *store.DB, logger *zap.Logger) *Applier {
	a := &Applier{
		projects: map[string]cfg.ProjectConfig{},
		maxForks: cfg.DefaultMaxForks,
		exec:     exec,
		store:    st,
		logger:   logging.WithComponent(logger, logging.ComponentAnsibleRunner),
		dbLogger: logging.WithComponent(logger, logging.ComponentDB),
	}
	for _, t := range projects {
		a.projects[t.Name] = t
	}
	return a
}

// SetMaxForks sets the maximum Ansible --forks value allowed for any playbook run.
// Values <= 0 fall back to cfg.DefaultMaxForks.
func (a *Applier) SetMaxForks(maxForks int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if maxForks <= 0 {
		maxForks = cfg.DefaultMaxForks
	}
	a.maxForks = maxForks
}

// UpdateProjects updates the configured projects, e.g. after a git sync has
// reloaded a project's .strangsible.yml.
func (a *Applier) UpdateProjects(projects []cfg.ProjectConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range projects {
		a.projects[t.Name] = t
	}
}

// ProjectNames returns the names of all configured projects, sorted.
func (a *Applier) ProjectNames() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	names := make([]string, 0, len(a.projects))
	for name := range a.projects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Project returns the resolved configuration of one project. The API uses
// it to expose projects as first-class entities under /api/v1/projects.
func (a *Applier) Project(name string) (cfg.ProjectConfig, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t, ok := a.projects[name]
	return t, ok
}

// KnownPlaybook reports whether name is one of the project's job names.
func (a *Applier) KnownPlaybook(project, name string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t, ok := a.projects[project]
	if !ok {
		return false
	}
	_, found := t.Playbook(name)
	return found
}

// Trigger runs one named job now, blocking until it finishes.
func (a *Applier) Trigger(ctx context.Context, project, name string) error {
	a.mu.RLock()
	t, ok := a.projects[project]
	a.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown project %q", project)
	}
	pb, ok := t.Playbook(name)
	if !ok {
		return fmt.Errorf("unknown playbook %q for project %q", name, project)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The bridge carries no scope information, so mark which SSH
	// manager serves this job; every job runs through strangsible_ssh.
	a.logger.Infow("running playbook",
		"project", t.Name,
		"playbook", pb.Name,
		"file", pb.PlaybookPath(),
	)
	if err := a.runPlaybook(ctx, t, pb, pb.SSHKey()); err != nil {
		a.logger.Warnw("playbook failed",
			"project", t.Name,
			"playbook", pb.Name,
			"error", err,
		)
		return err
	}
	return nil
}

// runPlaybook dispatches one playbook and persists its structured results.
// The display tail only explains failures; it is never parsed for results.
func (a *Applier) runPlaybook(ctx context.Context, project cfg.ProjectConfig, pb cfg.PlaybookConfig, sshScope string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	id := runIDFrom(ctx)
	started := time.Now().UTC()
	check := checkFrom(ctx) || pb.Options.Check
	id, limit := a.prepareRun(ctx, pb.ProjectName, pb.Name, id, started, check)

	var (
		streamMu      sync.Mutex
		streamedTasks []TaskResult
		recordedCount int
		failedRecords []TaskResult
	)
	onEvent := func(ev StreamEvent) {
		switch ev.Type {
		case protocol.EventTaskStart:
			if ev.TaskStart == nil || ev.TaskStart.Task == "" || a.store == nil || id == uuid.Nil {
				return
			}
			if err := a.store.UpdateRunCurrentTask(context.WithoutCancel(ctx), id, ev.TaskStart.Task); err != nil {
				a.dbLogger.Warnw("failed to update running task name",
					"run", id,
					"project", pb.ProjectName,
					"playbook", pb.Name,
					"task", ev.TaskStart.Task,
					"error", err,
				)
			}
		case protocol.EventTask:
			if ev.Task == nil {
				return
			}
			t := *ev.Task
			finishedAt := t.FinishedAt
			if finishedAt.IsZero() {
				finishedAt = time.Now().UTC()
				t.FinishedAt = finishedAt
			}
			streamMu.Lock()
			streamedTasks = append(streamedTasks, t)
			streamMu.Unlock()

			if a.store == nil || id == uuid.Nil {
				return
			}
			rec, err := a.store.RecordTaskRun(context.WithoutCancel(ctx), id, pb.ProjectName, pb.Name, store.TaskRunRecord{
				Host:       t.Host,
				Task:       t.Task,
				Status:     t.Status,
				Diff:       t.Diff,
				Error:      t.Error,
				FinishedAt: finishedAt,
			})
			streamMu.Lock()
			if err != nil {
				a.dbLogger.Errorw("failed to record playbook task",
					"run", id,
					"project", pb.ProjectName,
					"playbook", pb.Name,
					"host", t.Host,
					"task", t.Task,
					"error", err,
				)
				failedRecords = append(failedRecords, t)
			} else {
				recordedCount++
				a.logger.Debugw("playbook task recorded",
					"run", id,
					"task_run_id", rec.ID,
					"project", pb.ProjectName,
					"playbook", pb.Name,
					"host", t.Host,
					"task", t.Task,
					"status", t.Status,
				)
			}
			streamMu.Unlock()
		}
	}

	a.mu.RLock()
	maxForks := a.maxForks
	a.mu.RUnlock()
	pbRun := pb
	if maxForks > 0 && pbRun.Options.Forks > maxForks {
		pbRun.Options.Forks = maxForks
	}
	result, runErr := a.exec.RunPlaybook(ctx, project.Name, sshScope, pb.WorkingDir, pb.Env, pb.ExternalFacts, onEvent, pbRun.ArgsWithLimit(check, limit)...)
	finished := time.Now().UTC()

	summaries, tasks := result.Hosts, result.Tasks
	if len(tasks) == 0 && len(streamedTasks) > 0 {
		// Preserve tasks that were streamed before a mid-run worker failure.
		tasks = streamedTasks
		result.Tasks = streamedTasks
	}
	synthesizedSummaries := false
	if len(summaries) == 0 && len(tasks) > 0 {
		// Synthesize host summaries from streamed tasks when the run ended
		// before Ansible emitted a play recap (e.g. mid-run worker failure).
		summaries = synthesizeHostSummaries(tasks)
		synthesizedSummaries = true
	}
	a.logTaskEvents(pb, id, tasks, result.Errors)

	state := store.RunStateCompleted
	canceled := false
	if errors.Is(ctx.Err(), context.Canceled) {
		state = store.RunStateCancelled
		canceled = true
	}

	changedHosts, failedHosts, unreachableHosts := 0, 0, 0
	hostRuns := make([]store.HostRunRecord, 0, len(summaries))
	for _, s := range summaries {
		status := hostStatus(s)
		if synthesizedSummaries && runErr != nil && !canceled && status != "failed" && status != "unreachable" {
			status = "failed"
		}
		switch status {
		case "changed":
			changedHosts++
		case "failed":
			failedHosts++
		case "unreachable":
			unreachableHosts++
		}
		hostRuns = append(hostRuns, store.HostRunRecord{
			Project:      pb.ProjectName,
			Host:         s.Host,
			Status:       status,
			TaskCounters: s.TaskCounters,
		})
	}

	// Only pass tasks not already persisted incrementally during the run:
	// real streaming runs persist every task via onTask, while non-streaming
	// test executors return all tasks in Result.Tasks.
	tasksRecorded := recordedCount > 0
	var remainingTasks []TaskResult
	if tasksRecorded {
		remainingTasks = append(remainingTasks, failedRecords...)
		if len(tasks) > len(streamedTasks) {
			remainingTasks = append(remainingTasks, tasks[len(streamedTasks):]...)
		}
	} else {
		remainingTasks = tasks
	}

	taskStates := make([]store.TaskStateRecord, 0, len(remainingTasks))
	for _, ts := range remainingTasks {
		at := ts.FinishedAt
		if at.IsZero() {
			at = finished
		}
		taskStates = append(taskStates, store.TaskStateRecord{
			Project:   pb.ProjectName,
			Host:      ts.Host,
			Task:      ts.Task,
			Status:    ts.Status,
			LastRunAt: at,
			LastDiff:  ts.Diff,
			LastError: ts.Error,
		})
	}

	failure := runFailure(result, runErr)
	if !canceled {
		failure = inventoryFailure(pb, result, failure)
	}

	run := store.RunRecord{
		ID:               id,
		Project:          pb.ProjectName,
		Playbook:         pb.Name,
		StartedAt:        started,
		FinishedAt:       finished,
		DurationMS:       finished.Sub(started).Milliseconds(),
		ExitCode:         result.ExitCode,
		Success:          !canceled && failure == nil,
		Hosts:            len(summaries),
		ChangedHosts:     changedHosts,
		FailedHosts:      failedHosts,
		UnreachableHosts: unreachableHosts,
		State:            state,
		Canceled:         canceled,
		Check:            check,
		ErrorMessage:     failureMessage(failure),
	}

	// The run has completed: persist its results even if the context was
	// canceled while it was running (e.g. the process is shutting down).
	if err := a.store.SaveRun(context.WithoutCancel(ctx), store.RunInput{
		Run:           run,
		Hosts:         hostRuns,
		Tasks:         taskStates,
		TasksRecorded: tasksRecorded,
		Facts:         result.Facts,
	}); err != nil {
		a.dbLogger.Errorw("failed to save playbook run",
			"run", id,
			"project", pb.ProjectName,
			"playbook", pb.Name,
			"error", err,
		)
		return fmt.Errorf("save run: %w", err)
	}

	a.logger.Infow("playbook recorded",
		"project", pb.ProjectName,
		"playbook", pb.Name,
		"exit_code", result.ExitCode,
		"success", run.Success,
		"hosts", run.Hosts,
		"duration_ms", run.DurationMS,
		"playbook_errors", len(result.Errors),
	)

	if failure != nil {
		return failure
	}
	return nil
}

// runFailure renders why a run failed, or nil on success; the message is
// returned and persisted, carrying the display tail that explains failures.
func runFailure(result Result, runErr error) error {
	var err error
	switch {
	case runErr != nil:
		err = withDisplayTail(runErr, result.DisplayTail)
	case result.ExitCode == 0:
		return nil
	default:
		err = withDisplayTail(fmt.Errorf("ansible-playbook exited with code %d", result.ExitCode), result.DisplayTail)
	}
	if isSSHConnectionFailure(result) {
		return fmt.Errorf("%w: %v", ErrSSHConnection, err)
	}
	return err
}

// inventoryFailure adds a missing-inventory diagnosis to a run failure: a
// nonexistent -i path makes Ansible silently fall back to implicit localhost.
func inventoryFailure(pb cfg.PlaybookConfig, result Result, failure error) error {
	inv := strings.TrimSpace(pb.Inventory)
	if inv == "" || strings.Contains(inv, ",") {
		// No -i argument (implicit localhost) or an inline host list.
		return failure
	}
	path := pb.InventoryPath()
	if _, err := os.Stat(path); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return failure
	}
	invErr := fmt.Errorf("inventory %s does not exist", path)
	if failure == nil {
		return withDisplayTail(invErr, result.DisplayTail)
	}
	if strings.Contains(failure.Error(), invErr.Error()) {
		return failure
	}
	return withDisplayTail(fmt.Errorf("%v; %w", invErr, failure), result.DisplayTail)
}

// withDisplayTail appends the run's captured output to a transport/setup error
// when not already present; the explanation may only be in the display tail.
func withDisplayTail(err error, tail string) error {
	tail = strings.TrimSpace(tail)
	if tail == "" || strings.Contains(err.Error(), tail) {
		return err
	}
	return fmt.Errorf("%w; last output:\n%s", err, tail)
}

// failureMessage is the persisted form of a run failure.
func failureMessage(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// logTaskEvents emits one structured event per task, grouping Ansible's
// per-host results by task; failures additionally carry the play-level log.
func (a *Applier) logTaskEvents(pb cfg.PlaybookConfig, runID uuid.UUID, tasks []TaskResult, errs []store.PlaybookLog) {
	baseFields := []any{
		"run", runID,
		"project", pb.ProjectName,
		"playbook", pb.Name,
		"playbook_file", pb.PlaybookPath(),
		"inventory", pb.InventoryPath(),
	}

	// Preserve the order in which tasks first appeared.
	type taskGroup struct {
		name    string
		results []TaskResult
	}
	groups := make([]taskGroup, 0, len(tasks))
	byName := make(map[string]int, len(tasks))
	for _, ts := range tasks {
		i, ok := byName[ts.Task]
		if !ok {
			i = len(groups)
			byName[ts.Task] = i
			groups = append(groups, taskGroup{name: ts.Task})
		}
		groups[i].results = append(groups[i].results, ts)
	}

	for _, group := range groups {
		hosts := aggregateTaskHosts(group.results)
		fields := append([]any{}, baseFields...)
		fields = append(fields,
			"task", group.name,
			"hosts", hosts,
		)

		failed := false
		for _, h := range hosts {
			if h.Status == "failed" || h.Status == "unreachable" || h.Error != "" {
				failed = true
				break
			}
		}
		if failed && len(errs) > 0 {
			fields = append(fields, "error_logs", playbookLogsMarshaler(errs))
		}
		if failed {
			a.logger.Warnw("playbook task applied", fields...)
		} else {
			a.logger.Infow("playbook task applied", fields...)
		}
	}

	// Play-level errors can occur without any host/task result (for example
	// when no hosts remain), so emit them independently as well.
	for _, entry := range errs {
		fields := append([]any{}, baseFields...)
		fields = append(fields,
			"event", entry.Event,
			"message", entry.Message,
		)
		a.logger.Warnw("playbook error log", fields...)
	}
}

// prepareRun marks an enqueued run as running (or creates a running record for
// a scheduled run that had none pre-created) and returns the effective run ID
// and host limit. Store errors are only logged; the run still proceeds.
func (a *Applier) prepareRun(ctx context.Context, project, pb string, id uuid.UUID, started time.Time, check bool) (uuid.UUID, string) {
	if a.store == nil {
		return id, ""
	}
	if id == uuid.Nil {
		record := store.RunRecord{
			Project:   project,
			Playbook:  pb,
			StartedAt: started,
			State:     store.RunStateRunning,
			Check:     check,
			JobID:     jobIDFrom(ctx),
		}
		if err := a.store.CreateRun(ctx, &record); err != nil {
			a.dbLogger.Warnw("failed to create running record for scheduled run",
				"project", project, "playbook", pb, "error", err)
			return uuid.Nil, ""
		}
		return record.ID, ""
	}
	record, err := a.store.Run(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			created := store.RunRecord{
				ID:        id,
				Project:   project,
				Playbook:  pb,
				StartedAt: started,
				State:     store.RunStateRunning,
				Check:     check,
				JobID:     jobIDFrom(ctx),
			}
			if cerr := a.store.CreateRun(ctx, &created); cerr != nil {
				a.dbLogger.Warnw("failed to create running record for in-flight run", "run", id, "error", cerr)
			}
			return id, ""
		}
		a.dbLogger.Warnw("run record not found for in-flight run", "run", id, "error", err)
		return id, ""
	}
	if err := a.store.ClearRunResults(ctx, id); err != nil {
		a.dbLogger.Warnw("failed to clear stale results for run", "run", id, "error", err)
	}
	record.State = store.RunStateRunning
	record.CurrentTask = ""
	record.StartedAt = started
	record.FinishedAt = time.Time{}
	record.DurationMS = 0
	record.ErrorMessage = ""
	record.Canceled = false
	if record.JobID == "" {
		record.JobID = jobIDFrom(ctx)
	}
	if err := a.store.UpdateRun(ctx, record); err != nil {
		a.dbLogger.Warnw("failed to mark run as running", "run", id, "error", err)
	}
	return id, record.Limit
}

// hostStatus reduces a host's per-status counters to a single outcome.
func hostStatus(s HostSummary) string {
	switch {
	case s.Failed > 0:
		return "failed"
	case s.Unreachable > 0:
		return "unreachable"
	case s.Changed > 0:
		return "changed"
	}
	return "ok"
}

// synthesizeHostSummaries builds per-host summaries from streamed task results
// when a run ends before Ansible emits a play recap (e.g. a mid-run worker
// crash or cancellation).
func synthesizeHostSummaries(tasks []TaskResult) []HostSummary {
	byHost := make(map[string]*HostSummary)
	order := make([]string, 0)
	for _, t := range tasks {
		if t.Host == "" {
			continue
		}
		s, ok := byHost[t.Host]
		if !ok {
			s = &HostSummary{Host: t.Host}
			byHost[t.Host] = s
			order = append(order, t.Host)
		}
		switch t.Status {
		case "ok":
			s.Ok++
		case "changed":
			s.Changed++
		case "failed":
			s.Failed++
		case "unreachable":
			s.Unreachable++
		case "skipped":
			s.Skipped++
		case "rescued":
			s.Rescued++
		case "ignored":
			s.Ignored++
		}
	}
	out := make([]HostSummary, 0, len(order))
	for _, host := range order {
		out = append(out, *byHost[host])
	}
	return out
}
