---
id: base-prod-setup
title: 'Demo Base Production Setup'
---

# Base installation, step by step.

## Setup kakwalab repository

As Root

```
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

## Install strangle package

```
apt install strangle
```

## Install & create PostgreSQL DB

```
apt install postgresql
```

```
su - postgres
```

```
-- replace AAAAAAAAAAAAAAAAAA  with an actual password
postgres=# CREATE ROLE strangle LOGIN PASSWORD 'AAAAAAAAAAAAAAAAAA';
CREATE ROLE
postgres=# CREATE DATABASE strangle OWNER strangle;
CREATE DATABASE
postgres=#
```

## Create Base Server Configuration

```
listen_addr: ":8080"

log_level: info

river_logs:
  level: warn

database_logs:
  level: warn

schedule: "@every 15m"

database:
  dsn: postgres://strangle:BBBBBBBBBBBB@127.0.0.1:5432/strangle

encryption:
  key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA


workers: 2
workdir: /var/lib/strangle/


auth:
  local:
    enabled: true        # default off

sandbox:
  enabled: true
```

```
projects:
  - name: homelab
    path: /var/lib/strangle/homelab
    git:
      url: git@github.com:kakwa/home.tf.git
      branch: main
      sync_interval: 1m
      ssh_key: homelab
      submodules_sync: true
      host_keys:
        - host: github.com
          public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
    ssh_keys:
      - name: homelab
        private_key_file: /etc/strangle/ssh/homelab.key
  - name: backup
    path: /var/lib/strangle/backup
    ssh_keys:
      - name: backup
        private_key_file: /etc/strangle/ssh/backup.key
    git:
      url: git@github.com:kakwa/ansible-borg.git
      branch: main
      sync_interval: 1m
      submodules_sync: true
      ssh_key: backup
      host_keys:
        - host: github.com
          public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
  - name: netbsd
    path: /var/lib/strangle/netbsd
    ssh_keys:
      - name: netbsd
        private_key_file: /etc/strangle/ssh/netbsd.key
    git:
      url: git@github.com:kakwa/ansible-netbsd.git
      branch: main
      sync_interval: 1m
      submodules_sync: true
      ssh_key: netbsd
      host_keys:
        - host: github.com
          public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
  - name: mediacenter
    path: /var/lib/strangle/mediacenter
    ssh_keys:
      - name: mediacenter
        private_key_file: /etc/strangle/ssh/mediacenter.key
    git:
      url: git@github.com:kakwa/ansible-mediacenter.git
      branch: main
      sync_interval: 1m
      submodules_sync: true
      ssh_key: mediacenter
      host_keys:
        - host: github.com
          public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
```

```
mkdir -p /etc/strangle/ssh/
ssh-keygen -f /etc/strangle/ssh/backup.key
ssh-keygen -f /etc/strangle/ssh/netbsd.key
ssh-keygen -f /etc/strangle/ssh/homelab.key
ssh-keygen -f /etc/strangle/ssh/mediacenter.key
```

go register the pub keys on github:

- link: https://github.com/kakwa/ansble-borg/settings/keys

```
cat /etc/strangle/ssh/backup.key.pub
```

- https://github.com/kakwa/ansble-netbsd/settings/keys
  TODO
- https://github.com/kakwa/ansible-mediacenter/settings/keys
  TODO
- https://github.com/kakwa/home.tf/settings/keys
  TODO

Setup permissisions:

```
chown root:strangle /etc/strangle/ssh/*
chmod 440 /etc/strangle/ssh/*
chmod 640 server.yml /etc/strangle/server.yml /etc/strangle/project.yml
chown root:kakwa server.yml /etc/strangle/server.yml /etc/strangle/project.yml
```

Create an admin user

```
strangle-server user add admin --role admin -s server.yml
```
