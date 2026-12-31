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

// registerAPIRoutes wires the versioned route table — the single source of truth for URLs.
// Admission is per route: no middleware is public; requireAuth needs a session; role gates restrict.
func (s *Server) registerAPIRoutes(e *echo.Echo) {
	// --- system / authentication (no session required) ---------------------
	e.GET(apiPrefix+"/health", s.Health)
	e.POST(apiPrefix+"/login", s.Login)
	e.POST(apiPrefix+"/login/ldap", s.LoginLDAP)
	// Public: the sign-in screen needs the enabled backends before any session exists.
	e.GET(apiPrefix+"/login/methods", s.LoginMethods)
	e.GET(apiPrefix+"/login/oauth2", s.LoginOAuth2)
	e.GET(apiPrefix+"/login/oauth2/callback", s.LoginOAuth2Callback)
	e.POST(apiPrefix+"/logout", s.Logout)
	e.GET(apiPrefix+"/me", s.Me)
	// GET /api/v1/openapi.json is registered with the docs routes in api.go.

	// Role gates follow the role hierarchy (viewer < machine < user < secret-manager < admin);
	// project-scoped routes re-resolve against project.yml mappings automatically.
	asViewer := s.requireRole(auth.RoleViewer)
	asUser := s.requireRole(auth.RoleUser)
	asSecretManager := s.requireRole(auth.RoleSecretManager)
	asAdmin := s.requireRole(auth.RoleAdmin)

	// The sync hook accepts a project-scoped webhook key (or machine-role credentials).
	e.POST(apiPrefix+"/projects/:project/hook", s.Hook, s.requireWebhookAuth)

	// --- API tokens (owner-global credentials) -----------------------------
	tokens := e.Group(apiPrefix+"/tokens", s.requireAuth)
	tokens.GET("", s.ListTokens, asViewer)
	tokens.POST("", s.CreateToken, asAdmin)
	tokens.DELETE("/:name", s.DeleteToken, asAdmin)

	// --- projects and project-scoped resources -----------------------------
	projects := e.Group(apiPrefix+"/projects", s.requireAuth)
	projects.GET("", s.ListProjects, asViewer)

	project := projects.Group("/:project")
	project.GET("", s.GetProject, asViewer)
	project.GET("/hosts", s.ListHosts, asViewer)
	project.PATCH("/hosts/:host", s.PatchHost, asUser)
	project.GET("/hostkeys", s.ListHostKeys, asViewer)
	project.GET("/playbooks", s.ProjectPlaybooks, asViewer)
	project.GET("/runs", s.ProjectRuns, asViewer)
	project.GET("/runs/:run", s.ProjectRun, asViewer)
	project.PATCH("/runs/:run", s.PatchProjectRun, asUser)
	project.GET("/hook/events", s.ListWebhookEvents, asViewer)
	project.GET("/hook/keys", s.ListWebhookKeys, asViewer)
	project.POST("/hook/keys", s.CreateWebhookKey, asSecretManager)
	project.DELETE("/hook/keys/:name", s.DeleteWebhookKey, asSecretManager)
	project.GET("/ssh-keys", s.ListSSHKeys, asViewer)
	project.POST("/ssh-keys", s.CreateSSHKey, asSecretManager)
	project.DELETE("/ssh-keys/:name", s.DeleteSSHKey, asSecretManager)

	secrets := project.Group("/secrets", asSecretManager)
	secrets.GET("", s.ListSecrets)
	secrets.POST("", s.CreateSecret)
	secrets.GET("/:name", s.GetSecret)
	secrets.PUT("/:name", s.UpdateSecret)
	secrets.DELETE("/:name", s.DeleteSecret)

	// --- playbook-scoped resources -----------------------------------------
	playbook := project.Group("/playbooks/:playbook")
	playbook.GET("/files/:kind", s.PlaybookFile, asViewer)
	playbook.GET("/runs", s.PlaybookRuns, asViewer)
	playbook.POST("/runs", s.TriggerPlaybookRun, asUser)
	playbook.GET("/runs/:run", s.PlaybookRun, asViewer)
	playbook.PATCH("/runs/:run", s.PatchPlaybookRun, asUser)
	playbook.GET("/runs/:run/tasks", s.PlaybookRunTasks, asViewer)
	playbook.GET("/changes", s.PlaybookChanges, asViewer)

	pbHost := playbook.Group("/hosts/:host")
	pbHost.GET("/runs", s.HostRuns, asViewer)
	pbHost.POST("/runs", s.TriggerHostRun, asUser)
	pbHost.GET("/runs/:run", s.HostRun, asViewer)
	pbHost.PATCH("/runs/:run", s.PatchHostRun, asUser)
	pbHost.GET("/runs/:run/tasks", s.HostRunTasks, asViewer)
	pbHost.GET("/changes", s.HostChanges, asViewer)
}
