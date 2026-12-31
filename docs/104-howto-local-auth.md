---
id: howto-local-auth
title: 'Set up local authentication'
---

# Set up local authentication

This guide enables local (password) login for Strangsible and manages the
accounts. Local accounts are stored in the configured database and are
provisioned out of band with the `strangsible-server user` command (not through
the API).

For the full `auth` configuration, see the
[server.yml reference](./202-reference-server-yml.md#authentication).

## 1. Enable local login

In `server.yml`:

```yaml
auth:
  local:
    enabled: true
```

> [!NOTE]
> Unless `auth_disable: true` is set (development only), Strangsible refuses to
> start with no login backend enabled. Keep `auth.local.enabled: true` as a
> break-glass login when you also configure LDAP or OIDC.

## 2. Create an account

```sh
./bin/strangsible-server user add <name> -s server.yml
```

The password is prompted for on the terminal (with confirmation). To script it,
read the password from stdin or from the `STRANGSIBLE_USER_ADD_PASSWORD`
environment variable instead:

```sh
printf '%s\n' "$PASSWORD" | ./bin/strangsible-server user add <name> --password-stdin -s server.yml
STRANGSIBLE_USER_ADD_PASSWORD="$PASSWORD" ./bin/strangsible-server user add admin42 -s server.yml
```

The command opens the database configured in `server.yml` (so run it against the
same `server.yml` the server uses). Passwords are stored as hashes.

## 3. Manage accounts

List accounts (with their stored roles):

```sh
./bin/strangsible-server user list -s server.yml
```

Change an account's roles and/or password:

```sh
./bin/strangsible-server user update <name> --role viewer -s server.yml
printf '%s\n' "$NEW_PASSWORD" | ./bin/strangsible-server user update admin42 --password-stdin -s server.yml
```

`--role` replaces the stored roles (`--role ""` clears them); without it the
roles are left untouched. The password is changed from `--password-stdin`, or
prompted for on the terminal (an empty answer keeps the current password). A
role change takes effect at the account's next login.

Remove an account:

```sh
./bin/strangsible-server user remove <name> -s server.yml
```

## 4. Assign roles (optional)

A local account's role is stored with the account itself, set with `--role` when
you create it or `user update` afterwards. `auth.roles.default` is the role for
accounts with no stored roles (and for LDAP/OAuth2 identities that match no
group mapping):

```sh
./bin/strangsible-server user add admin42 --role admin -s server.yml
```

```yaml
auth:
  local:
    enabled: true
  roles:
    default: viewer
```

Roles, in increasing privilege: `viewer`, `machine`, `user`, `secret-manager`,
`admin`. See [Roles](./202-reference-server-yml.md#roles).

## 5. Sign in

Restart the server (if it was running) and sign in with the account name and
password at `http://<host>:<port>/`. API clients can obtain a session the same
way via the login endpoint (see the [HTTP API reference](./207-reference-api.md)).
