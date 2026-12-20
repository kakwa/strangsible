package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kakwa/strangsible/controller/jobqueue"
	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

// runTriggerRequest is the optional body of a manual run trigger. An empty
// body is accepted and triggers a normal run of the scoped playbook.
type runTriggerRequest struct {
	Comment string `json:"comment,omitempty"`
	Check   bool   `json:"check,omitempty"`
	// Limit is an Ansible host pattern. The host-scoped endpoint ignores it
	// and always uses the host from the URL.
	Limit string `json:"limit,omitempty"`
}

// runTriggerResponse confirms that a run record was created and its queue job
// was inserted.
type runTriggerResponse struct {
	Status   string `json:"status"`
	RunID    uint64 `json:"run_id"`
	Project  string `json:"project"`
	Playbook string `json:"playbook"`
	Check    bool   `json:"check,omitempty"`
	Comment  string `json:"comment,omitempty"`
	Limit    string `json:"limit,omitempty"`
}

// bindRunTrigger decodes an optional JSON body. Missing bodies are valid; a
// malformed body is not.
func bindRunTrigger(c *echo.Context) (runTriggerRequest, error) {
	var req runTriggerRequest
	if err := c.Bind(&req); err != nil && !errors.Is(err, io.EOF) {
		return req, err
	}
	return req, nil
}

// triggerRun creates the run record before enqueueing its job, so a worker can
// mark that exact record as running. limit is normally empty; a host-scoped
// trigger passes the host from the URL.
func (s *Server) triggerRun(c *echo.Context, limit string) error {
	if err := s.requirePlaybook(c); err != nil {
		return err
	}
	if s.ctl.Store == nil {
		return errRunHistoryStoreUnavailable()
	}
	if s.ctl.Enqueuer == nil {
		return errRunTriggeringUnavailable()
	}

	req, err := bindRunTrigger(c)
	if err != nil {
		return errInvalidRequest(err.Error())
	}
	req.Comment = strings.TrimSpace(req.Comment)
	req.Limit = strings.TrimSpace(req.Limit)
	if limit != "" {
		req.Limit = limit
	}

	project, playbook := c.Param("project"), c.Param("playbook")
	record := store.RunRecord{
		Project:  project,
		Playbook: playbook,
		Comment:  req.Comment,
		Limit:    req.Limit,
		Check:    req.Check,
		State:    store.RunStateQueued,
	}
	// Link the run to its project row so deleting the project removes
	// the run history. The scope check above guarantees the pair is
	// configured; if the row is missing (sync not run yet) CreateRun falls
	// back to creating it.
	if id, err := s.ctl.Store.ProjectID(c.Request().Context(), project); err == nil {
		record.ProjectID = &id
	}
	if err := s.ctl.Store.CreateRun(c.Request().Context(), &record); err != nil {
		return errInternal(err)
	}
	jobID, err := s.ctl.Enqueuer.EnqueueRun(c.Request().Context(), project, playbook, record.ID, req.Check)
	if err != nil {
		if errors.Is(err, jobqueue.ErrRunInFlight) {
			// The record was reserved for a job that will never run. Drop
			// it: retention pruning keeps queued runs forever, so leaving
			// it would pollute the run history.
			s.dropOrphanedRun(c.Request().Context(), record.ID)
			return errConflict(fmt.Sprintf("a run of %s/%s is already in flight", project, playbook))
		}
		return errInternal(err)
	}
	record.JobID = jobID
	if err := s.ctl.Store.UpdateRun(c.Request().Context(), record); err != nil {
		if s.logger != nil {
			s.logger.Warnw("failed to store job ID for manual run",
				"run", record.ID, "error", err)
		}
	}

	return c.JSON(http.StatusAccepted, runTriggerResponse{
		Status:   store.RunStateQueued,
		RunID:    record.ID,
		Project:  project,
		Playbook: playbook,
		Check:    req.Check,
		Comment:  req.Comment,
		Limit:    req.Limit,
	})
}

