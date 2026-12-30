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
// backends (subset of "local", "ldap", "oauth2"), used by the sign-in screen.
type loginMethodsResponse struct {
	Methods []string `json:"methods"`
}

// SessionCookie is the cookie carrying a UI session token. It lives here so
// handlers and the server's auth middleware share one definition.
const SessionCookie = "strangsible_session"

// sessionCookie builds the session cookie; Secure is unset since the API serves plain HTTP
// locally. A negative maxAge deletes it (delete cookies must repeat the original attributes).
func sessionCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure omitted for plain-HTTP local use
		Name:     SessionCookie,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

func setSessionCookie(c *echo.Context, token string) {
	c.SetCookie(sessionCookie(token, int(auth.SessionTTL.Seconds())))
}

// startSession creates a session for name, sets the session cookie and logs
// the login. via names the backend in the log line ("", " via ldap", ...).
func (s *Server) startSession(c *echo.Context, name string, role auth.Role, groups []string, via string) error {
	token, err := s.sessions.Create(c.Request().Context(), name, role, groups)
	if err != nil {
		return probInternal.new(err)
	}
	setSessionCookie(c, token)
	s.authLogger.Infow("user logged in"+via, "username", name, "role", role)
	return nil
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

func (s *Server) passwordLogin(c *echo.Context, via string, authFn func(loginRequest) (string, auth.Role, []string, error)) error {
	var req loginRequest
	if err := c.Bind(&req); err != nil {
		return probInvalidRequest.new(err)
	}
	if s.cfg.AuthDisable {
		return probAuthenticationDisabled.new()
	}
	name, role, groups, err := authFn(req)
	if err != nil {
		return err
	}
	if err := s.startSession(c, name, role, groups, via); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, meResponse{Authenticated: true, Username: name, Role: string(role)})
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
	return s.passwordLogin(c, "", func(req loginRequest) (string, auth.Role, []string, error) {
		if !s.cfg.Auth.Local.Enabled || s.authn.Users == nil {
			return "", "", nil, probLocalLoginDisabled.new()
		}
		user, err := s.authn.Users.GetUser(c.Request().Context(), req.Username)
		if err != nil || !auth.VerifyPassword(user.Hash, req.Password) {
			s.authLogger.Warnw("user login rejected", "username", req.Username)
			return "", "", nil, probInvalidCredentials.new()
		}
		return user.Name, s.authn.Roles.ResolveLocal(user.Name, user.Roles), nil, nil
	})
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
	return s.passwordLogin(c, " via ldap", func(req loginRequest) (string, auth.Role, []string, error) {
		if s.authn.LDAP == nil {
			return "", "", nil, probLDAPNotConfigured.new()
		}
		id, err := s.authn.LDAP.Authenticate(c.Request().Context(), req.Username, req.Password)
		if err != nil {
			s.authLogger.Warnw("ldap login rejected", "username", req.Username, "error", err)
			return "", "", nil, probInvalidCredentials.new()
		}
		return id.Name, s.authn.Roles.Resolve(id.Name, id.Groups), id.Groups, nil
	})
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
		return probAuthenticationDisabled.new()
	}
	if s.authn.OAuth2 == nil {
		return probOAuth2NotConfigured.new()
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
		return probOAuth2NotConfigured.new()
	}
	q := c.Request().URL.Query()
	state, code := q.Get("state"), q.Get("code")
	if code == "" {
		_ = c.Redirect(http.StatusFound, "/?login_error=1")
		return nil
	}
	id, err := s.authn.OAuth2.Complete(c.Request().Context(), state, code)
	if err != nil {
		s.authLogger.Warnw("oauth2 login rejected", "error", err)
		_ = c.Redirect(http.StatusFound, "/?login_error=1")
		return nil
	}
	role := s.authn.Roles.Resolve(id.Name, id.Groups)
	if err := s.startSession(c, id.Name, role, id.Groups, " via oauth2"); err != nil {
		return err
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
	c.SetCookie(sessionCookie("", -1))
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
		return probNotAuthenticated.new()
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
