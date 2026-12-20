---
id: reference-secrets
title: 'Secrets reference'
---

# Secrets reference

Endpoints and request fields of the secret store. For a goal-oriented
walkthrough, see [Manage secrets](./109-howto-secrets.md).

## Management endpoints

| Method   | Path                                        | Description                                                       |
| -------- | ------------------------------------------- | ------------------------------------------------------------------- |
| `GET`    | `/api/v1/projects/{project}/secrets`        | List secrets with name, settings and update time; never values.     |
| `POST`   | `/api/v1/projects/{project}/secrets`       | Create a secret from the request fields below.                      |
| `GET`    | `/api/v1/projects/{project}/secrets/{name}` | Return a secret's identity and settings.                            |
| `PUT`    | `/api/v1/projects/{project}/secrets/{name}` | Append values to the secret and optionally replace its settings.   |
| `DELETE` | `/api/v1/projects/{project}/secrets/{name}` | Delete the secret and its value history.                            |

Values are accepted in requests but never returned in responses: every
response carries only the secret's name, settings and update time.

## Request fields

| Field      | Type        | Description                                                                        |
| ---------- | ----------- | ---------------------------------------------------------------------------------- |
| `name`     | string      | Secret name; letters, digits, `.`, `_` and `-`. Create only.                        |
| `values`   | string list | Values of the secret; at least one, at most 10 kept per secret.                     |
| `settings` | object      | Optional free-form JSON stored as jsonb with the secret; never interpreted.         |

A secret keeps a list of values; the last one is the current value that runs
receive. `PUT` appends the request's values to the list (a value equal to the
current last one is skipped), which is how a secret is rotated; the settings
are replaced only when the request carries them. A value that parses as a JSON
object or array is passed to the playbook structured; otherwise it is a raw
string.

## Responses

Single-secret responses (`GET` one, `POST`, `PUT`) carry:

| Field        | Type   | Description                                  |
| ------------ | ------ | -------------------------------------------- |
| `name`       | string | The secret's name.                           |
| `settings`   | object | The stored settings, when any.               |
| `updated_at` | string | Last update time (RFC 3339).                 |

List responses wrap the same identity fields per entry in the paged envelope
described in [List responses and pagination](./internals/304-api-pagination.md).