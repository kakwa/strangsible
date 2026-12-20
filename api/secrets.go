package api

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

// Secret management endpoints. The API never returns secret values: every
// response carries only the secret's identity, version UUID and update time,
// and the worker resolves declared names from the store at run time.

type secretInfo struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updated_at"`
}

type secretListResponse struct {
	Data  []secretInfo `json:"data"`
	Links listLinks    `json:"_links"`
}

type secretCreateRequest struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Setting, when present, version-manages the secret: the value is
	// generated from the generator when absent, and rotation follows the
	// setting. Without a setting the secret stays manually managed.
	Setting *store.Setting `json:"setting,omitempty"`
}

// secretDetailResponse is the response of the single-secret endpoints. The
// API never returns secret values: the response carries the secret's
// identity, the current version UUID of a versioned secret (clients keep it
// and report usage through the ticker), and the update time.
type secretDetailResponse struct {
	Name      string    `json:"name"`
	UUID      string    `json:"uuid,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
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
			Name: s.Name, UpdatedAt: s.UpdatedAt,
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
// @Success 200 {object} secretDetailResponse "Secret identity and version UUID (values are never returned)"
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
	// Companion names are store internals: they are rejected before any
	// lookup, whether or not the companion record exists.
	if store.IsReservedName(name) {
		return errReservedSecretName(name)
	}
	secret, err := s.ctl.Store.Secret(r.Context(), id, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(name)
		}
		if errors.Is(err, store.ErrReservedSecretName) {
			return errReservedSecretName(name)
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret detail read",
			"project", c.Param("project"), "secret", name)
	}
	_, versionUUID, err := s.ctl.Store.ReadSecret(r.Context(), id, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(name)
		}
		if errors.Is(err, store.ErrReservedSecretName) {
			return errReservedSecretName(name)
		}
		return errInternal(err)
	}
	return c.JSON(http.StatusOK, secretDetailResponse{
		Name: name, UUID: versionUUID, UpdatedAt: secret.UpdatedAt,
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
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	value := req.Value
	if value == "" && req.Setting != nil {
		// A setting with a generator but no explicit value: generate the
		// first value from the generator.
		value, err = req.Setting.Generate()
		if err != nil {
			return errInvalidRequest(err.Error())
		}
	}
	if value == "" {
		return errInvalidRequest("value is required (or a setting that generates one)")
	}
	secret := store.SecretRecord{ProjectID: id, Name: req.Name, Value: value}
	if err := s.ctl.Store.AddSecret(r.Context(), secret); err != nil {
		if errors.Is(err, store.ErrSecretExists) {
			return errConflict(err.Error())
		}
		if errors.Is(err, store.ErrReservedSecretName) {
			return errReservedSecretName(req.Name)
		}
		return errInternal(err)
	}
	if req.Setting != nil {
		// Version-manage the freshly stored secret; on failure the secret
		// itself stays usable, it is simply left manually managed.
		if err := s.ctl.Store.SetSecretSetting(r.Context(), id, req.Name, *req.Setting); err != nil {
			if s.logger != nil {
				s.logger.Errorw("event", "secret.setting_failed",
					"project", c.Param("project"), "secret", req.Name, "error", err)
			}
		}
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret stored",
			"project", c.Param("project"), "secret", req.Name)
	}
	_, versionUUID, _ := s.ctl.Store.ReadSecret(r.Context(), id, req.Name)
	return c.JSON(http.StatusCreated, secretDetailResponse{Name: req.Name, UUID: versionUUID})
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
// @Param   request body secretCreateRequest true "new value"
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
	if req.Value == "" {
		return errInvalidRequest("value is required")
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	name := c.Param("name")
	// Companion names are store internals: they are rejected before any
	// lookup, whether or not the companion record exists.
	if store.IsReservedName(name) {
		return errReservedSecretName(name)
	}
	// A versioned secret rotates through the versioned path: the supplied
	// value replaces the current one, the old value becomes a previous
	// version, and the metadata and index are updated. An explicit PUT is an
	// admin action and always wins over the defer check.
	_, found, err := s.ctl.Store.SecretSetting(r.Context(), id, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(name)
		}
		return errInternal(err)
	}
	if found {
		res, err := s.ctl.Store.RotateSecret(r.Context(), id, name, store.RotateOptions{
			Value: req.Value, SkipDefer: true,
		})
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
		return c.JSON(http.StatusOK, secretDetailResponse{Name: name, UUID: res.UUID})
	}
	// Legacy path: the secret has no rotation setting and stays manually
	// managed — the value is simply replaced.
	if _, err := s.ctl.Store.UpdateSecret(r.Context(), id, name, req.Value); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(name)
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret rotated",
			"project", c.Param("project"), "secret", name)
	}
	_, versionUUID, _ := s.ctl.Store.ReadSecret(r.Context(), id, name)
	return c.JSON(http.StatusOK, secretDetailResponse{Name: name, UUID: versionUUID})
}

// RotateSecretRequest is the optional body of the admin rotate endpoint. A
// value may be supplied to rotate to a specific value; otherwise the setting's
// generator produces the new value.
type RotateSecretRequest struct {
	Value string `json:"value,omitempty"`
}

// RotateSecret godoc
//
// @ID      post_projects_project_secrets_name_rotate
// @Summary Rotate a versioned secret now (generation-based)
// @Tags    secrets
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   name path string true "Secret name"
// @Param   request body RotateSecretRequest false "optional explicit value"
// @Success 200 {object} secretDetailResponse "Rotated (values are never returned)"
// @Failure 400 {object} apiError "invalid request"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project or secret"
// @Router  /api/v1/projects/{project}/secrets/{name}/rotate [post]
func (s *Server) RotateSecret(c *echo.Context) error {
	r := c.Request()
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	var req RotateSecretRequest
	// An empty body is fine: the value is generated from the setting.
	if err := c.Bind(&req); err != nil && !errors.Is(err, io.EOF) {
		return errInvalidRequest(err.Error())
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	// A rotation setting is required for generation-based rotation.
	if _, found, err := s.ctl.Store.SecretSetting(r.Context(), id, c.Param("name")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(c.Param("name"))
		}
		if errors.Is(err, store.ErrReservedSecretName) {
			return errReservedSecretName(c.Param("name"))
		}
		return errInternal(err)
	} else if !found {
		return errNoRotationSetting(c.Param("name"))
	}
	res, err := s.ctl.Store.RotateSecret(r.Context(), id, c.Param("name"), store.RotateOptions{
		Value:     req.Value,
		SkipDefer: true,
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSecret(c.Param("name"))
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret rotated",
			"project", c.Param("project"), "secret", c.Param("name"), "forced", res.Forced)
	}
	return c.JSON(http.StatusOK, secretDetailResponse{
		Name: c.Param("name"), UUID: res.UUID,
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
		if errors.Is(err, store.ErrReservedSecretName) {
			return errReservedSecretName(c.Param("name"))
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("secret removed",
			"project", c.Param("project"), "secret", c.Param("name"))
	}
	return c.NoContent(http.StatusNoContent)
}
