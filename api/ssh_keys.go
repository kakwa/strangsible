package api

import (
	"errors"
	"net/http"

	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
	"golang.org/x/crypto/ssh"
)

type sshKeyCreateRequest struct {
	Name       string `json:"name"`
	PrivateKey string `json:"private_key"`
	Passphrase string `json:"passphrase,omitempty"`
}

type sshKeyInfo struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

type sshKeyListResponse struct {
	Data  []sshKeyInfo `json:"data"`
	Links listLinks    `json:"_links"`
}

// sshKeyFingerprint parses stored key material and returns the SHA256
// fingerprint of its public key. Material that fails to parse (e.g. added
// before validation existed) gets an empty fingerprint.
func sshKeyFingerprint(priv, passphrase string) string {
	var signer ssh.Signer
	var err error
	if passphrase != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(priv), []byte(passphrase))
	} else {
		signer, err = ssh.ParsePrivateKey([]byte(priv))
	}
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(signer.PublicKey())
}

// ListSSHKeys godoc
//
// @ID      get_projects_project_ssh_keys
// @Summary List the SSH private keys stored for a project
// @Tags    ssh_keys
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} sshKeyListResponse "Stored keys (material is never returned)"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Router  /api/v1/projects/{project}/ssh-keys [get]
func (s *Server) ListSSHKeys(c *echo.Context) error {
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
	keys, err := s.ctl.Store.ListSSHKeys(r.Context(), id)
	if err != nil {
		return errInternal(err)
	}
	items := make([]sshKeyInfo, 0, len(keys))
	for _, k := range keys {
		items = append(items, sshKeyInfo{
			Name:        k.Name,
			Fingerprint: sshKeyFingerprint(k.PrivateKey, k.Passphrase),
		})
	}
	page, err := paginate(r, items, defaultListLimit,
		func(i sshKeyInfo) cursorKey { return stringKey(i.Name) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, sshKeyListResponse(page))
}

// CreateSSHKey godoc
//
// @ID      post_projects_project_ssh_keys
// @Summary Store an SSH private key for a project
// @Tags    ssh_keys
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   request body sshKeyCreateRequest true "key details"
// @Success 201 {object} sshKeyInfo "Created"
// @Failure 400 {object} apiError "invalid request or unparseable key"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project"
// @Failure 409 {object} apiError "key name already exists"
// @Router  /api/v1/projects/{project}/ssh-keys [post]
func (s *Server) CreateSSHKey(c *echo.Context) error {
	r := c.Request()
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	var req sshKeyCreateRequest
	if err := c.Bind(&req); err != nil {
		return errInvalidRequest(err.Error())
	}
	if req.Name == "" || req.PrivateKey == "" {
		return errInvalidRequest("name and private_key are required")
	}
	// Reject material the workers could not use, so a bad key never sits in
	// the store turning every dial of the project into a failure.
	fingerprint := sshKeyFingerprint(req.PrivateKey, req.Passphrase)
	if fingerprint == "" {
		return errInvalidSSHKey()
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	key := store.SSHKeyRecord{ProjectID: id, Name: req.Name, PrivateKey: req.PrivateKey, Passphrase: req.Passphrase}
	if err := s.ctl.Store.AddSSHKey(r.Context(), key); err != nil {
		if errors.Is(err, store.ErrSSHKeyExists) {
			return errConflict(err.Error())
		}
		return errInternal(err)
	}
	if s.authLogger != nil {
		s.authLogger.Infow("SSH key stored",
			"project", c.Param("project"), "key", req.Name)
	}
	return c.JSON(http.StatusCreated, sshKeyInfo{Name: req.Name, Fingerprint: fingerprint})
}

// DeleteSSHKey godoc
//
// @ID      delete_projects_project_ssh_keys_name
// @Summary Remove a stored SSH private key from a project
// @Tags    ssh_keys
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   name path string true "Key name"
// @Success 204 {string} string "Removed"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "unknown project or key"
// @Router  /api/v1/projects/{project}/ssh-keys/{name} [delete]
func (s *Server) DeleteSSHKey(c *echo.Context) error {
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
	if err := s.ctl.Store.DeleteSSHKey(r.Context(), id, c.Param("name")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownSSHKey(c.Param("name"))
		}
		return errInternal(err)
	}
	return c.NoContent(http.StatusNoContent)
}
