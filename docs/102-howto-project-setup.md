---
id: howto-project-setup
title: 'Set up an Ansible project'
---

# Set up an Ansible project

This guide wires an Ansible project into Strangsible: register it in `project.yml`,
then describe how its playbooks run in a `.strangsible.yml` inside the project.

For the exhaustive key list, see the [project.yml](./203-reference-project-yml.md)
and [.strangsible.yml](./204-reference-strangsible-yml.md) references.

## 1. Register the project

Add the project to `project.yml` (the file passed to `-p`):

```yaml
projects:
  - name: site
    path: ./mysite/
```

- `name` is the identifier used in the API and UI (unique across projects).
- `path` is the project directory; relative paths resolve against `project.yml`.

Each entry points at a directory that must contain a `.strangsible.yml`.

`project.yml` is authoritative: at startup, projects no longer listed are
removed with their hosts, runs, secrets and keys.

## 2. Declare the playbooks

Create `.strangsible.yml` at the root of the Ansible project directory:

```yaml
playbooks:
  - name: hypervisors
    playbook: site.yml
    inventory: inventory/hypervisors.yml
```

Each playbook entry names a job and tells Strangsible which playbook and inventory
to run. Paths like `playbook` and `inventory` resolve relative to the project
directory (or `working_dir`, when set).

## 3. Set a schedule and options (optional)

Playbooks run on a cron schedule. A playbook without its own schedule uses the
server default (`schedule` in `server.yml`).

Jobs that share a schedule would all fire at the same instant.
`schedule_jitter` spreads them across a window: each job gets a stable
offset within it, capped to a quarter of the schedule period so a shift can
never look like missed runs. The default is `5m` (server level); `0s`
disables jittering. Like `schedule`, it follows job → project → server
precedence and is templated.

```yaml
# .strangsible.yml
schedule: '@every 30m' # default for playbooks in this project
schedule_jitter: 5m # spread jobs sharing a schedule across this window

playbooks:
  - name: base
    playbook: site.yml
    inventory: inventory/hosts.yml
    schedule: '0 */6 * * *' # overrides the project default
    schedule_jitter: 0s # fire this job exactly on the schedule
    options:
      user: deploy
      become: true
      check: false
      diff: false
```

Common `options` fields: `user`, `become`, `extra_vars`, `limit`, `tags`,
`skip_tags`, `check`, `diff`. See the
[.strangsible.yml reference](./204-reference-strangsible-yml.md#options) for the
full list.

## 4. Sync a git-backed project (optional)

Instead of a local directory, Strangsible can clone and keep a repository in sync.
Set `git.url` and a tracked ref (`branch` or `ref`); Strangsible clones into `path`
at startup and on every sync:

```yaml
projects:
  - name: site
    path: ./checkouts/site
    git:
      url: https://git.example.com/infra/site.git
      branch: main
      # token: <token>   # optional, for private HTTPS repos
```

### Pull periodically (optional)

By default a git-backed project syncs at startup and through the hook
endpoint. Set `git.sync_interval` to pull the repository on an interval as
well; a changed checkout refreshes the project's playbooks without a restart:

```yaml
projects:
  - name: site
    path: ./checkouts/site
    git:
      url: https://git.example.com/infra/site.git
      branch: main
      sync_interval: 15m
```

Git submodules of the repository can be synchronized as well: set
`git.submodules_sync` and every sync initializes the submodules and updates
them to the revisions recorded in the checkout, recursing into nested
submodules. They authenticate with the same credential as the superproject
(`token` or the project's SSH key). Submodule synchronization is off by
default:

```yaml
projects:
  - name: site
    path: ./checkouts/site
    git:
      url: https://git.example.com/infra/site.git
      branch: main
      submodules_sync: true
```

### Authenticate over SSH

For an SSH repository, set `git.ssh_key` to the name of a key in the project's
`ssh.static_keys` block; the key material is read from the database on every sync. A
name that is not in `ssh.static_keys` is not fatal: it may resolve from the database
(key added via the API or imported), and startup logs a warning instead of
refusing to start. Create the key pair as described in
[Set up SSH static deploy keys](./107-howto-ssh-static-deploy-keys.md):

```yaml
projects:
  - name: site
    path: /opt/strangsible/site
    git: # SSH upstream instead of HTTPS
      url: git@git.example.com:infra/site.git # or ssh://git@git.example.com/infra/site.git
      branch: main
      ssh_key: deploy # name from this project's ssh.static_keys
      host_key_policy: api # default: approve the server key in the UI
      # host_keys: # trusted up front instead of manual approval
      #   - host: git.example.com
      #     public_key: ssh-ed25519 AAAAC3Nza...
    ssh:
      static_keys:
        - name: deploy
          private_key_file: /run/secrets/ssh/id_ed25519
```

The same host keys can be declared once for all git-backed projects in the
root `ssh.known_host_keys` block of `project.yml`; they are merged into every
git-backed project's `git.host_keys` at load time.

### Trust the git server's host key

`git.host_key_policy` selects how the git server's host key is verified:
`api`, `known_hosts`, `ca`, `auto` or `insecure` — the same policies as for
hosts. Without `git.host_keys`, the default `api` policy turns an unknown
git server key into a pending request that blocks the sync until it is
approved in the UI (see [Set up SSH host keys](./106-howto-ssh-host-keys.md)).

To trust the server from the start, declare its host keys under
`git.host_keys`; they are stored as approved records at startu
like `ssh.static_keys`. Well-known ed25519 host keys (fingerprints as of December 2026;
verify against the provider's official documentation before pinning):

| Host           | SHA256 fingerprint                            | Public key                                                                         |
| -------------- | --------------------------------------------- | ---------------------------------------------------------------------------------- |
| `github.com`   | `+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU` | `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl` |
| `gitlab.com`   | `eUXGGm1YGsMAS7vkcx6JOJdOGHPem5gQp4taiCfCLB8` | `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAfuCHKVTjquxvt6CM6tdG4SLp1Btn/nOeHHE5UOzRdf` |
| `codeberg.org` | `mIlxA9k46MmM6qdJOdMnAQpzGxF4WIVVL+fj+wZbw0g` | `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIVIC02vnjFyL+I4RHfvIGNtOgJMe769VTF1VR4EB3ZB` |

```yaml
git:
  url: git@github.com:acme/site.git
  ssh_key: deploy
  host_keys:
    - host: github.com
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
```

The `host` must match the hostname in the repository URL (without port).
Providers rotate host keys rarely but do rotate them; if a key changes, the
sync fails with a "changed" error and the new key waits for approval under
the `api` policy.

### Re-sync on demand

With a `git` block, `POST /api/v1/projects/{project}/hook` re-syncs the
checkout and optionally switches ref; the hook admits the `machine` role, so
a dedicated service account can trigger re-syncs from a CI system:

```sh
curl -X POST localhost:8080/api/v1/projects/site/hook \
  -H "Authorization: Bearer <token>" -d '{"branch": "release-1.4"}'
```

Create the service account with the `machine` role stored on it (then mint an
API token for it):

```sh
strangsible-server user add sync-bot --role machine -s server.yml
```

A bad `.strangsible.yml` in the checkout keeps the previous playbook list and
reports the error; the checkout is not rolled back. The scheduler applies
changes within about 10 seconds.

## 5. Start (or restart) the server

```sh
./bin/strangsible-server serve -s server.yml -p project.yml
```

The registered projects and their playbooks appear in the UI and API. A playbook
runs on its schedule; you can also trigger it on demand from the UI/API.
