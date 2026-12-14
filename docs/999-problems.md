---
id: problems
title: 'RFC 9457 Problems'
---

# RFC 9457 Problem Details

Every error the strangsible API answers with is an [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) problem document, serialized as JSON with the media type `application/problem+json`. The document carries:

| Field      | Meaning                                                                                                                                                                                |
| ---------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `type`     | A URI reference identifying the condition. Strangsible's type URLs point at the section of this page that describes the condition, so a client can de-reference any error it receives. |
| `title`    | A short, human-readable summary of the condition.                                                                                                                                      |
| `status`   | The HTTP status code of the response.                                                                                                                                                  |
| `detail`   | A human-readable explanation specific to this occurrence.                                                                                                                              |
| `instance` | The URL of the request that triggered the error (set by the server).                                                                                                                   |

`type` is stable and machine-readable; match on it. `detail` describes the occurrence and is free to change.

A failed request to `GET /api/v1/projects/acme` answers with:

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#unknown-project",
  "title": "Unknown project",
  "status": 404,
  "detail": "unknown project \"acme\"",
  "instance": "https://strangsible.example.com/api/v1/projects/acme"
}
```

Every condition below shares this shape. Match on `type`, read `detail` for the occurrence, and use the hint to resolve it.

## 400 Bad Request

### invalid-request

A request that is malformed or fails validation: an unparsable body, a missing required field, or a value that no more specific condition covers.

**Hint:** check the body and required fields against the endpoint's schema in `/api/v1/openapi.json`; `detail` names the offending field.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#invalid-request",
  "title": "Invalid request",
  "status": 400,
  "detail": "invalid JSON body",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets"
}
```

### invalid-limit-or-cursor

The `limit` or `cursor` query parameter on a list endpoint is missing, not an integer, out of range, or not a cursor this server issued.

**Hint:** send `limit` as a positive integer within the server's maximum, and pass the cursor from the previous list response back unchanged — cursors are opaque and server-issued.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#invalid-limit-or-cursor",
  "title": "Invalid limit or cursor",
  "status": 400,
  "detail": "invalid cursor",
  "instance": "https://strangsible.example.com/api/v1/runs?limit=10&cursor=not-a-cursor"
}
```

### invalid-run-id

The `{run}` path parameter is not a positive integer.

**Hint:** `{run}` must be the numeric run ID returned by the run endpoints; copy it from a list response instead of constructing it.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#invalid-run-id",
  "title": "Invalid run ID",
  "status": 400,
  "detail": "invalid run ID \"abc\"",
  "instance": "https://strangsible.example.com/api/v1/projects/site/playbooks/base/runs/abc"
}
```

### invalid-json-patch

A JSON Patch body on the host-key decision endpoint is malformed, touches an unsupported path or operation, or carries a status other than `approved` or `rejected`.

**Hint:** send a JSON Patch array with supported operations on supported paths, and set the decision's `status` to `approved` or `rejected`.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#invalid-json-patch",
  "title": "Invalid JSON Patch",
  "status": 400,
  "detail": "unsupported JSON Patch path \"/fingerprint\"",
  "instance": "https://strangsible.example.com/api/v1/projects/site/hostkeys/web-01"
}
```

### ssh-approval-disabled

A host key decision was requested while SSH is not configured, so there is no pending host key to decide.

**Hint:** SSH is not configured on this server; set it up (see [SSH](./106-howto-ssh-host-keys.md)) before deciding host keys.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#ssh-approval-disabled",
  "title": "SSH host key approval is disabled",
  "status": 400,
  "detail": "SSH host key approval is not enabled",
  "instance": "https://strangsible.example.com/api/v1/projects/site/hostkeys/web-01"
}
```

### invalid-secret-name

A secret name is missing or does not match the allowed character set (letters, digits, `.`, `_`, `-`).

**Hint:** rename the secret to use only letters, digits, `.`, `_` and `-`.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#invalid-secret-name",
  "title": "Invalid secret name",
  "status": 400,
  "detail": "secret name must match [A-Za-z0-9._-]+",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets/bad name"
}
```

### reserved-secret-name

The secret name is reserved for the store's internals (the `__old_values__` companions of version-managed secrets) and cannot be used for a user secret.

**Hint:** `__old_values__` names belong to the store's version history; choose a different name.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#reserved-secret-name",
  "title": "Reserved secret name",
  "status": 400,
  "detail": "secret \"mysecret.__old_values__\": secret name is reserved",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets/mysecret.__old_values__"
}
```

