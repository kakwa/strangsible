package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
	"github.com/labstack/echo/v5"
)

type tokenCreateRequest struct {
	Name     string `json:"name"`
	TTLHours int64  `json:"ttl_hours,omitempty"`
}

type tokenCreateResponse struct {
	Raw   string     `json:"raw"`
	Token auth.Token `json:"token"`
}

type tokenListResponse struct {
	Data  []*auth.Token `json:"data"`
	Links listLinks     `json:"_links"`
}

// tokenOwner resolves the identity that owns managed tokens. A session or
// user token supplies its username; otherwise tokens are ownerless, so token
// management also works when authentication is disabled.
func tokenOwner(r *http.Request) string {
	owner, _ := UserFrom(r)
	return owner
}

// ListTokens godoc
//
// @ID      get_tokens
// @Summary List the caller's personal access tokens
// @Tags    tokens
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} tokenListResponse "Tokens"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 503 {object} apiError "token storage is not configured"
// @Router  /api/v1/tokens [get]
func (s *Server) ListTokens(c *echo.Context) error {
	if s.authn.Tokens == nil {
		return errTokenStorageNotConfigured()
	}
	r := c.Request()
	owner := tokenOwner(r)
	tokens, err := s.authn.Tokens.List(r.Context(), owner)
	if err != nil {
		return errInternal(err)
	}
	page, err := paginate(r, tokens, defaultListLimit,
		func(t *auth.Token) cursorKey { return stringKey(t.Name) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, tokenListResponse(page))
}

// CreateToken godoc
//
// @ID      post_tokens
// @Summary Create a personal access token for the caller
// @Tags    tokens
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   request body tokenCreateRequest true "token details"
// @Success 201 {object} tokenCreateResponse "Created; raw value is shown once"
// @Failure 400 {object} apiError "invalid request"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "insufficient role"
// @Failure 409 {object} apiError "token already exists"
// @Failure 503 {object} apiError "token storage is not configured"
// @Router  /api/v1/tokens [post]
func (s *Server) CreateToken(c *echo.Context) error {
	if s.authn.Tokens == nil {
		return errTokenStorageNotConfigured()
	}
	r := c.Request()
	owner := tokenOwner(r)
	var req tokenCreateRequest
	if err := c.Bind(&req); err != nil {
		return errInvalidRequest(err.Error())
	}
	raw, tok, err := s.authn.Tokens.Create(r.Context(), owner, req.Name, durationHours(req.TTLHours))
	if err != nil {
		if strings.Contains(err.Error(), "already exists") {
			return errConflict(err.Error())
		}
		return errInvalidRequest(err.Error())
	}
	if s.authLogger != nil {
		s.authLogger.Infow("API token created",
			"username", owner, "token", tok.Name)
	}
	return c.JSON(http.StatusCreated, tokenCreateResponse{Raw: raw, Token: *tok})
}

// DeleteToken godoc
//
// @ID      delete_tokens_name
// @Summary Revoke a personal access token of the caller
// @Tags    tokens
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   name path string true "Token name"
// @Success 204 {string} string "Revoked"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "insufficient role"
// @Failure 404 {object} apiError "unknown token"
// @Failure 503 {object} apiError "token storage is not configured"
// @Router  /api/v1/tokens/{name} [delete]
func (s *Server) DeleteToken(c *echo.Context) error {
	if s.authn.Tokens == nil {
		return errTokenStorageNotConfigured()
	}
	r := c.Request()
	owner := tokenOwner(r)
	if err := s.authn.Tokens.Remove(r.Context(), owner, c.Param("name")); err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			return errUnknownToken(c.Param("name"))
		}
		return errInternal(err)
	}
	return c.NoContent(http.StatusNoContent)
}

func durationHours(hours int64) time.Duration {
	return time.Duration(hours) * time.Hour
}