// dropOrphanedRun removes a run record whose queue job was never inserted.
// A failure here only leaves a queued record behind; it must not mask the
// error the caller is answering with.
func (s *Server) dropOrphanedRun(ctx context.Context, runID uint64) {
	if err := s.ctl.Store.DeleteRun(ctx, runID); err != nil && !errors.Is(err, store.ErrNotFound) {
		if s.logger != nil {
			s.logger.Warnw("failed to drop run record of a rejected run",
				"run", runID, "error", err)
		}
	}
}

// scopedRunDetail loads one run and checks that it belongs to the current
// project/playbook. When host is set, the run must also have a per-host
// result for that host.
func (s *Server) scopedRunDetail(c *echo.Context, host string) (store.RunRecord, error) {
	if err := s.requirePlaybook(c); err != nil {
		return store.RunRecord{}, err
	}
	if s.ctl.Store == nil {
		return store.RunRecord{}, errRunHistoryStoreUnavailable()
	}
	id, err := strconv.ParseUint(c.Param("run"), 10, 64)
	if err != nil {
		return store.RunRecord{}, errInvalidRunID(c.Param("run"))
	}
	run, err := s.ctl.Store.Run(c.Request().Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.RunRecord{}, errUnknownRun(fmt.Sprintf("unknown run %d", id))
		}
		return store.RunRecord{}, errInternal(err)
	}
	project, playbook := c.Param("project"), c.Param("playbook")
	if run.Project != project || run.Playbook != playbook {
		return store.RunRecord{}, errUnknownRun(
			fmt.Sprintf("run %d does not belong to project %q / playbook %q", id, project, playbook))
	}
	if host != "" {
		// A host-scoped trigger stores the host as the run's limit, so a
		// queued run is already reachable before its per-host recap exists.
		found := run.Limit == host
		if !found {
			hostRuns, err := s.ctl.Store.HostRuns(c.Request().Context(), host, 0)
			if err != nil {
				return store.RunRecord{}, errInternal(err)
			}
			for _, hr := range hostRuns {
				if hr.RunID == id && hr.Project == project && hr.Playbook == playbook {
					found = true
					break
				}
			}
		}
		if !found {
			return store.RunRecord{}, errUnknownRun(fmt.Sprintf("run %d has no result for host %q", id, host))
		}
	}
	return run, nil
}

// runDetailResponse is the full payload of one run: the run metadata plus the
// per-task results recorded while it ran. Tasks is never nil; runs without
// results (queued, or nothing recorded) carry an empty list.
type runDetailResponse struct {
	ID               uint64                `json:"id"`
	Project          string                `json:"project"`
	Playbook         string                `json:"playbook"`
	StartedAt        time.Time             `json:"started_at"`
	FinishedAt       time.Time             `json:"finished_at"`
	DurationMS       int64                 `json:"duration_ms"`
	ExitCode         int                   `json:"exit_code"`
	Success          bool                  `json:"success"`
	Hosts            int                   `json:"hosts"`
	ChangedHosts     int                   `json:"changed_hosts"`
	FailedHosts      int                   `json:"failed_hosts"`
	UnreachableHosts int                   `json:"unreachable_hosts"`
	State            string                `json:"state,omitempty"`
	Canceled         bool                  `json:"canceled,omitempty"`
	Check            bool                  `json:"check,omitempty"`
	Comment          string                `json:"comment,omitempty"`
	Limit            string                `json:"limit,omitempty"`
	Inventory        string                `json:"inventory,omitempty"`
	Error            string                `json:"error,omitempty"`
	Tasks            []store.TaskRunRecord `json:"tasks"`
}

