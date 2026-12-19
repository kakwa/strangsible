---
id: reference-server-yml
title: 'server.yml'
---

# server.yml

Exhaustive reference for every `server.yml` key. For a goal-oriented walkthrough, see
[Set up Base Strangsible Server](./101-howto-server-setup.md).

The `strangsible-server` command line is documented in [Command line](./201-reference-cli.md).

## Introduction

Strangsible configuration uses yaml. It's composed of three types of configurations files:

- `server.yml`: general Strangsible configuration, this page.
- `project.yml`: listing of projects (directory, git checkout, etc) containing Ansible playbooks.
- `.strangsible.yml`: placed in each ansible project, lists the playbooks run commands and associated parameters.

The `project.yml` and `.strangsible.yml` files are described in the
[projects reference](./203-reference-project-yml.md).

## Server settings

| Parameter                        | Default                              | Example                        | Description                                                                                             |
| -------------------------------- | ------------------------------------ | ------------------------------ | ------------------------------------------------------------------------------------------------------- |
| `listen_addr`                    | `:8080`                              | `127.0.0.1:9090`               | API and UI address.                                                                                     |
| `tls.enabled`                    | `false`                              | `true`                         | Serve the API and UI over HTTPS; both files below are then required.                                    |
| `tls.cert_file` / `tls.key_file` | —                                    | `/etc/strangsible/tls.crt`     | The TLS certificate and key (Required when `tls.enabled` is set); only used when `tls.enabled` is true. |
| `log_level`                      | `info`                               | `debug`                        | `debug`, `info`, `warn`, `error` (`warning` is accepted as an alias for `warn`); JSON logs on stderr.   |
| `river_logs.level`               | `warn`                               | `error`                        | River client/migrator logs.                                                                             |
| `database_logs.level`            | `warn`                               | `debug`                        | GORM SQL logs; `debug` logs every query.                                                                |
| `schedule`                       | `@every 15m`                         | `'0 3 * * 1'`                  | Fallback cron schedule.                                                                                 |
| `schedule_jitter`                | `5m`                                 | `10m`                          | Window jobs sharing a schedule spread across; `0s` disables; capped to a quarter of the period.         |
| `workers`                        | `1`                                  | `2`                            | Worker processes spawned per project.                                                                   |
| `workdir`                        | `workdir` beside `server.yml`        | `/var/lib/strangsible`         | Base Strangsible working direct. Relative paths resolve against the directory of `server.yml`.          |
| `problem_docs_url`               | [API error types](./999-problems.md) | `https://problems.example.com` | Base URL in the API's problem documentation.                                                            |

## Database

Strangsible supports either PostgreSQL or SQLite.
Examples: `postgres://user:pwd@db.example:5432/strangsible`, `sqlite://strangsible-test.db`.

| Parameter      | Default | Example                                           | Description                                                                                                       |
| -------------- | ------- | ------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------- |
| `database.dsn` | —       | `postgres://user:pwd@db.example:5432/strangsible` | (Required) Database connection string; `postgres://` or `postgresql://` selects PostgreSQL, anything else SQLite. |

See [Set up Base Strangsible Server](./101-howto-server-setup.md) for a full worked example.

## Encryption

Strangsible encrypts the sensitive material it stores in the database:
secret values (including the rotation `__old_values__` companions) and SSH private keys with their passphrases.

This is always on, so `encryption.key` is required and the server refuses to start without it.

| Parameter        | Default | Example                     | Description                                                                        |
| ---------------- | ------- | --------------------------- | ---------------------------------------------------------------------------------- |
| `encryption.key` | —       | `<openssl rand -base64 32>` | (Required) Base64 AES key (16/24/32 bytes) protecting secret and SSH private keys. |

## Authentication

At least one login backend must be enabled (unless `auth_disable` is set to `true`).

The authz backends supported **local** accounts, **LDAP** and **OAuth2/OIDC**.
Groups can be mapped to Strangsible roles.

