package api

import (
	"github.com/kakwa/strangsible/auth"
	"github.com/labstack/echo/v5"
)

// apiVersion is the current version of the HTTP API. Every API route lives
// under /api/v1; flat /api/* aliases have been removed.
const apiVersion = "v1"

// apiPrefix is the versioned prefix of every API route.
const apiPrefix = "/api/" + apiVersion

// Role gates for the routes. Reading is granted at the viewer level, so
// userRORoles admits every role. The lists below are shared by the global
// gates and the project-scoped gates: project-scoped routes resolve the
// caller's role for the route's project (a project's own role mappings in
// project.yml can raise it), while the global gates use the role fixed at
// login.
var (
	// userRORoles admits every role: reading is granted at the viewer level.
	userRORoles = []auth.Role{auth.RoleViewer, auth.RoleMachine, auth.RoleUser, auth.RoleSecretManager, auth.RoleAdmin}
	// userRWRoles admits user and above.
	userRWRoles = []auth.Role{auth.RoleUser, auth.RoleSecretManager, auth.RoleAdmin}
	// secretManagerRoles manages secrets and SSH keys on top of user access.
	secretManagerRoles = []auth.Role{auth.RoleSecretManager, auth.RoleAdmin}
	// adminRoles manages projects, users and tokens.
	adminRoles = []auth.Role{auth.RoleAdmin}
	// hookRoles is the sync hook: a write that also admits the machine role,
	// which must not reach the other user-gated routes.
	hookRoles = []auth.Role{auth.RoleUser, auth.RoleSecretManager, auth.RoleAdmin, auth.RoleMachine}

	asUserRO = requireRole(userRORoles...)
	asAdmin  = requireRole(adminRoles...)
)

// registerAPIRoutes wires the complete versioned route table. Handler
// implementations (and their swaggo annotations) live in this package; this
// file is the single source of truth for the URL layout. Each route carries
// its own admission: no middleware means the route is public, requireAuth
// demands a session user, and a role gate on top restricts which roles may
// call.
func (s *Server) registerAPIRoutes(e *echo.Echo) {
	// --- system / authentication (no session required) ---------------------
	e.GET(apiPrefix+"/health", s.Health)
	e.POST(apiPrefix+"/login", s.Login)
	e.POST(apiPrefix+"/login/ldap", s.LoginLDAP)
	// Public: the sign-in screen needs the enabled backends before any
	// session exists.
	e.GET(apiPrefix+"/login/methods", s.LoginMethods)
	e.GET(apiPrefix+"/login/oauth2", s.LoginOAuth2)
	e.GET(apiPrefix+"/login/oauth2/callback", s.LoginOAuth2Callback)
	e.POST(apiPrefix+"/logout", s.Logout)
	e.GET(apiPrefix+"/me", s.Me)
	// GET /api/v1/openapi.json is registered with the docs routes in api.go.

	// --- API tokens --------------------------------------------------------
	// Tokens are global credentials of their owner: they work against every
	// project, so the routes are not nested under one.
	tokens := e.Group(apiPrefix + "/tokens")
	tokens.GET("", s.ListTokens, s.requireAuth, asUserRO)
	tokens.POST("", s.CreateToken, s.requireAuth, asAdmin)
	tokens.DELETE("/:name", s.DeleteToken, s.requireAuth, asAdmin)

	// Project-scoped gates: the caller's role is resolved for the route's
	// project, so a project's own role mappings (project.yml) can raise it
	// above the global role fixed at login.
	projRO := s.projectRole(userRORoles...)
	projRW := s.projectRole(userRWRoles...)
	projSecretManager := s.projectRole(secretManagerRoles...)
	projHook := s.projectRole(hookRoles...)

	// --- projects --------------------------------------------------------
	e.GET(apiPrefix+"/projects", s.ListProjects, s.requireAuth, asUserRO)
	e.GET(apiPrefix+"/projects/:project", s.GetProject, s.requireAuth, projRO)

	// --- project resources ----------------------------------------------
	project := e.Group(apiPrefix + "/projects/:project")
	project.GET("/hosts", s.ListHosts, s.requireAuth, projRO)
	project.GET("/playbooks", s.ProjectPlaybooks, s.requireAuth, projRO)
	project.GET("/playbooks/:playbook/files/:kind", s.PlaybookFile, s.requireAuth, projRO)
	project.GET("/runs", s.ProjectRuns, s.requireAuth, projRO)
	project.GET("/runs/:run", s.ProjectRun, s.requireAuth, projRO)
	// The sync hook admits the machine role so machines can trigger a sync
	// without a user session; the role gate restricts it to machine and above.
	project.POST("/hook", s.Hook, s.requireAuth, projHook)
	project.GET("/ssh-keys", s.ListSSHKeys, s.requireAuth, projRO)
	project.POST("/ssh-keys", s.CreateSSHKey, s.requireAuth, projSecretManager)
	project.DELETE("/ssh-keys/:name", s.DeleteSSHKey, s.requireAuth, projSecretManager)
	project.GET("/secrets", s.ListSecrets, s.requireAuth, projRO)
	project.POST("/secrets", s.CreateSecret, s.requireAuth, projSecretManager)
	project.GET("/secrets/:name", s.GetSecret, s.requireAuth, projRO)
	project.PUT("/secrets/:name", s.UpdateSecret, s.requireAuth, projSecretManager)
	project.POST("/secrets/:name/rotate", s.RotateSecret, s.requireAuth, projSecretManager)
	project.DELETE("/secrets/:name", s.DeleteSecret, s.requireAuth, projSecretManager)
	// Any role may tick a version UUID it holds for this project, machine
	// accounts included.
	project.POST("/secret-tickers/:uuid", s.TickSecret, s.requireAuth, projRO)

	// --- host key resources -------------------------------------------------
	// Host keys are stored per project: the pending/rejected list and the
	// approve/reject patch live on the project, not on a playbook.
	host := e.Group(apiPrefix + "/projects/:project/hosts/:host")
	host.PATCH("", s.PatchHost, s.requireAuth, projRW)
	project.GET("/hostkeys", s.ListHostKeys, s.requireAuth, projRO)

	// --- playbook-scoped run resources -------------------------------------
	playbook := e.Group(apiPrefix + "/projects/:project/playbooks/:playbook")
	playbook.GET("/runs", s.PlaybookRuns, s.requireAuth, projRO)
	playbook.POST("/runs", s.TriggerPlaybookRun, s.requireAuth, projRW)
	playbook.GET("/runs/:run", s.PlaybookRun, s.requireAuth, projRO)
	playbook.GET("/runs/:run/tasks", s.PlaybookRunTasks, s.requireAuth, projRO)

	// --- playbook-scoped host resources ------------------------------------
	pbHost := e.Group(apiPrefix + "/projects/:project/playbooks/:playbook/hosts/:host")
	pbHost.GET("/runs", s.HostRuns, s.requireAuth, projRO)
	pbHost.POST("/runs", s.TriggerHostRun, s.requireAuth, projRW)
	pbHost.GET("/runs/:run", s.HostRun, s.requireAuth, projRO)
	pbHost.GET("/runs/:run/tasks", s.HostRunTasks, s.requireAuth, projRO)
}
