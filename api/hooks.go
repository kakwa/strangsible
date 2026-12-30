package api

import (
	"errors"
	"net/http"

	"github.com/kakwa/strangsible/controller/project_manager"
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
	if err != nil {
		switch {
		case errors.Is(err, project_manager.ErrUnknownTarget):
			return probUnknownProject.new(project)
		case errors.Is(err, project_manager.ErrNotGit):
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
