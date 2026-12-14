---
id: reference-project-yml
title: 'project.yml'
---

# project.yml

The server-wide list of Ansible projects. Each entry points at a directory
that contains a [.strangsible.yml](./204-reference-strangsible-yml.md) with the
project's playbooks.

## Parameters

| Parameter                         | Default                      | Example                           | Description                                                                                                                                                                                                                        |
| --------------------------------- | ---------------------------- | --------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `projects`                        | —                            | see below                         | (Required) Ordered project list; at least one entry. Legacy `collections:` / `targets:` keys are still accepted, but only one list may be given.                                                                                   |
| `projects[].name`                 | —                            | `site`                            | (Required) Globally unique identifier, used in the API and UI.                                                                                                                                                                     |
| `projects[].path`                 | —                            | `/opt/strangsible/site`           | (Required) Project directory containing `.strangsible.yml`; relative paths resolve against `project.yml`.                                                                                                                          |
| `projects[].vars`                 | `{}`                         | `environment: production`         | Template variables for the project's `.strangsible.yml` (see [templating](./204-reference-strangsible-yml.md#templating)).                                                                                                         |
| `projects[].git.url`              | —                            | `https://git.example.com/i/s.git` | Upstream repository. When set, strangsible clones into `path` and keeps the checkout in sync (in-process go-git; no system `git`).                                                                                                 |
| `projects[].git.ref`              | remote default branch        | `release-1.4`                     | Branch, tag or commit to track; takes precedence over `branch`.                                                                                                                                                                    |
| `projects[].git.branch`           | remote default branch `main` | `main`                            | Shorthand for `ref` when `ref` is unset.                                                                                                                                                                                           |
| `projects[].git.token`            | —                            | `glpat-...`                       | Optional credential embedded in HTTPS clone/fetch URLs.                                                                                                                                                                            |
| `projects[].git.ssh_key`          | —                            | `deploy`                          | Name of a key in this project's `ssh_keys`; authenticates SSH clone/fetch. Key material is read from the database on every sync. A name not in `ssh_keys` warns at startup (it may resolve from the database) rather than failing. |
| `projects[].git.host_key_policy`  | `api`                        | `known_hosts`                     | How the git server's host key is verified: `api`, `known_hosts`, `ca`, `auto` or `insecure` — the same policies as for hosts.                                                                                                      |
| `projects[].git.known_hosts_file` | —                            | `./git_known_hosts`               | OpenSSH known-hosts file for the `known_hosts` policy; relative paths resolve against `project.yml`.                                                                                                                               |
| `projects[].git.ca_files`         | `[]`                         | `[./host_ca.pub]`                 | Host CA public keys (authorized_keys format) for the `ca` policy.                                                                                                                                                                  |
| `projects[].git.host_keys`        | `[]`                         | `[{host, public_key}]`            | Git server host keys trusted up front; stored as approved records at startup.                                                                                                                                                      |
| `projects[].git.sync_interval`    | `0`                          | `15m`                             | Pull the repository on this interval, in addition to the startup sync and the hook endpoint; zero or unset syncs on startup and hooks only.                                                                                        |
| `projects[].git.submodules_sync`  | `false`                      | `true`                            | Initialize and update the checkout's git submodules (recursively) to the recorded revisions on every sync, over the superproject's transport.                                                                                      |
| `projects[].retention.max_age`    | no limit                     | `720h`                            | Delete finished runs older than this; `-1h` (any negative) never cleans.                                                                                                                                                           |
| `projects[].retention.max_count`  | no limit                     | `1000`                            | Keep the newest N finished runs; `-1` never cleans.                                                                                                                                                                                |
| `projects[].host_cleanup.delay`   | server policy                | `720h`                            | Remove hosts unseen for this long once they leave the inventory; `-1h` (any negative) never cleans.                                                                                                                                |
| `projects[].ssh_keys`             | —                            | `[{name, private_key(_file)}]`    | Private keys loaded into the database at startup and offered to workers dialing this project's hosts; `.strangsible.yml` references them by name.                                                                                  |
| `projects[].ssh_certificates`     | —                            | `[{name, backend}]`               | Short-lived user certificate signing mechanisms, referenced by name from `.strangsible.yml` (`ssh.certificate`); see the [SSH reference](./205-reference-ssh.md).                                                                  |
| `projects[].ssh_host_keys`        | —                            | `[{name, known_hosts_file}]`      | Host-key verification material (known-hosts files, host CA public keys), referenced by name from `.strangsible.yml` (`ssh.host_key`).                                                                                              |
| `projects[].roles`                | `{}`                         | `{ ops: secret-manager }`         | Project-scoped `group: role` mappings applied on top of server.yml's `auth.roles` (see [Roles](./202-reference-server-yml.md#roles)).                                                                                              |

A project's `roles` block maps directory group names to the role they grant in
this project, on top of the server-wide mapping. It only ever **raises** the
identity's global role for this project — a project mapping never downgrades
it. Identities without directory groups (local accounts, API tokens) keep
their global role everywhere.

A project `retention` / `host_cleanup` block replaces the server policy
verbatim: unset limits mean no limit (the server defaults are **not**
inherited), and the maintenance interval is process-wide.

`ssh_keys[]` entries need a unique `name` and exactly one of `private_key`
(inline PEM) or `private_key_file` (relative paths resolve against
`project.yml`), plus an optional `passphrase`. See the
[Set up SSH static deploy keys](./107-howto-ssh-static-deploy-keys.md).

`ssh_certificates[]` and `ssh_host_keys[]` entries also need a unique `name`.
All paths in these blocks resolve against `project.yml` and must exist when
the config loads; a certificate subject key referenced from `.strangsible.yml`
must be file-backed (a `private_key_file` declaration). The certificate and
host-key blocks are validated at load time (backend, TTL bounds, Vault role
and credentials); see the [SSH reference](./205-reference-ssh.md).

Vars keys follow `[A-Za-z0-9._-]`; `Name` and `Branch` are reserved.

For SSH git sync, trusted git server host keys and re-sync
hooks, see [Set up an Ansible project](./102-howto-project-setup.md).

## Example

```yaml
projects:
  - name: site # globally unique
    path: /opt/strangsible/site # contains .strangsible.yml
    vars: # template variables for .strangsible.yml
      environment: production
    git: # optional upstream
      url: https://git.example.com/infra/site.git
      branch: main # branch, tag or commit
      token: '...' # optional HTTPS credential
      sync_interval: 15m # optional: also pull on this interval
      submodules_sync: true # optional: init/update submodules on every sync
    retention: { max_age: 720h, max_count: 1000 }
    host_cleanup: { delay: 720h }
    roles: # project-scoped group-to-role mapping
      ops: secret-manager
    ssh_keys:
      - name: deploy
        private_key_file: /run/secrets/ssh/id_ed25519
    ssh_certificates:
      - name: lab
        backend: internal
        ttl: 15m
        principals: [deploy]
        internal:
          ca_key_file: /run/secrets/ssh/user_ca
    ssh_host_keys:
      - name: gh
        known_hosts_file: /etc/strangsible/known_hosts
```
