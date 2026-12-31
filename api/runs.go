package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/google/uuid"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/queue"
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
	Status   string    `json:"status"`
	RunID    uuid.UUID `json:"run_id"`
	Project  string    `json:"project"`
	Playbook string    `json:"playbook"`
	Check    bool      `json:"check,omitempty"`
	Comment  string    `json:"comment,omitempty"`
	Limit    string    `json:"limit,omitempty"`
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

// triggerRun creates the run record before enqueuing its job, so a worker marks
// that exact record; limit is normally empty (host-scoped triggers pass the host).
func (s *Server) triggerRun(c *echo.Context, limit string) error {
	if err := s.requirePlaybook(c); err != nil {
		return err
	}
	if s.ctl.Store == nil {
		return probRunHistoryStoreUnavailable.new()
	}
	if s.ctl.Enqueuer == nil {
		return probRunTriggeringUnavailable.new()
	}

	req, err := bindRunTrigger(c)
	if err != nil {
		return probInvalidRequest.new(err)
	}
	req.Comment = strings.TrimSpace(req.Comment)
	req.Limit = strings.TrimSpace(req.Limit)
	if limit != "" {
		req.Limit = limit
	}

	project, playbook := c.Param("project"), c.Param("playbook")
	record, err := controller.TriggerRun(c.Request().Context(), s.ctl.Store, s.ctl.Enqueuer,
		controller.RunRequest{Project: project, Playbook: playbook,
			Comment: req.Comment, Limit: req.Limit, Check: req.Check},
		s.logger)
	if err != nil {
		return mapErr(err, queue.ErrRunInFlight,
			probConflict.new(fmt.Sprintf("a run of %s/%s is already in flight", project, playbook)))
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

// patchRun applies an RFC 6902 JSON Patch to a run. Only transitioning /state
// to "cancelled" is supported; it asks the queue to cancel its River job (if
// any) and marks the run cancelled in the store.
func (s *Server) patchRun(c *echo.Context, host string) error {
	body, err := io.ReadAll(c.Request().Body)
	if err != nil {
		return probInvalidJSONPatch.new("cannot read request body")
	}
	var ops []patchOperation
	if err := json.Unmarshal(body, &ops); err != nil {
		return probInvalidJSONPatch.new(fmt.Sprintf("invalid JSON Patch: %v", err))
	}
	patch, err := jsonpatch.DecodePatch(body)
	if err != nil {
		return probInvalidJSONPatch.new(fmt.Sprintf("invalid JSON Patch: %v", err))
	}
	updated, err := patch.Apply([]byte(`{"state":""}`))
	if err != nil {
		return probInvalidJSONPatch.new(fmt.Sprintf("invalid JSON Patch: %v", err))
	}
	var fields map[string]any
	if err := json.Unmarshal(updated, &fields); err != nil {
		return probInvalidJSONPatch.new(fmt.Sprintf("invalid JSON Patch: %v", err))
	}
	for key := range fields {
		if key != "state" {
			return probInvalidJSONPatch.new(fmt.Sprintf("unsupported JSON Patch path %q", "/"+key))
		}
	}
	state, _ := fields["state"].(string)
	if state != store.RunStateCancelled {
		return probInvalidJSONPatch.new(fmt.Sprintf("state must be %q", store.RunStateCancelled))
	}

	run, err := s.scopedRunDetail(c, host)
	if err != nil {
		return err
	}
	if isTerminalRunState(run.State) {
		return probConflict.new(fmt.Sprintf("run %s is already %s", run.ID, run.State))
	}
	if run.JobID != "" {
		if canceler, ok := s.ctl.Enqueuer.(queue.RunCanceler); ok {
			if err := canceler.CancelRun(c.Request().Context(), run.JobID); err != nil {
				return probInternal.new(err)
			}
		}
	}
	now := time.Now().UTC()
	run.State = store.RunStateCancelled
	run.Canceled = true
	if run.FinishedAt.IsZero() {
		run.FinishedAt = now
	}
	if !run.StartedAt.IsZero() && run.DurationMS == 0 {
		run.DurationMS = run.FinishedAt.Sub(run.StartedAt).Milliseconds()
	}
	if err := s.ctl.Store.UpdateRun(c.Request().Context(), run); err != nil {
		return mapErr(err, store.ErrNotFound, probUnknownRun.new(fmt.Sprintf("unknown run %s", run.ID)))
	}
	return c.JSON(http.StatusOK, newRunMeta(run))
}

// PatchProjectRun godoc
//
// @ID      patch_projects_project_runs_run
// @Summary Update a project run with JSON Patch (cancel an in-flight run)
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project name"
// @Param   run path string true "Run ID"
// @Param   request body []patchOperation true "JSON Patch operations on /state"
// @Success 200 {object} runMeta "Updated run metadata"
// @Failure 400 {object} apiError "invalid patch or run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "insufficient role"
// @Failure 404 {object} apiError "unknown project or run"
// @Failure 409 {object} apiError "run is already finished"
// @Router  /api/v1/projects/{project}/runs/{run} [patch]
func (s *Server) PatchProjectRun(c *echo.Context) error { return s.patchRun(c, "") }

// PatchPlaybookRun godoc
//
// @ID      patch_projects_project_playbooks_playbook_runs_run
// @Summary Update a playbook run with JSON Patch (cancel an in-flight run)
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project name"
// @Param   playbook path string true "Playbook name"
// @Param   run path string true "Run ID"
// @Param   request body []patchOperation true "JSON Patch operations on /state"
// @Success 200 {object} runMeta "Updated run metadata"
// @Failure 400 {object} apiError "invalid patch or run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "insufficient role"
// @Failure 404 {object} apiError "unknown project, playbook or run"
// @Failure 409 {object} apiError "run is already finished"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/runs/{run} [patch]
func (s *Server) PatchPlaybookRun(c *echo.Context) error { return s.patchRun(c, "") }

// PatchHostRun godoc
//
// @ID      patch_projects_project_playbooks_playbook_hosts_host_runs_run
// @Summary Update a host run with JSON Patch (cancel an in-flight run)
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project name"
// @Param   playbook path string true "Playbook name"
// @Param   host path string true "Host name"
// @Param   run path string true "Run ID"
// @Param   request body []patchOperation true "JSON Patch operations on /state"
// @Success 200 {object} runMeta "Updated run metadata"
// @Failure 400 {object} apiError "invalid patch or run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "insufficient role"
// @Failure 404 {object} apiError "unknown project, playbook, host or run"
// @Failure 409 {object} apiError "run is already finished"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs/{run} [patch]
func (s *Server) PatchHostRun(c *echo.Context) error { return s.patchRun(c, c.Param("host")) }

// scopedRunDetail loads one run, checks it belongs to the current project (and playbook
// when :playbook is present), and — when host is set — requires a per-host result for host.
func (s *Server) scopedRunDetail(c *echo.Context, host string) (store.RunRecord, error) {
	playbook := c.Param("playbook")
	if playbook != "" {
		if err := s.requirePlaybook(c); err != nil {
			return store.RunRecord{}, err
		}
	} else if _, err := s.requireProject(c); err != nil {
		return store.RunRecord{}, err
	}
	if s.ctl.Store == nil {
		return store.RunRecord{}, probRunHistoryStoreUnavailable.new()
	}
	id, err := uuid.Parse(c.Param("run"))
	if err != nil {
		return store.RunRecord{}, probInvalidRunID.new(c.Param("run"))
	}
	run, err := s.ctl.Store.Run(c.Request().Context(), id)
	if err != nil {
		return store.RunRecord{}, mapErr(err, store.ErrNotFound, probUnknownRun.new(fmt.Sprintf("unknown run %s", id)))
	}
	project := c.Param("project")
	if run.Project != project || (playbook != "" && run.Playbook != playbook) {
		if playbook != "" {
			return store.RunRecord{}, probUnknownRun.new(
				fmt.Sprintf("run %s does not belong to project %q / playbook %q", id, project, playbook))
		}
		return store.RunRecord{}, probUnknownRun.new(
			fmt.Sprintf("run %s does not belong to project %q", id, project))
	}
	if host != "" {
		// A host-scoped trigger stores the host as the run's limit, so a
		// queued run is already reachable before its per-host recap exists.
		found := run.Limit == host
		if !found {
			hostRuns, err := s.ctl.Store.HostRuns(c.Request().Context(), host, 0)
			if err != nil {
				return store.RunRecord{}, probInternal.new(err)
			}
			for _, hr := range hostRuns {
				if hr.RunID == id && hr.Project == project && hr.Playbook == playbook {
					found = true
					break
				}
			}
		}
		if !found {
			hasTasks, err := s.ctl.Store.HasHostTaskRuns(c.Request().Context(), id, project, playbook, host)
			if err != nil {
				return store.RunRecord{}, probInternal.new(err)
			}
			found = hasTasks
		}
		if !found {
			return store.RunRecord{}, probUnknownRun.new(fmt.Sprintf("run %s has no result for host %q", id, host))
		}
	}
	return run, nil
}

// runMeta is one run's aggregate metadata without its per-task list.
type runMeta struct {
	runInfo
	Project      string `json:"project"`
	ChangedHosts int    `json:"changed_hosts"`
	Canceled     bool   `json:"canceled,omitempty"`
	Inventory    string `json:"inventory,omitempty"`
	Error        string `json:"error,omitempty"`
}

// runDetailResponse is one run's full payload: metadata plus per-task results.
// Tasks is never nil; runs without results carry an empty list.
type runDetailResponse struct {
	runMeta
	Tasks []store.TaskRunRecord `json:"tasks"`
}

func newRunMeta(run store.RunRecord) runMeta {
	return runMeta{
		runInfo:      newRunInfo(run),
		Project:      run.Project,
		ChangedHosts: run.ChangedHosts,
		Canceled:     run.Canceled,
		Error:        run.ErrorMessage,
	}
}

// tasksForHost keeps only tasks recorded for host (empty host keeps all, as the
// playbook-scoped URLs use); runs store tasks for every host they touched.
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
		runMeta: newRunMeta(run),
		Tasks:   tasks,
	}
}

