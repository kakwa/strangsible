---
id: base-prod-setup
title: "Kakwa's Personal Prod-like Setup"
---

# Toward a more production setup

This page should not be treated as a setup to reproduce:
these Ansible playbooks are specific to the author's home infrastructure.

But it will walk you through a more real-world basic setup:
install from a package, PostgreSQL setup, SSH deploy keys, GitHub integration,
multi-project configuration, short-lived SSH user certificates and signed host
keys (host certificates).

This page serves as inspiration for documenting your own base deployment.

Run the commands as `root` unless stated otherwise.

## 1. Set up the kakwalab repository

Register the repository signing key and apt source, then refresh the package
index.

```sh
# Get your OS version
. /etc/os-release

# Add the GPG key
mkdir -p /etc/apt/keyrings
wget -qO - https://kakwa.github.io/kakwalab-pkg/GPG-KEY.pub | \
    gpg --dearmor | tee /etc/apt/keyrings/kakwalab-pkg.gpg > /dev/null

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

Install the server, its systemd unit and the default configuration under
`/etc/strangsible/`. The service is installed but not enabled automatically.

```sh
apt install strangsible-server
```

## 3. Install and create the PostgreSQL database

Strangsible stores runs, users, tokens, secrets and the job queue in PostgreSQL.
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

Write `/etc/strangsible/server.yml`: listen address, logs, scheduler, database DSN,
encryption key, workers, local authentication and sandboxing.

Generate the encryption key first. Strangsible uses it to encrypt secrets and SSH
private keys at rest and refuses to start without it:

```sh
openssl rand -base64 32
```

The example below uses the `AAAAAAAA...` key and `BBBBBBBB...` database password
placeholders; replace them with the generated key and the password from the
previous step:

```yaml
listen_addr: ':8080'

log_level: info

river_logs:
  level: warn

database_logs:
  level: warn

schedule: '@every 1m'

database:
  dsn: postgres://strangsible:BBBBBBBBBBBB@127.0.0.1:5432/strangsible

encryption:
  key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA

workers: 2
workdir: /var/lib/strangsible/workdir

auth:
  local:
    enabled: true # default off

sandbox:
  enabled: true
```

## 5. Create the project list

Write `/etc/strangsible/project.yml` with the author's project list. Each entry
registers an Ansible project, clones its git repository into `path`, pulls it
every minute and authenticates with the named SSH key. All four checkouts live
under `/var/lib/strangsible/`.

The root-level `ssh.wellknown_host_keys` pins the ed25519 host keys of the
major git providers once; they are merged into every git-backed project's
`git.host_keys` at load time, so the project entries don't repeat them.
Verify the fingerprints against each provider's official documentation before
pinning.

The `ssh_keys` entries are **deploy keys for GitHub sync only**: GitHub
authenticates with a static public key and does not accept SSH user
certificates, so the repository clones keep a long-lived key. The connections
from the playbooks to the managed hosts use short-lived SSH certificates
instead (section 8); those are declared there in `project.yml` and
referenced by label from each project's `.strangsible.yml`.

Each cloned repository must contain its own `.strangsible.yml` declaring the
playbooks to run; see [Set up an Ansible project](./102-howto-project-setup.md).

```yaml
# Well-known git server host keys trusted up front (ed25519); merged into
# every git-backed project's git.host_keys at load time. Fingerprints as of
# December 2026; verify against each provider's official documentation.
ssh:
  wellknown_host_keys:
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

projects:
  - name: homelab
    path: /var/lib/strangsible/homelab
    ssh_keys:
      - name: homelab
        private_key_file: /etc/strangsible/ssh/homelab.key
    git:
      url: git@github.com:kakwa/home.tf.git
      branch: main
      sync_interval: 1m
      ssh_key: homelab
      submodules_sync: true
  - name: backup
    path: /var/lib/strangsible/backup
    ssh_keys:
      - name: backup
        private_key_file: /etc/strangsible/ssh/backup.key
    git:
      url: git@github.com:kakwa/ansible-borg.git
      branch: main
      sync_interval: 1m
      ssh_key: backup
      submodules_sync: true
  - name: netbsd
    path: /var/lib/strangsible/netbsd
    ssh_keys:
      - name: netbsd
        private_key_file: /etc/strangsible/ssh/netbsd.key
    git:
      url: git@github.com:kakwa/ansible-netbsd.git
      branch: main
      sync_interval: 1m
      ssh_key: netbsd
      submodules_sync: true
  - name: mediacenter
    path: /var/lib/strangsible/mediacenter
    ssh_keys:
      - name: mediacenter
        private_key_file: /etc/strangsible/ssh/mediacenter.key
    git:
      url: git@github.com:kakwa/ansible-mediacenter.git
      branch: main
      sync_interval: 1m
      ssh_key: mediacenter
      submodules_sync: true
