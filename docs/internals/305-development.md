---
id: int-development
title: 'Development'
slug: /internals/development
---

# Development

Quick reference for building, testing, and running Strangsible locally during development.

## Prerequisites

Install the build and runtime dependencies (Debian/Ubuntu):

```bash
sudo apt install ansible build-essential golang-go nodejs npm pkg-config python3 python3-dev
```

- **Go toolchain**: `swag`, `golangci-lint`, `govulncheck`, and `ginkgo` are pinned as Go tools in `go.mod` and invoked via `go tool` by the `Makefile`.
- **CPython headers**: `Makefile` sets `PKG_CONFIG` to `scripts/pkg-config-cpy` so `go.nhat.io/cpy/v3` builds against whichever `python3-embed` version is installed.
- **Container runtime** (for integration tests and the local dev stack): **Podman** (preferred when its user socket is active) or **Docker**.

## Makefile targets

### Build & Run

| Target        | Description                                                                                                                  |
| ------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| `make build`  | Regenerate OpenAPI (`swag`), build the web UI (`ui/dist`), and compile `./bin/strangsible-server` with version/date ldflags. |
| `make run`    | Build and run `./bin/strangsible-server serve`.                                                                              |
| `make ui`     | Install npm dependencies and build the Vue UI into `ui/dist`.                                                                |
| `make ui-dev` | Start the Vite dev server (`cd ui && npm run dev`) for frontend development.                                                 |

### Testing & Coverage

| Target             | Description                                                                                                                                                                                                       |
| ------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `make test`        | Run all Go unit and integration suites (`ginkgo -r --keep-going`). Automatically starts/stops missing container dependencies via `scripts/run-with-deps.sh` unless `STRANGSIBLE_TEST_*` env vars are already set. |
| `make coverage`    | Run `make test` with merged coverage (`coverage.out`, `coverage.html`), followed by `make ui-coverage`.                                                                                                           |
| `make ui-coverage` | Build an instrumented UI bundle (`ui/dist-coverage`) and run the Cypress E2E suite, writing the NYC report to `ui/coverage`.                                                                                      |

### Linting, Formatting & Codegen

| Target            | Description                                                              |
| ----------------- | ------------------------------------------------------------------------ |
| `make fmt`        | Format Go code (`go fmt ./...`) and UI/Markdown files with Prettier.     |
| `make lint`       | Run `golangci-lint` and Prettier format checks (`format:check`).         |
| `make vet`        | Regenerate OpenAPI and run `go vet ./...`.                               |
| `make vulncheck`  | Scan Go dependencies with `govulncheck ./...` (requires network access). |
| `make tidy`       | Run `go mod tidy`.                                                       |
| `make swag`       | Regenerate the OpenAPI 3.1 spec in `api/docs/` from Go annotations.      |
| `make swag-check` | Verify checked-in `api/docs/` files are up to date with annotations.     |

### Documentation

| Target                 | Description                                                                                  |
| ---------------------- | -------------------------------------------------------------------------------------------- |
| `make docs-api-assets` | Copy generated `openapi.json` and Stoplight Elements assets into `docs/website/static/api/`. |
| `make serve-md-doc`    | Start a live-reloading Docusaurus dev server watching `docs/`.                               |
| `make public-doc`      | Build the static Docusaurus site into `docs/website/build/`.                                 |

### Release

| Target     | Description                                                                                                                         |
| ---------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `make tag` | Read `Version` from `version/version.go`, verify `CHANGELOG.md` and a clean working tree, create an annotated git tag, and push it. |

## Local Dev Stack (Podman / Docker)

The local integration stack is defined in `docker-compose/docker-compose.yml` and managed with:

```bash
make start-deps   # start services and wait for health checks
make stop-deps    # stop and remove containers (named volumes are kept)
```

### Runtime selection

`Makefile` auto-detects the container runtime via `CONTAINER`:

1. `podman` if `podman` is installed and its user socket (`$XDG_RUNTIME_DIR/podman/podman.sock`) is active.
2. `docker` if `docker` is installed and `docker info` succeeds.

Override the detected runtime explicitly if needed:

```bash
make start-deps CONTAINER=docker
make test CONTAINER=podman
```

### Services & Ports

All services bind to unprivileged localhost ports so the stack works under rootless Podman:

| Service                               | Host Port(s)                  | Notes / Credentials                                                                                                                    |
| ------------------------------------- | ----------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| PostgreSQL 16                         | `15432`                       | `postgres://postgres@127.0.0.1:15432/strangsible` (trust auth, no password)                                                            |
| OpenLDAP                              | `1389` (LDAP), `1636` (LDAPS) | Admin `cn=admin,dc=example,dc=com` / `admin`; bind user `uid=strangsible,ou=people,dc=example,dc=com` / `strangsible`                  |
| Keycloak (OIDC)                       | `10443`                       | Admin console `admin` / `admin`; `oauth` realm with users `admin`, `secret-manager`, `user`, `machine`, `viewer` (password = username) |
| SSH target nodes (`node-1`..`node-4`) | `2201`–`2204`                 | User `abc`, password `node-1-password`..`node-4-password`, plus shared key loaded by `tests/stackload`                                 |

### Running against the dev stack

```bash
make start-deps
make build
go run ./tests/stackload

# Auth disabled
./bin/strangsible-server serve -s tests/server.yml -p tests/project.yml

# With Keycloak OIDC enabled
./bin/strangsible-server serve -s tests/server-oauth.yml -p tests/project.yml

# With LDAP enabled
./bin/strangsible-server serve -s tests/server-ldap.yml -p tests/project.yml
```
