---
id: howto-secrets
title: 'Manage secrets'
---

# Manage secrets

Strangsible keeps encrypted values in the database and renders them into the
project configuration as `{{ .Secrets.<name> }}`, so playbooks never carry
credentials in their files. This guide covers storing secret values and how
project configuration consumes them. For the endpoint list and field details,
see [Secrets reference](./206-reference-secrets.md).

## 1. Store a secret

Internal storage encrypts values at rest with the server's `encryption.key`
(see [Set up Base Strangsible Server](./101-howto-server-setup.md)). Create a
secret in the UI under **Secrets**, or through the API:

```text
POST /api/v1/projects/{project}/secrets
```

The create request carries a `name` and a list of `values`, plus optional
free-form `settings`:

```sh
curl -X POST localhost:8080/api/v1/projects/site/secrets \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"name": "db_creds", "values": ["s3cret"], "settings": {"owner": "team-db"}}'
```

Names must match `[A-Za-z0-9._-]`. A secret keeps a list of at most 10 values;
the last one is the current value. `settings` is stored as
jsonb and never interpreted by the server — it is free-form configuration the
operator attaches to the secret.

Secrets are listed with `GET /api/v1/projects/{project}/secrets`. Every secret
endpoint requires the `secret-manager` or `admin` role, and responses carry the
decrypted values: list, get, create and update responses include the secret's
name, values, settings and update time.

## 2. Consume a secret in the project

The templated fields of `.strangsible.yml` — `working_dir`, `playbook`,
`inventory`, `schedule` and `schedule_jitter` — reference the project's
stored secrets as `{{ .Secrets.<name> }}`:

```yaml
# .strangsible.yml
working_dir: 'sites/{{ .Secrets.env }}'
playbooks:
  - name: demo
    playbook: '{{ .Secrets.playbook }}.yml'
    inventory: inventory
```

Only secrets attached to the project are available; a field that references a
secret that is not stored fails the project load. Values are resolved when
the configuration is loaded or reloaded — at server startup, when a git hook
re-syncs the checkout or when an operator reloads the project — so a new or
rotated secret takes effect with the next load.

The rendered value becomes part of the project configuration, so it can show
up in run records and process arguments; treat it like any other
configuration value.

## 3. Manage stored secrets

Per project, through the API or the _Secrets_ UI:

```text
GET    /api/v1/projects/{project}/secrets
POST   /api/v1/projects/{project}/secrets
GET    /api/v1/projects/{project}/secrets/{name}
PUT    /api/v1/projects/{project}/secrets/{name}
DELETE /api/v1/projects/{project}/secrets/{name}
```

- **List** returns name, values, settings and update time.
- **Get one** returns the same. Reads are logged.
- **Update** appends the request's values to the secret's list (a value equal
  to the current last one is skipped) and replaces the settings only when the
  request carries them. This is how a secret is rotated: store the new value
  with `PUT`, and the project picks it up at the next load or reload.
- **Delete** removes the secret and its value history.

## 4. Storage

Values are stored in the database, encrypted at rest (AES-GCM, always on). A
secret keeps up to 10 values inline; when the list grows past that, the oldest
is evicted. The API returns the decrypted values to `secret-manager` and
`admin` callers: responses carry the secret's name, values, settings and
update time.

Values are resolved from the store when the project configuration is loaded
or reloaded, on both the master and the worker; they never cross the
master→worker RPC path and are not written to disk by the run workflow.

## Where to go next

- [Secrets reference](./206-reference-secrets.md) — endpoints and request fields.
