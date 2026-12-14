package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
	"github.com/moogar0880/problems"
)

// defaultProblemDocsBase is the fallback base for problem type URLs.
const defaultProblemDocsBase = "https://kakwa.github.io/strangsible/docs/problems"

// problemDocsBase is the effective base, overridable via problem_docs_url.
var problemDocsBase = defaultProblemDocsBase

func problemType(anchor string) string { return problemDocsBase + "#" + anchor }

// Every error the API answers with is an RFC 9457 problem document.

// errInvalidRequest is the generic 400.
func errInvalidRequest(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest, detail).
		WithType(problemType("invalid-request")).
		WithTitle("Invalid request")
}

// errInvalidLimitOrCursor covers a malformed limit or cursor query parameter.
func errInvalidLimitOrCursor(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest, detail).
		WithType(problemType("invalid-limit-or-cursor")).
		WithTitle("Invalid limit or cursor")
}

// errInvalidRunID covers a {run} path parameter that is not a positive integer.
func errInvalidRunID(runID string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest, fmt.Sprintf("invalid run ID %q", runID)).
		WithType(problemType("invalid-run-id")).
		WithTitle("Invalid run ID")
}

// errInvalidJSONPatch covers a malformed or unsupported JSON Patch request.
func errInvalidJSONPatch(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest, detail).
		WithType(problemType("invalid-json-patch")).
		WithTitle("Invalid JSON Patch")
}

// errSSHApprovalDisabled covers host key approval without SSH configured.
func errSSHApprovalDisabled() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest,
		"SSH host key approval is not enabled").
		WithType(problemType("ssh-approval-disabled")).
		WithTitle("SSH host key approval is disabled")
}

// errInvalidSecretName covers a missing or malformed secret name.
func errInvalidSecretName(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest, detail).
		WithType(problemType("invalid-secret-name")).
		WithTitle("Invalid secret name")
}

// errReservedSecretName covers a name reserved for the store's internals.
func errReservedSecretName(name string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest,
		fmt.Sprintf("secret %q: %s", name, store.ErrReservedSecretName.Error())).
		WithType(problemType("reserved-secret-name")).
		WithTitle("Reserved secret name")
}

// errUnknownSecretType covers a type other than internal or vault.
func errUnknownSecretType(typ string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest,
		fmt.Sprintf("unknown secret type %q (use %q or %q)", typ, store.SecretTypeInternal, store.SecretTypeVault)).
		WithType(problemType("unknown-secret-type")).
		WithTitle("Unknown secret type")
}

// errInvalidVaultSecret covers a vault secret request violating that type's rules.
func errInvalidVaultSecret(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest, detail).
		WithType(problemType("invalid-vault-secret")).
		WithTitle("Invalid vault secret")
}

// errVaultSecretExternallyManaged covers editing a vault secret whose value lives in Vault.
func errVaultSecretExternallyManaged() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest,
		store.ErrVaultSecretManagedExternally.Error()).
		WithType(problemType("vault-secret-externally-managed")).
		WithTitle("Vault secret is managed in Vault")
}

// errNoRotationSetting covers rotation of a secret without a rotation setting.
func errNoRotationSetting(name string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest,
		fmt.Sprintf("secret %q: %s", name, store.ErrNoRotationSetting.Error())).
		WithType(problemType("no-rotation-setting")).
		WithTitle("Secret has no rotation setting")
}

// errInvalidSSHKey covers unparseable private key material.
func errInvalidSSHKey() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadRequest,
		"private_key is not a parseable SSH private key").
		WithType(problemType("invalid-ssh-key")).
		WithTitle("Unparseable SSH private key")
}

// errNotAuthenticated covers requests without a usable session or token.
func errNotAuthenticated() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusUnauthorized, "not authenticated").
		WithType(problemType("not-authenticated")).
		WithTitle("Not authenticated")
}

// errInvalidCredentials is identical for unknown user and wrong password: the API must not allow account enumeration.
func errInvalidCredentials() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusUnauthorized, "invalid username or password").
		WithType(problemType("invalid-credentials")).
		WithTitle("Invalid credentials")
}

// errAuthenticationDisabled covers login while auth_disable is set.
func errAuthenticationDisabled() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusUnauthorized,
		"authentication is disabled by auth_disable").
		WithType(problemType("authentication-disabled")).
		WithTitle("Authentication is disabled")
}

// errLocalLoginDisabled covers local login while the local backend is off.
func errLocalLoginDisabled() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusUnauthorized,
		"local login is not enabled: set auth.local.enabled to true and create an account with strangsible-server user add").
		WithType(problemType("local-login-disabled")).
		WithTitle("Local login is disabled")
}

// errLDAPNotConfigured covers LDAP login without a configured LDAP client.
func errLDAPNotConfigured() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusUnauthorized, "LDAP login is not configured").
		WithType(problemType("ldap-not-configured")).
		WithTitle("LDAP login is not configured")
}

// errOAuth2NotConfigured covers OAuth2 login without a configured client.
func errOAuth2NotConfigured() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusUnauthorized, "OAuth2 login is not configured").
		WithType(problemType("oauth2-not-configured")).
		WithTitle("OAuth2 login is not configured")
}