// runTasksOf loads the per-task results of one already-validated run.
func (s *Server) runTasksOf(c *echo.Context, run store.RunRecord) ([]store.TaskRunRecord, error) {
	tasks, err := s.ctl.Store.RunTasks(c.Request().Context(), run.ID)
	if err != nil {
		return nil, mapErr(err, store.ErrNotFound, probUnknownRun.new(fmt.Sprintf("unknown run %s", run.ID)))
	}
	return tasks, nil
}

// serveRunDetail loads a scoped run and its tasks, returning JSON or streaming
// live updates via Server-Sent Events when requested (?sse=true or Accept: text/event-stream).
func (s *Server) serveRunDetail(c *echo.Context, host string) error {
	sse, err := wantsSSE(c.Request())
	if err != nil {
		return err
	}
	run, err := s.scopedRunDetail(c, host)
	if err != nil {
		return err
	}
	if sse {
		return s.streamRun(c, run, host, true)
	}
	c.Response().Header().Add("Vary", "Accept")
	tasks, err := s.runTasksOf(c, run)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, newRunDetail(run, tasks, host))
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
// @Success 200 {object} listPage[runInfo] "Runs"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project or playbook"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/runs [get]
func (s *Server) PlaybookRuns(c *echo.Context) error {
	if err := s.requirePlaybook(c); err != nil {
		return err
	}
	return s.listRuns(c, c.Param("project"), c.Param("playbook"))
}

