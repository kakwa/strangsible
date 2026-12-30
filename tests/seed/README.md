# Seed dataset

`tests/seed` fills a fresh database with deterministic test data through the
real `store` APIs: projects, hosts, facts, task state and past runs (some
failed). It can also generate matching config files and three local UI
accounts with different project access.

Always start the server with the generated config: `SyncProjects` deletes
database projects that are absent from `project.yml`, so the default
config would erase the dataset.

## Seed

Strangsible creates its own tables; SQLite needs no database server:

```sh
go run ./tests/seed \
  -dsn /tmp/strangsible-seed.db \
  -config-dir /tmp/strangsible-seed
```

`-config-dir` writes `server.yml`, `project.yml` and a `projects/` tree;
the generated `server.yml` already contains the DSN and a development-only
`encryption.key` (the dataset holds no secrets). Replace the key if you load
real data. The same seed value reproduces the same dataset. With the defaults: 16 projects, 51
playbooks, 3,961 hosts, 165 past runs (41 failed) and 3 accounts.

| Login / password      | Access                 |
| --------------------- | ---------------------- |
| `admin` / `admin`     | every project          |
| `one` / `one`         | the first project      |
| `two` / `two`         | the first two projects |

These are throwaway credentials. Generated schedules are `@every 87600h` (10
years) so the server does not overwrite the fixture; avoid manual triggers.

Useful flags (`go run ./tests/seed -h`):

| Flag                   | Default            | Meaning                                 |
| ---------------------- | ------------------ | --------------------------------------- |
| `-dsn`                 | `strangsible-seed.db` | SQLite file path or PostgreSQL DSN      |
| `-config-dir`          | —                  | Also emit the matching YAML config tree |
| `-reset`               | `false`            | Delete an existing SQLite file first    |
| `-seed`                | `1`                | Random seed                             |
| `-projects-min/max`    | `15` / `30`        | Number of projects                      |
| `-playbooks-min/max`   | `1` / `5`          | Playbooks per project                   |
| `-hosts-min/max`       | `5` / `1000`       | Hosts per project                       |
| `-runs-min/max`        | `2` / `5`          | Past runs per playbook                  |
| `-failure-rate`        | `0.25`             | Probability that a past run fails       |

The first project always gets the minimum host count and the last one the
maximum, so every dataset keeps both ends of the range; at least one run
fails overall even with `-failure-rate 0`.

## Run with the dataset

```sh
go run ./cmd/strangsible-server serve \
  -s /tmp/strangsible-seed/server.yml \
  -p /tmp/strangsible-seed/project.yml
```

Open <http://localhost:8080> and log in as `admin` / `admin` (or one of the
limited accounts to compare access). The API is under `/api/v1`; use the
embedded Swagger UI at `/api/docs` for its reference.

For PostgreSQL, create an empty database and pass its `postgres://` DSN instead.
The generator refuses a non-empty database; use `-reset` to replace a SQLite
file, or drop/recreate the PostgreSQL database.

```sh
sqlite3 /tmp/strangsible-seed.db "select count(*) from playbook_runs;"
```

## Tests

```sh
go test ./tests/seed/... -count=1
```