| Parameter            | Default  | Example                   | Description                                                                                                                                                               |
| -------------------- | -------- | ------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `auth_disable`       | `false`  | `true`                    | Run the API open (development only); unless set, at least one login backend must be enabled.                                                                              |
| `auth.local.enabled` | `false`  | `true`                    | Enable local strangsible user login (accounts created via `strangsible-server user add`).                                                                                 |
| `auth.roles.default` | `viewer` | `admin`                   | Role every identity gets unless a group mapping (or, for a local account, its stored role) grants a higher one; `none` denies unmapped identities.                        |
| `auth.roles.groups`  | —        | `{ ops: secret-manager }` | Global `group: role` map applied to groups from the backend; per-project overrides live in each project's `roles` block in [project.yml](./203-reference-project-yml.md). |

### LDAP

| Parameter                   | Default    | Example                        | Description                                                                            |
| --------------------------- | ---------- | ------------------------------ | -------------------------------------------------------------------------------------- |
| `auth.ldap.enabled`         | `false`    | `true`                         | Enable LDAP login.                                                                     |
| `auth.ldap.url`             | —          | `ldaps://ldap.example.com`     | LDAP/LDAPS URL (Required when `auth.ldap.enabled`).                                    |
| `auth.ldap.base_dn`         | —          | `ou=people,dc=example,dc=com`  | Base DN for user searches (Required with `url`).                                       |
| `auth.ldap.user_filter`     | `(uid=%s)` | `(mail=%s)`                    | Search filter for user entries; `%s` is replaced with the escaped username.            |
| `auth.ldap.bind_dn`         | —          | `cn=service,dc=example,dc=com` | Service account used before searching (directories without anonymous reads).           |
| `auth.ldap.bind_password`   | —          | `<password>`                   | Service account password.                                                              |
| `auth.ldap.group_base_dn`   | —          | `ou=groups,dc=example,dc=com`  | Base DN for group searches; empty disables group (and group-role) resolution.          |
| `auth.ldap.group_user_attr` | `member`   | `uniqueMember`                 | Group attribute that lists member DNs.                                                 |
| `auth.ldap.ca_file`         | —          | `/etc/ssl/certs/ldap-ca.pem`   | PEM file of CA certificates trusted for an `ldaps://` URL; system root CAs when empty. |
| `auth.ldap.skip_tls_verify` | `false`    | `true`                         | Disable TLS certificate verification.                                                  |

See [Set up LDAP authentication](./105-howto-ldap-auth.md).

### OAuth2 / OIDC

| Parameter                     | Default                | Example                                                        | Description                                                                                        |
| ----------------------------- | ---------------------- | -------------------------------------------------------------- | -------------------------------------------------------------------------------------------------- |
| `auth.oauth2.enabled`         | `false`                | `true`                                                         | Enable OAuth2/OIDC login.                                                                          |
| `auth.oauth2.client_id`       | —                      | `strangsible`                                                  | Registered OAuth2 client ID (Required when enabled).                                               |
| `auth.oauth2.client_secret`   | —                      | `<client-secret>`                                              | Registered OAuth2 client secret (Required when enabled).                                           |
| `auth.oauth2.auth_url`        | —                      | `https://idp.example.com/.../auth`                             | Provider authorization endpoint (Required when enabled).                                           |
| `auth.oauth2.token_url`       | —                      | `https://idp.example.com/.../token`                            | Provider token endpoint (Required when enabled).                                                   |
| `auth.oauth2.user_info_url`   | —                      | `https://idp.example.com/.../userinfo`                         | Provider userinfo endpoint (Required when enabled).                                                |
| `auth.oauth2.scopes`          | `openid profile email` | `[openid, profile, email]`                                     | Requested scopes.                                                                                  |
| `auth.oauth2.redirect_url`    | —                      | `https://strangsible.example.com/api/v1/login/oauth2/callback` | Must point at this server's `/api/v1/login/oauth2/callback` (Required when enabled).               |
| `auth.oauth2.username_claim`  | `preferred_username`   | `sub`                                                          | Userinfo claim carrying the username (falls back to `sub`).                                        |
| `auth.oauth2.groups_claim`    | —                      | `groups`                                                       | Userinfo claim carrying group names (list or comma string); empty disables group-role mapping.     |
| `auth.oauth2.ca_file`         | —                      | `/etc/ssl/certs/idp-ca.pem`                                    | PEM file of CA certificates trusted for the provider's TLS connection; system root CAs when empty. |
| `auth.oauth2.skip_tls_verify` | `false`                | `true`                                                         | Disable TLS certificate verification.                                                              |

See [Set up OIDC authentication](./104-howto-oidc-auth.md).

