---
id: howto-secrets
title: 'Manage secrets'
---

# Manage secrets

Strangsible keeps encrypted values in the database and injects them into playbook
runs as variables, so playbooks never carry credentials in their files. This
guide covers storing secret values, how playbooks consume them, and how run
output masks them. For the endpoint list and field details, see
[Secrets reference](./206-reference-secrets.md).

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
the last one is the current value that runs receive. `settings` is stored as
jsonb and never interpreted by the server — it is free-form configuration the
operator attaches to the secret.

Keys added per project are listed with
`GET /api/v1/projects/{project}/secrets`; values are never returned after
creation. The API never returns a secret value: list, get, create and update
responses carry only the identity (name, settings, update time).

## 2. Consume the secret in a playbook

A playbook declares the secret names it uses; the worker resolves them at run
time and injects one `strangsible_secrets` variable:

```yaml
# .strangsible.yml
playbooks:
  - name: demo
    playbook: site.yml
    secrets: [db_creds]
```

```jinja
{{ strangsible_secrets.db_creds }}
```

A missing secret fails the run before any task starts. Only secrets attached to
the run's project are present; values are injected in memory for the run and
are not written to disk.

## 3. Manage stored secrets

Per project, through the API or the _Secrets_ UI:

```text
GET    /api/v1/projects/{project}/secrets
POST   /api/v1/projects/{project}/secrets
GET    /api/v1/projects/{project}/secrets/{name}
PUT    /api/v1/projects/{project}/secrets/{name}
DELETE /api/v1/projects/{project}/secrets/{name}
```

- **List** returns name, settings and update time.
- **Get one** returns the same identity. Reads are logged.
- **Update** appends the request's values to the secret's list (a value equal
  to the current last one is skipped) and replaces the settings only when the
  request carries them. This is how a secret is rotated: store the new value
  with `PUT`, and runs pick it up from then on.
- **Delete** removes the secret and its value history.

## 4. Storage and masking

Values are stored in the database, encrypted at rest (AES-GCM, always on). A
secret keeps up to 10 values inline; when the list grows past that, the oldest
is evicted.

Secret values are replaced with `******` in task diffs, errors, facts and the
4 KiB failure tail before logging or storage. Every value of every resolved
secret is masked — the current one and the ones a rotation replaced — so a
rotated secret keeps being masked after rotation.

Only names cross the master/worker RPC boundary. The worker writes values to a
per-run `0600` extra-vars file and deletes it afterwards.

## Where to go next

- [Secrets reference](./206-reference-secrets.md) — endpoints and request fields.