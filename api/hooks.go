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

type webhookKeyCreateRequest struct {
	Name string `json:"name" validate:"required"`
}

type webhookKeyCreateResponse struct {
	Raw string                 `json:"raw"`
	Key store.WebhookKeyRecord `json:"key"`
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

// ListWebhookKeys godoc
//
// @ID      get_projects_project_hook_keys
// @Summary List webhook keys configured for a project
// @Tags    projects
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} listPage[store.WebhookKeyRecord] "Webhook keys"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Router  /api/v1/projects/{project}/hook/keys [get]
func (s *Server) ListWebhookKeys(c *echo.Context) error {
	r := c.Request()
	id, err := s.requireProjectID(c)
	if err != nil {
		return err
	}
	keys, err := s.ctl.Store.ListWebhookKeys(r.Context(), id)
	if err != nil {
		return probInternal.new(err)
	}
	return writePage(c, keys, defaultListLimit, func(k store.WebhookKeyRecord) string { return k.Name })
}

// CreateWebhookKey godoc
//
// @ID      post_projects_project_hook_keys
// @Summary Create a project-scoped webhook key
// @Tags    projects
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   request body webhookKeyCreateRequest true "webhook key details"
// @Success 201 {object} webhookKeyCreateResponse "Created; raw value is shown once"
// @Failure 400 {object} apiError "invalid request"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "insufficient role"
// @Failure 404 {object} apiError "unknown project"
// @Failure 409 {object} apiError "webhook key already exists"
// @Router  /api/v1/projects/{project}/hook/keys [post]
func (s *Server) CreateWebhookKey(c *echo.Context) error {
	r := c.Request()
	id, err := s.requireProjectID(c)
	if err != nil {
		return err
	}
	var req webhookKeyCreateRequest
	if err := bindAndValidate(c, &req); err != nil {
		return err
	}
	raw, key, err := s.ctl.Store.CreateWebhookKey(r.Context(), id, req.Name)
	if err != nil {
		if errors.Is(err, store.ErrWebhookKeyExists) {
			return probConflict.new(err)
		}
		return probInvalidRequest.new(err)
	}
	s.authLogger.Infow("webhook key created",
		"project", c.Param("project"), "key", key.Name, "user", FromRequest(r).User)
	return c.JSON(http.StatusCreated, webhookKeyCreateResponse{Raw: raw, Key: key})
}

// DeleteWebhookKey godoc
//
// @ID      delete_projects_project_hook_keys_name
// @Summary Revoke a project-scoped webhook key
// @Tags    projects
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   name path string true "Webhook key name"
// @Success 204 {string} string "Revoked"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "insufficient role"
// @Failure 404 {object} apiError "unknown project or webhook key"
// @Router  /api/v1/projects/{project}/hook/keys/{name} [delete]
func (s *Server) DeleteWebhookKey(c *echo.Context) error {
	r := c.Request()
	id, err := s.requireProjectID(c)
	if err != nil {
		return err
	}
	if err := s.ctl.Store.DeleteWebhookKey(r.Context(), id, c.Param("name")); err != nil {
		return mapErr(err, store.ErrNotFound, probUnknownWebhookKey.new(c.Param("name")))
	}
	return c.NoContent(http.StatusNoContent)
}
