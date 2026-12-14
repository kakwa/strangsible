---
id: howto-secrets
title: 'Manage secrets'
---

# Manage secrets

Strangsible keeps encrypted values in the database and injects them into playbook
runs as variables, so playbooks never carry credentials in their files. This
guide covers the two ways to provide secret values — internal storage and
Vault/OpenBao — and how playbooks consume, rotate and mask them. For the
endpoint list and setting fields, see
[Secrets reference](./206-reference-secrets.md).

## 1. Store a secret

Internal storage encrypts values at rest with the server's `encryption.key`
(see [Set up Base Strangsible Server](./101-howto-server-setup.md)). Create a
secret in the UI under **Secrets**, or through the API:

```text
POST /api/v1/projects/{project}/secrets
```

The create request carries a `name` and, for an internal secret, a `value`:

```sh
curl -X POST localhost:8080/api/v1/projects/site/secrets \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"name": "db_creds", "value": "{\"user\":\"app\",\"password\":\"s3cret\"}"}'
```

Names must match `[A-Za-z0-9._-]`. Names beginning with `__setting__`,
`__metadata__` or `__old_values__` are reserved. A value that parses as a JSON
object or array is passed to the playbook structured; otherwise it is a raw
string.

Keys added per project are listed with
`GET /api/v1/projects/{project}/secrets`; values are never returned after
creation. The API never returns a secret value: list, get, create, update and
rotate responses carry only the identity (name, type, vault path, version UUID,
update time).

## 2. Or read from Vault/OpenBao

A secret can instead point at a KV v2 path; the value is resolved from the
Vault at run time and never stored by Strangsible:

```yaml
# in the secret's definition, type: vault
vault:
  mount: secret
  path: projects/site/db_password
```

For this to work the server needs a `vault` block in `server.yml`:

```yaml
vault:
  addr: https://vault.example.com
  kv: secret # KV v2 mount (default "secret")
  auth_mount: approle # AppRole mount (default "approle")
  role_id_file: /run/secrets/vault_role_id
  secret_id_file: /run/secrets/vault_secret_id
```

The AppRole needs read access to the used KV paths, e.g.
`path "secret/data/projects/*" { capabilities = ["read"] }`. Without the
server block, vault-type secrets can be created and listed but resolving them
fails. Full details are in [Vault-backed secrets](./110-howto-vault-secrets.md).

## 3. Consume the secret in a playbook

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

## 4. Manage stored secrets

Per project, through the API or the _Secrets_ UI:

```text
GET    /api/v1/projects/{project}/secrets
POST   /api/v1/projects/{project}/secrets
GET    /api/v1/projects/{project}/secrets/{name}
PUT    /api/v1/projects/{project}/secrets/{name}
DELETE /api/v1/projects/{project}/secrets/{name}
POST   /api/v1/projects/{project}/secrets/{name}/rotate
```

- **List** returns name, type, vault path and update time.
- **Get one** returns the identity and, for versioned secrets, the version
  UUID. Reads are logged.
- **Update** replaces an internal value or a vault path.
- **Delete** removes the secret and its history.
- **Rotate** creates a new version from the generator or an explicit `value`.

## 5. Storage and masking

Internal values are stored in the database, encrypted at rest (AES-GCM, always
on).

Secret values are replaced with `******` in task diffs, errors, facts and the
4 KiB failure tail before logging or storage. Structured values are masked
leaf by leaf. Previous values in `__old_values__` are masked too. A manual
secret keeps the last 10 previous values; a versioned secret keeps what its
rotation setting allows.

Only names cross the master/worker RPC boundary. The worker writes values to a
per-run `0600` extra-vars file and deletes it afterwards.

## 6. Generate and rotate secrets

Give an internal secret a `setting` to generate and rotate it:

```json
{
  "type": "secret",
  "generator": { "kind": "random", "length": 32, "charset": "alnum" },
  "rotation": {
    "period": "30d",
    "coexisting": 2,
    "defer_if_active": true,
    "max_defer": "7d",
    "silence": "30d"
  }
}
```

Without a setting, the secret is manual and never rotates automatically.
Versioned secrets are rotated by a housekeeping pass that runs every hour; the
rotate endpoint works for both. For a `login+password` secret, use
`generator.login` and `generator.password`; the value becomes a
`{"login": "...", "password": "..."}` object.

`rotation.silence` is the quiet window after which a versioned secret with no
read or tick raises `secret.silent`; without it, the secret is never reported
silent.

Versioned secrets return a UUID. Clients can report usage without reading the
value:

```http
POST /api/v1/projects/{project}/secret-tickers/{uuid}
Content-Type: application/json

{"client": "svc-billing", "comment": "optional"}
```

`204` means the UUID is current, `200` that a newer version exists and `410`
that it was retired; `200` and `410` both mean re-fetch. The ticker is
optional. It has no role gate: any authenticated identity may tick, including
the `machine` role that exists for exactly these service accounts. The UUID
must belong to the named project.

See the [rotation design](./internals/305-secret-rotation.md) for companion
records and lifecycle details.

## Where to go next

- [Vault-backed secrets](./110-howto-vault-secrets.md) — the full Vault integration.
- [Secrets reference](./206-reference-secrets.md) — endpoints, request fields and rotation settings.
