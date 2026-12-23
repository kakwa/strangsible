---
id: howto-secrets
title: 'Manage secrets'
---

# Manage secrets

Strangsible keeps encrypted values in the database and renders them into the
project configuration as `{{ .Secrets.<name> }}`, so playbooks never carry
credentials in their files. This guide covers storing secret values, how
project configuration consumes them and how playbooks read them at run time
with the `strangsible_secret` lookup plugin. For the endpoint list and field
details, see [Secrets reference](./206-reference-secrets.md).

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

## 3. Read secrets from playbooks

The `strangsible_secret` lookup plugin reads a secret at task time, so a
playbook can use a value without it ever being templated into the project
configuration:

```yaml
- name: Connect with the stored password
  ansible.builtin.debug:
    msg: "connecting as app with {{ lookup('strangsible_secret', 'db_password') }}"
```

The worker injects the running project as the `strangsible_project` extra
var, so playbooks run by strangsible pass no `project=`. The lookup
authenticates to the server that spawned the worker: the master generates a
machine token for each project at startup and hands it to that project's
workers as the `STRANGSIBLE_TOKEN` environment variable. The token is valid
for that project's secrets only (the server refuses it on any other
project's routes), it is held in the server's memory only — never stored in
the database — and a new one is minted at every server restart, which is
safe because the master restarts its workers with it. No `STRANGSIBLE_TOKEN`
setup is needed for workers the master spawns. The base URL follows
`server.yml`'s `listen_addr`, so a wildcard or loopback bind works out of the
box. A worker started by hand (`strangsible worker ...`) gets no token
automatically: set `STRANGSIBLE_TOKEN` in its environment for a token whose
owner holds the `secret-manager` or `admin` role; access control still
applies.

As with every Ansible lookup the plugin resolves a list: a single term
renders to its value, and several terms render comma-joined unless
`wantlist=true` is passed.

### Reading from a dev laptop

Set `STRANGSIBLE_URL` and `STRANGSIBLE_TOKEN` to read from a remote server
with `ansible-playbook` directly; no worker is involved, so pass `project=`
explicitly:

```sh
export STRANGSIBLE_URL=https://strangsible.example.com
export STRANGSIBLE_TOKEN="$TOKEN"
ansible-playbook site.yml   # lookup('strangsible_secret', 'db_password', project='site')
```

### Installing the plugin in your own playbooks

Playbooks run by strangsible need no setup — the runner installs the plugin
into every embedded interpreter automatically. To use it with plain
`ansible-playbook`, copy the single file from the repository
(`controller/ansible_playbook_wrapper/plugins/lookup/strangsible_secret.py`)
into a lookup directory of your choice, commonly `plugins/lookup/` next to
your playbooks:

```text
my-project/
├── ansible.cfg
├── site.yml
├── plugins/
│   ├── lookup/
│   │   └── strangsible_secret.py
│   └── secretgen/        # optional: create modules, found automatically
│       └── secretgen.py
└── strangsible-secrets.yml
```

Ansible does not discover lookup plugins from `library/` (that directory is
for modules) and does not auto-load `plugins/lookup/` next to the playbook
either, so point it at the directory one of two ways:

- `ansible.cfg` next to the playbooks, with run commands issued from that
  directory (Ansible only loads `ansible.cfg` from the current directory, not
  from parent directories):

  ```ini
  [defaults]
  lookup_plugins = ./plugins/lookup
  ```

- the `ANSIBLE_LOOKUP_PLUGINS` environment variable, which works from any
  working directory:

  ```sh
  ANSIBLE_LOOKUP_PLUGINS=/path/to/my-project/plugins/lookup \
    ansible-playbook site.yml
  ```

The plugin itself depends only on the Python standard library and Ansible's
`LookupBase`; file mode additionally needs PyYAML, which ships with Ansible.
Outside strangsible there is no worker to inject the project, so export
`STRANGSIBLE_PROJECT` (a `strangsible_project` extra var or `project=` on the
lookup also work; a `project=` kwarg wins over all of them).

If you use a `create` function, modules in a `secretgen` directory are found
automatically. The plugin searches two places, in order:

1. `dirname(__file__)/../secretgen` — next to the plugin itself (e.g.
   `plugins/secretgen/` when the plugin lives in the project tree);
2. `<playbook_dir>/plugins/secretgen` — next to the playbook being run, so
   the create module is found even when the plugin is installed elsewhere
   (strangsible installs it from its embedded copy).

`playbook_dir` comes from the variables Ansible passes to lookups, so it is
the directory of the playbook containing the task. The plugin temporarily
adds the matching directory to `sys.path` for the import, so no `PYTHONPATH`
setup is needed. Anything else must be importable by the interpreter: the
working directory is not on the module search path, so pass it via
`PYTHONPATH` yourself.

### File backend

Set `STRANGSIBLE_LOCAL=true` to read from a local YAML file with no server at
all. The path comes from the `file` option or `STRANGSIBLE_LOCAL_FILE`,
defaulting to `strangsible-secrets.yml` in the working directory. Entries are
`name: value` or `name: [values]`; the last value is current, matching the
API:

```yaml
db_password: current-value
api_tokens:
  - first
  - rotated
```

### Creating a missing secret

Pass `create` — a dotted Python path called as `create(name)` — and the
lookup generates and stores the secret on first use, so later runs find it.
In API mode the value is POSTed; if a concurrent run stored its own value
first (HTTP 409), the stored value wins. In file mode the value is appended
to the YAML file, which is created with `0600` permissions:

```yaml
- name: Ensure an API key exists
  ansible.builtin.debug:
    msg: "{{ lookup('strangsible_secret', 'api_key', create='secretgen:generate') }}"
```

`create` accepts the `package.module:function` and `package.module.function`
forms, or comes from `STRANGSIBLE_CREATE` when the lookup passes none. The
function returns a string or a list of strings; empty results are an error.
Without a `create` function a missing secret fails the task — a typo'd name
never silently resolves to an empty string.

## 4. Manage stored secrets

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

## 5. Storage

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
