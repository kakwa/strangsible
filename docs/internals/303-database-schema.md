---
id: int-database-schema
title: 'Database schema'
slug: /internals/database-schema
---

# Database schema

GORM creates and migrates the schema at startup (see `model/db.go`). PostgreSQL and SQLite are supported. River owns its queue and migration tables (`river_job` etc.); they are not listed here. The diagram below mirrors the live PostgreSQL schema produced by `scripts/gen-dbschema`.

## Relationships

```mermaid
erDiagram
    projects ||--o{ hosts : "project_id"
    projects |o--o{ runs : "project_id"
    projects ||--o{ secrets : "project_id"
    projects ||--o{ ssh_keys : "project_id"
    projects ||--o{ host_keys : "project_id"
    projects ||..o{ secret_version_index : "logical project_id"

    runs ||--o{ host_runs : "run_id"
    hosts ||--o{ host_runs : "host_id"
    runs |o--o{ task_run_results : "run_id"
    hosts |o--o{ task_run_results : "host_id"
    hosts ||--o{ task_states : "host_id"
    runs |o--o{ task_states : "last_run_id"

    users ||..o{ api_tokens : "owner username"
    users ||..o{ sessions : "username"

    projects {
        bigint id PK
        varchar name UK
        varchar path
        jsonb options
        jsonb playbooks
        jsonb settings
        varchar schedule
    }

    hosts {
        bigint id PK
        bigint project_id FK
        varchar name
        varchar playbook
        varchar inventory
        text ip
        text user
        varchar groups
        timestamptz first_seen_at
        timestamptz last_seen_at
        timestamptz last_run_at
        text last_status
        timestamptz last_change_at
        jsonb facts
    }

    runs {
        bigint id PK
        bigint project_id FK
        varchar project
        varchar playbook
        timestamptz started_at
        timestamptz finished_at
        bigint duration_ms
        bigint exit_code
        boolean success
        bigint hosts
        bigint changed_hosts
        bigint failed_hosts
        bigint unreachable_hosts
        varchar state
        boolean canceled
        boolean check
        varchar comment
        varchar host_limit
        varchar job_id
        varchar inventory
    }

    host_runs {
        bigint run_id PK, FK
        bigint host_id PK, FK
        text status
        bigint ok
        bigint changed
        bigint failed
        bigint unreachable
        bigint skipped
        bigint rescued
        bigint ignored
    }

    task_run_results {
        bigint id PK
        bigint run_id FK
        bigint host_id FK
        varchar task
        text status
        text diff
        text error
        timestamptz finished_at
    }

    task_states {
        bigint id PK
        bigint host_id FK
        varchar task
        bigint last_run_id FK
        timestamptz last_run_at
        text last_status
        timestamptz last_changed_at
        text last_diff
        text last_error
    }

    secrets {
        bigint id PK
        bigint project_id FK
        varchar name
        varchar type
        varchar path
        text value
        timestamptz created_at
        timestamptz updated_at
    }

    secret_version_index {
        bigint id PK
        varchar uuid UK
        bigint project_id
        varchar name
        timestamptz created_at
    }

    ssh_keys {
        bigint id PK
        bigint project_id FK
        varchar name
        text private_key
        varchar passphrase
        timestamptz created_at
    }

    host_keys {
        bigint id PK
        bigint project_id FK
        varchar host
        varchar fingerprint
        text public_key
        varchar status
        timestamptz first_seen
    }

    users {
        bigint id PK
        varchar name UK
        varchar hash
        varchar roles
    }

    sessions {
        bigint id PK
        varchar token_hash UK
        varchar username
        varchar role
        varchar groups
        timestamptz created_at
        timestamptz expires_at
    }

    api_tokens {
        bigint id PK
        varchar owner
        varchar name
        varchar token_hash UK
        varchar prefix
        timestamptz created_at
        timestamptz expires_at
        timestamptz last_used_at
    }
```

Solid lines are foreign keys; dashed lines are logical references without a foreign key. Foreign keys cascade on delete unless noted. Deleting a project removes its hosts, runs, secrets, SSH keys and host-key decisions. `api_tokens.owner` and `sessions.username` reference a username, not a user ID. `secret_version_index.project_id` is a logical link to `secrets` (its metadata companion is authoritative), and `task_states.last_run_id` is nulled when the run it summarizes is deleted.

## Tables

