package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

// Playbook files are small configuration sources. Cap reads so a misconfigured
// path pointing at a huge file cannot stall the API.
const maxPlaybookFileBytes = 1 << 20

// projectFileRelativePath converts a configured playbook/inventory path into a
// path relative to the checkout root so it can be opened through os.Root.
// Config validation already rejected escaping paths; this only needs to
// preserve the same resolution (absolute as-is, otherwise relative to the
// playbook's working directory).
func projectFileRelativePath(root, workingDir, configured string) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	base := workingDir
	if base == "" {
		base = rootAbs
	}
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	path := configured
	if !filepath.IsAbs(path) {
		path = filepath.Join(baseAbs, path)
	}
	rel, err := filepath.Rel(rootAbs, path)
	if err != nil {
		return "", err
	}
	return rel, nil
}

// playbookListResponse is the list envelope of playbookInfo; the concrete
// response types named in the OpenAPI annotations exist because swag does not
// resolve generic types in @Success declarations.
type playbookListResponse struct {
	Data  []playbookInfo `json:"data"`
	Links listLinks      `json:"_links"`
}

type playbookInfo struct {
	Name             string     `json:"name"`
	Playbook         string     `json:"playbook"`
	Inventory        string     `json:"inventory"`
	LastStatus       string     `json:"last_status,omitempty"`
	LastRunID        uint64     `json:"last_run_id,omitempty"`
	LastRunAt        *time.Time `json:"last_run_at,omitempty"`
	Hosts            int        `json:"hosts"`
	FailedHosts      int        `json:"failed_hosts"`
	UnreachableHosts int        `json:"unreachable_hosts"`
}

// playbookInfos copies the configured playbooks of a project into list
// summaries, dropping the "./" prefix the configuration uses for relative
// paths.
func playbookInfos(configs []cfg.PlaybookConfig) []playbookInfo {
	pbs := make([]playbookInfo, 0, len(configs))
	for _, pb := range configs {
		pbs = append(pbs, playbookInfo{
			Name:      pb.Name,
			Playbook:  strings.TrimPrefix(pb.Playbook, "./"),
			Inventory: strings.TrimPrefix(pb.Inventory, "./"),
		})
	}
	return pbs
}

// requirePlaybook validates the {project}/{playbook} path components named in
// the URL, reporting a 404 when either is unknown.
func (s *Server) requirePlaybook(c *echo.Context) error {
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	project, playbook := c.Param("project"), c.Param("playbook")
	if s.ctl.Applier != nil && !s.ctl.Applier.KnownPlaybook(project, playbook) {
		return errUnknownPlaybook(playbook, project)
	}
	return nil
}

