---
id: base-prod-setup
title: 'Toward a production setup'
---

# Toward a production setup

This page will walk you through a more real-world basic setup:

- install Strangsible from packages
- PostgreSQL setup
- GitHub integration
- multi-project configuration
- short-lived SSH deploy certificates
- signed host keys

This page should not be treated as a setup to reproduce:
these Ansible playbooks are specific to the author's home infrastructure.

But this page could serve as inspiration for documenting your own deployment.

> [!NOTE]
> Run the commands as `root` unless stated otherwise.

## 1. Set up the kakwalab repository

Register the repository signing key and apt source, then refresh the package
index.

```sh
# Get your OS version
. /etc/os-release

# Add the GPG key
mkdir -p /etc/apt/keyrings
wget -qO - https://kakwa.github.io/kakwalab-pkg/GPG-KEY.pub | \
  tee /etc/apt/keyrings/kakwalab-pkg.gpg > /dev/null

# Add the repository (deb822 format)
cat << EOF | tee /etc/apt/sources.list.d/kakwalab-pkg.sources
Types: deb
URIs: https://kakwa.github.io/kakwalab-pkg/deb.${VERSION_CODENAME}.$(dpkg --print-architecture)/
Suites: ${VERSION_CODENAME}
Components: main
Architectures: $(dpkg --print-architecture)
Signed-By: /etc/apt/keyrings/kakwalab-pkg.gpg
EOF

# update
apt update
```

## 2. Install the Strangsible package

```sh
apt install strangsible-server
```

## 3. Install and create the PostgreSQL database

Strangsible stores runs, users, tokens, secrets, and the job queue in PostgreSQL.
Install the server, then create a dedicated role and database.

```sh
apt install postgresql
```

Connect to PostgreSQL as its administrator:

```sh
su - postgres
```

```sql
-- replace AAAAAAAAAAAAAAAAAA with an actual password
CREATE ROLE strangsible LOGIN PASSWORD 'AAAAAAAAAAAAAAAAAA';
CREATE DATABASE strangsible OWNER strangsible;
```

## 4. Create the server configuration

Generate the encryption key first.

Strangsible uses it to encrypt secrets and SSH private keys at rest and refuses
to start without it:

```sh
openssl rand -base64 32
```

> [!NOTE]
> Replace the `AAAAAAAA...` key and `BBBBBBBB...` password with your own secrets.

Edit `/etc/strangsible/server.yml` to match the following config:

```yaml
# Listen
# could be restricted to `[::1]:8080`/`127.0.0.1:8080`
# especially if fronted by nginx
listen_addr: ':8080'

# General logs
log_level: info

# Job server logging
river_logs:
  level: warn

# SQL query logging
database_logs:
  level: warn

# Default schedule (increase to something like 30m in production)
schedule: '@every 1m'

# DB connection string
database:
  dsn: postgres://strangsible:BBBBBBBBBBBB@127.0.0.1:5432/strangsible

# At-rest encryption key
encryption:
  key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA

# Number of workers per project
workers: 2

# Working directory
workdir: /var/lib/strangsible/workdir

# Enable local authentication
auth:
  local:
    enabled: true
#   roles:
#     default: admin # No RBAC
# Basic LDAP auth
#   ldap:
#     enabled: true
#     url: ldap://ldap.example.com
#     base_dn: ou=people,dc=example,dc=com
# Basic OAuth2 auth
#   oauth2:
#     enabled: true
#     client_id: ...
#     client_secret: ...
#     auth_url: https://keycloak.example.com/realms/strangsible/protocol/openid-connect/auth
#     token_url: https://keycloak.example.com/realms/strangsible/protocol/openid-connect/token
#     user_info_url: https://keycloak.example.com/realms/strangsible/protocol/openid-connect/userinfo

# Enable sandboxing
sandbox:
  enabled: true
# Extra read paths
# read_allow:
#   - /opt/enterprise/stuff
# Extra write paths.
# write_allow:
#   - /tmp/strangsible
# Extra executables (and their interpreters).
# exec_allow:
#   - /usr/bin/true
```

## 5. Create the project list

Write `/etc/strangsible/project.yml` with the Ansible projects.

