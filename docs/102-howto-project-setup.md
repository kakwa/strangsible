---
id: howto-project-setup
title: 'Set up an Ansible project'
---

# Set up an Ansible project

This guide presents how to declare an Ansible project in Strangsible:
- register the project in `project.yml`
- describe how its playbooks are run in `.strangsible.yml` (inside the project).

For the exhaustive list of options, see the [project.yml](./203-reference-project-yml.md)
and [.strangsible.yml](./204-reference-strangsible-yml.md) references.

## 1. Register the project

To do a minimal declaration, add the project to `project.yml`:

```yaml
projects:
  - name: website
    path: /var/lib/strangsible/mysite/
```

- `name` is the identifier used in the API and UI (unique across projects).
- `path` is the directory containing the Ansible code

> [!NOTE]
> Relative paths resolve against `project.yml` location.

A more complete, git-backed, setup would be declared as follows:

```yaml
projects:
  - name: homelab
    path: /var/lib/strangsible/homelab
    ssh:
      static_keys:
        - name: homelab
          private_key_file: /etc/strangsible/ssh/homelab.key
    git:
      url: git@github.com:kakwa/homelab.git
      branch: main
      sync_interval: 30m
      ssh_key: homelab
      submodules_sync: true
```

This setup, in addition to name and path, declares an ssh deploy key, and adds a git setup using this key, and declaring a synchronization frequency.

For git backed projects, http `POST /api/v1/projects/{project}/hook` can be used
to trigger synchronization via GitHub/GitLab/other webhooks.

```sh
curl -X POST localhost:8080/api/v1/projects/site/hook \
  -H "Authorization: Bearer <token>" -d '{"branch": "release-1.4"}'
```

The token is an API token created in the Strangsible web UI or via the [HTTP API](./207-reference-api.md) (`POST /api/v1/tokens`).

## 2. Declare the playbooks

Each project directory/git checkout must contain a `.strangsible.yml` at its root.
This file is used to declare the playbooks to run in each project along with their options
(inventory, concurrency, apply strategy, etc).

Create `.strangsible.yml` at the root of the Ansible project directory:

```yaml
playbooks:
  - name: app
    playbook: backend.yml
    inventory: inventory/app_servers.yml
  - name: data
    playbook: postgres.yml
    inventory: inventory/dbs.yml
```

## 3. Set a schedule and options

Playbooks run on a schedule. A playbook without its own schedule uses the
server default (`schedule` in `server.yml`).

`schedule_jitter` can be used to introduce a variable delay, spreading jobs,
and avoiding bursts.

```yaml
# .strangsible.yml
schedule: '@every 30m' # default for playbooks in this project
schedule_jitter: 5m # spread jobs sharing a schedule across this window

playbooks:
  - name: base
    playbook: backend.yml
    inventory: inventory/app_servers.yml
    schedule: '42 * * * *' # overrides the project default
    schedule_jitter: 4m
    options:
      user: deploy
      become: true
      check: false
```

## 4. Ansible options

Strangsible makes available the usual `ansible-playbook` options.

Common `options` fields: `user`, `become`, `extra_vars`, `limit`, `tags`,
`skip_tags`, `check`, `diff`.

See the [.strangsible.yml reference](./204-reference-strangsible-yml.md#options) for the
full list.

## 5. Git server's ssh host key trusting

The ssh host key from the git server needs to be trusted.

The trust policy can be set with `git.host_key_policy` (see [Set up SSH host keys](./108-howto-ssh-host-keys.md#acceptance-policies) and the [project.yml reference](./203-reference-project-yml.md) for details).

It's also possible to pre-declare known ssh host keys in the `project.yml` configuration:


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