```

## 6. Create the SSH deploy keys

Generate one deploy key per project. Strangsible uses these keys to clone and
update the repositories, so leave them without a passphrase.

```sh
mkdir -p /etc/strangsible/ssh/
ssh-keygen -N '' -f /etc/strangsible/ssh/backup.key
ssh-keygen -N '' -f /etc/strangsible/ssh/netbsd.key
ssh-keygen -N '' -f /etc/strangsible/ssh/homelab.key
ssh-keygen -N '' -f /etc/strangsible/ssh/mediacenter.key
```

## 7. Register the deploy keys on GitHub

In each of the example repositories, open **Settings → Deploy keys → Add deploy
key**, paste the matching public key and leave write access disabled.

| Repository                                                                        | Show the public key                            |
| --------------------------------------------------------------------------------- | ---------------------------------------------- |
| [ansible-borg](https://github.com/kakwa/ansible-borg/settings/keys)               | `cat /etc/strangsible/ssh/backup.key.pub`      |
| [ansible-netbsd](https://github.com/kakwa/ansible-netbsd/settings/keys)           | `cat /etc/strangsible/ssh/netbsd.key.pub`      |
| [home.tf](https://github.com/kakwa/home.tf/settings/keys)                         | `cat /etc/strangsible/ssh/homelab.key.pub`     |
| [ansible-mediacenter](https://github.com/kakwa/ansible-mediacenter/settings/keys) | `cat /etc/strangsible/ssh/mediacenter.key.pub` |

## 8. Set up short-lived SSH certificates

The example uses short-lived SSH user certificates, signed locally by a CA,
instead of authorizing a long-lived key on each host for the playbook
connections. Generate the CA on the Strangsible host (the private key never
leaves it):

```sh
ssh-keygen -N '' -C strangsible-user-ca -f /etc/strangsible/ssh/user_ca
```

Strangsible generates an ephemeral subject keypair in memory for each
certificate refresh, asks the CA to sign it, and reissues it before expiry, so
no long-lived subject key is stored on disk or on the targets.

### Issue the certificates for every project

The mechanism declarations are admin-controlled and go in `project.yml`; the
`.strangsible.yml` files from the Ansible repositories only reference them by
label (see
[Set up SSH short-lived certificates](./108-howto-ssh-short-lived-certificates.md)).
Every project dials the same targets with the same principals, so declare the CA
once at the inventory root: `ssh.certificates` is merged into every project's
`ssh_certificates` at load time, so no project entry repeats the block (the git
sync keys stay normal static `ssh_keys` entries):

```yaml
# project.yml, root level
ssh:
  certificates:
    - name: main_ca
      backend: internal # sign locally with the CA key, no Vault needed
      ttl: 10m # default; between 1m and 24h
      principals:
        - kakwa # login account on the targets
      key_id_prefix: strangsible
      internal:
        ca_key_file: /etc/strangsible/ssh/user_ca
```

A project that needs a different CA declares its own `ssh_certificates` entry
(next to its `ssh_keys`, same shape); its entry wins over a shared one with the
same name.

Then reference the label once at the project level in each `.strangsible.yml`, so
every playbook inherits it:

```yaml
# .strangsible.yml, at the root of each project repository
options:
  ssh:
    # Strangsible generates an ephemeral key and authenticates with a
    # short-lived certificate signed by the CA above.
    certificate: main_ca
