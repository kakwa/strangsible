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

- [Secrets reference](./206-reference-secrets.md) — endpoints, fields, and environment variables.