Each cloned repository must contain its own `.strangsible.yml` declaring the
playbooks to run (see [step 8](#8-set-up-the-project-strangsibleyml-files) and
[Set up an Ansible project](./102-howto-project-setup.md)).

```yaml
ssh:
  # Well-known git server host keys trusted up front (ed25519) (as of December 2026)
  known_host_keys:
    - host: github.com
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
    - host: gitlab.com
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAfuCHKVTjquxvt6CM6tdG4SLp1Btn/nOeHHE5UOzRdf
    - host: codeberg.org
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIVIC02vnjFyL+I4RHfvIGNtOgJMe769VTF1VR4EB3ZB
    - host: bitbucket.org
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIazEu89wgQZ4bqs3d63QSMzYVa0MuJ2e2gKTKqu+UUO
    - host: git.sr.ht
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMZvRd4EtM7R+IHVMWmDkVU3VLQTSwQDSAvW0t2Tkj60
  # Shared user CA used for short-lived SSH certificates (referenced by label
  # from .strangsible.yml as ssh.certificate). Merged into every project by
  # default; set `ssh.modes.user_cas: override` on a project to use only its own.
  user_cas:
    - name: main_ca
      backend: internal
      ttl: 10m
      principals: [kakwa]
      key_id_prefix: strangsible
      internal:
        ca_key_file: /etc/strangsible/ssh/user_ca
  # Shared host CA for host-key verification (referenced by label from
  # .strangsible.yml as ssh.host_key with host_key_policy: ca). Merged into every
  # project by default; set `ssh.modes.host_cas: override` on a project to use
  # only its own. (Don't share CAs across teams you don't trust equally.)
  host_cas:
    - name: main_ca
      ca_files:
        - /etc/strangsible/ssh/host_ca.pub

projects:
  - name: homelab
    path: /var/lib/strangsible/homelab
    ssh:
      static_keys:
        - name: homelab
          private_key_file: /etc/strangsible/ssh/homelab.key
    git:
      url: git@github.com:kakwa/home.tf.git
      branch: main
      sync_interval: 5m
      ssh_key: homelab
      submodules_sync: true
  - name: netbsd
    path: /var/lib/strangsible/netbsd
    ssh:
      static_keys:
        - name: netbsd
          private_key_file: /etc/strangsible/ssh/netbsd.key
    git:
      url: git@github.com:kakwa/ansible-netbsd.git
      branch: main
      sync_interval: 5m
      ssh_key: netbsd
      submodules_sync: true
```

The root `ssh:` block is merged into every project by default; a project opts
out per list with `ssh.modes.<list>: override` (lists: `known_host_keys`,
`static_keys`, `user_cas`, `host_cas`).

## 6. Set up short-lived SSH certificates

Generate the CA used by Strangsible to generate short-lived deploy keys:

```sh
ssh-keygen -N '' -C strangsible-user-ca -f /etc/strangsible/ssh/user_ca
```

See [SSH short-lived certificates](./108-howto-ssh-short-lived-certificates.md).

## 7. Create the SSH deploy keys

Generate one deploy key per project, and register them in GitHub:

```sh
mkdir -p /etc/strangsible/ssh/
ssh-keygen -N '' -f /etc/strangsible/ssh/netbsd.key
ssh-keygen -N '' -f /etc/strangsible/ssh/homelab.key
```

In each of the example repositories, open **Settings → Deploy keys → Add deploy key**,
or open this page directly: [github.com/YOURORG/YOURPROJECT/settings/keys](https://github.com/YOURORG/YOURPROJECT/settings/keys) (replace `YOURORG` and `YOURPROJECT`).

Paste the matching public key, leaving write access disabled.

| Repository                                                                                  | Show the public key                        |
| ------------------------------------------------------------------------------------------- | ------------------------------------------ |
| [kakwa/ansible-netbsd/settings/keys](https://github.com/kakwa/ansible-netbsd/settings/keys) | `cat /etc/strangsible/ssh/netbsd.key.pub`  |
| [kakwa/home.tf/settings/keys](https://github.com/kakwa/home.tf/settings/keys)               | `cat /etc/strangsible/ssh/homelab.key.pub` |

## 8. Set up the project `.strangsible.yml` files

Each cloned repository must contain its own `.strangsible.yml` at the project
root (the `path` from `project.yml`) declaring the playbooks to run.

`kakwa/home.tf` (`.strangsible.yml`):

```yaml
# Playbooks to run, in order (paths relative to this directory).
playbooks:
  - name: hypervisors
    playbook: ./ansible/hypervisor.yml # playbook to run
    inventory: ./ansible/inventory/hypervisor.yml # inventory to target
    options:
      user: kakwa # SSH user
      become: true # privilege escalation
  - name: base_infra
    playbook: ./ansible/infra.yml
    inventory: ./ansible/inventory/infra.yml
    options:
      user: kakwa
      become: true
  - name: ai_inference
    playbook: ./ansible/ai.yml
    inventory: ./ansible/inventory/ai.yml
    options:
      user: kakwa
      become: true
```

`kakwa/ansible-netbsd` (`.strangsible.yml`):

```yaml
playbooks:
  - name: sun-v100
    playbook: netbsd-kakwa.yml # playbook to run
    inventory: 'sun.kakwalab.ovh,' # inline inventory (single host)
    options:
      user: kakwa # SSH user
      become: true # privilege escalation
```

### Trust the user CA

This snippet deploys the CA on a managed host:

```sh
export TARGET=ansible-master.int.kakwalab.ovh
export SSH_USER=kakwa
export SUDO=sudo # empty when logging in as root

cat /etc/strangsible/ssh/user_ca.pub | ssh "$SSH_USER@$TARGET" "
  set -eu
  $SUDO mkdir -p /etc/ssh/sshd_config.d /etc/ssh-ca
  $SUDO tee /etc/ssh/sshd_config.d/99-strangsible.conf > /dev/null <<'EOF'
TrustedUserCAKeys /etc/ssh-ca/user_ca.pub
EOF
  $SUDO tee /etc/ssh-ca/user_ca.pub > /dev/null
  $SUDO chmod 0644 /etc/ssh-ca/user_ca.pub
  $SUDO systemctl restart ssh
"
```

> [!NOTE]
> Ideally, this CA should be injected by a mechanism like cloud-init

## 9. Sign host keys (shared host CA)

To trust hosts without per-host approval in the UI, sign each host's SSH host
key with a host CA and verify certificates against it (`host_key_policy: ca`).

Generate the host CA once (private key stays on the signing/provisioning side;
the public key is what Strangsible trusts):

```sh
ssh-keygen -N '' -C strangsible-host-ca -f /etc/strangsible/ssh/host_ca
```

Declare the host CA once in the root `ssh:` block of `project.yml` (section 5)
as `host_cas`, so it is shared by every project. Per project, it is merged by
default (`ssh.modes.host_cas: merge`); set `ssh.modes.host_cas: override` on a
project to use only that project's own `ssh.host_cas` (no shared CAs). Reference
the label from `.strangsible.yml`:

```yaml
# .strangsible.yml
options:
  ssh:
    host_key_policy: ca
    host_key: main_ca
```

Sign a target's host key and configure `sshd` to present the certificate (run
from the Strangsible host, which holds the host CA private key). The `-n`
principals must cover every name Strangsible dials:

```sh
TARGET=ansible-master.int.kakwalab.ovh
SSH_USER=kakwa
SUDO=sudo # empty when logging in as root

# Fetch the host public key and sign it (-h = host cert).
scp "$SSH_USER@$TARGET:/etc/ssh/ssh_host_ed25519_key.pub" /tmp/${TARGET}.host.pub
ssh-keygen -s /etc/strangsible/ssh/host_ca -h \
  -I "host-${TARGET%%.*}" -n "${TARGET%%.*},${TARGET}" -V +52w /tmp/${TARGET}.host.pub

# Install the certificate and point sshd at it.
scp /tmp/${TARGET}.host-cert.pub "$SSH_USER@$TARGET:/tmp/ssh_host_ed25519_key-cert.pub"
ssh "$SSH_USER@$TARGET" "
  set -eu
  $SUDO install -o root -g root -m 0644 /tmp/ssh_host_ed25519_key-cert.pub /etc/ssh/ssh_host_ed25519_key-cert.pub
  printf '%s\n' 'HostCertificate /etc/ssh/ssh_host_ed25519_key-cert.pub' | $SUDO tee /etc/ssh/sshd_config.d/99-strangsible-hostcert.conf > /dev/null
  $SUDO systemctl restart ssh
"
rm -f /tmp/${TARGET}.host.pub /tmp/${TARGET}.host-cert.pub
```

Re-run signing after a host-key rotation or rebuild. See
[SSH host keys](./106-howto-ssh-host-keys.md) for cloud-init first-boot signing.

## 10. Set file permissions

Make the private keys and configuration readable by the `strangsible` service
group, while keeping them writable only by root.

```sh
chown root:strangsible /etc/strangsible/ssh/*
chmod 640 /etc/strangsible/ssh/*

chown root:strangsible /etc/strangsible/server.yml /etc/strangsible/project.yml
chmod 640 /etc/strangsible/server.yml /etc/strangsible/project.yml
```

## 11. Create an admin user

Create the author's local administrator account (`kakwa`) used to log in to the
web UI and API. The command prompts for the password; set
`STRANGSIBLE_USER_ADD_PASSWORD` to avoid the prompt in scripts.

```sh
strangsible-server user add kakwa --role admin -s /etc/strangsible/server.yml
```

## 12. Start the service

Enable the service at boot and start it now. The database schema is
created/migrated automatically at startup.

```sh
systemctl enable --now strangsible-server
systemctl status strangsible-server
journalctl -u strangsible-server -f
```

The UI and API should then be available at `http://<host>:8080/`.