// ProjectPlaybooks godoc
//
// @ID      get_projects_project_playbooks
// @Summary Playbooks of this project
// @Tags    playbooks
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Param   match query string false "Case-insensitive substring match on playbook name"
// @Success 200 {object} playbookListResponse "Playbooks"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks [get]
func (s *Server) ProjectPlaybooks(c *echo.Context) error {
	r := c.Request()
	t, err := s.requireProject(c)
	if err != nil {
		return err
	}
	runs, err := s.ctl.Store.ListRuns(r.Context(), 0)
	if err != nil {
		return errInternal(err)
	}
	latest := map[string]store.RunRecord{}
	for _, run := range runs {
		if run.Project != t.Name {
			continue
		}
		if cur, ok := latest[run.Playbook]; !ok || run.FinishedAt.After(cur.FinishedAt) {
			latest[run.Playbook] = run
		}
	}
	infos := make([]playbookInfo, 0, len(t.Playbooks))
	for _, pb := range playbookInfos(t.Playbooks) {
		if !matchFilter(r, pb.Name) {
			continue
		}
		if run, ok := latest[pb.Name]; ok {
			// A run whose hosts were all unreachable has no failed hosts to
			// speak of; surface it as "unreachable" so the UI can tell that
			// the connection failed rather than the tasks.
			if run.UnreachableHosts > 0 && run.UnreachableHosts == run.Hosts {
				pb.LastStatus = "unreachable"
			} else {
				pb.LastStatus = map[bool]string{true: "ok", false: "failed"}[run.Success]
			}
			pb.LastRunID = run.ID
			at := run.FinishedAt
			pb.LastRunAt = &at
			pb.Hosts = run.Hosts
			pb.FailedHosts = run.FailedHosts
			pb.UnreachableHosts = run.UnreachableHosts
		}
		infos = append(infos, pb)
	}
	page, err := paginate(r, infos, defaultListLimit,
		func(pb playbookInfo) cursorKey { return stringKey(pb.Name) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, playbookListResponse(page))
}

// playbookFileResponse is the raw configuration source behind a playbook or
// inventory entry. Path is the configured path (as shown in the UI), not an
// absolute filesystem path.
type playbookFileResponse struct {
	Playbook string `json:"playbook"`
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	Content  string `json:"content"`
}

// PlaybookFile godoc
//
// @ID      get_projects_project_playbooks_playbook_files_kind
// @Summary Content of a playbook or inventory file
// @Description Reads a file configured for the named playbook. Only the configured playbook/inventory paths can be requested.
// @Tags    playbooks
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook name"
// @Param   kind path string true "File kind" Enums(playbook, inventory)
// @Success 200 {object} playbookFileResponse
// @Failure 400 {object} apiError "invalid file kind"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project, playbook or file"
// @Failure 413 {object} apiError "file too large"
// @Failure 500 {object} apiError "could not read file"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/files/{kind} [get]
func (s *Server) PlaybookFile(c *echo.Context) error {
	t, err := s.requireProject(c)
	if err != nil {
		return err
	}
	name := c.Param("playbook")
	pb, ok := t.Playbook(name)
	if !ok {
		return errUnknownPlaybook(name, t.Name)
	}

	kind := c.Param("kind")
	var configuredPath, resolvedPath string
	switch kind {
	case "playbook":
		configuredPath, resolvedPath = pb.Playbook, pb.PlaybookPath()
	case "inventory":
		configuredPath, resolvedPath = pb.Inventory, pb.InventoryPath()
	default:
		return errInvalidRequest(fmt.Sprintf("unknown file kind %q", kind))
	}
	if resolvedPath == "" {
		return errNoFileConfigured(fmt.Sprintf("no %s configured for playbook %q", kind, name))
	}

	// Re-check containment at open time: a git sync (or any filesystem change)
	// may have replaced a directory with a symlink since config validation.
	// os.Root refuses paths that escape the checkout through ".." or symlinks.
	root, err := os.OpenRoot(t.Path)
	if err != nil {
		return errInternal(err)
	}
	defer func() { _ = root.Close() }()
	relPath, err := projectFileRelativePath(t.Path, pb.WorkingDir, configuredPath)
	if err != nil {
		return errInvalidRequest(err.Error())
	}
	f, err := root.Open(relPath)
	if err != nil {
		if os.IsNotExist(err) {
			return errNoFileConfigured(err.Error())
		}
		return errInternal(err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxPlaybookFileBytes+1))
	if err != nil {
		return errInternal(err)
	}
	if len(data) > maxPlaybookFileBytes {
		return errFileTooLarge(fmt.Sprintf("%s exceeds the %d byte limit", kind, maxPlaybookFileBytes))
	}

	return c.JSON(http.StatusOK, playbookFileResponse{
		Playbook: name,
		Kind:     kind,
		Path:     configuredPath,
		Content:  string(data),
	})
}

// runInfo is the run summary used by the run list endpoints.
type runInfo struct {
	ID               uint64    `json:"id"`
	Playbook         string    `json:"playbook"`
	StartedAt        time.Time `json:"started_at"`
	FinishedAt       time.Time `json:"finished_at"`
	DurationMS       int64     `json:"duration_ms"`
	ExitCode         int       `json:"exit_code"`
	Success          bool      `json:"success"`
	State            string    `json:"state,omitempty"`
	Hosts            int       `json:"hosts"`
	FailedHosts      int       `json:"failed_hosts"`
	UnreachableHosts int       `json:"unreachable_hosts"`
	Check            bool      `json:"check,omitempty"`
	Comment          string    `json:"comment,omitempty"`
	Limit            string    `json:"limit,omitempty"`
}

// runListResponse is the list envelope of runInfo, shared by the project and
// playbook run-history endpoints.
type runListResponse struct {
	Data  []runInfo `json:"data"`
	Links listLinks `json:"_links"`
}

// newRunInfo copies a run record into the list summary.
func newRunInfo(run store.RunRecord) runInfo {
	return runInfo{
		ID: run.ID, Playbook: run.Playbook, StartedAt: run.StartedAt,
		FinishedAt: run.FinishedAt, DurationMS: run.DurationMS,
		ExitCode: run.ExitCode, Success: run.Success, State: run.State,
		Hosts: run.Hosts, FailedHosts: run.FailedHosts,
		UnreachableHosts: run.UnreachableHosts, Check: run.Check,
		Comment: run.Comment, Limit: run.Limit,
	}
}

// ProjectRuns godoc
//
// @ID      get_projects_project_runs
// @Summary Playbook runs of this project, newest first
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   limit query int false "Maximum number of runs" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} runListResponse
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/runs [get]
func (s *Server) ProjectRuns(c *echo.Context) error {
	t, err := s.requireProject(c)
	if err != nil {
		return err
	}
	runs, err := s.ctl.Store.ListRuns(c.Request().Context(), 0)
	if err != nil {
		return errInternal(err)
	}
	infos := make([]runInfo, 0, len(runs))
	for _, run := range runs {
		if run.Project != t.Name {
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

// ProjectRun godoc
//
// @ID      get_projects_project_runs_run
// @Summary One playbook run of this project with its per-task results
// @Tags    runs
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   run path uint64 true "Run ID"
// @Success 200 {object} runDetailResponse
// @Failure 400 {object} apiError "invalid run ID"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown run"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/runs/{run} [get]
func (s *Server) ProjectRun(c *echo.Context) error {
	t, err := s.requireProject(c)
	if err != nil {
		return err
	}
	id, err := strconv.ParseUint(c.Param("run"), 10, 64)
	if err != nil {
		return errInvalidRunID(c.Param("run"))
	}
	run, err := s.ctl.Store.Run(c.Request().Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownRun(fmt.Sprintf("unknown run %d", id))
		}
		return errInternal(err)
	}
	if run.Project != t.Name {
		return errUnknownRun(fmt.Sprintf("run %d does not belong to project %q", id, t.Name))
	}
	tasks, err := s.runTasksOf(c, run)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, newRunDetail(run, tasks, ""))
}
