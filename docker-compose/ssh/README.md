# Shared test SSH key

A hardcoded Ed25519 keypair used by the test setups against the four
simulated nodes in `../docker-compose.yml`:

- `id_ed25519` — the private key (PEM, `OPENSSH PRIVATE KEY` format). This is
  what the loader tool loads into strangsible's `ssh_keys` table.
- `id_ed25519.pub` / `authorized_keys` — the public key. It is bind-mounted
  read-only at `/keys/authorized_keys` inside every node container; the image
  entrypoint copies it to the user's `/config/.ssh/authorized_keys` (via the
  `PUBLIC_KEY_FILE` env var, see `../docker-compose.yml`).

## Node setup

Each node is the `linuxserver/openssh-server` image built through
[`../Dockerfile.node`](../Dockerfile.node) (which adds `python3`, required by
Ansible modules). The image ships a built-in `abc` user that the entrypoint
renames to `linuxserver.io` unless `USER_NAME=abc`; the compose file sets
`USER_NAME: abc` (so the user stays `abc`) and `PUID`/`PGID: 1001`, and the
test playbooks connect as `abc` with this key (host-key policy `insecure`).

## Loading the key into the database

The key is loaded into the database by the loader tool
[`../../tests/stackload`](../../tests/stackload/main.go) (not via the API):

```sh
# From the repository root. Loads the key (and the test dataset) into the
# SQLite database of the dedicated test configuration (tests/server.yml):
go run ./tests/stackload

# Or just the key, for any database (SQLite path or Postgres DSN):
go run ./tests/stackload keys -dsn 'postgres://postgres@127.0.0.1:5432/strangsible'
```

The tool inserts one `ssh_keys` row **per project** (keys are scoped by
`(project_id, name)`), resolved by project name, and is idempotent: an
existing key of the same name is replaced only when its material differs.
Run it **after the projects exist** — either after the server has started
once with the test project config, or simply let the tool sync the projects
itself (its default `all` command does init + dataset + keys). No server
restart is needed afterwards: workers read DB keys on every dial.
