package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
	"github.com/labstack/echo/v5"
)

type tokenCreateRequest struct {
	Name     string `json:"name" validate:"required"`
	TTLHours int64  `json:"ttl_hours,omitempty" validate:"gte=0"`
}

type tokenCreateResponse struct {
	Raw   string     `json:"raw"`
	Token auth.Token `json:"token"`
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
// @Success 200 {object} listPage[auth.Token] "Tokens"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 503 {object} apiError "token storage is not configured"
// @Router  /api/v1/tokens [get]
func (s *Server) ListTokens(c *echo.Context) error {
	if s.authn.Tokens == nil {
		return probTokenStorageNotConfigured.new()
	}
	r := c.Request()
	owner := FromRequest(r).User
	tokens, err := s.authn.Tokens.List(r.Context(), owner)
	if err != nil {
		return probInternal.new(err)
	}
	return writePage(c, tokens, defaultListLimit, func(t *auth.Token) string { return t.Name })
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
		return probTokenStorageNotConfigured.new()
	}
	r := c.Request()
	owner := FromRequest(r).User
	var req tokenCreateRequest
	if err := bindAndValidate(c, &req); err != nil {
		return err
	}
	raw, tok, err := s.authn.Tokens.Create(r.Context(), owner, req.Name, time.Duration(req.TTLHours)*time.Hour)
	if err != nil {
		if strings.Contains(err.Error(), "already exists") {
			return probConflict.new(err)
		}
		return probInvalidRequest.new(err)
	}
	s.authLogger.Infow("API token created",
		"username", owner, "token", tok.Name)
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
		return probTokenStorageNotConfigured.new()
	}
	r := c.Request()
	owner := FromRequest(r).User
	if err := s.authn.Tokens.Remove(r.Context(), owner, c.Param("name")); err != nil {
		return mapErr(err, auth.ErrNotFound, probUnknownToken.new(c.Param("name")))
	}
	return c.NoContent(http.StatusNoContent)
}