```

Notes:

- The endpoint user is always added as a principal, so `principals` only needs
  the extra accounts the playbooks dial.
- Use either a static key (`private_key`/`use_agent`/`password`) or a
  `certificate` label, not both. With `certificate` set, Strangsible generates
  an ephemeral subject key per certificate refresh (no static subject key).
- File paths in `.strangsible.yml` are rejected outright, so a compromised
  repository cannot point Strangsible at server-side files; unknown labels fail
  the config load.
- `options.ssh` is frozen at worker start, so changing it requires a restart of
  `strangsible-server`.

### Deploy the user CA on a Debian target

The targets only need the CA public key in `TrustedUserCAKeys`. On a Debian
target (such as `ansible-master.int.kakwalab.ovh`), drop the key into
`/etc/ssh/sshd_config.d/` and restart `ssh`:

```sh
TARGET=ansible-master.int.kakwalab.ovh

SSH_USER=kakwa
SUDO=sudo # empty when logging in as root

cat /etc/strangsible/ssh/user_ca.pub | ssh "$SSH_USER@$TARGET" "
  set -eu
  $SUDO mkdir -p /etc/ssh/sshd_config.d
  $SUDO tee /etc/ssh/sshd_config.d/99-strangsible.conf > /dev/null <<'EOF'
TrustedUserCAKeys /etc/ssh-ca/user_ca.pub
EOF
  $SUDO mkdir -p /etc/ssh-ca
  $SUDO tee /etc/ssh-ca/user_ca.pub > /dev/null
  $SUDO chmod 0644 /etc/ssh-ca/user_ca.pub
  $SUDO systemctl restart ssh
"
```

The playbooks run with `become: true`, so this assumes the login account has
passwordless `sudo`.

### Basic setup for the NetBSD `sun-v100` target

The `sun.kakwalab.ovh` NetBSD host is the target of the `netbsd` project's
`sun-v100` playbook. Instead of a short-lived certificate, it uses a static
key deployed via `ssh-copy-id`:

```sh
# Bootstrap NetBSD prerequisites first
ssh kakwa@sun.kakwalab.ovh '
  pkg_add https://cdn.NetBSD.org/pub/pkgsrc/packages/NetBSD/$(uname -m)/$(uname -r)/All/pkgin
  pkgin update
  pkgin install sudo python312
  usermod -G wheel kakwa
'

# Copy the static SSH key for the ansible connection
ssh-copy-id -i /etc/strangsible/ssh/ansible.key.pub kakwa@sun.kakwalab.ovh
```

The project's `project.yml` declares the static `netbsd` key as an `ssh_keys`
entry (see the example above); the shared `main_ca` declaration above is also
merged into this project, but nothing references it, so the `.strangsible.yml`
uses the `kakwa` account, enables privilege escalation for the playbook and
authenticates with the static key by label:

```yaml
playbooks:
  - name: sun-v100
    playbook: netbsd-kakwa.yml
    inventory: 'sun.kakwalab.ovh,'
    options:
      user: kakwa
      become: true
      ssh:
        # Static key: this target does not trust the user CA, so it dials
        # with the static netbsd key instead of a certificate. No certificate
        # label here (a project-level certificate would apply to every
        # playbook of this project).
        private_key: netbsd
```

With the default `api` host-key policy, approve the target host key in the UI
on the first run. See
[Set up SSH static deploy keys](./107-howto-ssh-static-deploy-keys.md)
for static key configuration.

## 9. Sign host keys (host certificates)

To trust hosts without per-host approval in the UI, sign each host's SSH host
key with a host CA and verify certificates against it (`host_key_policy: ca`).

Generate the host CA once (private key stays on the signing/provisioning side;
the public key is what Strangsible trusts):

```sh
ssh-keygen -N '' -C strangsible-host-ca -f /etc/strangsible/ssh/host_ca
```

Declare the CA in `project.yml` and reference it from `.strangsible.yml`:

```yaml
# project.yml (inside a project entry)
ssh_host_keys:
  - name: main_ca
    ca_files:
      - /etc/strangsible/ssh/host_ca.pub
```

```yaml
# .strangsible.yml
options:
  ssh:
    host_key_policy: ca
    host_key: main_ca
```

Sign a Debian target's host key and configure `sshd` to present the certificate
(run from the Strangsible host, which holds the host CA private key). The `-n`
principals must cover every name Strangsible dials (FQDN, short name, IP as
needed):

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

Re-run the signing step after a host-key rotation or rebuild (the certificate
does not travel with the key). For cloud-init first-boot signing, see
[Set up SSH host keys](./106-howto-ssh-host-keys.md).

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
