---
id: howto-ssh
title: 'SSH overview'
---

# SSH overview

Every playbook uses `strangsible_ssh`, the built-in Strangsible Go SSH transport.
No `ssh`, `sftp` or `rsync` binary is spawned. Connections are lazy and pooled per
playbook scope, so they are reused across tasks and runs.

SSH configuration has two independent parts: proving the host is trustworthy (SSH host keys)
and proving Strangsible is allowed in (SSH user keys). Both are configured through `options.ssh`
and covered by the following pages:

1. [Host keys](./108-howto-ssh-host-keys.md): how Strangsible decides a host is
   trustworthy—setting up acceptance policies (signed certificates, TOFU, insecure, etc.).
2. [Static deploy keys](./109-howto-ssh-static-deploy-keys.md): how to set up static keys for
   Strangsible authentication on managed nodes.
3. [Short-lived certificates](./110-howto-ssh-short-lived-certificates.md): using
   short-lived user certificates instead of a static key for Strangsible authentication.

## Configuration

The full option set is in the [SSH options reference](./205-reference-ssh.md).

Options can be set at the project level and overridden per playbook:

```yaml
options:
  ssh:
    user: deploy
    port: 22
    # Host trust and user authentication are covered by the guides above.
```

## Next steps

Start with [host keys](./108-howto-ssh-host-keys.md), then configure
[static deploy keys](./109-howto-ssh-static-deploy-keys.md) or
[short-lived certificates](./110-howto-ssh-short-lived-certificates.md).