// tasksForHost keeps only the tasks recorded for host. An empty host keeps all
// tasks; that is what the playbook-scoped URLs use. The run's tasks are stored
// for every host it touched, so host-scoped URLs must filter them here.
func tasksForHost(tasks []store.TaskRunRecord, host string) []store.TaskRunRecord {
	if host == "" {
		return tasks
	}
	filtered := make([]store.TaskRunRecord, 0, len(tasks))
	for _, t := range tasks {
		if t.Host == host {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

// newRunDetail builds the detail payload from a run record and the per-task
// results of that run. When host is set, only that host's tasks are kept.
func newRunDetail(run store.RunRecord, tasks []store.TaskRunRecord, host string) runDetailResponse {
	tasks = tasksForHost(tasks, host)
	if tasks == nil {
		tasks = []store.TaskRunRecord{}
	}
	return runDetailResponse{
		ID: run.ID, Project: run.Project, Playbook: run.Playbook,
		StartedAt: run.StartedAt, FinishedAt: run.FinishedAt,
		DurationMS: run.DurationMS, ExitCode: run.ExitCode, Success: run.Success,
		Hosts: run.Hosts, ChangedHosts: run.ChangedHosts, FailedHosts: run.FailedHosts,
		UnreachableHosts: run.UnreachableHosts,
		State:            run.State, Canceled: run.Canceled, Check: run.Check,
		Comment: run.Comment, Limit: run.Limit, Inventory: run.Inventory,
		Error: run.ErrorMessage,
		Tasks: tasks,
	}
}

// runTasksOf loads the per-task results of one already-validated run.
func (s *Server) runTasksOf(c *echo.Context, run store.RunRecord) ([]store.TaskRunRecord, error) {
	tasks, err := s.ctl.Store.RunTasks(c.Request().Context(), run.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errUnknownRun(fmt.Sprintf("unknown run %d", run.ID))
		}
		return nil, errInternal(err)
	}
	return tasks, nil
}

// TriggerPlaybookRun godoc
//
// @ID      post_playbooks_playbook_runs
// @Summary Trigger a run of one playbook
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   request body runTriggerRequest false "optional comment, check flag and host limit"
// @Success 202 {object} runTriggerResponse "Run queued"
// @Failure 400 {object} apiError "invalid request"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project or playbook"
// @Failure 409 {object} apiError "a run of the pair is already in flight"
// @Failure 500 {object} apiError "store or queue error"
// @Failure 503 {object} apiError "run triggering unavailable"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/runs [post]
func (s *Server) TriggerPlaybookRun(c *echo.Context) error {
	return s.triggerRun(c, "")
}

// PlaybookRuns godoc
//
// @ID      get_playbooks_playbook_runs
// @Summary Run history of one playbook, newest first
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   limit query int false "Maximum number of runs" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} runListResponse "Runs"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project or playbook"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/runs [get]
func (s *Server) PlaybookRuns(c *echo.Context) error {
	if err := s.requirePlaybook(c); err != nil {
		return err
	}
	if s.ctl.Store == nil {
		return errRunHistoryStoreUnavailable()
	}
	runs, err := s.ctl.Store.ListRuns(c.Request().Context(), 0)
	if err != nil {
		return errInternal(err)
	}
	project, playbook := c.Param("project"), c.Param("playbook")
	infos := make([]runInfo, 0, len(runs))
	for _, run := range runs {
		if run.Project != project || run.Playbook != playbook {
			continue
		}
		infos = append(infos, newRunInfo(run))
	}
	page, err := paginate(c.Request(), infos, defaultListLimit,
		func(run runInfo) cursorKey { return numericKey(run.ID) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, runListResponse(page))
}

// PlaybookRun godoc
//
// @ID      get_playbooks_playbook_runs_run
// @Summary One run of one playbook with its per-task results
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   run path uint64 true "Run ID"
// @Success 200 {object} runDetailResponse "Run with task results"
// @Failure 400 {object} apiError "invalid run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown run"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/runs/{run} [get]
func (s *Server) PlaybookRun(c *echo.Context) error {
	run, err := s.scopedRunDetail(c, "")
	if err != nil {
		return err
	}
	tasks, err := s.runTasksOf(c, run)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, newRunDetail(run, tasks, ""))
}

// TriggerHostRun godoc
//
// @ID      post_playbooks_playbook_hosts_host_runs
// @Summary Trigger a playbook run restricted to one host
// @Tags    hosts
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   host path string true "Inventory host name"
// @Param   request body runTriggerRequest false "optional comment and check flag"
// @Success 202 {object} runTriggerResponse "Run queued"
// @Failure 400 {object} apiError "invalid request"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project, playbook or host"
// @Failure 500 {object} apiError "store or queue error"
// @Failure 503 {object} apiError "run triggering unavailable"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs [post]
func (s *Server) TriggerHostRun(c *echo.Context) error {
	return s.triggerRun(c, c.Param("host"))
}

// HostRun godoc
//
// @ID      get_playbooks_playbook_hosts_host_runs_run
// @Summary One run of one host for one playbook with its per-task results
// @Tags    hosts
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   host path string true "Inventory host name"
// @Param   run path uint64 true "Run ID"
// @Success 200 {object} runDetailResponse "Run with the host's task results"
// @Failure 400 {object} apiError "invalid run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown run or host"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs/{run} [get]
func (s *Server) HostRun(c *echo.Context) error {
	host := c.Param("host")
	run, err := s.scopedRunDetail(c, host)
	if err != nil {
		return err
	}
	tasks, err := s.runTasksOf(c, run)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, newRunDetail(run, tasks, host))
}

