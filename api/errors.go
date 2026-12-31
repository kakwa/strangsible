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

// problemSpec defines an RFC 9457 problem template: HTTP status, docs anchor
// slug, title, and a printf format string for detail (used verbatim without args).
type problemSpec struct {
	status int
	slug   string
	title  string
	detail string
}

func (p problemSpec) new(args ...any) *problems.Problem {
	detail := p.detail
	if len(args) > 0 {
		detail = fmt.Sprintf(p.detail, args...)
	}
	return problems.NewDetailedProblem(p.status, detail).
		WithType(problemType(p.slug)).
		WithTitle(p.title)
}

var (
	probInvalidRequest             = problemSpec{http.StatusBadRequest, "invalid-request", "Invalid request", "%v"}
	probInvalidLimitOrCursor       = problemSpec{http.StatusBadRequest, "invalid-limit-or-cursor", "Invalid limit or cursor", "%v"}
	probInvalidRunID               = problemSpec{http.StatusBadRequest, "invalid-run-id", "Invalid run ID", "invalid run ID %q"}
	probInvalidJSONPatch           = problemSpec{http.StatusBadRequest, "invalid-json-patch", "Invalid JSON Patch", "%v"}
	probInvalidSecretName          = problemSpec{http.StatusBadRequest, "invalid-secret-name", "Invalid secret name", "%v"}
	probInvalidSSHKey              = problemSpec{http.StatusBadRequest, "invalid-ssh-key", "Unparseable SSH private key", "private_key is not a parseable SSH private key"}
	probNotAuthenticated           = problemSpec{http.StatusUnauthorized, "not-authenticated", "Not authenticated", "not authenticated"}
	probInvalidCredentials         = problemSpec{http.StatusUnauthorized, "invalid-credentials", "Invalid credentials", "invalid username or password"}
	probAuthenticationDisabled     = problemSpec{http.StatusUnauthorized, "authentication-disabled", "Authentication is disabled", "authentication is disabled by auth_disable"}
	probLocalLoginDisabled         = problemSpec{http.StatusUnauthorized, "local-login-disabled", "Local login is disabled", "local login is not enabled: set auth.local.enabled to true and create an account with strangsible-server user add"}
	probLDAPNotConfigured          = problemSpec{http.StatusUnauthorized, "ldap-not-configured", "LDAP login is not configured", "LDAP login is not configured"}
	probOAuth2NotConfigured        = problemSpec{http.StatusUnauthorized, "oauth2-not-configured", "OAuth2 login is not configured", "OAuth2 login is not configured"}
	probInsufficientRole           = problemSpec{http.StatusForbidden, "insufficient-role", "Insufficient role", "insufficient role: this action requires the %s role"}
	probForbidden                  = problemSpec{http.StatusForbidden, "forbidden", "Forbidden", "%v"}
	probManagedByConfig            = problemSpec{http.StatusForbidden, "managed-by-config", "Managed by configuration", "%v"}
	probUnknownProject             = problemSpec{http.StatusNotFound, "unknown-project", "Unknown project", "unknown project %q"}
	probUnknownPlaybook            = problemSpec{http.StatusNotFound, "unknown-playbook", "Unknown playbook", "unknown playbook %q for project %q"}
	probUnknownSecret              = problemSpec{http.StatusNotFound, "unknown-secret", "Unknown secret", "unknown secret %q"}
	probUnknownToken               = problemSpec{http.StatusNotFound, "unknown-token", "Unknown token", "unknown token %q"}
	probUnknownWebhookKey          = problemSpec{http.StatusNotFound, "unknown-webhook-key", "Unknown webhook key", "unknown webhook key %q"}
	probUnknownRun                 = problemSpec{http.StatusNotFound, "unknown-run", "Unknown run", "%v"}
	probUnknownSSHKey              = problemSpec{http.StatusNotFound, "unknown-ssh-key", "Unknown SSH key", "unknown SSH key %q"}
	probNoFileConfigured           = problemSpec{http.StatusNotFound, "no-file-configured", "No file configured", "%v"}
	probNoGitSyncConfigured        = problemSpec{http.StatusNotFound, "no-git-sync-configured", "No git sync configured", "no git-backed project is configured"}
	probNoPendingHostKey           = problemSpec{http.StatusNotFound, "no-pending-host-key", "No pending host key", "no pending host key for host %q"}
	probConflict                   = problemSpec{http.StatusConflict, "conflict", "Conflict", "%v"}
	probFileTooLarge               = problemSpec{http.StatusRequestEntityTooLarge, "file-too-large", "File too large", "%v"}
	probBadGateway                 = problemSpec{http.StatusBadGateway, "bad-gateway", "Bad gateway", "%v"}
	probTokenStorageNotConfigured  = problemSpec{http.StatusServiceUnavailable, "token-storage-not-configured", "Token storage is not configured", "token storage is not configured"}
	probRunHistoryStoreUnavailable = problemSpec{http.StatusServiceUnavailable, "run-history-store-unavailable", "Run history store is unavailable", "run history store is unavailable"}
	probRunTriggeringUnavailable   = problemSpec{http.StatusServiceUnavailable, "run-triggering-unavailable", "Run triggering is unavailable", "run triggering is unavailable"}
	probInternal                   = problemSpec{http.StatusInternalServerError, "internal", "Internal server error", "%v"}
)

// mapErr returns mapped when err matches target, or probInternal.new(err) otherwise.
func mapErr(err, target error, mapped *problems.Problem) error {
	if errors.Is(err, target) {
		return mapped
	}
	return probInternal.new(err)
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
