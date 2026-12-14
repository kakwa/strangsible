---
id: howto-ssh
title: 'SSH overview'
---

# SSH overview

Every playbook uses `strangsible_ssh`, the built-in Go SSH transport; no `ssh`,
`sftp` or `rsync` binary is spawned. Connections are lazy and pooled per
playbook scope, so they are reused across tasks and runs.

SSH has two independent parts: proving the host is trustworthy and proving
strangsible is allowed in. Both are configured through `options.ssh` and covered
by three guides:

1. [Host keys](./106-howto-ssh-host-keys.md) — how strangsible decides a host is
   trustworthy: pre-signed host certificates, manual approval in the UI, and
   the acceptance policies.
2. [Static deploy keys](./107-howto-ssh-static-deploy-keys.md) — the keys
   strangsible authenticates with.
3. [Short-lived certificates](./108-howto-ssh-short-lived-certificates.md) —
   short-lived user certificates issued on dial instead of a static key.

## Configuration

`options.ssh` is frozen at worker start; changing it needs a master restart
(database-stored keys are the exception). `options.ssh.enabled` is accepted but
ignored: the transport is always on. Inventory entries may set
`ansible_connection=strangsible_ssh`. The full option set is in the
[SSH options reference](./205-reference-ssh.md).

Options can be set at the project level and overridden per playbook:

```yaml
options:
  ssh:
    user: deploy
    port: 22
    # Host trust and user authentication are covered by the guides above.
```

## Host trust and user authentication

Before connecting, strangsible verifies the host's key. How strictly it does so
depends on how host keys are provisioned — pre-signed certificates or manual
approval of pending keys — and on the acceptance policy for the remaining
cases.

Once the host is trusted, strangsible authenticates with a static key
(`private_key` label or `use_agent`) or a short-lived certificate
(`certificate` label). `.strangsible.yml` references authentication and host-key
mechanisms by the labels declared in `project.yml`, never by file path. A
`password` fallback exists but is discouraged.

## Next steps

Start with [host keys](./106-howto-ssh-host-keys.md), then configure
[static deploy keys](./107-howto-ssh-static-deploy-keys.md) or
[short-lived certificates](./108-howto-ssh-short-lived-certificates.md).
