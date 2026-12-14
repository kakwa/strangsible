---
id: howto-ssh-host-keys
title: 'Set up SSH host keys'
---

# Set up SSH host keys

Host-key trust is the first of three SSH guides. This one focuses on how
strangle decides that a host is trustworthy; see the
[SSH overview](./106-howto-ssh.md) for the transport, shared options, and the
[static deploy key](./107-howto-ssh-static-deploy-keys.md) and
[short-lived certificate](./108-howto-ssh-short-lived-certificates.md) guides.

Before connecting, strangle verifies the host's key. How strictly it does so
depends on how host keys are provisioned — pre-signed certificates or manual
approval of pending keys — and on the acceptance policy for the remaining
cases.

## Pre-signed host keys

With the `ca` policy, strangle trusts any host presenting a certificate signed
by one of the `ca_files` CAs — no per-host approval, scales to a fleet.
Declare the CA public keys in `project.yml` and reference them by label:

```yaml
# project.yml
projects:
  - name: site
    path: /opt/strangle/site
    ssh_host_keys:
      - name: lab
        ca_files:
          - /run/secrets/ssh_host_ca.pub # host CA public key, authorized_keys format
```

```yaml
# strangle.yml — labels only; the material lives in project.yml
options:
  ssh:
    user: deploy
    host_key_policy: ca
    host_key: lab
```

Generate the host CA once, out of band; the private key stays with the hosts,
the public key goes into strangle's `ca_files`:

```sh
# host CA: private key -> hosts, public key -> strangle ca_files
ssh-keygen -t ed25519 -N '' -C strangle-host-ca -f ssh-host-ca
```

New hosts can sign their own host keys on first boot with cloud-init:

```yaml
#cloud-config
# Inject the key material through your own channel (NoCloud seed, cloud-init
# secrets, image baking); never commit it to a repository.

write_files:
  # Host CA private key; the host signs its own host key with it.
  - path: /etc/ssh-ca/host_ca
    owner: root:root
    permissions: '0600'
    content: |
      -----BEGIN OPENSSH PRIVATE KEY-----
      <ssh-host-ca>
      -----END OPENSSH PRIVATE KEY-----

runcmd:
  # Use the host key the distribution generated; create one if the image lacks it.
  - test -f /etc/ssh/ssh_host_ed25519_key || ssh-keygen -q -t ed25519 -N '' -f /etc/ssh/ssh_host_ed25519_key
  # Sign it: certificate identity, principals = the names strangle dials, one year.
  - ssh-keygen -q -s /etc/ssh-ca/host_ca -I "host-$(hostname -s)" -n "$(hostname -s),$(hostname -f)" -V +52w /etc/ssh/ssh_host_ed25519_key.pub
  # sshd drop-in: present the host certificate.
  - |
    cat > /etc/ssh/sshd_config.d/99-strangle.conf <<'EOF'
    HostCertificate /etc/ssh/ssh_host_ed25519_key-cert.pub
    EOF
  - systemctl restart ssh # sshd on RHEL derivatives
```

Notes:

- The host certificate's principals must cover every name strangle dials the
  host by: short name, FQDN, and the IP address when the inventory uses
  addresses. A certificate is only valid for its own principals.
- Re-run the signing step after a host-key rotation or a rebuild from the
  image; the certificate does not travel with the key.
- The drop-in lives in `/etc/ssh/sshd_config.d/`, which both Debian/Ubuntu and
  RHEL include before their defaults, so it wins.

## Manual approval in the UI

With the default `api` policy, unknown keys become pending and block the
connection until approved. Approve or reject them in the UI, or through the
API:

```text
GET   /api/v1/projects/{project}/hostkeys
PATCH /api/v1/projects/{project}/hosts/{host}
```

The PATCH body is JSON Patch; set `status` to `approved` or `rejected`. An
optional `fingerprint` must match the pending key. Changed keys are rejected.

## Acceptance policies

The `host_key_policy` option decides what happens when a host's key is
unknown or changes:

| Policy          | Behavior                                                                                                              |
| --------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `api` (default) | Unknown keys become pending and block the connection; changed keys are rejected.                                          |
| `known_hosts`   | Strict check against the `known_hosts_file` of the referenced `ssh_host_keys` entry (`host_key`).                          |
| `ca`            | Trust host certificates signed by the `ca_files` of the referenced entry (`host_key`).                                    |
| `auto`          | Trust the first key, reject later changes.                                                                                |
| `insecure`      | Accept anything; development only.                                                                                         |

Trust decisions live in the database, per project, and are shared by all its
playbooks. The `known_hosts` and `ca` policies require `host_key`; the other
policies reject it.