## Roles

Available Strangsible roles, in increasing order of privilege:

| Role             | Grants                                                                                                                                                                                   |
| ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `none`           | No access. Only valid as `auth.roles.default`, to deny identities that match no explicit mapping.                                                                                        |
| `viewer`         | Read projects, runs and hosts.                                                                                                                                                           |
| `machine`        | A machine-to-machine identity: viewer reads plus the [secret version ticker](./206-reference-secrets.md#rotation) and the project sync hook; it cannot trigger runs or manage resources. |
| `user`           | Trigger runs, accept host keys and manage run artifacts, on top of `viewer`.                                                                                                             |
| `secret-manager` | Manage secrets and SSH keys, on top of `user`. API tokens, projects and users stay `admin` territory.                                                                                    |
| `admin`          | Manage projects, users and tokens, on top of `secret-manager`.                                                                                                                           |

Resolution takes the **highest** of the default role, the roles mapped for each of the identity's groups and — for a local account — the roles stored with the account itself; a lower mapping never downgrades. Local accounts carry their roles with them (set with `strangsible-server user add --role` / `user update --role`), so `auth.roles.default` is only their fallback. When the `auth.roles` block is absent entirely, every authenticated identity is an `admin` — set it to restrict access.

Each project can raise roles for specific groups on top of this global mapping with a `roles` block in its [project.yml](./203-reference-project-yml.md) entry (`roles: { ops: secret-manager }` grants `secret-manager` for that project only). Project mappings only ever raise the global role — they never lower it — and apply to identities with directory groups (LDAP/OAuth2); local accounts and API tokens have no groups.

## Sandboxing

Strangsible sandboxes each project in its own space, relying on [Landlock](https://landlock.io/) Linux Kernel sandboxing applied per worker. The `sandbox` parameters are documented in [Troubleshoot sandboxing](./112-howto-sandbox-troubleshooting.md).

## Retention and host cleanup

| Parameter               | Default           | Example | Description                                                                |
| ----------------------- | ----------------- | ------- | -------------------------------------------------------------------------- |
| `retention.interval`    | `1h` when enabled | `6h`    | Prune old runs job cadence.                                                |
| `retention.max_age`     | `180d`            | `720h`  | Delete finished runs older than this. `-1h` (any negative) to never clean. |
| `retention.max_count`   | `10000`           | `1000`  | Keep the newest N finished runs per project. `-1` to never clean.          |
| `host_cleanup.interval` | `1h` when enabled | `6h`    | Prun stale hosts cadence.                                                  |
| `host_cleanup.delay`    | `30d`             | `720h`  | Remove hosts unseen for this long. `-1h` (any negative) to never clean.    |

Retention and host cleanup are off until their block is set; unset limits then take the defaults above. Only finished runs are pruned. A host is removed only after it disappears from the inventory snapshot and has not been seen for `host_cleanup.delay`. Projects can override retention limits and cleanup delay, not the interval.

## Vault

| Parameter              | Default   | Example                        | Description                                                                               |
| ---------------------- | --------- | ------------------------------ | ----------------------------------------------------------------------------------------- |
| `vault.addr`           | —         | `https://vault.example.com`    | Vault/OpenBao address; the block is active when set (Required to use vault-type secrets). |
| `vault.namespace`      | —         | `team-a`                       | Enterprise namespaces; empty for single-tenant.                                           |
| `vault.kv`             | `secret`  | `secret`                       | KV v2 mount.                                                                              |
| `vault.auth_mount`     | `approle` | `approle`                      | AppRole auth mount.                                                                       |
| `vault.role_id_file`   | —         | `/run/secrets/vault_role_id`   | AppRole role id file (or inline `role_id`).                                               |
| `vault.secret_id_file` | —         | `/run/secrets/vault_secret_id` | AppRole secret id file (or inline `secret_id`).                                           |
| `vault.ca_cert_file`   | —         | `/etc/ssl/vault-ca.pem`        | CA certificate for the Vault connection.                                                  |

See [Set up Vault secrets](./110-howto-vault-secrets.md) for the block's fields.

## Sample configuration

A fully commented `server.yml` with every key set. Values in angle brackets are placeholders.

```yaml
# Server settings.
listen_addr: ':8080' # API and UI address
tls: # serve the API and UI over HTTPS; both files are then required
  enabled: true
  cert_file: /etc/strangsible/tls.crt
  key_file: /etc/strangsible/tls.key
log_level: info # debug, info, warn, error; JSON logs on stderr
river_logs:
  level: warn # River client/migrator logs
database_logs:
  level: warn # GORM SQL logs; debug logs every query
schedule: '@every 15m' # fallback cron schedule
schedule_jitter: 5m # spread jobs sharing a schedule across this window; 0s disables
workers: 2 # worker processes per project
workdir: workdir # worker sockets, scratch and runtime files; relative paths resolve against this file
problem_docs_url: https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md # base of the problem-document type URLs

# Runs, users, tokens, secrets and the job queue share this database.
# postgres:// or postgresql:// selects PostgreSQL; anything else selects SQLite.
database:
  dsn: postgres://strangsible:change-me@127.0.0.1:5432/strangsible

# Base64 AES key (16/24/32 bytes). Required: secret values and SSH private
# keys are always encrypted at rest. Generate with `openssl rand -base64 32`.
encryption:
  key: <openssl rand -base64 32>

# Run the API open (development only). Unless set, at least one login
# backend below must be enabled or the server refuses to start.
auth_disable: false

auth:
  local:
    enabled: true # local user login (accounts from `strangsible-server user add`)
  roles:
    default: viewer # role for identities without a more specific mapping
    groups:
      ops: secret-manager # global; per-project overrides live in project.yml's roles blocks
  ldap:
    enabled: true
    url: ldaps://ldap.example.com
    base_dn: ou=people,dc=example,dc=com
    user_filter: (uid=%s) # %s is replaced with the escaped username
    bind_dn: cn=service,dc=example,dc=com # service account for directories without anonymous reads
    bind_password: <password>
    group_base_dn: ou=groups,dc=example,dc=com # empty disables group (and group-role) resolution
    group_user_attr: member
    # ca_file: /etc/ssl/certs/ldap-ca.pem  # CA for an ldaps:// url; system roots otherwise
    skip_tls_verify: false
  oauth2:
    enabled: true
    client_id: strangsible
    client_secret: <client-secret>
    auth_url: https://idp.example.com/realms/strangsible/protocol/openid-connect/auth
    token_url: https://idp.example.com/realms/strangsible/protocol/openid-connect/token
    user_info_url: https://idp.example.com/realms/strangsible/protocol/openid-connect/userinfo
    scopes: [openid, profile, email]
    redirect_url: https://strangsible.example.com/api/v1/login/oauth2/callback
    username_claim: preferred_username
    groups_claim: groups # empty disables group-role mapping
    # ca_file: /etc/ssl/certs/idp-ca.pem  # CA for the provider's TLS connection; system roots otherwise
    skip_tls_verify: false

# Landlock worker isolation; enabled by default.
sandbox:
  enabled: true
  read_allow:
    - /opt/roles # extra readable paths (also for /etc entries, e.g. /etc/machine-id)
  write_allow:
    - /var/cache/strangsible # extra writable paths; the checkout stays read-only
  exec_allow:
    - /usr/bin/pvesh # extra executable binaries

# Retention: prune finished runs. Off until the block is set; unset limits
# default to 180d / 10000, and a negative value (-1h) means never clean.
# Both limits may be combined.
retention:
  interval: 1h
  max_age: 720h # delete finished runs older than this (default 180d, -1h never)
  max_count: 1000 # keep the newest N finished runs per project (default 10000, -1 never)

# Stale-host cleanup: remove hosts unseen for the delay once they disappear
# from the inventory snapshot. Off until the block is set; the delay defaults
# to 30d and a negative value (-1h) means never clean.
host_cleanup:
  interval: 1h
  delay: 720h

# Vault/OpenBao KV v2 backend for vault-type secrets; strangsible only reads.
# The AppRole needs read access to the used KV paths.
vault:
  addr: https://vault.example.com
  namespace: '' # Enterprise namespaces; empty for single-tenant
  kv: secret # KV v2 mount
  auth_mount: approle
  role_id_file: /run/secrets/vault_role_id # or role_id: <inline>
  secret_id_file: /run/secrets/vault_secret_id # or secret_id: <inline>
  ca_cert_file: /etc/ssl/vault-ca.pem
```
