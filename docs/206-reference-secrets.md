---
id: reference-secrets
title: 'Secrets reference'
---

# Secrets reference

Endpoints and request fields of the secret store. For a goal-oriented
walkthrough, see [Manage secrets](./109-howto-secrets.md).

## Management endpoints

| Method   | Path                                        | Description                                                      |
| -------- | ------------------------------------------- | ---------------------------------------------------------------- |
| `GET`    | `/api/v1/projects/{project}/secrets`        | List secrets with name, values, settings and update time.        |
| `POST`   | `/api/v1/projects/{project}/secrets`        | Create a secret from the request fields below.                   |
| `GET`    | `/api/v1/projects/{project}/secrets/{name}` | Return a secret's identity, values and settings.                 |
| `PUT`    | `/api/v1/projects/{project}/secrets/{name}` | Append values to the secret and optionally replace its settings. |
| `DELETE` | `/api/v1/projects/{project}/secrets/{name}` | Delete the secret and its value history.                         |

All secret endpoints require the `secret-manager` or `admin` role. Responses
carry the decrypted `values` of the secret; the database row stays encrypted at
rest.

## Request fields

| Field      | Type        | Description                                                                 |
| ---------- | ----------- | --------------------------------------------------------------------------- |
| `name`     | string      | Secret name; letters, digits, `.`, `_` and `-`. Create only.                |
| `values`   | string list | Values of the secret; at least one, at most 10 kept per secret.             |
| `settings` | object      | Optional free-form JSON stored as jsonb with the secret; never interpreted. |

A secret keeps a list of values; the last one is the value that templated
fields render. `PUT` appends the request's values to the list (a value equal
to the current last one is skipped), which is how a secret is rotated; the
settings are replaced only when the request carries them.

## Responses

Single-secret responses (`GET` one, `POST`, `PUT`) carry:

| Field        | Type   | Description                         |
| ------------ | ------ | ----------------------------------- |
| `name`       | string | The secret's name.                  |
| `values`     | list   | The decrypted values, oldest first. |
| `settings`   | object | The stored settings, when any.      |
| `updated_at` | string | Last update time (RFC 3339).        |

List responses wrap the same fields per entry in the paged envelope
described in [List responses and pagination](./internals/304-api-pagination.md).

## Lookup plugin

Playbooks read secrets with the `strangsible_secret` lookup plugin
(`controller/ansible_playbook_wrapper/plugins/lookup/strangsible_secret.py`,
installed into every embedded interpreter; see
[Installing the plugin in your own playbooks](./109-howto-secrets.md) for
using it with plain `ansible-playbook`). The current value of a secret is
its last stored value, matching `{{ .Secrets.<name> }}`. `run` returns a
list: a single term renders to that string, several terms render
comma-joined unless `wantlist=true` is passed.

### Options

| Option    | Type | Description                                                                                                                                                                                                |
| --------- | ---- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `project` | str  | Project the secret belongs to; defaults to the `strangsible_project` extra var the worker injects.                                                                                                         |
| `create`  | str  | Dotted Python path (`module:function` or `module.function`) called as `create(name)` when the secret is missing; the result (string or list of strings) is stored. Also settable via `STRANGSIBLE_CREATE`. |
| `file`    | str  | YAML file for `STRANGSIBLE_LOCAL` file mode; defaults to `STRANGSIBLE_LOCAL_FILE` or `strangsible-secrets.yml`.                                                                                            |

### Environment

| Variable                 | Effect                                                                                                                                                                                                                           |
| ------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `STRANGSIBLE_URL`        | Base URL of a remote server; when set, the plugin reads (and creates) secrets over the REST API.                                                                                                                                 |
| `STRANGSIBLE_LOCAL_URL`  | Base URL used when neither `STRANGSIBLE_URL` nor `STRANGSIBLE_LOCAL` is set; the worker derives it from `server.yml`'s `listen_addr` (wildcard/empty host → `127.0.0.1`, scheme per TLS), defaulting to `http://127.0.0.1:8080`. |
| `STRANGSIBLE_LOCAL`      | Truthy (`1`, `true`, `yes`, `on`) switches to the YAML file backend, when `STRANGSIBLE_URL` is unset.                                                                                                                            |
| `STRANGSIBLE_LOCAL_FILE` | Default file for file mode.                                                                                                                                                                                                      |
| `STRANGSIBLE_TOKEN`      | Bearer token sent with every API request, in both API modes; its owner needs the `secret-manager` or `admin` role.                                                                                                               |
| `STRANGSIBLE_CREATE`     | Fallback create function when the lookup passes none.                                                                                                                                                                            |
| `STRANGSIBLE_INSECURE`   | Truthy skips TLS certificate verification (self-signed servers); opt-in, never the default.                                                                                                                                      |

### Behaviour

- A missing secret without a `create` function fails the task; with one, the
  function runs, the value is POSTed (API mode) or written to the file (file
  mode, created with `0600`), and a `409` conflict means a concurrent run
  stored its value first — the stored value wins.
- File-mode entries are `name: value` or `name: [values]`; the last value is
  current. The file must be a mapping.
- The worker's project arrives as the `strangsible_project` extra var, so
  playbooks run by strangsible pass no `project=`; outside strangsible pass
  it explicitly or set the extra var yourself.