// listRuns returns the paginated run history of one project, optionally
// restricted to one playbook, newest first.
func (s *Server) listRuns(c *echo.Context, project, playbook string) error {
	if s.ctl.Store == nil {
		return probRunHistoryStoreUnavailable.new()
	}
	runs, err := s.ctl.Store.ListRuns(c.Request().Context(), 0)
	if err != nil {
		return probInternal.new(err)
	}
	infos := make([]runInfo, 0, len(runs))
	for _, run := range runs {
		if run.Project != project || (playbook != "" && run.Playbook != playbook) {
			continue
		}
		infos = append(infos, newRunInfo(run))
	}
	return writePage(c, infos, defaultListLimit, func(run runInfo) string { return run.ID.String() })
}

// PlaybookRun godoc
//
// @ID      get_playbooks_playbook_runs_run
// @Summary One run of one playbook with its per-task results
// @Tags    runs
// @Produce json,text/event-stream
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   run path string true "Run ID (UUID)"
// @Param   sse query bool false "Stream live run and task updates as Server-Sent Events (also enabled by Accept: text/event-stream)"
// @Param   after query uint64 false "When streaming (SSE), emit only tasks with ID greater than this value (also honors Last-Event-ID)"
// @Success 200 {object} runDetailResponse "Run with task results (or text/event-stream with run, task and done events)"
// @Failure 400 {object} apiError "invalid run ID or query parameter"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown run"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/runs/{run} [get]
func (s *Server) PlaybookRun(c *echo.Context) error {
	return s.serveRunDetail(c, "")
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
// @Produce json,text/event-stream
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   host path string true "Inventory host name"
// @Param   run path string true "Run ID (UUID)"
// @Param   sse query bool false "Stream live run and task updates as Server-Sent Events (also enabled by Accept: text/event-stream)"
// @Param   after query uint64 false "When streaming (SSE), emit only tasks with ID greater than this value (also honors Last-Event-ID)"
// @Success 200 {object} runDetailResponse "Run with the host's task results (or text/event-stream with run, task and done events)"
// @Failure 400 {object} apiError "invalid run ID or query parameter"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown run or host"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs/{run} [get]
func (s *Server) HostRun(c *echo.Context) error {
	return s.serveRunDetail(c, c.Param("host"))
}

// runTasks lists the per-task results of one run after verifying the scope of
// the run detail URL, or streams them via SSE when requested.
func (s *Server) runTasks(c *echo.Context, host string) error {
	sse, err := wantsSSE(c.Request())
	if err != nil {
		return err
	}
	run, err := s.scopedRunDetail(c, host)
	if err != nil {
		return err
	}
	if sse {
		return s.streamRun(c, run, host, false)
	}
	c.Response().Header().Add("Vary", "Accept")
	tasks, err := s.runTasksOf(c, run)
	if err != nil {
		return err
	}
	tasks = tasksForHost(tasks, host)
	if tasks == nil {
		tasks = []store.TaskRunRecord{}
	}
	return writePage(c, tasks, defaultListLimit, func(task store.TaskRunRecord) uint64 { return task.ID })
}

// PlaybookRunTasks godoc
//
// @ID      get_playbooks_playbook_runs_run_tasks
// @Summary Task results of one playbook run
// @Tags    runs
// @Produce json,text/event-stream
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   run path string true "Run ID (UUID)"
// @Param   limit query int false "Maximum number of tasks" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Param   sse query bool false "Stream live task results as Server-Sent Events (also enabled by Accept: text/event-stream)"
// @Param   after query uint64 false "When streaming (SSE), emit only tasks with ID greater than this value (also honors Last-Event-ID)"
// @Success 200 {object} listPage[store.TaskRunRecord] "Tasks (or text/event-stream with task and done events)"
// @Failure 400 {object} apiError "invalid limit, cursor, query parameter or run ID"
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
// @Summary Task results of one host-scoped run
// @Tags    hosts
// @Produce json,text/event-stream
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   host path string true "Inventory host name"
// @Param   run path string true "Run ID (UUID)"
// @Param   limit query int false "Maximum number of tasks" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Param   sse query bool false "Stream live task results as Server-Sent Events (also enabled by Accept: text/event-stream)"
// @Param   after query uint64 false "When streaming (SSE), emit only tasks with ID greater than this value (also honors Last-Event-ID)"
// @Success 200 {object} listPage[store.TaskRunRecord] "Tasks (or text/event-stream with task and done events)"
// @Failure 400 {object} apiError "invalid limit, cursor, query parameter or run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown run or host"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs/{run}/tasks [get]
func (s *Server) HostRunTasks(c *echo.Context) error {
	return s.runTasks(c, c.Param("host"))
}

func (s *Server) taskChanges(c *echo.Context, host string) error {
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	r := c.Request()
	project := c.Param("project")
	playbook := c.Param("playbook")
	taskFilter := r.URL.Query().Get("task")
	changes, err := s.ctl.Store.TaskChanges(r.Context(), project, playbook, host, taskFilter, 500)
	if err != nil {
		return probInternal.new(err)
	}
	if changes == nil {
		changes = []store.TaskRunRecord{}
	}
	return writePage(c, changes, defaultListLimit, func(task store.TaskRunRecord) uint64 { return task.ID })
}

// PlaybookChanges godoc
//
// @ID      get_playbooks_playbook_changes
// @Summary Recent changed task results for one playbook
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   task query string false "Case-insensitive substring filter on task name"
// @Param   limit query int false "Maximum number of task changes" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} listPage[store.TaskRunRecord] "Task changes"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/changes [get]
func (s *Server) PlaybookChanges(c *echo.Context) error {
	return s.taskChanges(c, "")
}

// HostChanges godoc
//
// @ID      get_playbooks_playbook_hosts_host_changes
// @Summary Recent changed task results for one host in a playbook
// @Tags    hosts
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   host path string true "Inventory host name"
// @Param   task query string false "Case-insensitive substring filter on task name"
// @Param   limit query int false "Maximum number of task changes" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} listPage[store.TaskRunRecord] "Task changes"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/changes [get]
func (s *Server) HostChanges(c *echo.Context) error {
	return s.taskChanges(c, c.Param("host"))
}
