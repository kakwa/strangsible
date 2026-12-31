---
id: howto-secrets
title: 'Manage secrets'
---

# Manage secrets

Strangsible stores encrypted secrets in its database and exposes them to
projects in two ways: templated into `.strangsible.yml` (`{{ .Secrets.<name> }}`),
or read at task time with the `strangsible_secret` lookup plugin.

For the full API and environment variable reference, see
[Secrets reference](./206-reference-secrets.md).

## Store a secret

Create a secret in the UI under **Secrets**, or via the API (requires the
`secret-manager` or `admin` role):

```sh
curl -X POST http://localhost:8080/api/v1/projects/site/secrets \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"name": "db_creds", "values": ["s3cret"], "settings": {"owner": "team-db"}}'
```

- Names must match `[A-Za-z0-9._-]`.
- Each secret keeps up to 10 values (the last one is current; older ones are evicted).
- `settings` is optional free-form JSONB metadata.
- Values are encrypted at rest with `encryption.key` (AES-GCM).

## Consume secrets in `.strangsible.yml`

Templated fields (`working_dir`, `playbook`, `inventory`, `schedule`,
`schedule_jitter`) can reference the project's secrets as `{{ .Secrets.<name> }}`:

```yaml
# .strangsible.yml
working_dir: 'sites/{{ .Secrets.env }}'
playbooks:
  - name: demo
    playbook: '{{ .Secrets.playbook }}.yml'
    inventory: inventory
```

Values are resolved when the project config is loaded or reloaded (startup,
git sync, or manual reload). Missing secrets fail the project load.

> [!NOTE]
> Rendered `.strangsible.yml` values become part of the project configuration
> and may appear in run records or process arguments. Use the lookup plugin
> below for credentials.

## Read secrets from playbooks

Use the `strangsible_secret` lookup plugin to read a secret at task time:

```yaml
- name: Connect with the stored password
  ansible.builtin.debug:
    msg: "connecting as app with {{ lookup('strangsible_secret', 'db_password') }}"
```

Playbooks run by Strangsible need no setup: the worker installs the plugin,
injects `strangsible_project`, and receives a short-lived, project-scoped
`STRANGSIBLE_TOKEN` from the server automatically.

### Creating a missing secret on first use

Pass `create='module:function'` (or set `STRANGSIBLE_CREATE`) to generate and
store a secret if it does not exist yet:

```yaml
- name: Ensure an API key exists
  ansible.builtin.debug:
    msg: "{{ lookup('strangsible_secret', 'api_key', create='secretgen:generate') }}"
```

The function is called as `create(name)` and must return a non-empty string or
list of strings. Modules placed in `<playbook_dir>/plugins/secretgen/` (or
next to the plugin) are discovered automatically. Without `create`, a missing
secret fails the task.

### Using the plugin outside Strangsible

To run playbooks with plain `ansible-playbook`:

1. Copy `controller/ansible/plugins/lookup/strangsible_secret.py` into
   `plugins/lookup/` and configure `lookup_plugins = ./plugins/lookup` in
   `ansible.cfg` (or set `ANSIBLE_LOOKUP_PLUGINS`).
2. Point it at a Strangsible server:

   ```sh
   export STRANGSIBLE_URL=https://strangsible.example.com
   export STRANGSIBLE_TOKEN="$TOKEN"
   export STRANGSIBLE_PROJECT=site
   ansible-playbook site.yml
   ```

3. Or use a local YAML file with no server (`STRANGSIBLE_LOCAL=true`,
   defaulting to `strangsible-secrets.yml` or `STRANGSIBLE_LOCAL_FILE`):

   ```yaml
   db_password: current-value
   api_tokens:
     - first
     - rotated
   ```

## Manage stored secrets

### Using the `strangsible-client` CLI

Log in via your browser to get a short-lived token (12 hours by default) and
export `STRANGSIBLE_URL` and `STRANGSIBLE_TOKEN` into your shell:

```sh
eval "$(strangsible-client login --url https://strangsible.example.com)"
export STRANGSIBLE_PROJECT=site
```

You can also generate and copy the same `export` snippet directly from the
**Tokens** page in the web UI.

Manage individual secrets:

```sh
strangsible-client secrets list
strangsible-client secrets create db_password 's3cret'
strangsible-client secrets get db_password
strangsible-client secrets update db_password 'rotated-s3cret'
strangsible-client secrets set db_password 'latest-s3cret'
strangsible-client secrets delete db_password
```

Batch-load secrets from a `strangsible_secret` local YAML file (defaults to
`STRANGSIBLE_LOCAL_FILE` or `./strangsible-secrets.yml`):

```sh
# Preview what will be uploaded
strangsible-client secrets import --dry-run

# Create missing secrets (skips existing ones by default)
strangsible-client secrets import

# Create missing secrets and rotate existing ones
strangsible-client secrets import --update ./strangsible-secrets.yml

# Export remote secrets back to a 0600 local YAML file
strangsible-client secrets export ./strangsible-secrets.yml
```

Because `STRANGSIBLE_URL` + `STRANGSIBLE_TOKEN` take precedence over
`STRANGSIBLE_LOCAL=true` in the lookup plugin, running `eval "$(strangsible-client login)"`
after sourcing a local `env.sh` switches `ansible-playbook` to the remote
server without modifying `STRANGSIBLE_PROJECT` or `STRANGSIBLE_LOCAL`.

### Using the UI or REST API

Per project, via the **Secrets** UI or API:

```text
GET    /api/v1/projects/{project}/secrets
POST   /api/v1/projects/{project}/secrets
GET    /api/v1/projects/{project}/secrets/{name}
PUT    /api/v1/projects/{project}/secrets/{name}
DELETE /api/v1/projects/{project}/secrets/{name}
```

`PUT` appends new values to the secret's list (rotating it) and only replaces
`settings` when provided.

## Next steps

- [Command line](./201-reference-cli.md) — full `strangsible-client` and `strangsible-server` CLI reference.
- [Secrets reference](./206-reference-secrets.md) — endpoints, fields, and environment variables.