### unknown-secret-type

A secret was requested with a type other than `internal` or `vault`.

**Hint:** set the secret's `type` to `internal` or `vault` (see [Secrets](./109-howto-secrets.md)).

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#unknown-secret-type",
  "title": "Unknown secret type",
  "status": 400,
  "detail": "unknown secret type \"external\" (use \"internal\" or \"vault\")",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets"
}
```

### invalid-vault-secret

A vault-type secret request violates the rules of that type: storing a value, requesting version management, or a malformed KV path.

**Hint:** for `vault` secrets, do not send a value or request version management, and give a well-formed KV path (see [Vault secrets](./110-howto-vault-secrets.md)).

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#invalid-vault-secret",
  "title": "Invalid vault secret",
  "status": 400,
  "detail": "vault secret path must not be empty",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets"
}
```

### vault-secret-externally-managed

An attempt to change the value of a vault-type secret. Its value lives in Vault and is managed there; only its path can be changed from strangsible.

**Hint:** manage the value in Vault itself; from strangsible only the secret's `path` can change.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#vault-secret-externally-managed",
  "title": "Vault secret is managed in Vault",
  "status": 400,
  "detail": "vault secret is managed in Vault; only its path can be changed",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets/db_password/value"
}
```

### no-rotation-setting

A generation-based rotation was requested for a secret that has no rotation setting, so no generator can produce a new value.

**Hint:** give the secret a rotation setting first; generated rotation needs a generator configured (see [Secrets](./109-howto-secrets.md)).

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#no-rotation-setting",
  "title": "Secret has no rotation setting",
  "status": 400,
  "detail": "secret \"db_password\": secret has no rotation setting",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets/db_password/rotate"
}
```

### invalid-ssh-key

The supplied SSH private key material is not parseable.

**Hint:** `private_key` must contain a parseable SSH private key (OpenSSH or PEM format); check for truncation or stray headers.

## 401 Unauthorized

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#invalid-ssh-key",
  "title": "Unparseable SSH private key",
  "status": 400,
  "detail": "private_key is not a parseable SSH private key",
  "instance": "https://strangsible.example.com/api/v1/projects/site/ssh-keys"
}
```

### not-authenticated

A request to an authenticated route carries no usable session or user token.

**Hint:** sign in (`POST /api/v1/login` or the OAuth2 flow) and retry with the session cookie or an `Authorization: Bearer <token>` header.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#not-authenticated",
  "title": "Not authenticated",
  "status": 401,
  "detail": "not authenticated",
  "instance": "https://strangsible.example.com/api/v1/projects"
}
```

### invalid-credentials

A login attempt with an unknown user or a wrong password. Deliberately identical for both cases: the API must not allow account enumeration.

**Hint:** check the username and password. The error cannot distinguish an unknown user from a wrong password by design, so verify both rather than probing which one failed.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#invalid-credentials",
  "title": "Invalid credentials",
  "status": 401,
  "detail": "invalid username or password",
  "instance": "https://strangsible.example.com/api/v1/login"
}
```

### authentication-disabled

A login attempt while authentication is turned off with `auth_disable`.

**Hint:** the server runs with `auth_disable: true`, so login endpoints are intentionally unavailable; remove that setting in `server.yml` (see [Server configuration](./202-reference-server-yml.md)) to log in.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#authentication-disabled",
  "title": "Authentication is disabled",
  "status": 401,
  "detail": "authentication is disabled by auth_disable",
  "instance": "https://strangsible.example.com/api/v1/login"
}
```

### local-login-disabled

A local login attempt while the local backend is not enabled (`auth.local.enabled` is not `true`).

