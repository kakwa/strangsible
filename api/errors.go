package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/moogar0880/problems"
)

// defaultProblemDocsBase is the fallback base for problem type URLs.
const defaultProblemDocsBase = "https://kakwa.github.io/strangsible/docs/problems"

// problemDocsBase is the effective base, overridable via problem_docs_url.
var problemDocsBase = defaultProblemDocsBase

func problemType(anchor string) string { return problemDocsBase + "#" + anchor }

// Every error the API answers with is an RFC 9457 problem document.

// newProblem builds a problem document whose type is the docs anchor slug.
func newProblem(status int, slug, title, detail string) *problems.Problem {
	return problems.NewDetailedProblem(status, detail).
		WithType(problemType(slug)).
		WithTitle(title)
}

// errInvalidRequest is the generic 400.
func errInvalidRequest(detail string) *problems.Problem {
	return newProblem(http.StatusBadRequest, "invalid-request", "Invalid request", detail)
}

// errInvalidLimitOrCursor covers a malformed limit or cursor query parameter.
func errInvalidLimitOrCursor(detail string) *problems.Problem {
	return newProblem(http.StatusBadRequest, "invalid-limit-or-cursor", "Invalid limit or cursor", detail)
}

// errInvalidRunID covers a {run} path parameter that is not a positive integer.
func errInvalidRunID(runID string) *problems.Problem {
	return newProblem(http.StatusBadRequest, "invalid-run-id", "Invalid run ID",
		fmt.Sprintf("invalid run ID %q", runID))
}

// errInvalidJSONPatch covers a malformed or unsupported JSON Patch request.
func errInvalidJSONPatch(detail string) *problems.Problem {
	return newProblem(http.StatusBadRequest, "invalid-json-patch", "Invalid JSON Patch", detail)
}

// errInvalidSecretName covers a missing or malformed secret name.
func errInvalidSecretName(detail string) *problems.Problem {
	return newProblem(http.StatusBadRequest, "invalid-secret-name", "Invalid secret name", detail)
}

// errInvalidSSHKey covers unparseable private key material.
func errInvalidSSHKey() *problems.Problem {
	return newProblem(http.StatusBadRequest, "invalid-ssh-key", "Unparseable SSH private key",
		"private_key is not a parseable SSH private key")
}

// errNotAuthenticated covers requests without a usable session or token.
func errNotAuthenticated() *problems.Problem {
	return newProblem(http.StatusUnauthorized, "not-authenticated", "Not authenticated", "not authenticated")
}

// errInvalidCredentials is identical for unknown user and wrong password: the API must not allow account enumeration.
func errInvalidCredentials() *problems.Problem {
	return newProblem(http.StatusUnauthorized, "invalid-credentials", "Invalid credentials", "invalid username or password")
}

// errAuthenticationDisabled covers login while auth_disable is set.
func errAuthenticationDisabled() *problems.Problem {
	return newProblem(http.StatusUnauthorized, "authentication-disabled", "Authentication is disabled",
		"authentication is disabled by auth_disable")
}

// errLocalLoginDisabled covers local login while the local backend is off.
func errLocalLoginDisabled() *problems.Problem {
	return newProblem(http.StatusUnauthorized, "local-login-disabled", "Local login is disabled",
		"local login is not enabled: set auth.local.enabled to true and create an account with strangsible-server user add")
}

// errLDAPNotConfigured covers LDAP login without a configured LDAP client.
func errLDAPNotConfigured() *problems.Problem {
	return newProblem(http.StatusUnauthorized, "ldap-not-configured", "LDAP login is not configured", "LDAP login is not configured")
}

// errOAuth2NotConfigured covers OAuth2 login without a configured client.
func errOAuth2NotConfigured() *problems.Problem {
	return newProblem(http.StatusUnauthorized, "oauth2-not-configured", "OAuth2 login is not configured", "OAuth2 login is not configured")
}

// errInsufficientRole covers an identity without the role the route requires.
func errInsufficientRole(required string) *problems.Problem {
	return newProblem(http.StatusForbidden, "insufficient-role", "Insufficient role",
		fmt.Sprintf("insufficient role: this action requires the %s role", required))
}

// errForbidden covers an identity that is authenticated but not allowed on the
// route (e.g. a worker token used outside its project).
func errForbidden(detail string) *problems.Problem {
	return newProblem(http.StatusForbidden, "forbidden", "Forbidden", detail)
}

// errUnknownProject covers a project with no configuration or database row.
func errUnknownProject(name string) *problems.Problem {
	return newProblem(http.StatusNotFound, "unknown-project", "Unknown project",
		fmt.Sprintf("unknown project %q", name))
}

// errUnknownPlaybook covers a playbook not configured for its project.
func errUnknownPlaybook(playbook, project string) *problems.Problem {
	return newProblem(http.StatusNotFound, "unknown-playbook", "Unknown playbook",
		fmt.Sprintf("unknown playbook %q for project %q", playbook, project))
}

