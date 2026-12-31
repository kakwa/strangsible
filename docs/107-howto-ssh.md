---
id: howto-ssh
title: 'SSH set up'
---

# SSH set up

SSH configuration in Strangsible has two independent parts, which we refer to as:

- **SSH host keys**: identify the managed host so Strangsible can verify it is trustworthy.
- **SSH user keys**: authenticate Strangsible to the managed host.

Both are configured through `options.ssh` and covered by the following pages:

- [Static SSH host keys](./109-howto-ssh-host-keys.md): manual approval, `known_hosts`, TOFU (`auto`, trust on first use), and `insecure` modes.
- [SSH host certificates](./108-howto-ssh-host-certificates.md): pre-signed SSH host keys using a host CA.
- [Static SSH user keys](./110-howto-ssh-static-deploy-keys.md): static SSH user keys for Strangsible authentication on managed nodes.
- [SSH short-lived user certificates](./111-howto-ssh-short-lived-certificates.md): ephemeral SSH user keys (certificates) instead of static keys for Strangsible authentication.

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

Start with [host keys](./109-howto-ssh-host-keys.md), then configure
[static SSH user keys](./110-howto-ssh-static-deploy-keys.md) or
[SSH short-lived user certificates](./111-howto-ssh-short-lived-certificates.md).
