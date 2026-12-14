---
id: howto-vault-secrets
title: 'Set up Vault secrets'
---

# Set up Vault secrets

Vault-type secrets store only a KV v2 path in Strangsible; the values stay in
Vault/OpenBao and are read on demand — Strangsible never writes to the store.
This is separate from the Vault backend used to sign
[SSH certificates](./108-howto-ssh-short-lived-certificates.md#vault).

## 1. Configure the server

```yaml
vault:
  addr: https://vault.example.com # required; absent means unconfigured
  namespace: '' # optional
  kv: secret # KV v2 mount, default "secret"
  auth_mount: approle # AppRole mount, default "approle"
  role_id_file: /run/secrets/vault_role_id # or role_id inline
  secret_id_file: /run/secrets/vault_secret_id # or secret_id inline
  ca_cert_file: /etc/ssl/vault-ca.pem # optional
```

The block is active when `addr` is set. Without it the API still stores, lists
and details vault-type secrets — it never reads values — but the worker cannot
resolve them at run time.

Strangsible logs in through AppRole and caches the token until shortly before
lease expiry. The role needs read access to the used paths:

```hcl
path "secret/data/projects/*" {
  capabilities = ["read"]
}
```

## 2. Store a value

Strangsible reads the value under the secret's own key. For secret `db_creds` at
path `projects/site/db`:

```sh
vault kv put secret/projects/site/db db_creds='{"user":"app","password":"s3cret"}'
```

The path is relative to the KV mount and rejects empty, `.` or `..` segments.

## 3. Manage vault-type secrets

Use the normal secret endpoints with `type: vault` and `path`:

```http
POST /api/v1/projects/site/secrets
Content-Type: application/json

{"name": "db_creds", "type": "vault", "path": "projects/site/db"}
```

- Create stores only name, type and path.
- Update changes the path; a vault secret accepts no `value`.
- List and detail never return the value: detail answers with the path, so the
  API needs no Vault connection at all.

The worker resolves values at run time and injects them as
`strangsible_secrets.<name>`. See [Manage secrets](./109-howto-secrets.md) and
the [secrets reference](./206-reference-secrets.md).

For local development, the [docker-compose/](https://github.com/kakwa/strangsible/tree/main/docker-compose) directory of the repository provides a dev Vault with a KV
v2 mount, SSH engine and seeded `strangsible` AppRole. `make start-deps` prints
the credentials.
