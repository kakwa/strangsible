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
    projects ||--o{ playbooks : "project_id"
    playbooks ||--o{ hosts : "playbook_id"
    projects |o..o{ playbook_runs : "project_id"
    playbooks |o..o{ playbook_runs : "playbook_id"
    projects ||--o{ secrets : "project_id"
    projects ||--o{ ssh_keys : "project_id"
    projects ||--o{ host_keys : "project_id"

    playbook_runs ||--o{ host_runs : "run_id"
    hosts ||--o{ host_runs : "host_id"
    playbook_runs ||--o{ task_runs : "run_id"
    hosts ||--o{ task_runs : "host_id"

    users ||..o{ api_tokens : "owner username"
    users ||..o{ sessions : "username"

    projects {
        bigint id PK
        varchar name UK
        varchar path
        jsonb options
        jsonb settings
        varchar schedule
    }

    playbooks {
        bigint id PK
        bigint project_id FK
        varchar name
        varchar playbook
        varchar inventory
        jsonb options
    }

    hosts {
        bigint id PK
        bigint playbook_id FK
        varchar name
        text ip
        text ipv4
        text ipv6
        text user
        varchar groups
        timestamptz first_seen_at
        timestamptz last_seen_at
        timestamptz last_run_at
        text last_status
        timestamptz last_change_at
        jsonb facts
        timestamptz created_at
        timestamptz updated_at
    }

    playbook_runs {
        uuid id PK
        bigint project_id
        bigint playbook_id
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
        varchar current_task
        boolean canceled
        boolean check
        varchar host_limit
        varchar job_id
        text error_message
    }

    host_runs {
        uuid run_id PK, FK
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

    task_runs {
        bigint id PK
        uuid run_id FK
        bigint host_id FK
        varchar task
        text status
        text diff
        text error
        timestamptz finished_at
    }

    secrets {
        bigint id PK
        bigint project_id FK
        varchar name
        jsonb settings
        text value
        timestamptz created_at
        timestamptz updated_at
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

    oauth_states {
        varchar state PK
        timestamptz expires_at
    }

    ssh_backoffs {
        bigint id PK
        varchar project UK
        varchar playbook UK
        bigint failures
        timestamptz backoff_until
        timestamptz updated_at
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

    versions {
        bigint id PK
        varchar version UK
        timestamptz applied_at
    }
```

Solid lines are foreign keys; dashed lines are logical references without a foreign key. Foreign keys cascade on delete unless noted. Deleting a project removes its playbooks (and their hosts, host runs and task runs), secrets, SSH keys and host-key decisions. `playbook_runs.project_id` and `playbook_runs.playbook_id` are indexed nullable references without foreign keys. `api_tokens.owner` and `sessions.username` reference a username, not a user ID.

## Tables

| Table           | Keys and indexes                                                                                                                              | Notes                                                                                                                                                                                                                                                |
| --------------- | --------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `projects`      | PK `id`; unique `idx_projects_name` (`name`)                                                                                                  | Mirrors `project.yml`: rows are created or overwritten at every startup and stale projects are deleted. `options` and `settings` are `jsonb`.                                                                                                        |
| `playbooks`     | PK `id`; FK `project_id` → `projects` (cascade); unique `idx_playbook_project_name` (`project_id`, `name`); index `idx_playbooks_project_id`  | One row per playbook configured in a project; synced from `project.yml` at startup and stale playbooks are deleted. `options` is `jsonb`.                                                                                                            |
| `hosts`         | PK `id`; FK `playbook_id` → `playbooks` (cascade); unique `idx_host_playbook_name` (`playbook_id`, `name`); index `idx_hosts_playbook_id`     | One row per host within a playbook; pruned once a host stops being seen. `facts` is `jsonb`; `groups` is a comma-separated list.                                                                                                                     |
| `playbook_runs` | PK `id` (`uuid`); indexes on `project_id`, `playbook_id`, `project`, `playbook`, `finished_at`, `state`, `job_id`                             | Run aggregate (UUIDv7 primary key): exit code, success, host counts, state, `canceled`/`check` flags, host limit, job id and error message. `project` and `playbook` duplicate the names for listings.                                               |
| `host_runs`     | PK (`run_id`, `host_id`); FKs `run_id` → `playbook_runs` and `host_id` → `hosts` (cascade)                                                    | One recap line per host per run: `ok`, `changed`, `failed`, `unreachable`, `skipped`, `rescued`, `ignored`.                                                                                                                                          |
| `task_runs`     | PK `id`; FKs `run_id` → `playbook_runs` and `host_id` → `hosts` (cascade); indexes `idx_task_runs_run_id`, `idx_task_runs_host_id`            | Append-only history of every task result of every run (status, diff, error). The latest state of a task on a host is derived from the newest row per `(host_id, task)`.                                                                              |
| `secrets`       | PK `id`; FK `project_id` → `projects` (cascade); unique `idx_secrets_project_name` (`project_id`, `name`); index `idx_secrets_project_id`     | `value` holds the encrypted JSON array of the secret's values (oldest first, last is current); `settings` is free-form `jsonb` the store never interprets.                                                                                           |
| `ssh_keys`      | PK `id`; FK `project_id` → `projects` (cascade); unique `idx_ssh_keys_project_name` (`project_id`, `name`); index `idx_ssh_keys_project_id`   | Per-project private keys; `private_key` and `passphrase` are encrypted at rest.                                                                                                                                                                      |
| `host_keys`     | PK `id`; FK `project_id` → `projects` (cascade); unique `idx_host_keys_project_host` (`project_id`, `host`); index `idx_host_keys_project_id` | One trust decision per host; `status` is `pending`, `approved` or `rejected`. A changed key supersedes the previous row and must be approved again.                                                                                                  |
| `users`         | PK `id`; unique `idx_users_name` (`name`)                                                                                                     | Local UI accounts; `hash` is an argon2id PHC string; `roles` is a comma-separated role list stored with the account.                                                                                                                                 |
| `sessions`      | PK `id`; unique `idx_sessions_token_hash` (`token_hash`); indexes `idx_sessions_username` and `idx_sessions_expires_at`                       | One row per authenticated UI login; `token_hash` is the SHA-256 of the raw session token, which is never stored. `groups` is the JSON-encoded directory group list captured at login, feeding per-project role resolution; empty for local accounts. |
| `oauth_states`  | PK `state`; index `idx_oauth_states_expires_at`                                                                                               | Short-lived OAuth2/OIDC CSRF state tokens persisted across servers so `/login/oauth2` and `/login/oauth2/callback` can be served by different instances without sticky sessions.                                                                     |
| `ssh_backoffs`  | PK `id`; unique `idx_ssh_backoff_pair` (`project`, `playbook`)                                                                                | Per-`(project, playbook)` consecutive SSH connection failure count and pause-until timestamp, shared across servers so scheduled runs back off consistently.                                                                                         |
| `api_tokens`    | PK `id`; unique `idx_api_tokens_token_hash` (`token_hash`); unique `idx_api_tokens_owner_name` (`owner`, `name`)                              | `owner` is a username (no foreign key); `token_hash` is the SHA-256 of the raw token value.                                                                                                                                                          |
| `versions`      | PK `id`; unique `idx_versions_version` (`version`)                                                                                            | Audit trail of distinct application versions whose `AutoMigrate` ran against this database.                                                                                                                                                          |

A secret's value history lives inline in its encrypted `value` array; there are no companion records. See [Manage secrets](../111-howto-secrets.md).

## Notes

- SQLite stores booleans as numeric columns; GORM models use `bool`.
- `projects.options`, `projects.settings`, `playbooks.options`, `hosts.facts` and `secrets.settings` are JSON (`jsonb` on PostgreSQL).
- Secret values, SSH private keys and passphrases are encrypted at rest with `encryption.key`.
- Migrations are additive at startup; dropping columns or tables is manual.
- Membership and organization layers are retired: `project_members`, `groups`, `group_users` and the `orgs` tables are not created — the live role data lives in `users.roles`, `sessions.groups` and the server configuration.