// taskRunListResponse is the list envelope of store.TaskRunRecord, shared by
// the playbook-run and host-run task endpoints.
type taskRunListResponse struct {
	Data  []store.TaskRunRecord `json:"data"`
	Links listLinks             `json:"_links"`
}

// runTasks lists the per-task results of one run after verifying the scope of
// the run detail URL.
func (s *Server) runTasks(c *echo.Context, host string) error {
	if _, err := s.scopedRunDetail(c, host); err != nil {
		return err
	}
	tasks, err := s.ctl.Store.RunTasks(c.Request().Context(), numericIDFrom(c))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownRun(fmt.Sprintf("unknown run %d", numericIDFrom(c)))
		}
		return errInternal(err)
	}
	tasks = tasksForHost(tasks, host)
	if tasks == nil {
		tasks = []store.TaskRunRecord{}
	}
	page, err := paginate(c.Request(), tasks, defaultListLimit,
		func(task store.TaskRunRecord) cursorKey { return numericKey(task.ID) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, taskRunListResponse(page))
}

// numericIDFrom parses the run ID of a scoped run URL. scopedRunDetail has
// already validated it before this helper is used.
func numericIDFrom(c *echo.Context) uint64 {
	id, _ := strconv.ParseUint(c.Param("run"), 10, 64)
	return id
}

// PlaybookRunTasks godoc
//
// @ID      get_playbooks_playbook_runs_run_tasks
// @Summary Task results of one playbook run, newest first
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   run path uint64 true "Run ID"
// @Param   limit query int false "Maximum number of tasks" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} taskRunListResponse "Tasks"
// @Failure 400 {object} apiError "invalid limit, cursor or run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown run"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/runs/{run}/tasks [get]
func (s *Server) PlaybookRunTasks(c *echo.Context) error {
	return s.runTasks(c, "")
}

// HostRunTasks godoc
//
// @ID      get_playbooks_playbook_hosts_host_runs_run_tasks
// @Summary Task results of one host-scoped run, newest first
// @Tags    hosts
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   host path string true "Inventory host name"
// @Param   run path uint64 true "Run ID"
// @Param   limit query int false "Maximum number of tasks" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} taskRunListResponse "Tasks"
// @Failure 400 {object} apiError "invalid limit, cursor or run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown run or host"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs/{run}/tasks [get]
func (s *Server) HostRunTasks(c *echo.Context) error {
	return s.runTasks(c, c.Param("host"))
}
