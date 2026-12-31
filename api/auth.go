package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/kakwa/strangsible/auth"
	"github.com/labstack/echo/v5"
)

// Authenticator holds the auth dependencies; every field may be nil while its feature is off.
type Authenticator struct {
	Users    auth.UserStore
	Tokens   auth.TokenStore
	Sessions auth.SessionStore
	Roles    *auth.RoleSettings
	LDAP     *auth.LDAPClient
	OAuth2   *auth.OAuth2Client
	// WorkerTokens is the master's in-memory registry of machine tokens handed
	// to project workers at spawn; nil when worker tokens are not used.
	WorkerTokens *auth.WorkerTokens
}

// Auth is the request identity; Role is the level role-gated routes enforce (admin when off). Groups
// are session directory memberships feeding project gates; empty for local accounts and bearer tokens.
type Auth struct {
	User        string
	SessionUser string
	Role        auth.Role
	Groups      []string
	// WorkerToken names the project a machine-issued worker token is bound to;
	// empty for every other identity. Such tokens may only use the routes that
	// carry exactly that project (enforced in requireAuth).
	WorkerToken string
}

type authKey struct{}

// FromRequest returns the identity attached by the middleware; the zero value is
// returned when it did not run (unit tests calling a handler directly).
func FromRequest(r *http.Request) Auth {
	if a, ok := r.Context().Value(authKey{}).(Auth); ok {
		return a
	}
	return Auth{}
}

// initAuth sets up the session table and decides once whether auth is enforced; auth_disable
// runs open, otherwise a backend must be enabled or startup is fatal. Idempotent for Routes().
func (s *Server) initAuth() {
	if s.cfg.AuthDisable {
		s.authOn = false
		return
	}
	if s.sessions != nil {
		return
	}
	s.sessions = s.authn.Sessions
	local := s.cfg.Auth.Local.Enabled
	if !local && !s.cfg.Auth.LDAP.Enabled && !s.cfg.Auth.OAuth2.Enabled {
		s.authLogger.Fatalw("no authentication backend enabled",
			"hint", "set auth.local.enabled, auth.ldap.enabled or auth.oauth2.enabled to true, or auth_disable: true to run the API open")
	}
	s.authOn = true
	var n int
	if s.authn.Users != nil {
		n, _ = s.authn.Users.CountUsers(context.Background()) //nolint:errcheck // store errors only affect the log line below
	}
	switch {
	case n > 0:
		s.authLogger.Infow("UI authentication enabled", "users", n, "backends", s.loginBackends())
	case local:
		s.authLogger.Warnw("local login enabled but no users are configured yet",
			"backends", s.loginBackends(),
			"hint", "create the first account with: strangsible-server user add <name> -s server.yml")
	default:
		s.authLogger.Infow("UI authentication enabled via external login backends", "backends", s.loginBackends())
	}
}

// loginBackends lists the enabled backends ("local", "ldap", "oauth2") for the
// startup log lines and the GET /api/v1/login/methods response.
func (s *Server) loginBackends() []string {
	b := []string{}
	if s.cfg.Auth.Local.Enabled {
		b = append(b, "local")
	}
	if s.cfg.Auth.LDAP.Enabled {
		b = append(b, "ldap")
	}
	if s.cfg.Auth.OAuth2.Enabled {
		b = append(b, "oauth2")
	}
	return b
}

// resolveAuth checks r's credentials — a session (role fixed at login, groups feed project
// gates) wins over a bearer token; bearer tokens are tried against the master's in-memory
// worker-token registry first, then the database token store (owner role re-resolved per
// request); auth off means admin.
func (s *Server) resolveAuth(r *http.Request) Auth {
	var a Auth
	if sess, ok := s.sessionFrom(r); ok {
		a.User = sess.Username
		a.SessionUser = sess.Username
		a.Role = sess.Role
		a.Groups = sess.Groups
	} else if raw, ok := bearerTokenValue(r); ok {
		if wt, ok := s.authn.WorkerTokens.Lookup(raw); ok {
			// Machine-issued worker tokens carry the secret-manager role and are
			// bound to one project; the scope is enforced in requireAuth.
			a.User = wt.Owner
			a.Role = auth.RoleSecretManager
			a.WorkerToken = wt.Project
		} else if s.authn.Tokens != nil {
			if tok, err := s.authn.Tokens.Lookup(r.Context(), raw); err == nil {
				a.User = tok.Owner
				a.Role = s.tokenRole(r.Context(), tok.Owner)
			}
		}
	}
	if !s.authOn {
		a.Role = auth.RoleAdmin
	}
	return a
}

