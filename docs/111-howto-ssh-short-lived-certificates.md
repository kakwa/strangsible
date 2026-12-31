---
id: howto-ssh-shortlived-certificates
title: 'Set up SSH short-lived user certificates'
---

# Set up SSH short-lived user certificates

At scale, static SSH user keys can be difficult to manage, and in particular, rotate.

A common way to circumvent this issue is to use ephemeral SSH user keys (short-lived user certificates).

This section will explain how to set up Strangsible to generate an ephemeral
subject keypair in memory for each run.

## Internal CA

The first step is to generate the CA.
The CA key must be unencrypted PEM and readable by Strangsible,
the public key goes to the managed hosts:

```sh
# user CA: private key -> strangsible certificate backend, public key -> hosts
ssh-keygen -t ed25519 -N '' -C strangsible-user-ca -f ssh-user-ca
```

> [!TIP]
> For a ready-to-use helper to bootstrap and sign SSH host and user certificates,
> see [kakwa/ssh-certs-bootstrap](https://github.com/kakwa/ssh-certs-bootstrap).

Then declare this CA in `project.yml`:

```yaml
projects:
  - name: site
    path: /var/lib/strangsible/site
    ssh:
      user_cas:
        - name: lab
          backend: internal
          ttl: 10m
          principals: [kakwa] # login account(s) on the targets
          key_id_prefix: strangsible
          internal:
            ca_key_file: /etc/strangsible/ssh/user_ca
```

And reference it by its `name` in the project `.strangsible.yml` file:

```yaml
options:
  ssh:
    certificate: lab # the ssh.user_cas name
```

> [!TIP]
> It's also possible to declare global CAs which could be shared across
> projects with `ssh.user_cas` at the root of `project.yml`.
> Individual projects can opt-in/opt-out with `ssh.modes.user_cas`.
> See [project.yml reference](./203-reference-project-yml.md).

## Trust the CA on managed hosts

Hosts accept Strangsible's certificates by configuring sshd's `TrustedUserCAKeys`:

```
TrustedUserCAKeys /etc/ssh-ca/user_ca.pub
```

At provisioning, this would be typically bootstrapped by cloud-init:

```yaml
#cloud-config
write_files:
  # User CA public key; sshd accepts user certificates signed with it.
  - path: /etc/ssh-ca/user_ca.pub
    owner: root:root
    permissions: '0644'
    content: |
      ssh-ed25519 AAAAC3Nza... strangsible-user-ca

runcmd:
  # sshd drop-in: trust user certificates signed with the user CA
  - |
    cat > /etc/ssh/sshd_config.d/99-strangsible.conf <<'EOF'
    TrustedUserCAKeys /etc/ssh-ca/user_ca.pub
    EOF
  - systemctl restart ssh # sshd on RHEL derivatives
```
