---
id: howto-ssh-host-certificates
title: 'Set up SSH host certificates'
---

# Set up SSH host certificates

Pre-signed SSH host certificates let Strangsible trust any host presenting a
certificate signed by a configured host CA—no per-host approval is needed, so
this scales cleanly to a fleet.

See the [SSH overview](./107-howto-ssh.md) for shared options, and
[static SSH host keys](./109-howto-ssh-host-keys.md) for manual approval,
TOFU (`auto`, trust on first use), `known_hosts`, and `insecure` modes.

## Configure the host CA

Declare the host CA public keys in `project.yml` and reference them by label in
`.strangsible.yml`:

```yaml
# project.yml
projects:
  - name: site
    path: /var/lib/strangsible/site
    ssh:
      host_cas:
        - name: lab
          ca_files:
            - /run/secrets/ssh_host_ca.pub # host CA public key, authorized_keys format
```

```yaml
# .strangsible.yml — labels only; the material lives in project.yml
options:
  ssh:
    user: deploy
    host_key_policy: ca
    host_key: lab
```

Generate the host CA once, out of band; the private key stays with the hosts,
and the public key goes into Strangsible's `ca_files`:

```sh
# host CA: private key -> hosts, public key -> Strangsible ca_files
ssh-keygen -t ed25519 -N '' -C strangsible-host-ca -f ssh-host-ca
```

> [!TIP]
> For a ready-to-use helper to bootstrap and sign SSH host and user certificates,
> see [kakwa/ssh-certs-bootstrap](https://github.com/kakwa/ssh-certs-bootstrap).

## Sign host keys with cloud-init

New hosts can sign their own SSH host keys on first boot with cloud-init:

```yaml
#cloud-config
# Inject the key material through your own channel (NoCloud seed, cloud-init
# secrets, image baking); never commit it to a repository.

write_files:
  # Host CA private key; the host signs its own SSH host key with it.
  - path: /etc/ssh-ca/host_ca
    owner: root:root
    permissions: '0600'
    content: |
      -----BEGIN OPENSSH PRIVATE KEY-----
      <ssh-host-ca>
      -----END OPENSSH PRIVATE KEY-----

runcmd:
  # Use the SSH host key the distribution generated; create one if the image lacks it.
  - test -f /etc/ssh/ssh_host_ed25519_key || ssh-keygen -q -t ed25519 -N '' -f /etc/ssh/ssh_host_ed25519_key
  # Sign it: certificate identity, principals = the names Strangsible dials, one year.
  - ssh-keygen -q -s /etc/ssh-ca/host_ca -I "host-$(hostname -s)" -n "$(hostname -s),$(hostname -f)" -V +52w /etc/ssh/ssh_host_ed25519_key.pub
  # sshd drop-in: present the host certificate.
  - |
    cat > /etc/ssh/sshd_config.d/99-strangsible.conf <<'EOF'
    HostCertificate /etc/ssh/ssh_host_ed25519_key-cert.pub
    EOF
  - systemctl restart ssh # sshd on RHEL derivatives
```

Notes:

- The host certificate's principals must cover every name Strangsible dials the
  host by: short name, FQDN, and the IP address when the inventory uses
  addresses. A certificate is only valid for its own principals.
- Re-run the signing step after an SSH host key rotation or a rebuild from the
  image; the certificate does not travel with the key.
- The drop-in lives in `/etc/ssh/sshd_config.d/`, which both Debian/Ubuntu and
  RHEL include before their defaults, so it wins.
