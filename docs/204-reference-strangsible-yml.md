---
id: reference-strangsible-yml
title: '.strangsible.yml'
---

# .strangsible.yml

The named playbooks of one project. It lives in the project directory that
[project.yml](./203-reference-project-yml.md) points at. Misspelled keys are
rejected (strict decoding).

## Top-level parameters

| Parameter         | Default                          | Example       | Description                                                                                         |
| ----------------- | -------------------------------- | ------------- | --------------------------------------------------------------------------------------------------- |
| `playbooks`       | —                                | see below     | (Required) Non-empty list of named jobs.                                                            |
| `schedule`        | server `schedule` (`@every 15m`) | `'0 3 * * 1'` | Project default schedule; templated.                                                                |
| `schedule_jitter` | server `schedule_jitter` (`5m`)  | `10m`         | Project default jitter window; `0s` disables; templated.                                            |
| `working_dir`     | project path                     | `ansible/`    | Directory jobs run from (Ansible resolves `ansible.cfg`, roles and relative paths here); templated. |
| `env`             | —                                | see below     | Environment variables set before running every job (key → value); values are templated.             |
| `options`         | —                                | see below     | Defaults merged field by field into every job.                                                      |

Schedules use [robfig/cron v3](https://github.com/robfig/cron) syntax
(`0 3 * * 1`, `@daily`, `@every 30m`) and run in the server's local time.
Precedence is **job → project → server**. Jobs wait for their first cron
tick; there is no startup run.

Jobs sharing a schedule would otherwise all fire at the same instant.
`schedule_jitter` (default `5m`, `0s` disables) gives each job a stable
offset within the window, capped to a quarter of the schedule period so a
shift can never look like missed runs. Like `schedule`, it follows job →
project → server precedence.

> [!TIP]
> `env` can be used to configure Ansible behavior via `ANSIBLE_*` environment
> variables. See the
> [Ansible Configuration Settings](https://docs.ansible.com/projects/ansible/latest/reference_appendices/config.html#environment-variables)
> documentation for the list of supported environment variables.

## `playbooks[]`

| Parameter         | Default                   | Example               | Description                                                                                                                                                                          |
| ----------------- | ------------------------- | --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `name`            | —                         | `hypervisors`         | (Required) Job identifier in the API, UI and run history; `[A-Za-z0-9._-]`, unique per project.                                                                                      |
| `playbook`        | —                         | `site.yml`            | (Required) Playbook file, relative to `working_dir` (absolute allowed); templated.                                                                                                   |
| `inventory`       | —                         | `inventory/hosts.yml` | (Required) Inventory file or directory, relative to `working_dir`; templated.                                                                                                        |
| `schedule`        | project `schedule`        | `'0 3 * * 1'`         | Job schedule; templated.                                                                                                                                                             |
| `schedule_jitter` | project `schedule_jitter` | `10m`                 | Job jitter window; `0s` disables; templated.                                                                                                                                         |
| `external_facts`  | `false`                   | `true`                | Injects the stored facts of every project host as `external_fact`, keyed by host name; see [Leverage playbook facts](./113-howto-facts.md#2-share-facts-across-runs-external_facts). |
| `env`             | —                         | see below             | Per-job environment variables merged over the project `env`; values are templated.                                                                                                   |
| `options`         | —                         | see below             | Per-job overrides merged over the project `options`.                                                                                                                                 |

`working_dir`, `playbook` and `inventory` must stay inside the project
checkout. Absolute paths are allowed only when they resolve inside it; `..`
components and symlinks pointing outside are rejected when the configuration
is loaded, and the file-reading API checks containment again when it opens a
file. Paths that do not exist yet (for example a branch-specific inventory)
are fine as long as their existing parents stay inside the checkout.

## `options`

Project and job options merge field by field; a nested block replaces only
the fields it names.

| Parameter                                                                 | Default             | Example                       | Description                                                                                                                                                                                                                                          |
| ------------------------------------------------------------------------- | ------------------- | ----------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `user`                                                                    | —                   | `deploy`                      | Remote user (`-u`); also the SSH fallback user.                                                                                                                                                                                                      |
| `connection`                                                              | `strangsible_ssh`   | `local`                       | Ansible connection plugin, passed through as-is.                                                                                                                                                                                                     |
| `become`                                                                  | `false`             | `true`                        | Privilege escalation (`-b`).                                                                                                                                                                                                                         |
| `become_method`                                                           | Ansible default     | `sudo`                        | Escalation method.                                                                                                                                                                                                                                   |
| `become_user`                                                             | remote user         | `root`                        | Account to escalate to.                                                                                                                                                                                                                              |
| `become_password_file`, `connection_password_file`, `vault_password_file` | —                   | `/run/secrets/become_pw`      | Password files; the embedded interpreter cannot answer interactive prompts, so passwords must come from files.                                                                                                                                       |
| `vault_ids`                                                               | —                   | `['prod@/run/secrets/vault']` | Vault identities (`--vault-id`), may be specified multiple times.                                                                                                                                                                                    |
| `force_handlers`                                                          | `false`             | `true`                        | Run handlers even if a task fails (`--force-handlers`).                                                                                                                                                                                              |
| `check`                                                                   | `false`             | `true`                        | Always run in check (dry-run) mode (`--check`).                                                                                                                                                                                                      |
| `forks`                                                                   | Ansible default (5) | `10`                          | Number of parallel processes to use (`--forks`, must be `>= 1`).                                                                                                                                                                                     |
| `limit`                                                                   | —                   | `webservers`                  | Further limit selected hosts to an additional pattern (`--limit`); overridden by per-run API/UI limits.                                                                                                                                              |
| `start_at_task`                                                           | —                   | `Install packages`            | Start the playbook at the task matching this name (`--start-at-task`).                                                                                                                                                                               |
| `tags`                                                                    | —                   | `['deploy', 'config']`        | Only run plays and tasks tagged with these values (`--tags`).                                                                                                                                                                                        |
| `skip_tags`                                                               | —                   | `['slow']`                    | Only run plays and tasks whose tags do not match these values (`--skip-tags`).                                                                                                                                                                       |
| `extra_vars`                                                              | —                   | `['env=prod', '@vars.yml']`   | Additional variables as `key=value`, YAML/JSON, or `@file` (`--extra-vars`).                                                                                                                                                                         |
| `module_path`                                                             | —                   | `['./library']`               | Prepend colon-separated path(s) to module library (`--module-path`).                                                                                                                                                                                 |
| `ssh`                                                                     | see below           |                               | SSH transport options: user, port (`22`), agent, host-key policy (`api`), and **labels** (`private_key`, `certificate`, `host_key`) naming mechanisms declared in `project.yml` — never file paths. See the [SSH reference](./205-reference-ssh.md). |

`--diff` is always passed to Ansible.

## Templating

`working_dir`, `playbook`, `inventory`, `schedule`, `schedule_jitter` and `env` values are Go templates:

| Variable           | Value                                              |
| ------------------ | -------------------------------------------------- |
| `{{ .Branch }}`    | tracked ref (git-backed projects; empty otherwise) |
| `{{ .Name }}`      | project name                                       |
| `{{ .Secrets.x }}` | current value of the project's stored secret `x`   |
| `{{ .<var> }}`     | value of a `vars` entry in `project.yml`           |

```yaml
# .strangsible.yml
inventory: inventories/{{ .Branch }}-{{ .environment }}.ini
```

Unknown variables are a load error, including `{{ .Secrets.x }}` when the
project has no secret named `x`. Secret values are resolved from the database
when the configuration is loaded or reloaded; see
[Manage secrets](./112-howto-secrets.md). Paths and run options apply
immediately; SSH settings are frozen at worker start, so changing them
requires a master restart.

## Example

An exhaustive sample `.strangsible.yml` showing every parameter; settings that
would change a default are commented out where useful. Strict decoding rejects
misspelled or unknown keys.

```yaml
# .strangsible.yml — exhaustive sample of every parameter.

# Directory jobs run from; Ansible resolves ansible.cfg, roles and relative
# paths here. Relative to the project path. Templated.
working_dir: ansible/

# Project default environment variables set before running every job;
# playbooks[].env merges and overrides them per job. Values are templated
# and may reference secrets.
# env:
#   ANSIBLE_REMOTE_TMP: /tmp/.ansible-{{ .Name }}
#   CLOUD_API_TOKEN: '{{ .Secrets.cloud_token }}'

# Project default schedule for every job (robfig/cron v3, server local time);
# jobs override it with playbooks[].schedule, and an unset schedule falls
# back to server.yml's (default @every 15m). Templated.
# schedule: '0 3 * * 1'

# Project default jitter window: jobs sharing a schedule spread across it
# instead of firing together; 0s disables. Capped to a quarter of the
# schedule period. Templated.
# schedule_jitter: 5m

# Defaults merged field by field into every job; playbooks[].options overrides
# them per job.
options:
  # Remote user (-u); also the SSH fallback user.
  user: deploy

  # Ansible connection plugin, passed through as-is; defaults to
  # strangsible_ssh, the bridge into the process's SSH multiplexer.
  # connection: strangsible_ssh

  # Privilege escalation (-b).
  become: true
  become_method: sudo # escalation method (Ansible default: sudo)
  become_user: root # account to escalate to (default: the remote user)

  # The embedded interpreter cannot answer interactive prompts, so passwords
  # must come from files.
  # become_password_file: /run/secrets/strangsible/become_pw
  # connection_password_file: /run/secrets/strangsible/conn_pw
  # vault_password_file: /run/secrets/strangsible/vault_pw
  # vault_ids:
  #   - prod@/run/secrets/strangsible/vault_pw

  # Additional Ansible playbook options.
  # force_handlers: true
  # check: false
  # forks: 10
  # limit: webservers
  # start_at_task: Install packages
  # tags:
  #   - deploy
  # skip_tags:
  #   - slow
  # extra_vars:
  #   - env=prod
  #   - '@vars/extra.yml'
  # module_path:
  #   - ./library

  # SSH transport options. Labels only: they name mechanisms declared in
  # project.yml (static_keys, user_cas, host_cas) — never file
  # paths, and unknown labels fail the load. See the SSH reference.
  ssh:
    # enabled is accepted but ignored: every playbook always runs through the
    # strangsible_ssh connection.
    # enabled: true
    user: deploy # fallback SSH user (default: options.user)
    port: 22 # fallback SSH port
    private_key: deploy # ssh.static_keys entry in project.yml (static signer)
    use_agent: false # true: use keys from SSH_AUTH_SOCK
    # password: '<password>' # password authentication fallback; discouraged
    host_key_policy: api # api | known_hosts | ca | auto | insecure
    # host_key: lab # ssh.host_cas entry; required by known_hosts and ca
    # certificate: lab # ssh.user_cas entry; short-lived user certificates

playbooks:
  - name: base # unique job identifier ([A-Za-z0-9._-])
    # Playbook file, relative to working_dir (absolute paths inside the
    # checkout allowed). Templated.
    playbook: site.yml
    # Inventory file or directory, relative to working_dir. Must stay inside
    # the checkout. Templated, e.g.
    # inventory: inventories/{{ .Branch }}.ini
    inventory: inventory/hosts.yml
    # Job schedule, overriding the project schedule. Templated.
    # schedule: '@daily'
    # Job jitter window, overriding the project one; 0s disables. Templated.
    # schedule_jitter: 10m
    # Inject the stored facts of every project host as external_fact, keyed by
    # host name.
    # external_facts: true
    # Per-job environment variables merged over the project env above.
    # Values are templated.
    # env:
    #   DEPLOY_ENV: '{{ .Branch }}'
    # Per-job overrides merged over the project options above.
    options:
      become: false
      ssh:
        host_key_policy: known_hosts
        host_key: strict
```