// errInsufficientRole covers an identity without the role the route requires.
func errInsufficientRole(required string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusForbidden,
		fmt.Sprintf("insufficient role: this action requires the %s role", required)).
		WithType(problemType("insufficient-role")).
		WithTitle("Insufficient role")
}

// errUnknownProject covers a project with no configuration or database row.
func errUnknownProject(name string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound, fmt.Sprintf("unknown project %q", name)).
		WithType(problemType("unknown-project")).
		WithTitle("Unknown project")
}

// errUnknownPlaybook covers a playbook not configured for its project.
func errUnknownPlaybook(playbook, project string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound,
		fmt.Sprintf("unknown playbook %q for project %q", playbook, project)).
		WithType(problemType("unknown-playbook")).
		WithTitle("Unknown playbook")
}

// errUnknownSecret covers a secret that does not exist in its project.
func errUnknownSecret(name string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound, fmt.Sprintf("unknown secret %q", name)).
		WithType(problemType("unknown-secret")).
		WithTitle("Unknown secret")
}

// errUnknownToken covers a token that does not exist for its owner.
func errUnknownToken(name string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound, fmt.Sprintf("unknown token %q", name)).
		WithType(problemType("unknown-token")).
		WithTitle("Unknown token")
}

// errUnknownRun covers a run that does not exist or does not match the URL.
func errUnknownRun(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound, detail).
		WithType(problemType("unknown-run")).
		WithTitle("Unknown run")
}

// errUnknownSSHKey covers an SSH key that does not exist for its project.
func errUnknownSSHKey(name string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound, fmt.Sprintf("unknown SSH key %q", name)).
		WithType(problemType("unknown-ssh-key")).
		WithTitle("Unknown SSH key")
}

// errNoFileConfigured covers a file kind with no configured path, or a missing one.
func errNoFileConfigured(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound, detail).
		WithType(problemType("no-file-configured")).
		WithTitle("No file configured")
}

// errNoGitSyncConfigured covers the project hook without a git syncer configured.
func errNoGitSyncConfigured() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound,
		"no git-backed project is configured").
		WithType(problemType("no-git-sync-configured")).
		WithTitle("No git sync configured")
}

// errNoPendingHostKey covers a decision for a host with no pending key.
func errNoPendingHostKey(host string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusNotFound,
		fmt.Sprintf("no pending host key for host %q", host)).
		WithType(problemType("no-pending-host-key")).
		WithTitle("No pending host key")
}

// errConflict covers creating an existing resource or a contradictory decision.
func errConflict(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusConflict, detail).
		WithType(problemType("conflict")).
		WithTitle("Conflict")
}

// errFileTooLarge covers a file exceeding the size limit the API serves.
func errFileTooLarge(detail string) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusRequestEntityTooLarge, detail).
		WithType(problemType("file-too-large")).
		WithTitle("File too large")
}

// errBadGateway covers a failure of the upstream git sync.
func errBadGateway(err error) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusBadGateway, err.Error()).
		WithType(problemType("bad-gateway")).
		WithTitle("Bad gateway")
}

// errTokenStorageNotConfigured covers token endpoints without token storage.
func errTokenStorageNotConfigured() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusServiceUnavailable, "token storage is not configured").
		WithType(problemType("token-storage-not-configured")).
		WithTitle("Token storage is not configured")
}

// errRunHistoryStoreUnavailable covers run history endpoints without a store.
func errRunHistoryStoreUnavailable() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusServiceUnavailable, "run history store is unavailable").
		WithType(problemType("run-history-store-unavailable")).
		WithTitle("Run history store is unavailable")
}

// errRunTriggeringUnavailable covers run triggers without a queue configured.
func errRunTriggeringUnavailable() *problems.Problem {
	return problems.NewDetailedProblem(http.StatusServiceUnavailable, "run triggering is unavailable").
		WithType(problemType("run-triggering-unavailable")).
		WithTitle("Run triggering is unavailable")
}

// errInternal is the 500 pass-through; the raw error is kept in detail for debugging.
func errInternal(err error) *problems.Problem {
	return problems.NewDetailedProblem(http.StatusInternalServerError, err.Error()).
		WithType(problemType("internal")).
		WithTitle("Internal server error")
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
	p := new(problems.Problem)
	if errors.As(err, &p) {
		p.Instance = c.Request().URL.String()
		_ = c.JSON(p.Status, p)
		c.Response().Header().Set("Content-Type", problems.ProblemMediaType)
		return
	}
	var he *echo.HTTPError
	if errors.As(err, &he) {
		_ = c.JSON(he.Code, apiError{
			Type:   problems.DefaultURL,
			Title:  http.StatusText(he.Code),
			Status: he.Code,
			Detail: err.Error(),
		})
		c.Response().Header().Set("Content-Type", problems.ProblemMediaType)
		return
	}
	_ = c.JSON(http.StatusInternalServerError, apiError{
		Type:   problemType("internal"),
		Title:  "Internal server error",
		Status: http.StatusInternalServerError,
		Detail: err.Error(),
	})
	c.Response().Header().Set("Content-Type", problems.ProblemMediaType)
}
