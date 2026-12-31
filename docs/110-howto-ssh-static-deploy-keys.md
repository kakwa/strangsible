---
id: howto-ssh-static-deploy-keys
title: 'Set up static SSH user keys'
---

# Set up static SSH user keys

Static SSH user keys that Strangsible authenticates with on managed nodes. See
the [SSH overview](./107-howto-ssh.md) for shared options,
[SSH host certificates](./108-howto-ssh-host-certificates.md) /
[static SSH host keys](./109-howto-ssh-host-keys.md) for host trust, and
[short-lived certificates](./111-howto-ssh-short-lived-certificates.md) for
ephemeral SSH user keys.

A playbook combines static options (the `private_key` label, `use_agent`,
`password`) and private keys stored for the project in the database. Static
and agent keys are offered as public-key methods; `password` is a fallback.

## Declare keys in project.yml

Declare the project's keys in `project.yml` — they are loaded into the database
at startup and offered to workers dialing the project's hosts:

```yaml
projects:
  - name: site
    path: /var/lib/strangsible/site
    ssh:
      static_keys:
        - name: deploy
          private_key_file: /run/secrets/ssh/id_ed25519
          passphrase: '' # optional
        - name: backup
          private_key: |
            -----BEGIN OPENSSH PRIVATE KEY-----
            ...
            -----END OPENSSH PRIVATE KEY-----
```

Each entry needs a unique `name` and exactly one of `private_key` or
`private_key_file`. Relative paths resolve against `project.yml`.
`project.yml` overwrites declared keys at startup; keys added through the API
or UI are left alone.

## Manage keys at runtime

Keys can also be managed at runtime, per project:

```text
GET    /api/v1/projects/{project}/ssh-keys
POST   /api/v1/projects/{project}/ssh-keys
DELETE /api/v1/projects/{project}/ssh-keys/{name}
```

## Use the keys in a playbook

Then point the playbook at what to use, by label — `.strangsible.yml` never names
a file path:

```yaml
options:
  ssh:
    user: deploy
    port: 22
    private_key: deploy # the ssh.static_keys name from project.yml
    # or: use_agent: true — keys from SSH_AUTH_SOCK
```

## cloud-init: the deploy key

The same first-boot run can place the deploy public key in the user's
`authorized_keys`:

```yaml
#cloud-config
users:
  # Deploy user; ssh_authorized_keys writes /home/deploy/.ssh/authorized_keys.
  - name: deploy
    gecos: Strangsible deploy
    groups: [sudo] # wheel on RHEL derivatives
    shell: /bin/bash
    sudo: ['ALL=(ALL) NOPASSWD:ALL']
    ssh_authorized_keys:
      - ssh-ed25519 AAAAC3Nza... strangsible-deploy
```

The deploy key is the first-access and non-certificate fallback; remove it if
static public-key login should be impossible.
