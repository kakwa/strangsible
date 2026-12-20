package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

// Secret management endpoints. The API never returns secret values: every
// response carries only the secret's identity, its settings and its update
// time, and the worker resolves declared names from the store at run time.

type secretInfo struct {
	Name      string          `json:"name"`
	Settings  json.RawMessage `json:"settings,omitempty"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type secretListResponse struct {
	Data  []secretInfo `json:"data"`
	Links listLinks    `json:"_links"`
}

type secretCreateRequest struct {
	Name   string          `json:"name"`
	Values []string        `json:"values"`
	// Settings is optional free-form JSON configuration stored with the
	// secret as jsonb. The store never interprets it.
	Settings json.RawMessage `json:"settings,omitempty"`
}

// secretDetailResponse is the response of the single-secret endpoints. The
// API never returns secret values: the response carries the secret's
// identity, its settings and its update time.
type secretDetailResponse struct {
	Name      string          `json:"name"`
	Settings  json.RawMessage `json:"settings,omitempty"`
	UpdatedAt time.Time       `json:"updated_at,omitempty"`
}

// ListSecrets godoc
//
// @ID      get_projects_project_secrets
// @Summary List the secrets stored for a project
// @Tags    secrets
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} secretListResponse "Stored secrets (values are never returned)"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Router  /api/v1/projects/{project}/secrets [get]
func (s *Server) ListSecrets(c *echo.Context) error {
	r := c.Request()
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	secrets, err := s.ctl.Store.ListSecrets(r.Context(), id)
	if err != nil {
		return errInternal(err)
	}
	items := make([]secretInfo, 0, len(secrets))
	for _, s := range secrets {
		items = append(items, secretInfo{
			Name: s.Name, Settings: json.RawMessage(s.Settings), UpdatedAt: s.UpdatedAt,
		})
	}
	page, err := paginate(r, items, defaultListLimit,
		func(i secretInfo) cursorKey { return stringKey(i.Name) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, secretListResponse(page))
}

// GetSecret godoc
//
// @ID      get_projects_project_secrets_name
// @Summary Read the detail of one secret of a project
// @Tags    secrets
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   name path string true "Secret name"
// @Success 200 {object} secretDetailResponse "Secret identity and settings (values are never returned)"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project or secret"
// @Router  /api/v1/projects/{project}/secrets/{name} [get]
func (s *Server) GetSecret(c *echo.Context) error {
	r := c.Request()
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	name := c.Param("name")
	secret, err := s.ctl.Store.Secret(r.Context(), id, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(name)
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret detail read",
			"project", c.Param("project"), "secret", name)
	}
	return c.JSON(http.StatusOK, secretDetailResponse{
		Name: name, Settings: json.RawMessage(secret.Settings), UpdatedAt: secret.UpdatedAt,
	})
}

// CreateSecret godoc
//
// @ID      post_projects_project_secrets
// @Summary Store a secret for a project
// @Tags    secrets
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   request body secretCreateRequest true "secret details"
// @Success 201 {object} secretDetailResponse "Created (values are never returned)"
// @Failure 400 {object} apiError "invalid request"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project"
// @Failure 409 {object} apiError "secret name already exists"
// @Router  /api/v1/projects/{project}/secrets [post]
func (s *Server) CreateSecret(c *echo.Context) error {
	r := c.Request()
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	var req secretCreateRequest
	if err := c.Bind(&req); err != nil {
		return errInvalidRequest(err.Error())
	}
	if req.Name == "" {
		return errInvalidSecretName("name is required")
	}
	if !cfg.ValidSecretName(req.Name) {
		return errInvalidSecretName("invalid secret name (use letters, digits, '.', '_' or '-')")
	}
	if len(req.Values) == 0 {
		return errInvalidRequest("at least one value is required")
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	secret := store.SecretRecord{
		ProjectID: id, Name: req.Name,
		Settings: json.RawMessage(req.Settings), Values: req.Values,
	}
	if err := s.ctl.Store.AddSecret(r.Context(), secret); err != nil {
		if errors.Is(err, store.ErrSecretExists) {
			return errConflict(err.Error())
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret stored",
			"project", c.Param("project"), "secret", req.Name)
	}
	return c.JSON(http.StatusCreated, secretDetailResponse{
		Name: req.Name, Settings: json.RawMessage(secret.Settings), UpdatedAt: secret.UpdatedAt,
	})
}

// UpdateSecret godoc
//
// @ID      put_projects_project_secrets_name
// @Summary Rotate a stored secret of a project
// @Tags    secrets
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   name path string true "Secret name"
// @Param   request body secretCreateRequest true "new values and optional settings"
// @Success 200 {object} secretDetailResponse "Rotated (values are never returned)"
// @Failure 400 {object} apiError "invalid request"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project or secret"
// @Router  /api/v1/projects/{project}/secrets/{name} [put]
func (s *Server) UpdateSecret(c *echo.Context) error {
	r := c.Request()
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	var req secretCreateRequest
	if err := c.Bind(&req); err != nil {
		return errInvalidRequest(err.Error())
	}
	if len(req.Values) == 0 {
		return errInvalidRequest("at least one value is required")
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	name := c.Param("name")
	// The store appends the values to the secret's list, so the values the
	// rotation replaces stay masked in run output. Settings are replaced
	// only when the request carries them.
	var settings []byte
	if len(req.Settings) > 0 {
		settings = []byte(req.Settings)
	}
	updated, err := s.ctl.Store.UpdateSecret(r.Context(), id, name, settings, req.Values)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(name)
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret rotated",
			"project", c.Param("project"), "secret", name)
	}
	return c.JSON(http.StatusOK, secretDetailResponse{
		Name: name, Settings: json.RawMessage(updated.Settings), UpdatedAt: updated.UpdatedAt,
	})
}

// DeleteSecret godoc
//
// @ID      delete_projects_project_secrets_name
// @Summary Remove a stored secret from a project
// @Tags    secrets
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   name path string true "Secret name"
// @Success 204 {string} string "Removed"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project or secret"
// @Router  /api/v1/projects/{project}/secrets/{name} [delete]
func (s *Server) DeleteSecret(c *echo.Context) error {
	r := c.Request()
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	if err := s.ctl.Store.DeleteSecret(r.Context(), id, c.Param("name")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(c.Param("name"))
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret removed",
			"project", c.Param("project"), "secret", c.Param("name"))
	}
	return c.NoContent(http.StatusNoContent)
}