// errUnknownSecret covers a secret that does not exist in its project.
func errUnknownSecret(name string) *problems.Problem {
	return newProblem(http.StatusNotFound, "unknown-secret", "Unknown secret",
		fmt.Sprintf("unknown secret %q", name))
}

// errUnknownToken covers a token that does not exist for its owner.
func errUnknownToken(name string) *problems.Problem {
	return newProblem(http.StatusNotFound, "unknown-token", "Unknown token",
		fmt.Sprintf("unknown token %q", name))
}

// errUnknownRun covers a run that does not exist or does not match the URL.
func errUnknownRun(detail string) *problems.Problem {
	return newProblem(http.StatusNotFound, "unknown-run", "Unknown run", detail)
}

// errUnknownSSHKey covers an SSH key that does not exist for its project.
func errUnknownSSHKey(name string) *problems.Problem {
	return newProblem(http.StatusNotFound, "unknown-ssh-key", "Unknown SSH key",
		fmt.Sprintf("unknown SSH key %q", name))
}

// errNoFileConfigured covers a file kind with no configured path, or a missing one.
func errNoFileConfigured(detail string) *problems.Problem {
	return newProblem(http.StatusNotFound, "no-file-configured", "No file configured", detail)
}

// errNoGitSyncConfigured covers the project hook without a git syncer configured.
func errNoGitSyncConfigured() *problems.Problem {
	return newProblem(http.StatusNotFound, "no-git-sync-configured", "No git sync configured",
		"no git-backed project is configured")
}

// errNoPendingHostKey covers a decision for a host with no pending key.
func errNoPendingHostKey(host string) *problems.Problem {
	return newProblem(http.StatusNotFound, "no-pending-host-key", "No pending host key",
		fmt.Sprintf("no pending host key for host %q", host))
}

// errConflict covers creating an existing resource or a contradictory decision.
func errConflict(detail string) *problems.Problem {
	return newProblem(http.StatusConflict, "conflict", "Conflict", detail)
}

// errFileTooLarge covers a file exceeding the size limit the API serves.
func errFileTooLarge(detail string) *problems.Problem {
	return newProblem(http.StatusRequestEntityTooLarge, "file-too-large", "File too large", detail)
}

// errBadGateway covers a failure of the upstream git sync.
func errBadGateway(err error) *problems.Problem {
	return newProblem(http.StatusBadGateway, "bad-gateway", "Bad gateway", err.Error())
}

// errTokenStorageNotConfigured covers token endpoints without token storage.
func errTokenStorageNotConfigured() *problems.Problem {
	return newProblem(http.StatusServiceUnavailable, "token-storage-not-configured", "Token storage is not configured",
		"token storage is not configured")
}

// errRunHistoryStoreUnavailable covers run history endpoints without a store.
func errRunHistoryStoreUnavailable() *problems.Problem {
	return newProblem(http.StatusServiceUnavailable, "run-history-store-unavailable", "Run history store is unavailable",
		"run history store is unavailable")
}

// errRunTriggeringUnavailable covers run triggers without a queue configured.
func errRunTriggeringUnavailable() *problems.Problem {
	return newProblem(http.StatusServiceUnavailable, "run-triggering-unavailable", "Run triggering is unavailable",
		"run triggering is unavailable")
}

// errInternal is the 500 pass-through; the raw error is kept in detail for debugging.
func errInternal(err error) *problems.Problem {
	return newProblem(http.StatusInternalServerError, "internal", "Internal server error", err.Error())
}

// apiError mirrors the problem JSON shape for the OpenAPI description; the
// runtime body is a problems.Problem serialized by the error handler.
type apiError struct {
	Type     string `json:"type" example:"https://kakwa.github.io/strangsible/docs/problems#unknown-project"`
	Title    string `json:"title" example:"Unknown project"`
	Status   int    `json:"status" example:"404"`
	Detail   string `json:"detail" example:"unknown project \"acme\""`
	Instance string `json:"instance,omitempty"`
}

// apiErrorHandler writes problem documents for Problem and HTTPError, with a
// 500 fallback for anything else.
func apiErrorHandler(c *echo.Context, err error) {
	status, body := http.StatusInternalServerError, any(apiError{
		Type:   problemType("internal"),
		Title:  "Internal server error",
		Status: http.StatusInternalServerError,
		Detail: err.Error(),
	})
	var p *problems.Problem
	var he *echo.HTTPError
	switch {
	case errors.As(err, &p):
		p.Instance = c.Request().URL.String()
		status, body = p.Status, p
	case errors.As(err, &he):
		status, body = he.Code, apiError{
			Type:   problems.DefaultURL,
			Title:  http.StatusText(he.Code),
			Status: he.Code,
			Detail: err.Error(),
		}
	}
	_ = c.JSON(status, body)
	c.Response().Header().Set("Content-Type", problems.ProblemMediaType)
}
