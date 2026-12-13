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
      url: https://github.com/kakwa/home.tf.git
      branch: main
      sync_interval: 5m
      submodules_sync: true
  - name: backup
    path: /var/lib/strangle/backup
    git:
      url: git@github.com:kakwa/ansible-borg.git
      branch: main
      sync_interval: 5m
      submodules_sync: true
      ssh_key: deploy
      host_keys:
        - host: github.com
          public_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
```

```
mkdir -p /etc/strangle/ssh/
touch /etc/strangle/ssh/deploy.key
chmod 640 /etc/strangle/ssh/deploy.key
chown root:strangle /etc/strangle/ssh/deploy.key

vim /etc/strangle/ssh/deploy.key
```

```
-----BEGIN OPENSSH PRIVATE KEY-----
[...]
-----END OPENSSH PRIVATE KEY-----
```

```
strangle-server user add admin --role admin -s server.yml
```
