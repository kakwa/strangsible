package api

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

type projectInfo struct {
	Name      string         `json:"name"`
	Playbooks []playbookInfo `json:"playbooks,omitempty"`
}

type projectDetailResponse struct {
	Name       string            `json:"name"`
	Git        bool              `json:"git"`
	LastSync   *time.Time        `json:"last_sync,omitempty"`
	Playbooks  []playbookInfo    `json:"playbooks"`
	Links      map[string]string `json:"links"`
	WebhookURL string            `json:"webhook_url,omitempty"`
}

// projectByName resolves a project by its globally unique name.
func (s *Server) projectByName(name string) (cfg.ProjectConfig, bool) {
	if s.ctl.Applier == nil {
		return cfg.ProjectConfig{}, false
	}
	return s.ctl.Applier.Project(name)
}

// requireProject resolves the route's {project} parameter, answering a 404 status
// error for an unknown name; every project route carries the parameter.
func (s *Server) requireProject(c *echo.Context) (cfg.ProjectConfig, error) {
	name := c.Param("project")
	t, ok := s.projectByName(name)
	if !ok {
		return cfg.ProjectConfig{}, probUnknownProject.new(name)
	}
	return t, nil
}

// requireProjectID resolves the project named in the route's {project}
// parameter to its store row ID, answering 404 for an unknown name or row.
func (s *Server) requireProjectID(c *echo.Context) (uint64, error) {
	if _, err := s.requireProject(c); err != nil {
		return 0, err
	}
	name := c.Param("project")
	id, err := s.ctl.Store.ProjectID(c.Request().Context(), name)
	if err != nil {
		return 0, mapErr(err, store.ErrNotFound, probUnknownProject.new(name))
	}
	return id, nil
}

// visibleProjects returns all projects as a flat list.
func (s *Server) visibleProjects() []projectInfo {
	out := []projectInfo{}
	if s.ctl.Applier == nil {
		return out
	}
	for _, name := range s.ctl.Applier.ProjectNames() {
		t, ok := s.projectByName(name)
		if !ok {
			continue
		}
		out = append(out, projectInfo{
			Name:      name,
			Playbooks: playbookInfos(t.Playbooks),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ListProjects godoc
//
// @ID      get_projects
// @Summary List the visible projects
// @Tags    projects
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} listPage[projectInfo] "Projects"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Router  /api/v1/projects [get]
func (s *Server) ListProjects(c *echo.Context) error {
	return writePage(c, s.visibleProjects(), defaultListLimit, func(col projectInfo) string { return col.Name })
}

// GetProject godoc
//
// @ID      get_projects_project
// @Summary Describe one project and its sub-resource links
// @Tags    projects
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Success 200 {object} projectDetailResponse "Project"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Router  /api/v1/projects/{project} [get]
func (s *Server) GetProject(c *echo.Context) error {
	t, err := s.requireProject(c)
	if err != nil {
		return err
	}
	var webhookURL string
	if s.cfg != nil && strings.TrimSpace(s.cfg.WebhookURL) != "" {
		webhookURL = strings.TrimRight(strings.TrimSpace(s.cfg.WebhookURL), "/") + "/api/v1/projects/" + url.PathEscape(t.Name) + "/hook"
	}
	var lastSync *time.Time
	if s.ctl.Syncer != nil {
		if ts, ok := s.ctl.Syncer.LastSync(t.Name); ok {
			lastSync = &ts
		}
	}
	if lastSync == nil && s.ctl.Store != nil {
		if ts, ok, err := s.ctl.Store.ProjectLastSync(c.Request().Context(), t.Name); err == nil && ok {
			lastSync = &ts
		}
	}
	return c.JSON(http.StatusOK, projectDetailResponse{
		Name:       t.Name,
		Git:        t.Git.IsSet(),
		LastSync:   lastSync,
		Playbooks:  playbookInfos(t.Playbooks),
		WebhookURL: webhookURL,
		Links: map[string]string{ //nolint:gosec // G101: keys are link labels, not credentials
			"hosts":     "/api/v1/projects/" + t.Name + "/hosts",
			"playbooks": "/api/v1/projects/" + t.Name + "/playbooks",
			"tokens":    "/api/v1/tokens",
			"secrets":   "/api/v1/projects/" + t.Name + "/secrets",
			"hook":      "/api/v1/projects/" + t.Name + "/hook",
		},
	})
}