**Hint:** set `auth.local.enabled: true` in `server.yml` and create the first account with `strangsible-server user add`, or log in through another backend.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#local-login-disabled",
  "title": "Local login is disabled",
  "status": 401,
  "detail": "local login is not enabled: set auth.local.enabled to true and create an account with strangsible-server user add",
  "instance": "https://strangsible.example.com/api/v1/login"
}
```

### ldap-not-configured

A login attempt on the LDAP backend without a configured LDAP client.

**Hint:** configure the LDAP block (`auth.ldap.enabled`, `url`, `base_dn`) in `server.yml` (see [Server configuration](./202-reference-server-yml.md)).

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#ldap-not-configured",
  "title": "LDAP login is not configured",
  "status": 401,
  "detail": "LDAP login is not configured",
  "instance": "https://strangsible.example.com/api/v1/login"
}
```

### oauth2-not-configured

A login attempt on the OAuth2/OIDC backend without a configured client.

**Hint:** configure the OAuth2/OIDC block in `server.yml` (see [Server configuration](./202-reference-server-yml.md)).

## 403 Forbidden

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#oauth2-not-configured",
  "title": "OAuth2 login is not configured",
  "status": 401,
  "detail": "OAuth2 login is not configured",
  "instance": "https://strangsible.example.com/api/v1/login/oauth2"
}
```

### insufficient-role

The request's identity does not carry the role the route requires (for example, an admin-only action by a non-admin user).

**Hint:** `detail` names the required role; raise the identity's role through the `auth.roles` mappings or a project's `roles` block (see [Roles](./202-reference-server-yml.md#roles)) or act with a more privileged identity.

## 404 Not Found

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#insufficient-role",
  "title": "Insufficient role",
  "status": 403,
  "detail": "insufficient role: this action requires the admin role",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets"
}
```

### unknown-project

The project named in the URL is not configured (or has no database row yet).

**Hint:** check the name against the projects in `project.yml` (see [Projects](./203-reference-project-yml.md)); names are matched exactly.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#unknown-project",
  "title": "Unknown project",
  "status": 404,
  "detail": "unknown project \"acme\"",
  "instance": "https://strangsible.example.com/api/v1/projects/acme"
}
```

### unknown-playbook

The playbook named in the URL is not configured for its project.

**Hint:** check the playbook names configured for that project (see [Projects](./203-reference-project-yml.md)).

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#unknown-playbook",
  "title": "Unknown playbook",
  "status": 404,
  "detail": "unknown playbook \"deploy\" for project \"site\"",
  "instance": "https://strangsible.example.com/api/v1/projects/site/playbooks/deploy"
}
```

### unknown-secret

The secret named in the URL does not exist in its project. This also covers version-lookup and ticker failures that resolve to a missing secret (unknown version, unknown project name, owner mismatch, or a tick that references no secret).

**Hint:** check the secret name; for version lookups, use a version UUID the server previously issued for that secret.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#unknown-secret",
  "title": "Unknown secret",
  "status": 404,
  "detail": "unknown secret \"db_password\"",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets/db_password"
}
```

### unknown-token

The personal access token named in the URL does not exist for its owner.

**Hint:** list the owner's tokens (`GET /api/v1/tokens`) and use a name that exists.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#unknown-token",
  "title": "Unknown token",
  "status": 404,
  "detail": "unknown token \"ci\"",
  "instance": "https://strangsible.example.com/api/v1/tokens/ci"
}
```

### unknown-run

The run named in the URL does not exist or does not belong to the project, playbook or host named in the URL.

**Hint:** the run ID must belong to that project, playbook and host; list runs first to get a valid ID.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#unknown-run",
  "title": "Unknown run",
  "status": 404,
  "detail": "unknown run 42 for project \"site\" playbook \"base\"",
  "instance": "https://strangsible.example.com/api/v1/projects/site/playbooks/base/runs/42"
}
```

### no-file-configured

A playbook file was requested for a kind the playbook has no configured path for, or for a configured path that is missing on disk.

**Hint:** check the playbook's file configuration: either no path is set for the requested kind, or the configured file is missing on disk.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#no-file-configured",
  "title": "No file configured",
  "status": 404,
  "detail": "no inventory file is configured for playbook \"base\"",
  "instance": "https://strangsible.example.com/api/v1/projects/site/playbooks/base/inventory"
}
```

### no-git-sync-configured

The project hook was called while the server has no git syncer configured, so no project can be synchronized.

