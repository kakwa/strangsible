---
id: reference-project-yml
title: 'project.yml'
---

# project.yml

The server-wide list of Ansible projects. Each entry points at a directory
that contains a [.strangsible.yml](./204-reference-strangsible-yml.md) with the
project's playbooks.

## Parameters

| Parameter                         | Default                      | Example                           | Description                                                                                                                                                                                                                                                                             |
| --------------------------------- | ---------------------------- | --------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `projects`                        | —                            | see below                         | (Required) Ordered project list; at least one entry. Legacy `collections:` / `targets:` keys are still accepted, but only one list may be given.                                                                                                                                        |
| `projects[].name`                 | —                            | `site`                            | (Required) Globally unique identifier, used in the API and UI.                                                                                                                                                                                                                          |
| `projects[].path`                 | —                            | `/opt/strangsible/site`           | (Required) Project directory containing `.strangsible.yml`; relative paths resolve against `project.yml`.                                                                                                                                                                               |
| `projects[].vars`                 | `{}`                         | `environment: production`         | Template variables for the project's `.strangsible.yml` (see [templating](./204-reference-strangsible-yml.md#templating)).                                                                                                                                                              |
| `projects[].git.url`              | —                            | `https://git.example.com/i/s.git` | Upstream repository. When set, strangsible clones into `path` and keeps the checkout in sync (in-process go-git; no system `git`).                                                                                                                                                      |
| `projects[].git.ref`              | remote default branch        | `release-1.4`                     | Branch, tag or commit to track; takes precedence over `branch`.                                                                                                                                                                                                                         |
| `projects[].git.branch`           | remote default branch `main` | `main`                            | Shorthand for `ref` when `ref` is unset.                                                                                                                                                                                                                                                |
| `projects[].git.token`            | —                            | `glpat-...`                       | Optional credential embedded in HTTPS clone/fetch URLs.                                                                                                                                                                                                                                 |
| `projects[].git.ssh_key`          | —                            | `deploy`                          | Name of a key in this project's `ssh.static_keys`; authenticates SSH clone/fetch. Key material is read from the database on every sync. A name not in `ssh.static_keys` warns at startup (it may resolve from the database) rather than failing.                                        |
| `projects[].git.host_key_policy`  | `api`                        | `known_hosts`                     | How the git server's host key is verified: `api`, `known_hosts`, `ca`, `auto` or `insecure` — the same policies as for hosts.                                                                                                                                                           |
| `projects[].git.known_hosts_file` | —                            | `./git_known_hosts`               | OpenSSH known-hosts file for the `known_hosts` policy; relative paths resolve against `project.yml`.                                                                                                                                                                                    |
| `projects[].git.ca_files`         | `[]`                         | `[./host_ca.pub]`                 | Host CA public keys (authorized_keys format) for the `ca` policy.                                                                                                                                                                                                                       |
| `projects[].git.host_keys`        | `[]`                         | `[{host, public_key}]`            | Git server host keys trusted up front; stored as approved records at startup.                                                                                                                                                                                                           |
| `projects[].git.sync_interval`    | `0`                          | `15m`                             | Pull the repository on this interval, in addition to the startup sync and the hook endpoint; zero or unset syncs on startup and hooks only.                                                                                                                                             |
| `projects[].git.submodules_sync`  | `false`                      | `true`                            | Initialize and update the checkout's git submodules (recursively) to the recorded revisions on every sync, over the superproject's transport.                                                                                                                                           |
| `projects[].retention.max_age`    | no limit                     | `720h`                            | Delete finished runs older than this; `-1h` (any negative) never cleans.                                                                                                                                                                                                                |
| `projects[].retention.max_count`  | no limit                     | `1000`                            | Keep the newest N finished runs; `-1` never cleans.                                                                                                                                                                                                                                     |
| `projects[].host_cleanup.delay`   | server policy                | `720h`                            | Remove hosts unseen for this long once they leave the inventory; `-1h` (any negative) never cleans.                                                                                                                                                                                     |
| `projects[].ssh.known_host_keys`  | `[]`                         | `[{host, public_key}]`            | Git server host keys trusted up front, merged with root `ssh.known_host_keys` (see [`ssh.modes`](#ssh-modes)).                                                                                                                                                                          |
| `projects[].ssh.static_keys`      | —                            | `[{name, private_key(_file)}]`    | Private keys loaded into the database at startup and offered to workers dialing this project's hosts; `.strangsible.yml` references them by name. Merged with root `ssh.static_keys`.                                                                                                   |
| `projects[].ssh.user_cas`         | —                            | `[{name, backend}]`               | Short-lived user certificate signing mechanisms (user CAs), referenced by name from `.strangsible.yml` (`ssh.certificate`); see the [SSH reference](./205-reference-ssh.md). Merged with root `ssh.user_cas`.                                                                           |
| `projects[].ssh.host_cas`         | —                            | `[{name, known_hosts_file}]`      | Host-key verification material (known-hosts files, host CAs), referenced by name from `.strangsible.yml` (`ssh.host_key`). Merged with root `ssh.host_cas`.                                                                                                                             |
| `projects[].ssh.modes`            | all `merge`                  | `{user_cas: override}`            | Per-list combination with the root shared `ssh:` lists; see [ssh.modes](#ssh-modes).                                                                                                                                                                                                    |
| `projects[].roles`                | `{}`                         | `{ ops: secret-manager }`         | Project-scoped `group: role` mappings applied on top of server.yml's `auth.roles` (see [Roles](./202-reference-server-yml.md#roles)).                                                                                                                                                   |
| `ssh.known_host_keys`             | `[]`                         | `[{host, public_key}]`            | Root-level git server host keys (GitHub, GitLab, Codeberg, Bitbucket, Sourcehut, ...); merged into every git-backed project's `ssh.known_host_keys` (and thus `git.host_keys`) at load time.                                                                                            |
| `ssh.static_keys`                 | `[]`                         | `[{name, private_key(_file)}]`    | Root-level private keys shared by every project (same entries as `projects[].ssh.static_keys`). Merged by default; a project can set `ssh.modes.static_keys: override` to ignore them. A project declaring the same name keeps its own entry.                                           |
| `ssh.user_cas`                    | `[]`                         | `[{name, backend}]`               | Root-level short-lived user CAs shared by every project (same entries as `projects[].ssh.user_cas`). Merged by default; a project can set `ssh.modes.user_cas: override` to ignore them. A project declaring the same name keeps its own entry.                                         |
| `ssh.host_cas`                    | `[]`                         | `[{name, ca_files}]`              | Root-level host-key verification sources (host CAs / known_hosts files) shared by every project (same entries as `projects[].ssh.host_cas`). Merged by default; a project can set `ssh.modes.host_cas: override` to ignore them. A project declaring the same name keeps its own entry. |

## ssh.modes

The root `ssh:` block defines shared entries merged into every project by
default. A project's `ssh.modes` map controls how each of its lists combines
with the shared one:

| Mode       | Behaviour                                                                                          |
| ---------- | -------------------------------------------------------------------------------------------------- |
| `merge`    | (Default) Shared root entries plus the project's own; on a name conflict the project's entry wins. |
| `override` | Only the project's entries for that list are used; the shared root entries are ignored entirely.   |

The four lists: `known_host_keys`, `static_keys`, `user_cas`, `host_cas`.
Any other value fails the load.

## Example

```yaml
# Shared SSH material (same `ssh:` shape as a project's, minus `modes`).
# Merged into every project by default; a project opts out per list with
# `ssh.modes.<list>: override` (lists: known_host_keys, static_keys,
# user_cas, host_cas).
ssh:
  # Well-known git server host keys (ed25519). Verify fingerprints against the
  # provider's docs before pinning (as of December 2026).
  known_host_keys:
    - host: github.com
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
    - host: gitlab.com
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAfuCHKVTjquxvt6CM6tdG4SLp1Btn/nOeHHE5UOzRdf
    - host: codeberg.org
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIVIC02vnjFyL+I4RHfvIGNtOgJMe769VTF1VR4EB3ZB
    - host: bitbucket.org
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIazEu89wgQZ4bqs3d63QSMzYVa0MuJ2e2gKTKqu+UUO
    - host: git.sr.ht
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMZvRd4EtM7R+IHVMWmDkVU3VLQTSwQDSAvW0t2Tkj60
  # Short-lived user CAs shared by every project (a project keeps its own entry
  # on name conflict; set ssh.modes.user_cas: override to ignore these).
  user_cas:
    - name: lab
      backend: internal # internal | vault
      ttl: 10m
      principals: [deploy]
      internal:
        ca_key_file: /run/secrets/ssh/user_ca
  # Host CAs / known_hosts shared by every project (referenced by ssh.host_key).
  host_cas:
    - name: fleet
      ca_files:
        - /run/secrets/ssh/host_ca.pub

projects:
  - name: site # globally unique
    path: /opt/strangsible/site # contains .strangsible.yml
    vars: # template variables for .strangsible.yml
      environment: production
    git: # optional upstream
      url: https://git.example.com/infra/site.git
      branch: main # branch, tag or commit
      token: '...' # optional HTTPS credential
      ssh_key: deploy # name of an ssh.static_keys entry (SSH clone/fetch)
      host_key_policy: api # api | known_hosts | ca | auto | insecure
      # known_hosts_file: /etc/strangsible/git_known_hosts # known_hosts policy
      # ca_files: # ca policy (host CA public keys, authorized_keys format)
      #   - /run/secrets/ssh_host_ca.pub
      sync_interval: 15m # optional: also pull on this interval
      submodules_sync: true # optional: init/update submodules on every sync
    retention: { max_age: 720h, max_count: 1000 }
    host_cleanup: { delay: 720h }
    roles: # project-scoped group-to-role mapping
      ops: secret-manager
    ssh: # project SSH material; modes control merging with the root ssh block
      modes:
        # user_cas: override # use only this project's user CAs
      static_keys:
        - name: deploy
          private_key_file: /run/secrets/ssh/id_ed25519
          # passphrase: '...' # optional key passphrase
      user_cas:
        - name: lab
          backend: internal # internal | vault
          ttl: 15m
          principals: [deploy]
          # key_id_prefix: strangsible
          internal:
            ca_key_file: /run/secrets/ssh/user_ca
          # vault: # alternative backend: sign with Vault's SSH secrets engine
          #   addr: https://vault.example.com:8200
          #   role: deployer
          #   role_id_file: /run/secrets/vault/role_id
          #   secret_id_file: /run/secrets/vault/secret_id
      host_cas:
        - name: gh
          known_hosts_file: /etc/strangsible/known_hosts
          # ca_files: # ca policy (host CA public keys, authorized_keys format)
          #   - /run/secrets/ssh_host_ca.pub
```