// tokenRole resolves a bearer token owner's role: local accounts add stored roles on top of
// the default; external identities use default and group mappings, with no group claims.
func (s *Server) tokenRole(ctx context.Context, owner string) auth.Role {
	if s.authn.Users != nil {
		if u, err := s.authn.Users.GetUser(ctx, owner); err == nil {
			return s.authn.Roles.ResolveLocal(owner, u.Roles)
		}
	}
	return s.authn.Roles.Resolve(owner, nil)
}

// sessionFrom resolves the session carried by the request cookie, if any.
func (s *Server) sessionFrom(r *http.Request) (*auth.Session, bool) {
	if s.sessions == nil {
		return nil, false
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return nil, false
	}
	sess, err := s.sessions.Lookup(r.Context(), c.Value)
	if err != nil || sess == nil {
		return nil, false
	}
	return sess, true
}

// bearerTokenValue reads a bearer credential from Authorization, falling back to
// the webhook header only when that header is absent.
func bearerTokenValue(r *http.Request) (string, bool) {
	value := r.Header.Get("Authorization")
	if token := r.Header.Get("X-Strangsible-Token"); token != "" && value == "" {
		value = "Bearer " + token
	}
	token, ok := strings.CutPrefix(value, "Bearer ")
	if !ok || token == "" {
		return "", false
	}
	return token, true
}

// authMiddleware resolves the identity per request into the context (read via
// FromRequest); admission is decided per route by the route table, not here.
func (s *Server) authMiddleware(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		r := c.Request()
		a := s.resolveAuth(r)
		c.SetRequest(r.WithContext(context.WithValue(r.Context(), authKey{}, a)))
		return next(c)
	}
}

// requireAuth rejects requests without a session user; the route table
// applies it to every route that is not open. Machine-issued worker tokens
// are additionally bound to one project: they are refused on every route
// that does not carry exactly that project.
func (s *Server) requireAuth(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if s.authOn {
			id := FromRequest(c.Request())
			if id.User == "" {
				return probNotAuthenticated.new()
			}
			if id.WorkerToken != "" && c.Param("project") != id.WorkerToken {
				return probForbidden.new("worker token is scoped to project " + id.WorkerToken)
			}
		}
		return next(c)
	}
}

// requireRole gates a route on the caller holding at least min. On project-scoped routes
// (:project present), project.yml group mappings may raise the role above the session role.
func (s *Server) requireRole(min auth.Role) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			id := FromRequest(c.Request())
			if s.roleForProject(c.Param("project"), id).AtLeast(min) {
				return next(c)
			}
			return probInsufficientRole.new(min)
		}
	}
}

// requireWebhookAuth authenticates a git sync webhook call. It accepts either:
//   - a project-scoped webhook key (whk_...) in Authorization: Bearer or X-Strangsible-Token, or
//   - an authenticated user/session/token with at least RoleMachine on the project.
func (s *Server) requireWebhookAuth(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if !s.authOn {
			return next(c)
		}
		r := c.Request()
		project := c.Param("project")
		if raw, ok := bearerTokenValue(r); ok && s.ctl.Store != nil {
			if projectID, err := s.ctl.Store.ProjectID(r.Context(), project); err == nil {
				if _, err := s.ctl.Store.LookupWebhookKey(r.Context(), projectID, raw); err == nil {
					return next(c)
				}
			}
		}
		id := FromRequest(r)
		if id.User == "" {
			return probNotAuthenticated.new()
		}
		if id.WorkerToken != "" && project != id.WorkerToken {
			return probForbidden.new("worker token is scoped to project " + id.WorkerToken)
		}
		if !s.roleForProject(project, id).AtLeast(auth.RoleMachine) {
			return probInsufficientRole.new(auth.RoleMachine)
		}
		return next(c)
	}
}

// roleForProject resolves id's role in the project: the global role raised by the project's
// group mappings. It never falls below the session role, so changes apply at next login.
func (s *Server) roleForProject(project string, id Auth) auth.Role {
	if project == "" || len(id.Groups) == 0 || s.authn.Roles == nil {
		return id.Role
	}
	role := s.authn.Roles.ResolveFor(id.User, id.Groups, project)
	if id.Role.AtLeast(role) {
		return id.Role
	}
	return role
}