**Hint:** configure git sync for the server before calling the project hook (see [Projects](./203-reference-project-yml.md)).

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#no-git-sync-configured",
  "title": "No git sync configured",
  "status": 404,
  "detail": "no git-backed project is configured",
  "instance": "https://strangsible.example.com/api/v1/projects/site/hook"
}
```

### no-pending-host-key

A host key decision was requested for a host that has no pending key awaiting a decision.

**Hint:** list pending keys (`GET /api/v1/projects/{project}/hostkeys`) and decide on a key that is actually pending.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#no-pending-host-key",
  "title": "No pending host key",
  "status": 404,
  "detail": "no pending host key for host \"web-01\"",
  "instance": "https://strangsible.example.com/api/v1/projects/site/hostkeys/web-01"
}
```

### unknown-ssh-key

The SSH key named in the URL does not exist for its project.

**Hint:** check the key name against `GET /api/v1/projects/{project}/ssh-keys`.

## 409 Conflict

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#unknown-ssh-key",
  "title": "Unknown SSH key",
  "status": 404,
  "detail": "unknown SSH key \"deploy\"",
  "instance": "https://strangsible.example.com/api/v1/projects/site/ssh-keys/deploy"
}
```

### conflict

The request would create a resource that already exists (a secret or SSH key with the same name) or a decision that contradicts the stored state (a host key fingerprint that does not match the pending key).

**Hint:** pick another name or update the existing resource instead; for host key decisions, the fingerprint in the patch must match the currently pending key.

## 413 Payload Too Large

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#conflict",
  "title": "Conflict",
  "status": 409,
  "detail": "secret \"db_password\" already exists",
  "instance": "https://strangsible.example.com/api/v1/projects/site/secrets"
}
```

### file-too-large

A playbook or inventory file exceeds the size limit the API serves.

**Hint:** reduce the playbook or inventory file below the size limit the API serves.

## 502 Bad Gateway

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#file-too-large",
  "title": "File too large",
  "status": 413,
  "detail": "file exceeds the 1048576 byte limit",
  "instance": "https://strangsible.example.com/api/v1/projects/site/playbooks/base/playbook"
}
```

### bad-gateway

An upstream dependency failed: the git sync of the project hook.

**Hint:** the project's git sync failed upstream; check the git remote's reachability and credentials, and the server logs.

## 503 Service Unavailable

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#bad-gateway",
  "title": "Bad gateway",
  "status": 502,
  "detail": "git sync failed: authentication required",
  "instance": "https://strangsible.example.com/api/v1/projects/site/hook"
}
```

### token-storage-not-configured

A request to the personal access token endpoints while no token storage (database) is configured.

**Hint:** token endpoints need a database; configure `database.dsn` in `server.yml`.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#token-storage-not-configured",
  "title": "Token storage is not configured",
  "status": 503,
  "detail": "token storage is not configured",
  "instance": "https://strangsible.example.com/api/v1/tokens"
}
```

### run-history-store-unavailable

A request to a run-history endpoint while no store is configured.

**Hint:** run history needs a store; configure `database.dsn` in `server.yml`.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#run-history-store-unavailable",
  "title": "Run history store is unavailable",
  "status": 503,
  "detail": "run history store is unavailable",
  "instance": "https://strangsible.example.com/api/v1/runs"
}
```

### run-triggering-unavailable

A run trigger while no queue is configured, so runs cannot be started.

**Hint:** run triggering needs the job queue, which is PostgreSQL-only; use a `postgres://` DSN in `database.dsn`.

## 500 Internal Server Error

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#run-triggering-unavailable",
  "title": "Run triggering is unavailable",
  "status": 503,
  "detail": "run triggering is unavailable",
  "instance": "https://strangsible.example.com/api/v1/projects/site/playbooks/base/trigger"
}
```

### internal

An unexpected error from the store, the queue or any other dependency. The raw error message is kept in `detail` to aid debugging; treat it as diagnostic, not as a stable contract.

**Hint:** `detail` carries the raw error for diagnosis; check the server logs (JSON on stderr) and report reproducible failures.

**Example:**

```json
{
  "type": "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md#internal",
  "title": "Internal server error",
  "status": 500,
  "detail": "sql: database is closed",
  "instance": "https://strangsible.example.com/api/v1/projects"
}
```
