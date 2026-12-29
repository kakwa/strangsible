// Package ansible_playbook_wrapper runs Ansible playbooks and records their
// results: run metadata, per-host recap lines and per-task change traces.
package ansible_playbook_wrapper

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
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// Executor runs one playbook and reports its outcome: exit code, callback
// results and errors. externalFacts injects stored host facts into the run.
type Executor interface {
	RunPlaybook(ctx context.Context, project, scope, workingDir string, externalFacts bool, args ...string) (Result, error)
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

// Ansible applies playbooks for every configured project by dispatching each
// run to a worker process and records the results in a model.
type Ansible struct {
	mu       sync.RWMutex
	projects map[string]cfg.ProjectConfig
	exec     Executor
	store    store.Store
	logger   *zap.SugaredLogger
	dbLogger *zap.SugaredLogger
}

// NewAnsible returns an Applier for the given projects. Runs are executed by
// the given executor (a pool of worker processes in production).
func NewAnsible(projects []cfg.ProjectConfig, exec Executor, st store.Store, logger *zap.Logger) *Ansible {
	a := &Ansible{
		projects: map[string]cfg.ProjectConfig{},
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

// UpdateProjects updates the configured projects, e.g. after a git sync has
// reloaded a project's .strangsible.yml.
func (a *Ansible) UpdateProjects(projects []cfg.ProjectConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range projects {
		a.projects[t.Name] = t
	}
}

// ProjectNames returns the names of all configured projects, sorted.
func (a *Ansible) ProjectNames() []string {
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
func (a *Ansible) Project(name string) (cfg.ProjectConfig, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t, ok := a.projects[name]
	return t, ok
}

// Playbooks returns the names of the configured jobs of one project.
func (a *Ansible) Playbooks(project string) []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t, ok := a.projects[project]
	if !ok {
		return nil
	}
	names := make([]string, 0, len(t.Playbooks))
	for _, pb := range t.Playbooks {
		names = append(names, pb.Name)
	}
	return names
}

// KnownPlaybook reports whether name is one of the project's job names.
func (a *Ansible) KnownPlaybook(project, name string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t, ok := a.projects[project]
	if !ok {
		return false
	}
	_, found := t.Playbook(name)
	return found
}

// RunCycle runs every playbook of every project in order and records the
// results. It returns the first error; later playbooks still run.
func (a *Ansible) RunCycle(ctx context.Context) error {
	a.mu.RLock()
	projects := make([]cfg.ProjectConfig, 0, len(a.projects))
	for _, t := range a.projects {
		projects = append(projects, t)
	}
	a.mu.RUnlock()
	sort.Slice(projects, func(i, j int) bool { return projects[i].Name < projects[j].Name })

	var firstErr error
	for _, t := range projects {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.runTarget(ctx, t); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			a.logger.Errorw("project cycle failed", "project", t.Name, "error", err)
		}
	}
	return firstErr
}

// Trigger runs one named job now, blocking until it finishes. Runs dispatched
// through different workers may overlap with an in-progress cycle.
func (a *Ansible) Trigger(ctx context.Context, project, name string) error {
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
	return a.runTarget(ctx, t, pb)
}

// runTarget runs the project's playbooks (or one, when specified) on a
// snapshot safe without a.mu; returns the first error, later playbooks run.
func (a *Ansible) runTarget(ctx context.Context, t cfg.ProjectConfig, only ...cfg.PlaybookConfig) error {
	playbooks := t.Playbooks
	if len(only) > 0 {
		playbooks = only
	}

	var targetErr error
	for _, pb := range playbooks {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The bridge carries no scope information, so mark which SSH
		// manager serves this job; every job runs through strangsible_ssh.
		sshScope := pb.SSHKey()
		a.logger.Infow("running playbook",
			"project", t.Name,
			"playbook", pb.Name,
			"file", pb.PlaybookPath(),
		)
		if err := a.runPlaybook(ctx, t, pb, sshScope); err != nil {
			a.logger.Errorw("playbook failed",
				"project", t.Name,
				"playbook", pb.Name,
				"error", err,
			)
			if targetErr == nil {
				targetErr = err
			}
		}
	}
	return targetErr
}

// runPlaybook dispatches one playbook and persists its structured results.
// The display tail only explains failures; it is never parsed for results.
func (a *Ansible) runPlaybook(ctx context.Context, project cfg.ProjectConfig, pb cfg.PlaybookConfig, sshScope string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	id := runIDFrom(ctx)
	started := time.Now().UTC()
	limit := a.prepareRun(ctx, id, started)
	check := checkFrom(ctx)
	result, runErr := a.exec.RunPlaybook(ctx, project.Name, sshScope, pb.WorkingDir, pb.ExternalFacts, pb.ArgsWithLimit(check, limit)...)
	finished := time.Now().UTC()

	summaries, tasks := result.Hosts, result.Tasks
	a.logTaskEvents(pb, id, tasks, result.Errors)

	state := store.RunStateCompleted
	canceled := false
	if ctx.Err() != nil {
		state = store.RunStateCancelled
		canceled = true
	}

	changedHosts, failedHosts, unreachableHosts := 0, 0, 0
	hostRuns := make([]store.HostRunRecord, 0, len(summaries))
	for _, s := range summaries {
		status := hostStatus(s)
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

	taskStates := make([]store.TaskStateRecord, 0, len(tasks))
	for _, ts := range tasks {
		taskStates = append(taskStates, store.TaskStateRecord{
			Project:   pb.ProjectName,
			Host:      ts.Host,
			Task:      ts.Task,
			Status:    ts.Status,
			LastRunAt: finished,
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
		Run:   run,
		Hosts: hostRuns,
		Tasks: taskStates,
		Facts: result.Facts,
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
		err = playbookError(result)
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

// playbookError renders a non-zero exit code with the display tail so the
// failure is diagnosable from the error alone; the tail may be empty.
func playbookError(result Result) error {
	tail := strings.TrimSpace(result.DisplayTail)
	if tail == "" {
		return fmt.Errorf("ansible-playbook exited with code %d", result.ExitCode)
	}
	return fmt.Errorf("ansible-playbook exited with code %d; last output:\n%s", result.ExitCode, tail)
}

// logTaskEvents emits one structured event per task, grouping Ansible's
// per-host results by task; failures additionally carry the play-level log.
func (a *Ansible) logTaskEvents(pb cfg.PlaybookConfig, runID uuid.UUID, tasks []TaskResult, errs []store.PlaybookLog) {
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
			fields = append(fields, "error_logs", playbookLogArray(errs))
		}
		if failed {
			a.logger.Errorw("playbook task applied", fields...)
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
		a.logger.Errorw("playbook error log", fields...)
	}
}

// prepareRun marks the enqueued run as running and returns its host pattern;
// a missing record or store error is only logged, the run still proceeds.
func (a *Ansible) prepareRun(ctx context.Context, id uuid.UUID, started time.Time) string {
	if id == uuid.Nil || a.store == nil {
		return ""
	}
	record, err := a.store.Run(ctx, id)
	if err != nil {
		a.dbLogger.Warnw("run record not found for in-flight run", "run", id, "error", err)
		return ""
	}
	record.State = store.RunStateRunning
	record.StartedAt = started
	if err := a.store.UpdateRun(ctx, record); err != nil {
		a.dbLogger.Warnw("failed to mark run as running", "run", id, "error", err)
	}
	return record.Limit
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
