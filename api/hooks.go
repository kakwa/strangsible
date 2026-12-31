package api

import (
	"errors"
	"net/http"

	"github.com/kakwa/strangsible/controller/projects"
	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

type syncRequest struct {
	Branch string `json:"branch,omitempty"`
}

type syncResponse struct {
	Project string `json:"project"`
	Rev     string `json:"rev"`
	Changed bool   `json:"changed"`
}

// Hook godoc
//
// @ID      post_projects_project_hook
// @Summary Synchronize a git-backed project (git hook)
// @Tags    projects
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   request body syncRequest true "hook payload"
// @Success 200 {object} syncResponse "Synchronized"
// @Failure 400 {object} apiError "invalid request or not a git project"
// @Failure 401 {object} apiError "missing or invalid credentials"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project"
// @Failure 502 {object} apiError "git failure"
// @Router  /api/v1/projects/{project}/hook [post]
func (s *Server) Hook(c *echo.Context) error {
	r := c.Request()
	if s.ctl.Syncer == nil {
		return probNoGitSyncConfigured.new()
	}
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	var req syncRequest
	if err := c.Bind(&req); err != nil {
		return probInvalidRequest.new(err)
	}
	project := c.Param("project")
	rev, changed, err := s.ctl.Syncer.Sync(r.Context(), project, req.Branch)
	if s.ctl.Store != nil {
		if projectID, idErr := s.ctl.Store.ProjectID(r.Context(), project); idErr == nil {
			ev := store.WebhookEventRecord{
				ProjectID: projectID,
				Branch:    req.Branch,
				Rev:       rev,
				Changed:   changed,
				Status:    "ok",
			}
			if err != nil {
				ev.Status = "error"
				ev.Error = err.Error()
			}
			_ = s.ctl.Store.RecordWebhookEvent(r.Context(), ev)
		}
	}
	if err != nil {
		switch {
		case errors.Is(err, projects.ErrUnknownTarget):
			return probUnknownProject.new(project)
		case errors.Is(err, projects.ErrNotGit):
			return probInvalidRequest.new(err)
		default:
			return probBadGateway.new(err)
		}
	}
	if s.ctl.Applier != nil {
		s.ctl.Applier.UpdateProjects(s.ctl.Syncer.Projects())
	}
	return c.JSON(http.StatusOK, syncResponse{Project: project, Rev: rev, Changed: changed})
}

// ListWebhookEvents godoc
//
// @ID      get_projects_project_hook_events
// @Summary List recent git sync webhook events for a project
// @Tags    projects
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} listPage[store.WebhookEventRecord] "Webhook events"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Router  /api/v1/projects/{project}/hook/events [get]
func (s *Server) ListWebhookEvents(c *echo.Context) error {
	r := c.Request()
	id, err := s.requireProjectID(c)
	if err != nil {
		return err
	}
	events, err := s.ctl.Store.ListWebhookEvents(r.Context(), id, 100)
	if err != nil {
		return probInternal.new(err)
	}
	return writePage(c, events, defaultListLimit, func(ev store.WebhookEventRecord) uint64 { return ev.ID })
}