| Table                  | Keys and indexes                                                                                                                                         | Notes                                                                                                                                                                                                                                                |
| ---------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `projects`             | PK `id`; unique `idx_projects_name` (`name`)                                                                                                             | Mirrors `project.yml`: rows are created or overwritten at every startup and stale projects are deleted. `options`, `playbooks` and `settings` are `jsonb`.                                                                                           |
| `hosts`                | PK `id`; FK `project_id` → `projects` (cascade); unique `idx_host_context` (`project_id`, `name`, `playbook`, `inventory`); index `idx_hosts_project_id` | One row per host appearance in a context; pruned once a host stops being seen. `facts` is `jsonb`; `groups` is a comma-separated list.                                                                                                               |
| `runs`                 | PK `id`; FK `project_id` → `projects` (cascade, nullable); indexes on `project_id`, `project`, `playbook`, `state`, `finished_at`, `job_id`              | Run aggregate: exit code, success, host counts, state, `canceled`/`check` flags, comment, host limit, job id and inventory. `project` duplicates the name for listings.                                                                              |
| `host_runs`            | PK (`run_id`, `host_id`); FKs `run_id` → `runs` and `host_id` → `hosts` (cascade)                                                                        | One recap line per host per run: `ok`, `changed`, `failed`, `unreachable`, `skipped`, `rescued`, `ignored`.                                                                                                                                          |
| `task_run_results`     | PK `id`; FKs `run_id` → `runs` and `host_id` → `hosts` (cascade, nullable); index `idx_task_run_results_run_id`                                          | Append-only history of every task result of every run (status, diff, error).                                                                                                                                                                         |
| `task_states`          | PK `id`; FK `host_id` → `hosts` (cascade); FK `last_run_id` → `runs` (`ON DELETE SET NULL`); unique `idx_taskstate_host_task` (`host_id`, `task`)        | Latest known state of one task on one host; survives deletion of the run it summarizes.                                                                                                                                                              |
| `secrets`              | PK `id`; FK `project_id` → `projects` (cascade); unique `idx_secrets_project_name` (`project_id`, `name`); index `idx_secrets_project_id`                | `value` holds the encrypted secret document.                                                                                                                                                                                                         |
| `secret_version_index` | PK `id`; unique `idx_secret_version_index_uuid` (`uuid`); index `idx_secret_version_index_project_id`                                                    | Maps version UUIDs to `(project_id, name)`; deliberately has no foreign key. The `__metadata__` companion is authoritative.                                                                                                                          |
| `ssh_keys`             | PK `id`; FK `project_id` → `projects` (cascade); unique `idx_ssh_keys_project_name` (`project_id`, `name`); index `idx_ssh_keys_project_id`              | Per-project private keys; `private_key` and `passphrase` are encrypted at rest.                                                                                                                                                                      |
| `host_keys`            | PK `id`; FK `project_id` → `projects` (cascade); unique `idx_host_keys_project_host` (`project_id`, `host`); index `idx_host_keys_project_id`            | One trust decision per host; `status` is `pending`, `approved` or `rejected`. A changed key supersedes the previous row and must be approved again.                                                                                                  |
| `users`                | PK `id`; unique `idx_users_name` (`name`)                                                                                                                | Local UI accounts; `hash` is an argon2id PHC string; `roles` is a comma-separated role list stored with the account.                                                                                                                                 |
| `sessions`             | PK `id`; unique `idx_sessions_token_hash` (`token_hash`); indexes `idx_sessions_username` and `idx_sessions_expires_at`                                  | One row per authenticated UI login; `token_hash` is the SHA-256 of the raw session token, which is never stored. `groups` is the JSON-encoded directory group list captured at login, feeding per-project role resolution; empty for local accounts. |
| `api_tokens`           | PK `id`; unique `idx_api_tokens_token_hash` (`token_hash`); unique `idx_api_tokens_owner_name` (`owner`, `name`)                                         | `owner` is a username (no foreign key); `token_hash` is the SHA-256 of the raw token value.                                                                                                                                                          |

Reserved secret companions (`__setting__`, `__metadata__`, `__old_values__`) live in `secrets` and are hidden from the normal API. See [secret rotation](./305-secret-rotation.md).

## Notes

- SQLite stores booleans as numeric columns; GORM models use `bool`.
- `projects.options`, `projects.playbooks`, `projects.settings` and `hosts.facts` are JSON (`jsonb` on PostgreSQL).
- Secret values, SSH private keys and passphrases are encrypted at rest with `encryption.key`.
- Migrations are additive at startup; dropping columns or tables is manual.
- Membership and organization layers are retired: `project_members`, `groups`, `group_users` and the `orgs` tables are not created — the live role data lives in `users.roles`, `sessions.groups` and the server configuration.
