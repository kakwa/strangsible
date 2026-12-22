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
