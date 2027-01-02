# Strangsible

[![CI](https://github.com/kakwa/strangsible/actions/workflows/ci.yml/badge.svg)](https://github.com/kakwa/strangsible/actions/workflows/ci.yml)
[![codecov](https://codecov.io/gh/kakwa/strangsible/branch/main/graph/badge.svg)](https://codecov.io/gh/kakwa/strangsible)
<img src="ui/public/favicon.svg" alt="Strangsible logo" width="160" align="right" />

Strangsible is an Ansible control server that keeps your infrastructure in sync with your playbooks.

It provides a sandboxed environment to execute playbooks on a regular schedule, reporting errors and resource changes.

It also comes with other features like `Ansible Facts` recording, `Secret Management`, `Git/Webhook` integration or on-demand triggers.

Full documentation is available on [kakwa.github.io/strangsible](https://kakwa.github.io/strangsible/).

A live demo is available at [strangsible-demo.kakwalab.ovh](https://strangsible-demo.kakwalab.ovh) (login: `demo`, password: `demo`).

## Screenshots

<p align="center">
  <a href="docs/website/static/img/screenshots/00-login.png"><img src="docs/website/static/img/screenshots/00-login.png" alt="Login" width="25%" /></a>
  <a href="docs/website/static/img/screenshots/01-dashboard.png"><img src="docs/website/static/img/screenshots/01-dashboard.png" alt="Dashboard" width="25%" /></a>
  <a href="docs/website/static/img/screenshots/02-playbooks.png"><img src="docs/website/static/img/screenshots/02-playbooks.png" alt="Playbooks" width="25%" /></a>
</p>
<p align="center">
  <a href="docs/website/static/img/screenshots/04-hosts.png"><img src="docs/website/static/img/screenshots/04-hosts.png" alt="Hosts" width="25%" /></a>
  <a href="docs/website/static/img/screenshots/05-host-detail.png"><img src="docs/website/static/img/screenshots/05-host-detail.png" alt="Host detail" width="25%" /></a>
  <a href="docs/website/static/img/screenshots/06-run-detail.png"><img src="docs/website/static/img/screenshots/06-run-detail.png" alt="Run detail" width="25%" /></a>
</p>

## Build

Install build dependencies

```bash
# Debian/Ubuntu
# note: (ansible and python3 are needed at runtime).
sudo apt install ansible build-essential golang-go nodejs npm pkg-config python3 python3-dev
```

Compile `./bin/strangsible-server`:

```bash
make build
```

## Run Strangsible

1. **Configure the server and projects.**

```bash
# Tweak to your liking the listen address, database DSN, auth, encryption key, ...
vim config/server.yml

# Create a local user (if you keep auth enabled)
./bin/strangsible-server user add admin --role admin -s config/server.yml

# Add your Ansible projects dir/git Strangsible should manage
vim config/project.yml
```

2. **Add a `.strangsible.yml` conf to your Ansible project.**
   Each project referenced by `project.yml` needs a `.strangsible.yml`.
   This file declares how Strangsible should run the project's playbooks (inventory, options, schedule, etc).

For example:

```yaml
# .strangsible.yml (at the root of your Ansible project)
playbooks:
  - name: base
    playbook: ./site.yml
    inventory: ./inventory.yml
    schedule: '@every 30m'
    options:
      user: deploy
      become: true
```

3. **Start the server.**

```bash
./bin/strangsible-server serve -s config/server.yml -p config/project.yml
```

4. **Open Strangsible in your browser.** <http://localhost:8080>.

## Running Strangsible with Podman Test Stack

For a more prod-like setup, you can use the podman stack used for testing

### 1. Start the dependencies

```bash
apt install podman
make start-deps

# Use `make stop-deps` to tear the stack down.
```

### 2. Build, load test data, and run

```bash
# Build
make build

# Load the test dataset into the local test DB (projects, shared SSH key, demo secret)
go run ./tests/stackload

# Run against the Podman test stack configuration (auth disabled)
./bin/strangsible-server serve -s tests/server.yml -p tests/project.yml

# Or with Keycloak (OAuth2/OIDC) login pre-enabled
# (keycloak URL: http://127.0.0.1:10443 admin/admin)
./bin/strangsible-server serve -s tests/server-oauth.yml -p tests/project.yml
```

Then sign in at <http://localhost:8080>.

OIDC/Keycloak users:

| Username         | Password         | Strangsible role |
| ---------------- | ---------------- | ---------------- |
| `admin`          | `admin`          | `admin`          |
| `secret-manager` | `secret-manager` | `secret-manager` |
| `user`           | `user`           | `user`           |
| `machine`        | `machine`        | `machine`        |
| `viewer`         | `viewer`         | `viewer`         |
