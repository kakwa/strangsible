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

This should not be treated as a setup to reproduce:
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

Strangsible uses it to encrypt secrets at rest and refuses to start without it:

```sh
openssl rand -base64 32
```

> [!NOTE]
> Replace the `AAAAAAAA...` key and `BBBBBBBB...` password with your own secrets.

Edit `/etc/strangsible/server.yml` to match the following config:

```yaml
# Listen address (default :8080).
# could be restricted to `[::1]:8080`/`127.0.0.1:8080`
# especially if fronted by nginx
listen_addr: ':8080'

# debug, info, warn or error (default info).
log_level: info

# River logs (default warn).
river_logs:
  level: warn

# SQL logs; debug logs all queries (default warn).
database_logs:
  level: warn

# Fallback cron schedule (default "@every 15m").
schedule: '@every 2m'
# Spread jobs sharing the schedule across a jitter window (default 5m, 0s disables).
schedule_jitter: 2m

# PostgreSQL DSN (required).
database:
  dsn: postgres://strangsible:BBBBBBBBBBBB@127.0.0.1:5432/strangsible

# Secrets/SSH keys at rest. Required: openssl rand -base64 32
encryption:
  key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA

# Workers per project (default 1).
workers: 2

# Runtime directory; relative paths resolve here (default "workdir").
workdir: /var/lib/strangsible/workdir

# Disable auth (Do not leave that on the internet).
#auth_disable: true

# Local user: strangsible-server user add <name> --role admin --password-stdin
auth:
  local:
    enabled: true # default off

# Linux Kernel Landlock sandboxing.
sandbox:
  enabled: true
  # read_allow:
  #   - /opt/enterprise/stuff
  # write_allow:
  #   - /var/cache/strangsible
  # exec_allow:
  #   - /usr/bin/pvesh
```

## 5. Create the project list

Write `/etc/strangsible/project.yml` with the Ansible projects.

```yaml
ssh:
  # Well-known git server host keys trusted up front (ed25519) (as of December 2026)
  known_host_keys:
    - host: github.com
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
    - host: gitlab.com
      public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAfuCHKVTjquxvt6CM6tdG4SLp1Btn/nOeHHE5UOzRdf
  # Shared user CA used for short-lived SSH certificates.
  user_cas:
    - name: main
      backend: internal
      ttl: 10m # default; between 1m and 24h
      principals:
        - kakwa # login account on the targets
      key_id_prefix: strangsible
      internal:
        ca_key_file: /etc/strangsible/ssh/user_ca
  # Shared host CA for host-key verification.
  host_cas:
    - name: main
      ca_files:
        - /etc/strangsible/ssh/host_ca.pub

projects:
  - name: homelab
    path: /var/lib/strangsible/homelab
    ssh:
      static_keys:
        - name: homelab
          private_key_file: /etc/strangsible/ssh/homelab.key
        - name: ansible # certificate subject key
          private_key_file: /etc/strangsible/ssh/ansible.key
    git:
      url: git@github.com:kakwa/home.tf.git
      branch: main
      sync_interval: 1m
      ssh_key: homelab
      submodules_sync: true
  - name: netbsd
    path: /var/lib/strangsible/netbsd
    ssh:
      static_keys:
        - name: netbsd
          private_key_file: /etc/strangsible/ssh/netbsd.key
        - name: static
          private_key_file: /etc/strangsible/ssh/static.key
    git:
      url: git@github.com:kakwa/ansible-netbsd.git
      branch: main
      sync_interval: 1m
      submodules_sync: true
      ssh_key: netbsd
```

## 6. Set up SSH user and host certificates CAs

Generate the CA used by Strangsible to generate short-lived deploy keys:

```sh
ssh-keygen -N '' -C infra-user-ca -f /etc/strangsible/ssh/user_ca
```

Generate the host SSH CA:

```sh
ssh-keygen -N '' -C infra-host-ca -f /etc/strangsible/ssh/host_ca
```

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

The `project.yml` above also references two extra static keys (one per
project). Generate them the same way; they are loaded into the database and
offered to workers dialing those projects' hosts, but are not registered in
GitHub:

```sh
ssh-keygen -N '' -f /etc/strangsible/ssh/ansible.key
ssh-keygen -N '' -f /etc/strangsible/ssh/static.key
```

## 8. Set up the project `.strangsible.yml` files

Each cloned repository must contain its own `.strangsible.yml` at the project
root (the `path` from `project.yml`) declaring the playbooks to run.

`kakwa/home.tf` (`.strangsible.yml`):

```yaml
# SSH options applied to every playbook: short-lived user certificates signed
# by the shared `main` user CA, host keys verified against the shared `main`
# host CA.
options:
  ssh:
    certificate: main
    host_key_policy: ca
    host_key: main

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
      ssh:
        certificate: main
        host_key_policy: ca
        host_key: main
```

### Trust the user CA

This snippet deploys the user CA on a managed host:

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

## 9. Sign Existing host keys

You can adapt and use the following snippet to sign pre-existing hosts:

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

## 10. Set file permissions

Make the private keys and configuration readable by the `strangsible` service
group, while keeping them writable only by root.

```sh
chown root:strangsible /etc/strangsible/ssh/*
chmod 640 /etc/strangsible/ssh/*
chown root:root /etc/strangsible/ssh/host_ca
chmod 600 /etc/strangsible/ssh/host_ca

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
