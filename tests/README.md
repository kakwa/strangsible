# Test and demo configs

This directory holds every example configuration and Ansible playbook used for
testing or demonstrating strangsible. The live defaults the binaries load are in
[`../config`](../config) (`server.yml` and `project.yml`).

## The docker-compose test stack

A self-contained, end-to-end test setup that runs real playbook runs over the
Go-managed SSH transport against the four simulated nodes of
[`../docker-compose`](../docker-compose). It is fully described here; the node
containers and the shared SSH key are documented in
[`../docker-compose/README.md`](../docker-compose/README.md).

- [`server.yml`](server.yml), [`server-oauth.yml`](server-oauth.yml), [`server-ldap.yml`](server-ldap.yml) and [`project.yml`](project.yml) — the dedicated
  server and project configuration for the stack. They use the compose
  stack's **PostgreSQL** by default (`make start-deps` creates the
  `strangsible` database on first start; the SQLite DSN is left commented) and
  point at the two projects below. Start the server from the repository root:

  ```sh
  # auth disabled (open)
  ./bin/strangsible-server serve -s tests/server.yml -p tests/project.yml

  # or with Keycloak (OAuth2/OIDC) login pre-enabled
  ./bin/strangsible-server serve -s tests/server-oauth.yml -p tests/project.yml

  # or with LDAP login pre-enabled (docker-compose OpenLDAP)
  ./bin/strangsible-server serve -s tests/server-ldap.yml -p tests/project.yml
  ```

  [`server-oauth.yml`](server-oauth.yml) is the auth-enabled variant: it logs in
  via the docker-compose Keycloak `oauth` realm. Pre-provisioned users are
  named after their Strangsible role (password = username): `admin`,
  `secret-manager`, `user`, `machine`, `viewer`. Each user carries a matching
  Keycloak realm role exposed as the `roles` userinfo claim; the role
  mapping is claim-based via `auth.oauth2.groups_claim` + `auth.roles.groups`
  (not per-user).

  [`server-ldap.yml`](server-ldap.yml) is the LDAP auth-enabled variant: it logs in
  against the docker-compose OpenLDAP directory (`dc=example,dc=com`). The
  seeded example user is `uid=strangsible` / `strangsible` (see
  `docker-compose/ldap/ldif/50-bootstrap.ldif`). Group/role mapping is configured
  via `auth.roles.groups` (empty by default in the example).

- [`stack-multi/`](stack-multi) — project with **three hosts** (node-1..3).
  Its `apply` playbook always reports **changed** (it rewrites a marker file
  with the current time) and uses the internal secret `marker_secret` through
  `{{ strangsible_secrets.marker_secret }}`.
- [`stack-single/`](stack-single) — project with **one host** (node-4). Its
  `apply` playbook always **fails**, so the run history has a failure to show.
- [`stackload/`](stackload/main.go) — a small Go tool that prepares the
  database for the stack. It goes through the real store APIs, so the rows it
  writes are exactly what the server, API and UI read. Commands:

  | Command   | Effect                                                        |
  |-----------|---------------------------------------------------------------|
  | `init`    | open the store and create the schema (migrations)             |
  | `dataset` | sync the two projects from `project.yml`, load the `marker_secret` internal secret |
  | `keys`    | load the Ed25519 key from `docker-compose/ssh/id_ed25519` into every project (name `deploy`) |
  | `all`     | all of the above, in order (the default)                      |

  ```sh
  # From the repository root, against the compose stack's PostgreSQL
  # (make start-deps creates the strangsible database on first start):
  go run ./tests/stackload

  # Against a SQLite file instead (removes the file first for a fresh
  # database):
  go run ./tests/stackload -dsn tests/strangsible-test.db -reset
  ```

  The steps are idempotent and safe to re-run. `dataset` syncs the projects
  from the same `project.yml` the server loads, so seeding before the first
  start is safe: the server replaces the `projects` table at every startup
  (deleting rows for projects the config no longer lists), but secrets and
  keys are never deleted. Workers read DB keys on every dial, so no restart
  is needed after `keys`.

## Verifying the stack

With the nodes up (`make start-deps`, or at least the four `node-*`
containers) and the server started as above:

```sh
# stack-multi: always succeeds, all three hosts report changed
curl -s -X POST http://127.0.0.1:8080/api/v1/projects/stack-multi/playbooks/apply/runs
# stack-single: always fails, by design
curl -s -X POST http://127.0.0.1:8080/api/v1/projects/stack-single/playbooks/apply/runs
```

`GET /api/v1/projects/{p}/runs/{id}` shows the per-host task results. A
successful `stack-multi` run leaves `/tmp/strangsible-marker.txt` on nodes 1–3
containing `secret=demo-secret-value` (the value of the `marker_secret`
internal secret, injected as `strangsible_secrets.marker_secret`); the value is
redacted in the persisted run output. `stack-single` ends with a genuine
`fail` task on node-4 (`failed_hosts: 1`, `unreachable_hosts: 0`).

The test database is disposable. With the default PostgreSQL, stop the
server, drop and recreate the `strangsible` database, and re-run
`go run ./tests/stackload` (`WITH (FORCE)` detaches any connections the
stopped server left behind):

```sh
docker exec strangsible-postgres psql -U postgres -c 'DROP DATABASE IF EXISTS strangsible WITH (FORCE)'
docker exec strangsible-postgres createdb -O postgres strangsible
```

(Or reset the whole stack, volumes included: `docker compose -f
docker-compose/docker-compose.yml down -v && make start-deps`. With the
SQLite alternative, see the note at the bottom of this file.)

The nodes need a Python interpreter for Ansible modules; the image built by
[`../docker-compose/Dockerfile.node`](../docker-compose/Dockerfile.node)
provides it. Without it, runs fail with `/usr/bin/python3: not found` even
though SSH itself works.

## Other

- [`config/.strangsible.yml`](config/.strangsible.yml) — documented reference for a
  per-project `.strangsible.yml`.
- [`seed/`](seed/README.md) — deterministic generator for a large test dataset
  (orgs, projects, playbooks, hosts and past runs, some failed), with
  instructions for creating the database and running the server against it.
- [`demo/`](demo) — self-contained project that runs a playbook against
  localhost. Add it to `project.yml` as a project pointing at
  `tests/demo` to run it.
- [`ssh/`](ssh) — inventory and playbook for the Go-managed SSH transport;
  see [`../docs/013-howto-ssh.md`](../docs/013-howto-ssh.md).
- [`sandbox/validate/`](sandbox/validate) — project and playbook that
  verify Landlock isolation; see its [README](sandbox/validate/README.md).

## SQLite note

If you point a test configuration at the SQLite alternative
(`tests/strangsible-test.db`) instead of the compose stack's PostgreSQL, the
file is shared by the master process, the worker children and the queue. Both the
store (GORM) and the queue (River) open it with the same pragmas — `busy_timeout`,
`foreign_keys`, `journal_mode(WAL)` and `_txlock=immediate` (see
`model/dialect.go` and `controller/jobqueue/riverqueue.go`); the two pools must
stay in lockstep, because mismatched locking semantics corrupted the file under
the `@every 1m` schedule (`database disk image is malformed (11)`).

The database is still disposable — if you ever hit such an error, reset it as
described in [Verifying the stack](#verifying-the-stack).
