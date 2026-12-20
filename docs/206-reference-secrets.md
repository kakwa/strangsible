---
id: reference-secrets
title: 'Secrets reference'
---

# Secrets reference

Endpoints and setting fields of the secret store. For a goal-oriented
walkthrough, see [Manage secrets](./109-howto-secrets.md).

## Management endpoints

| Method   | Path                                               | Description                                                                       |
| -------- | -------------------------------------------------- | --------------------------------------------------------------------------------- |
| `GET`    | `/api/v1/projects/{project}/secrets`               | List secrets with name and update time; never values.                             |
| `POST`   | `/api/v1/projects/{project}/secrets`               | Create a secret from the request fields below.                                    |
| `GET`    | `/api/v1/projects/{project}/secrets/{name}`        | Return a secret's identity and, for a versioned secret, its current version UUID. |
| `PUT`    | `/api/v1/projects/{project}/secrets/{name}`        | Replace the secret's value.                                                       |
| `DELETE` | `/api/v1/projects/{project}/secrets/{name}`        | Delete the secret and its version history.                                        |
| `POST`   | `/api/v1/projects/{project}/secrets/{name}/rotate` | Create a new version from the setting's generator or an explicit value.           |
| `POST`   | `/api/v1/projects/{project}/secret-tickers/{uuid}` | Record that a client uses a version; the UUID must belong to the project.         |

Values are accepted in requests but never returned in responses.

## Request fields

| Field     | Type   | Description                                                              |
| --------- | ------ | ------------------------------------------------------------------------ |
| `name`    | string | Secret name; letters, digits, `.`, `_` and `-`.                          |
| `value`   | string | Value of the secret.                                                     |
| `setting` | object | Generation and rotation policy of the secret; see [Rotation](#rotation). |
| `client`  | string | Ticker only: identity of the reporting client.                           |
| `comment` | string | Ticker only: optional free-form note.                                    |

A value that parses as a JSON object or array is passed to the playbook
structured; otherwise it is a raw string.

## Rotation

`setting` version-manages a secret. Without it, the secret is manual.

| Field       | Type   | Default | Description                   |
| ----------- | ------ | ------- | ----------------------------- |
| `type`      | string | —       | `secret` or `login+password`. |
| `generator` | object | —       | Value generator; see below.   |
| `rotation`  | object | —       | Rotation policy; see below.   |

### Generator

| Field      | Type    | Default  | Description                                                                               |
| ---------- | ------- | -------- | ----------------------------------------------------------------------------------------- |
| `kind`     | string  | `random` | `random`, `uuid`, `hex`, `base64` or `passphrase`.                                        |
| `length`   | integer | —        | Length in bytes or runes for `random`, `hex` and `base64`.                                |
| `charset`  | string  | `alnum`  | `alnum`, `upper`, `lower`, `digits`, `hex`, `special`, `all`, or a literal character set. |
| `words`    | integer | —        | Number of words for `passphrase`.                                                         |
| `login`    | object  | —        | Per-half generator for a `login+password` secret.                                         |
| `password` | object  | —        | Per-half generator for a `login+password` secret.                                         |

For `login+password`, the generated value is
`{"login": "...", "password": "..."}`.

### Rotation policy

| Field             | Type     | Default | Description                                                            |
| ----------------- | -------- | ------- | ---------------------------------------------------------------------- |
| `period`          | duration | `0`     | Interval between automatic rotations; `0` disables scheduled rotation. |
| `coexisting`      | integer  | `1`     | Valid versions including the current one; minimum 1.                   |
| `defer_if_active` | boolean  | `true`  | Defer evicting a version ticked within the last hour.                  |
| `max_defer`       | duration | `7d`    | Rotate anyway after this delay; `0` never forces.                      |
| `silence`         | duration | `0`     | Quiet window before `secret.silent`; `0` disables the alert.           |

Durations accept `d` for days (`30d`, `1d12h`) or a bare number of days.

### Ticker responses

| Status | Description                                   |
| ------ | --------------------------------------------- |
| `204`  | Current version; tick recorded.               |
| `200`  | A newer version exists; re-fetch.             |
| `410`  | Version retired; re-fetch.                    |
| `404`  | Unknown project, or UUID not of this project. |
