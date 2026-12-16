---
id: howto-ssh-shortlived-certificates
title: 'Set up SSH short-lived certificates'
---

# Set up SSH short-lived certificates

Short-lived user certificates instead of a static key, the third of three SSH
guides. See the [SSH overview](./106-howto-ssh.md) for the transport and shared
options; the others cover [host keys](./106-howto-ssh-host-keys.md) and
[static deploy keys](./107-howto-ssh-static-deploy-keys.md).

A `ssh.user_cas` entry in `project.yml`, referenced by name through
`options.ssh.certificate`, issues a short-lived user certificates signed by
that CA:

- No static `ssh.private_key` / subject key is configured. Strangsible generates
  an ephemeral subject keypair in memory for each certificate refresh; the
  private key never leaves the process, and only the public key is signed (and
  sent to Vault when using the Vault backend).
- `use_agent` is rejected in certificate mode (there is no static key to pair
  with an agent).
- `ttl` defaults to `10m` and must be between `1m` and `24h`.
- Certificates are issued on first dial and reissued before expiry. Pooled
  connections close at the refresh deadline, never during a task.
- The endpoint user is always a principal.

## Internal CA

With your own CA key, declare the mechanism in `project.yml`:

```yaml
projects:
  - name: site
    path: /opt/strangsible/site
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

and reference it by label from `.strangsible.yml`:

```yaml
options:
  ssh:
    certificate: lab # the ssh.user_cas name
```

When several projects share the same CA, declare it once at the inventory
root: `ssh.user_cas` in `project.yml` is merged into every project's
`ssh.user_cas`, so no project repeats the block (a project can opt out with
`ssh.modes.user_cas: override`; see the
[project.yml reference](./203-reference-project-yml.md)).

The CA key must be unencrypted PEM and readable by the worker; keep it outside
the project. Generate the user CA once, out of band; the private key stays
with strangsible, the public key goes to the hosts:

```sh
# user CA: private key -> strangsible certificate backend, public key -> hosts
ssh-keygen -t ed25519 -N '' -C strangsible-user-ca -f ssh-user-ca
```

## Vault

Or have Vault/OpenBao sign for you:

```yaml
projects:
  - name: site
    path: /opt/strangsible/site
    ssh:
      user_cas:
        - name: lab
          backend: vault
          ttl: 15m
          vault:
            addr: https://vault.example.com
            namespace: team-a # optional
            mount: ssh # default ssh
            role: strangsible
            auth_mount: approle # default approle
            role_id_file: /run/secrets/vault_role_id
            secret_id_file: /run/secrets/vault_secret_id
            ca_cert_file: /etc/ssl/vault-ca.pem
```

Inline `role_id`/`secret_id` work, but files are preferable. Strangsible
generates an ephemeral subject key for each certificate and sends only its
public key to Vault; the AppRole token is cached until shortly before expiry.
The server-level `vault` block for secrets is separate; see
[Vault secrets](./110-howto-vault-secrets.md).

## cloud-init: trust the user CA

Hosts accept strangsible's certificates through `TrustedUserCAKeys`:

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

`TrustedUserCAKeys` needs OpenSSH 7.6 or newer.
