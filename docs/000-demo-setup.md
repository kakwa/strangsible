---
id: demo-setup
title: 'Demo setup'
---

# Demo setup

This tutorial walks you through a minimal Strangsible setup: one server, one demo
project and a playbook that pushes a file into `/tmp/`.

By the end, Strangsible will run the playbook on a schedule,
record every run and keep the project in sync for you.

The setup is intentionally as small as possible: a SQLite database (no server
to install), authentication disabled and a local-connection playbook (no SSH
target needed).

Every simplification is flagged; see the how-to guides for the
production-grade versions.

## What you will build

```text
strangsible-demo/
├── server.yml      # the server configuration
├── project.yml     # the project list
└── demo/           # one Ansible project
    ├── inventory.ini
    ├── site.yml    # the playbook: pushes a file into /tmp/
    └── .strangsible.yml
```

## Prerequisites

- A Debian/Ubuntu-like machine (or equivalent packages). `ansible` and
  `python3` are needed at runtime.
- The build dependencies:

```sh
sudo apt install ansible build-essential git golang-go nodejs npm pkg-config python3 python3-dev
```

## 1. Build Strangsible

Clone the repository:

```sh
git clone https://github.com/kakwa/strangsible
cd strangsible
```

Run make rom the repository root:

```sh
make build
```

This compiles `./bin/strangsible-server` (the UI is built and embedded into the
binary).

## 2. Create the demo project

Create a `strangsible-demo/demo` directory inside the repository checkout:

```bash
mkdir -p strangsible-demo/demo/
```

Create a basic Ansible inventory & playbook:

```ini
# strangsible-demo/demo/inventory.ini
localhost ansible_connection=local
```

```yaml
# strangsible-demo/demo/site.yml
- name: Push a file into /tmp
  hosts: localhost
  gather_facts: true
  tasks:
    - name: Write the demo file
      ansible.builtin.copy:
        dest: /tmp/strangsible-demo.txt
        content: "Hello from Strangsible!\nGenerated on {{ ansible_date_time.iso8601 }}\n"
        mode: '0644'
```

Create the `.strangsible.yml` telling how Strangsible should run the playbook:

```yaml
# strangsible-demo/demo/.strangsible.yml
playbooks:
  - name: demo
    playbook: site.yml
    inventory: inventory.ini
    schedule: '@every 1m'
```

`.strangsible.yml` declares how Strangsible runs the project's playbooks:
here one playbook named `demo`, run every minute.

The resource should change every time since it includes the current date.

## 3. Create the server configuration

Generate an encryption key — Strangsible always encrypts sensitive material at
rest and refuses to start without one:

```sh
openssl rand -base64 32
```

Then write the two Strangsible Server configuration files:

```yaml
# strangsible-demo/server.yml
listen_addr: ':8080' # API and UI address
log_level: info

# Fallback schedule for playbooks that declare none.
schedule: '@every 1m'

# SQLite keeps the demo self-contained: no database server to install.
# The queue and the store share this DSN. SQLite is experimental (fine for
# local demos); use PostgreSQL for anything serious — see
# [Set up Base Strangsible Server](./101-howto-server-setup.md).
database:
  dsn: sqlite://strangsible-demo.db

# Required: base64 AES key generated above.
encryption:
  key: <paste-the-openssl-output>

# Since we don't go through ssh, we need to disable the sandbox.
# In production, keep it enabled, and use ssh.
sandbox:
  enabled: false

# Development only: open the API without any login. Every real setup enables
# at least one login backend instead — see
# [Set up LDAP authentication](./106-howto-ldap-auth.md).
auth_disable: true
```

> [!IMPORTANT]
> In production, re-enable sandboxing

```yaml
# strangsible-demo/project.yml
projects:
  - name: demo
    path: ./demo # resolves relative to strangsible-demo/project.yml
```

## 4. Start the server

From inside `strangsible-demo/`:

```sh
./bin/strangsible-server serve -s strangsible-demo/server.yml -p strangsible-demo/project.yml
```

## 5. Watch it run

Open `http://localhost:8080` in your browser. After the first cron tick (up to
a minute), the `demo` playbook shows up in the project's run history: every
run reports _changed_ because the file content includes the current timestamp.

Verify the playbook did its job:

```sh
cat /tmp/strangsible-demo.txt
# Hello from Strangsible!
Generated on 2026-12-11T20:10:31Z
```

## What's next

- [Ansible Documention](https://docs.ansible.com/) — If you are not familiar with Ansible, checkout their `Getting Started` section.
- [Set up Base Strangsible Server](./101-howto-server-setup.md) — toward a more production-ready setup:
  database (move off SQLite to PostgreSQL), auth, workers, retention, TLS, etc.
- [Set up SSH](./107-howto-ssh.md) — configure ssh keys and run playbooks against real hosts.
- [server.yml reference](./202-reference-server-yml.md) — every configuration parameters.
