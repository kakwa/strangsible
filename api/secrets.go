package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

// Secret management endpoints. The API never returns secret values: every
// response carries only the secret's identity, type, KV path, version UUID
// and update time, and the worker resolves declared names from the store at
// run time. A vault-type secret is the exception to value storage: its row
// holds only the KV path of the value, and the value itself stays in the
// configured Vault (or OpenBao) KV v2 mount, read by the worker at run time.

type secretInfo struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// Path is the KV path of a vault-type secret; empty for internal.
	Path      string    `json:"path,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type secretListResponse struct {
	Data  []secretInfo `json:"data"`
	Links listLinks    `json:"_links"`
}

type secretCreateRequest struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Type selects where the value lives: internal (default) stores the
	// value in the database; vault stores only the KV path in the database
	// and reads the value from the configured Vault KV store on demand.
	Type string `json:"type,omitempty"`
	// Path is the KV v2 path, relative to the configured KV mount, of a
	// vault-type secret's value.
	Path string `json:"path,omitempty"`
	// Setting, when present, version-manages the secret: the value is
	// generated from the generator when absent, and rotation follows the
	// setting. Without a setting the secret stays manually managed. Only
	// internal secrets can carry a setting.
	Setting *store.Setting `json:"setting,omitempty"`
}

// secretDetailResponse is the response of the single-secret endpoints. The
// API never returns secret values: the response carries the secret's
// identity and type, the KV path of a vault-type secret, the current version
// UUID of a versioned internal secret (clients keep it and report usage
// through the ticker), and the update time.
type secretDetailResponse struct {
	Name      string    `json:"name"`
	Type      string    `json:"type,omitempty"`
	Path      string    `json:"path,omitempty"`
	UUID      string    `json:"uuid,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// validateKVPath checks a KV v2 path relative to the configured KV mount: it
// is trimmed of leading and trailing slashes and must not contain empty,
// "." or ".." segments.
func validateKVPath(path string) (string, error) {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return "", errors.New("path must not be empty")
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid vault path %q: segments must not be empty, \".\" or \"..\"", path)
		}
	}
	return trimmed, nil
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
			Name: s.Name, Type: s.Type, Path: s.Path, UpdatedAt: s.UpdatedAt,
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
// @Success 200 {object} secretDetailResponse "Secret identity, version UUID and vault path (values are never returned)"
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
	// A vault-type secret has no stored value and no version metadata: the
	// detail carries only its KV path, the value stays in Vault.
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
			"project", c.Param("project"), "secret", name, "type", secret.Type)
	}
	if secret.Type == store.SecretTypeVault {
		return c.JSON(http.StatusOK, secretDetailResponse{
			Name: name, Type: secret.Type, Path: secret.Path, UpdatedAt: secret.UpdatedAt,
		})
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
		Name: name, Type: secret.Type, UUID: versionUUID, UpdatedAt: secret.UpdatedAt,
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
	secretType := req.Type
	switch secretType {
	case "":
		secretType = store.SecretTypeInternal
	case store.SecretTypeInternal, store.SecretTypeVault:
	default:
		return errUnknownSecretType(req.Type)
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	if secretType == store.SecretTypeVault {
		// A vault secret stores only the KV path of its value: no value and
		// no version management, the value itself lives in Vault.
		if req.Value != "" {
			return errInvalidVaultSecret("vault secrets must not store a value; set only the path")
		}
		if req.Setting != nil {
			return errInvalidVaultSecret("vault secrets are not version-managed; omit the setting")
		}
		path, perr := validateKVPath(req.Path)
		if perr != nil {
			return errInvalidVaultSecret(perr.Error())
		}
		secret := store.SecretRecord{ProjectID: id, Name: req.Name, Type: secretType, Path: path}
		if err := s.ctl.Store.AddSecret(r.Context(), secret); err != nil {
			if errors.Is(err, store.ErrSecretExists) {
				return errConflict(err.Error())
			}
			if errors.Is(err, store.ErrReservedSecretName) {
				return errReservedSecretName(req.Name)
			}
			return errInternal(err)
		}
		if s.authLogger != nil {
			s.authLogger.Infow("secret stored",
				"project", c.Param("project"), "secret", req.Name, "type", "vault")
		}
		return c.JSON(http.StatusCreated, secretDetailResponse{Name: req.Name, Type: secretType, Path: path})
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
	return c.JSON(http.StatusCreated, secretDetailResponse{Name: req.Name, Type: secretType, UUID: versionUUID})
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
// @Param   request body secretCreateRequest true "new value (internal) or new path (vault)"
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
	if req.Value == "" && req.Path == "" {
		return errInvalidRequest("value (internal type) or path (vault type) is required")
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
	// The stored type decides what the update may change: a vault secret is
	// externally managed in Vault, so only its path can change; an internal
	// secret only its value.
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
	if secret.Type == store.SecretTypeVault {
		if req.Value != "" {
			return errVaultSecretExternallyManaged()
		}
		if req.Path == "" {
			return errInvalidVaultSecret("path is required to update a vault secret")
		}
		path, perr := validateKVPath(req.Path)
		if perr != nil {
			return errInvalidVaultSecret(perr.Error())
		}
		updated, uerr := s.ctl.Store.UpdateSecretPath(r.Context(), id, name, path)
		if uerr != nil {
			if errors.Is(uerr, store.ErrNotFound) {
				return errUnknownSecret(name)
			}
			return errInternal(uerr)
		}
		if s.authLogger != nil {
			s.authLogger.Infow("secret path updated",
				"project", c.Param("project"), "secret", name)
		}
		return c.JSON(http.StatusOK, secretDetailResponse{Name: name, Type: secret.Type, Path: updated.Path})
	}
	if req.Path != "" {
		return errInvalidRequest("path can only be set on vault-type secrets")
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
		return c.JSON(http.StatusOK, secretDetailResponse{Name: name, Type: secret.Type, UUID: res.UUID})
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
	return c.JSON(http.StatusOK, secretDetailResponse{Name: name, Type: secret.Type})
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
		Name: c.Param("name"), Type: store.SecretTypeInternal, UUID: res.UUID,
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
