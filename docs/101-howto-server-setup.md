---
id: howto-server-setup
title: 'Set up Strangsible Server'
---

# Set up Strangsible Server

This section covers the base setup of a Strangsible server:

- installation from the kakwalab repository
- creation of the PostgreSQL database
- configuration of `server.yml`
- simple `project.yml` & `.strangsible.yml`
- creation of a local admin user

## 1. Set up the kakwalab repository

Register the repository signing key and package source, then install
`strangsible-server`.

### Debian/Ubuntu

```sh
# Get your OS version
. /etc/os-release

# Add the GPG key
sudo mkdir -p /etc/apt/keyrings
wget -qO - https://kakwa.github.io/kakwalab-pkg/GPG-KEY.pub | \
  sudo tee /etc/apt/keyrings/kakwalab-pkg.gpg > /dev/null

# Add the repository (deb822 format)
cat << EOF | sudo tee /etc/apt/sources.list.d/kakwalab-pkg.sources
Types: deb
URIs: https://kakwa.github.io/kakwalab-pkg/deb.${VERSION_CODENAME}.$(dpkg --print-architecture)/
Suites: ${VERSION_CODENAME}
Components: main
Architectures: $(dpkg --print-architecture)
Signed-By: /etc/apt/keyrings/kakwalab-pkg.gpg
EOF

# Update and install
sudo apt update
sudo apt install strangsible-server
```

### RHEL/Rocky/Fedora

```sh
# Get your OS version
. /etc/os-release

# Determine distro prefix (el for RHEL/Rocky, fc for Fedora)
if [[ "$ID" == "fedora" ]]; then
    DISTRO_PREFIX="fc"
else
    DISTRO_PREFIX="el"
fi

# Create the repository entry
cat << EOF | sudo tee -a /etc/dnf/dnf.conf
[kakwalab-pkg]
name=kakwalab-pkg
baseurl=https://kakwa.github.io/kakwalab-pkg/rpm.${DISTRO_PREFIX}\$releasever.\$basearch/\$releasever/\$basearch/
enabled=1
gpgcheck=1
gpgkey=https://kakwa.github.io/kakwalab-pkg/GPG-KEY.pub
EOF

# Install
sudo dnf install strangsible-server
```

## 2. Create the database and its account

Strangsible requires a database to run.

For a production setup, PostgreSQL is the recommended option:

Install and connect to the database:

```shell
# Install PostgreSQL (Debian/Ubuntu)
sudo apt install postgresql

# Install PostgreSQL (RHEL/Rocky/Fedora)
sudo dnf install postgresql-server
sudo postgresql-setup --initdb
sudo systemctl enable --now postgresql

# Connect to postgres
sudo -u postgres '/usr/bin/psql'
```

Create DB:

```sql
CREATE ROLE strangsible LOGIN PASSWORD '<change-me>';
CREATE DATABASE strangsible OWNER strangsible;
```

> [!TIP]
> For local tests and demos, SQLite is available, but should be considered **experimental and unstable**.
>
> ```yaml
> database:
>   dsn: sqlite://strangsible.db
> ```

## 3. Tune the server configuration

Create `/etc/strangsible/server.yml` with the main settings:

```yaml
listen_addr: ':8080' # API and UI address
log_level: info # debug, info, warn or error

# Fallback cron schedule for playbooks that declare none.
schedule: '@every 15m'

# Worker processes spawned per project (concurrent runs per project).
workers: 2

# Runs, users, tokens, secrets and the job queue share this database.
# postgres:// or postgresql:// selects PostgreSQL; anything else selects
# SQLite (experimental, local/demo use only).
database:
  dsn: postgres://strangsible:<change-me>@127.0.0.1:5432/strangsible
  # TLS DSN: postgres://strangsible:<change-me>@db.example.com:5432/strangsible?sslmode=verify-full
  # Skip certificate verification: use "?sslmode=require" in the DSN instead of "sslmode=verify-full"
  # Custom CA: add "&sslrootcert=/etc/strangsible/pg-ca.pem" to the DSN

# Required: base64 AES key (16/24/32 bytes) protecting secrets and SSH private keys at rest.
# Generate it with:
#   openssl rand -base64 32
encryption:
  key: <base64-key>

# Local auth backend for API & UI; LDAP and OAuth2 are also available
auth:
  local:
    enabled: true
```

Optional: serve the API and UI over HTTPS. Both files become required when
`tls.enabled` is set:

```yaml
tls:
  enabled: true
  cert_file: /etc/strangsible/tls.crt
  key_file: /etc/strangsible/tls.key
```

Optional: tune the logs of the River job queue and the GORM SQL queries
independently of `log_level`. Both default to `warn`; `debug` logs every
query:

```yaml
river_logs:
  level: warn
database_logs:
  level: warn
```

Optional: prune the run history. The block is off until it is set; unset
limits default to 180 days and 10000 runs, and a negative value (`-1h` /
`-1`) means never clean:

```yaml
retention:
  interval: 1h # pruning job cadence
  max_age: 720h # delete finished runs older than this
  max_count: 1000 # keep the newest N finished runs per project
```

## 4. Point to an Ansible project

Strangsible requires a `project.yml` file to know the location of your playbooks:

```yaml
projects:
  - name: site
    path: ./mysite/
```

> [!TIP]
> For more complex configuration (git in particular), check [Set up an Ansible project](./102-howto-project-setup.md).

Inside the project itself, you also need a `.strangsible.yml` file telling Strangsible how to run the playbook(s):

```yaml
playbooks:
  - name: hypervisors
    playbook: site.yml
    inventory: inventory/hypervisors.yml
```

## 5. Create an admin user

With local auth enabled, you need to create at least one account in the Strangsible DB:

```sh
strangsible-server user add admin --role admin -s /etc/strangsible/server.yml
```

> [!TIP]
> The `STRANGSIBLE_USER_ADD_PASSWORD` environment variable can be used to script user creation and avoid the password prompt.

> [!TIP]
> [LDAP](./106-howto-ldap-auth.md) and [OIDC](./105-howto-oidc-auth.md) authentication are also available. See the [Authentication overview](./103-howto-auth.md) for login backends and role resolution.

## 6. Start the server

```sh
strangsible-server serve -s /etc/strangsible/server.yml -p project.yml
```

The DB schema is created/migrated automatically at startup.

Once initialized, the server should become available at `http://localhost:8080`.

## Links & Next steps

- [Set up an Ansible project](./102-howto-project-setup.md) - Register a project and declare its playbooks
- [Authentication overview](./103-howto-auth.md) - Login backends, roles and group-to-role mapping
- [Set up local authentication](./104-howto-local-auth.md) - Create and manage local login accounts
- [Set up OIDC authentication](./105-howto-oidc-auth.md) - OAuth2/OIDC login with group-to-role mapping
- [Set up LDAP authentication](./106-howto-ldap-auth.md) - LDAP login with group-to-role mapping
- [server.yml reference](./202-reference-server-yml.md) - Full configuration file parameters reference
