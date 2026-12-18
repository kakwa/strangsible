package api

import (
	"net/http"

	"github.com/kakwa/strangsible/auth"
	"github.com/labstack/echo/v5"
)

type statusResponse struct {
	Status string `json:"status"`
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type meResponse struct {
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username,omitempty"`
	Role          string `json:"role,omitempty"`
}

// loginMethodsResponse is the body of GET /api/v1/login/methods: the enabled
// login backends (a subset of "local", "ldap", "oauth2"), which the sign-in
// screen uses to decide what to offer.
type loginMethodsResponse struct {
	Methods []string `json:"methods"`
}

// SessionCookie is the cookie carrying a UI session token. It lives here so
// handlers and the server's auth middleware share one definition.
const SessionCookie = "strangsible_session"

// setSessionCookie writes the session cookie for token. Secure is not set:
// the API also serves plain HTTP for local use, and browsers would drop a
// Secure cookie set over HTTP.
func setSessionCookie(c *echo.Context, token string) {
	c.SetCookie(&http.Cookie{ //nolint:gosec // G124: Secure omitted for plain-HTTP local use
		Name:     SessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(auth.SessionTTL.Seconds()),
	})
}

// resolveRole maps an authenticated identity to its role. A nil role
// settings (roles not configured) resolves everything to admin.
func (s *Server) resolveRole(name string, groups []string) auth.Role {
	if s.authn.Roles == nil {
		return auth.RoleAdmin
	}
	return s.authn.Roles.Resolve(name, groups)
}

// resolveLocalRole maps a local account to its role: the configured default
// raised by the roles stored with the account itself. A nil role settings
// (roles not configured) resolves everything to admin.
func (s *Server) resolveLocalRole(name string, roles []string) auth.Role {
	if s.authn.Roles == nil {
		return auth.RoleAdmin
	}
	return s.authn.Roles.ResolveLocal(name, roles)
}

// Health godoc
//
// @ID      get_health
// @Summary Liveness probe
// @Tags    system
// @Produce json
// @Success 200 {object} statusResponse "Server is up; status is \"reloading\" while the initial project sync is in flight"
// @Router  /api/v1/health [get]
func (s *Server) Health(c *echo.Context) error {
	status := "ok"
	if s.syncing != nil && s.syncing() {
		status = "reloading"
	}
	return c.JSON(http.StatusOK, statusResponse{Status: status})
}

// Login godoc
//
// @ID      post_login
// @Summary Log in and start a session
// @Tags    auth
// @Produce json
// @Param   request body loginRequest true "credentials"
// @Success 200 {object} meResponse "Authenticated; sets the strangsible_session cookie"
// @Failure 400 {object} apiError "invalid JSON"
// @Failure 401 {object} apiError "invalid credentials"
// @Router  /api/v1/login [post]
func (s *Server) Login(c *echo.Context) error {
	var req loginRequest
	if err := c.Bind(&req); err != nil {
		return errInvalidRequest(err.Error())
	}
	if s.cfg.AuthDisable {
		return errAuthenticationDisabled()
	}
	if !s.cfg.Auth.Local.Enabled || s.authn.Users == nil {
		return errLocalLoginDisabled()
	}
	user, err := s.authn.Users.GetUser(c.Request().Context(), req.Username)
	if err != nil || !auth.VerifyPassword(user.Hash, req.Password) {
		if s.authLogger != nil {
			s.authLogger.Warnw("user login rejected", "username", req.Username)
		}
		// Same error for unknown user and wrong password: no account enumeration.
		return errInvalidCredentials()
	}
	// The role is fixed for the lifetime of the session; a role change via
	// `strangsible-server user update` takes effect at the next login. Local
	// accounts carry no directory groups, so the session stores none.
	role := s.resolveLocalRole(user.Name, user.Roles)
	token, err := s.sessions.Create(c.Request().Context(), user.Name, role, nil)
	if err != nil {
		return errInternal(err)
	}
	setSessionCookie(c, token)
	if s.authLogger != nil {
		s.authLogger.Infow("user logged in", "username", user.Name, "role", role)
	}
	return c.JSON(http.StatusOK, meResponse{Authenticated: true, Username: user.Name, Role: string(role)})
}

// LoginMethods godoc
//
// @ID      get_login_methods
// @Summary List the enabled login backends
// @Tags    auth
// @Produce json
// @Success 200 {object} loginMethodsResponse "Enabled login backends (subset of local, ldap, oauth2)"
// @Router  /api/v1/login/methods [get]
//
// The route is public: the sign-in screen needs the answer before any
// session exists.
func (s *Server) LoginMethods(c *echo.Context) error {
	return c.JSON(http.StatusOK, loginMethodsResponse{Methods: s.loginBackends()})
}

// LoginLDAP godoc
//
// @ID      post_login_ldap
// @Summary Log in against the configured LDAP directory and start a session
// @Tags    auth
// @Produce json
// @Param   request body loginRequest true "LDAP credentials"
// @Success 200 {object} meResponse "Authenticated; sets the strangsible_session cookie"
// @Failure 400 {object} apiError "invalid JSON"
// @Failure 401 {object} apiError "invalid credentials or LDAP not configured"
// @Router  /api/v1/login/ldap [post]
func (s *Server) LoginLDAP(c *echo.Context) error {
	var req loginRequest
	if err := c.Bind(&req); err != nil {
		return errInvalidRequest(err.Error())
	}
	if s.cfg.AuthDisable {
		return errAuthenticationDisabled()
	}
	if s.authn.LDAP == nil {
		return errLDAPNotConfigured()
	}
	id, err := s.authn.LDAP.Authenticate(c.Request().Context(), req.Username, req.Password)
	if err != nil {
		if s.authLogger != nil {
			s.authLogger.Warnw("ldap login rejected", "username", req.Username, "error", err)
		}
		// Same error for unknown user and wrong password: no account enumeration.
		return errInvalidCredentials()
	}
	role := s.resolveRole(id.Name, id.Groups)
	token, err := s.sessions.Create(c.Request().Context(), id.Name, role, id.Groups)
	if err != nil {
		return errInternal(err)
	}
	setSessionCookie(c, token)
	if s.authLogger != nil {
		s.authLogger.Infow("user logged in via ldap", "username", id.Name, "role", role)
	}
	return c.JSON(http.StatusOK, meResponse{Authenticated: true, Username: id.Name, Role: string(role)})
}

// LoginOAuth2 godoc
//
// @ID      get_login_oauth2
// @Summary Start the OAuth2/OIDC login flow; redirects to the provider
// @Tags    auth
// @Produce html
// @Param   next query string false "UI path to return to after login"
// @Success 302 {string} string "Redirect to the provider's authorization URL"
// @Failure 401 {object} apiError "OAuth2 not configured"
// @Router  /api/v1/login/oauth2 [get]
func (s *Server) LoginOAuth2(c *echo.Context) error {
	if s.cfg.AuthDisable {
		return errAuthenticationDisabled()
	}
	if s.authn.OAuth2 == nil {
		return errOAuth2NotConfigured()
	}
	// Begin embeds a random state in the provider URL; the callback matches
	// the echoed state against the in-memory state store.
	_, providerURL := s.authn.OAuth2.Begin()
	return c.Redirect(http.StatusFound, providerURL)
}

// LoginOAuth2Callback godoc
//
// @ID      get_login_oauth2_callback
// @Summary Complete the OAuth2/OIDC login flow; starts a session and redirects to the UI
// @Tags    auth
// @Produce html
// @Param   code query string true "Authorization code from the provider"
// @Param   state query string true "Opaque state from the provider"
// @Success 302 {string} string "Redirect to the UI with the session cookie set"
// @Failure 302 {string} string "Redirect to the UI with ?login_error on failure"
// @Router  /api/v1/login/oauth2/callback [get]
func (s *Server) LoginOAuth2Callback(c *echo.Context) error {
	if s.cfg.AuthDisable || s.authn.OAuth2 == nil {
		return errOAuth2NotConfigured()
	}
	q := c.Request().URL.Query()
	state, code := q.Get("state"), q.Get("code")
	if code == "" {
		_ = c.Redirect(http.StatusFound, "/?login_error=1")
		return nil
	}
	id, err := s.authn.OAuth2.Complete(c.Request().Context(), state, code)
	if err != nil {
		if s.authLogger != nil {
			s.authLogger.Warnw("oauth2 login rejected", "error", err)
		}
		_ = c.Redirect(http.StatusFound, "/?login_error=1")
		return nil
	}
	role := s.resolveRole(id.Name, id.Groups)
	token, err := s.sessions.Create(c.Request().Context(), id.Name, role, id.Groups)
	if err != nil {
		return errInternal(err)
	}
	setSessionCookie(c, token)
	if s.authLogger != nil {
		s.authLogger.Infow("user logged in via oauth2", "username", id.Name, "role", role)
	}
	_ = c.Redirect(http.StatusFound, "/")
	return nil
}

// Logout godoc
//
// @ID      post_logout
// @Summary Clear the session cookie
// @Tags    auth
// @Produce json
// @Success 200 {object} statusResponse "Logged out"
// @Router  /api/v1/logout [post]
func (s *Server) Logout(c *echo.Context) error {
	if ck, err := c.Request().Cookie(SessionCookie); err == nil && s.sessions != nil {
		_ = s.sessions.Destroy(c.Request().Context(), ck.Value)
	}
	// The delete cookie must repeat the original attributes for the browser
	// to match it.
	c.SetCookie(&http.Cookie{ //nolint:gosec // G124: Secure omitted for plain-HTTP local use
		Name:     SessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	return c.JSON(http.StatusOK, statusResponse{Status: "logged out"})
}

// Me godoc
//
// @ID      get_me
// @Summary Current session identity
// @Tags    auth
// @Produce json
// @Success 200 {object} meResponse "Identity (or unauthenticated)"
// @Failure 401 {object} apiError "not authenticated"
// @Router  /api/v1/me [get]
func (s *Server) Me(c *echo.Context) error {
	if !s.authOn {
		return c.JSON(http.StatusOK, meResponse{})
	}
	id := FromRequest(c.Request())
	if id.SessionUser == "" {
		return errNotAuthenticated()
	}
	return c.JSON(http.StatusOK, meResponse{Authenticated: true, Username: id.SessionUser, Role: string(id.Role)})
}

// OpenAPISpec godoc
//
// @ID      get_openapi_json
// @Summary OpenAPI 3 description of the versioned API
// @Tags    system
// @Produce json
// @Success 200 {object} map[string]any "OpenAPI document"
// @Router  /api/v1/openapi.json [get]
//
// The document itself is served by the server package; this anchor keeps the
// annotation beside the handler group that owns the versioned API.
func (s *Server) OpenAPISpec() {}

// SwaggerUI godoc
//
// @ID      get_api_docs
// @Summary Swagger UI for the versioned API
// @Tags    system
// @Produce html
// @Success 200 {string} string "Swagger UI"
// @Router  /api/docs [get]
func (s *Server) SwaggerUI() {}
