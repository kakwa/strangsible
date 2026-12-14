// Package ansible_playbook_wrapper runs Ansible playbooks on a schedule and
// records their results: run metadata, per-host recap lines and per-task
// change traces.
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

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// Executor runs one playbook and reports its outcome: the ansible-playbook
// exit code, the structured results recorded by the callbacks (per-host recap,
// per-task results and facts) and an error for failures outside the
// interpreter (setup, transport or a closed worker). The master's worker pool
// implements it; tests can provide their own. secrets carries the names of the
// secret documents this run declares; only the names are passed, the worker
// resolves the values. externalFacts makes the worker inject the stored facts
// of every project host into the run under the external_fact variable.
type Executor interface {
	RunPlaybook(ctx context.Context, project, scope, workingDir string, secrets []string, externalFacts bool, args ...string) (Result, error)
}

type runIDKey struct{}

// WithRunID attaches the store run ID to a run's context so the applier can
// update the record created when the job was enqueued.
func WithRunID(ctx context.Context, id uint64) context.Context {
	return context.WithValue(ctx, runIDKey{}, id)
}

func runIDFrom(ctx context.Context) uint64 {
	id, _ := ctx.Value(runIDKey{}).(uint64)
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

// RunCycle runs every playbook of every project, in order, and records the
// results. It returns the first error encountered; playbooks after a failure
// still run.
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

// Trigger runs one named job of a project now. It blocks until the run
// finishes. Runs dispatched through different workers may overlap with an
// in-progress cycle.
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

// runTarget runs the given project's playbooks (or just one, when specified)
// and records the results. The project is a snapshot, safe to run without
// holding a.mu. It returns the first error encountered; playbooks after a
// failure still run.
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
		// The worker's bridge carries no scope information, so tell it which
		// SSH manager should serve this job. Every playbook runs through the
		// strangsible_ssh connection, so every job has a scope.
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

// runPlaybook dispatches one playbook to the worker pool and persists the
// structured results it returns. The tail of the display output is kept only
// to explain failures; it is never parsed for recap lines or task outcomes.
func (a *Ansible) runPlaybook(ctx context.Context, project cfg.ProjectConfig, pb cfg.PlaybookConfig, sshScope string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	id := runIDFrom(ctx)
	started := time.Now().UTC()
	a.markRunning(ctx, id, started)
	check := checkFrom(ctx)
	limit := a.storedRunLimit(ctx, id)
	result, runErr := a.exec.RunPlaybook(ctx, project.Name, sshScope, pb.WorkingDir, pb.Secrets, pb.ExternalFacts, pb.ArgsWithLimit(check, limit)...)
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
		Inventory:        pb.Inventory,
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

// runFailure renders the reason a run failed, or nil when it succeeded. The
// message is both returned to the queue and persisted on the run record, so it
// carries the display tail that explains failures without a task result.
func runFailure(result Result, runErr error) error {
	if runErr != nil {
		err := withDisplayTail(runErr, result.DisplayTail)
		if isSSHConnectionFailure(result) {
			return fmt.Errorf("%w: %v", ErrSSHConnection, err)
		}
		return err
	}
	if result.ExitCode == 0 {
		return nil
	}
	err := playbookError(result)
	if isSSHConnectionFailure(result) {
		return fmt.Errorf("%w: %v", ErrSSHConnection, err)
	}
	return err
}

// inventoryFailure adds a missing-inventory diagnosis to a run failure. An
// Ansible inventory passed to -i may be a path (file, directory or executable
// script) or an inline comma-separated host list; only a path that does not
// exist is a strangsible-side error. Ansible silently falls back to implicit
// localhost in that case, which makes a misconfigured run look successful.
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

// withDisplayTail appends a run's captured output to a transport/setup error
// when it is not already part of the message. Runs that die inside Ansible can
// return a generic error while the explanation is only in the display output.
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

// playbookError renders a non-zero exit code together with the tail of the
// display output, so the failure is diagnosable from the returned error
// alone. The tail is empty when nothing was displayed (e.g. the run died
// before producing output).
func playbookError(result Result) error {
	tail := strings.TrimSpace(result.DisplayTail)
	if tail == "" {
		return fmt.Errorf("ansible-playbook exited with code %d", result.ExitCode)
	}
	return fmt.Errorf("ansible-playbook exited with code %d; last output:\n%s", result.ExitCode, tail)
}

// logTaskEvents emits one structured event per task. Ansible reports one
// result per host/task, so the results are grouped by task and each host keeps
// its own status (with diff/error where relevant) inside the hosts array.
// inventory and playbook_file are absolute paths; `playbook` stays the job
// name. `run` is the store run ID, matching other run logs. Failures
// additionally carry Ansible's play-level error log.
func (a *Ansible) logTaskEvents(pb cfg.PlaybookConfig, runID uint64, tasks []TaskResult, errs []store.PlaybookLog) {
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

// markRunning updates the store record created when the run was enqueued so
// the API can show it as running. A missing record or store error is only
// logged: the run itself still proceeds.
func (a *Ansible) markRunning(ctx context.Context, id uint64, started time.Time) {
	if id == 0 || a.store == nil {
		return
	}
	record, err := a.store.Run(ctx, id)
	if err != nil {
		a.dbLogger.Warnw("run record not found for in-flight run", "run", id, "error", err)
		return
	}
	record.State = store.RunStateRunning
	record.StartedAt = started
	if err := a.store.UpdateRun(ctx, record); err != nil {
		a.dbLogger.Warnw("failed to mark run as running", "run", id, "error", err)
	}
}

// storedRunLimit reads the host pattern saved when a manual run was queued.
// The queue payload intentionally stays small, so the worker looks it up by
// run ID instead of carrying mutable run metadata through River.
func (a *Ansible) storedRunLimit(ctx context.Context, id uint64) string {
	if id == 0 || a.store == nil {
		return ""
	}
	record, err := a.store.Run(ctx, id)
	if err != nil {
		a.dbLogger.Warnw("run record not found for in-flight run", "run", id, "error", err)
		return ""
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
