---
id: howto-local-auth
title: 'Set up local authentication'
---

# Set up local authentication

This guide enables local (password) login for Strangsible and shows how to manage
the accounts.

Local accounts are stored in the Strangsible database and are
provisioned out of band with the `strangsible-server user` command.

For the full `auth` configuration, see the
[server.yml reference](./202-reference-server-yml.md#authentication).

## 1. Enable local login

In `/etc/strangsible/server.yml`:

```yaml
auth:
  local:
    enabled: true
```

> [!NOTE]
> Check that `auth_disable` is not set (or is `false`) if you get no login prompt.

## 2. Create accounts

Here is how to create a user with the `admin` role:

```sh
# The password prompt should appear on the terminal
strangsible-server user add <name> -s /etc/strangsible/server.yml --role admin
```

> [!TIP]
> To script user creation non-interactively, pass the password via the `STRANGSIBLE_USER_ADD_PASSWORD` environment variable:
>
> ```sh
> STRANGSIBLE_USER_ADD_PASSWORD="$PASSWORD" strangsible-server user add admin42 -s /etc/strangsible/server.yml
> ```

> [!TIP]
> Roles, in increasing privilege: `viewer`, `machine`, `user`, `secret-manager`,
> `admin`. See [Roles](./202-reference-server-yml.md#roles).

## 3. Manage accounts

List accounts (with their stored roles):

```sh
strangsible-server user list -s /etc/strangsible/server.yml
```

Change an account's roles and/or password:

```sh
strangsible-server user update <name> --role viewer -s /etc/strangsible/server.yml
printf '%s\n' "$NEW_PASSWORD" | strangsible-server user update admin42 --password-stdin -s /etc/strangsible/server.yml
```

> [!NOTE]
> `--role` replaces all the previous roles. You can use `--role ""` to clear them.

Remove an account:

```sh
strangsible-server user remove <name> -s /etc/strangsible/server.yml
```
