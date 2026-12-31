---
id: howto-auth
title: 'Authentication overview'
---

# Authentication overview

Strangsible supports [local](./104-howto-local-auth.md),
[LDAP](./106-howto-ldap-auth.md), and [OAuth2/OIDC](./105-howto-oidc-auth.md)
authentication, and these backends can be combined.

For Strangsible to start, either at least one backend must be enable, or auth must be explicitly disabled via `auth_disable: true`.

## Supported backends

| Backend                                 | Identity source                | Role source                                     |
| --------------------------------------- | ------------------------------ | ----------------------------------------------- |
| [Local](./104-howto-local-auth.md)      | Accounts stored by Strangsible | Roles stored on the account                     |
| [LDAP](./106-howto-ldap-auth.md)        | Directory entries              | Directory groups, mapped by `auth.roles.groups` |
| [OAuth2/OIDC](./105-howto-oidc-auth.md) | OIDC provider                  | Groups claim, mapped by `auth.roles.groups`     |

## Roles

Strangsible has several level of permissions or roles.

These roles, in increasing order of privilege are:

| Role             | Grants                                                                          |
| ---------------- | ------------------------------------------------------------------------------- |
| `none`           | No access. Only valid as `auth.roles.default` to deny unmatched identities.     |
| `viewer`         | Read projects, runs, and hosts.                                                 |
| `machine`        | `viewer` plus the project sync hook (cannot trigger runs or manage resources).  |
| `user`           | `viewer` plus triggering runs, accepting host keys, and managing run artifacts. |
| `secret-manager` | `user` plus managing secrets and SSH keys.                                      |
| `admin`          | `secret-manager` plus managing projects, users, and API tokens.                 |

## Role resolution

An identity receives the highest role from:

- `auth.roles.default` (defaults to `viewer`).
- Any matching group in `auth.roles.groups` (shared by LDAP and OAuth2/OIDC).
- For local accounts, the roles set via `--role` on `strangsible-server user add` / `user update` (applied at next login).

If `auth.roles` is omitted entirely, every authenticated identity is `admin`.

## Per-project roles

A project can grant higher roles to specific LDAP/OAuth2 groups using a `roles`
block in [project.yml](./203-reference-project-yml.md):

```yaml
projects:
  - name: site
    path: /var/lib/strangsible/site
    roles:
      strangsible-ops: secret-manager # manage this project's secrets and SSH keys
      strangsible-users: user # trigger this project's runs
```

- Scoped to that project and only **raises** the global role (never lowers it).
- Applies only to identities with directory groups (not local accounts or API tokens).
- Group changes take effect at next login; `project.yml` edits take effect on server restart.

## Example configuration

```yaml
auth:
  local:
    enabled: true
  roles:
    default: viewer
    groups:
      strangsible-admins: admin
      strangsible-ops: secret-manager
      strangsible-users: user
```

## Next steps

- [Set up local authentication](./104-howto-local-auth.md)
- [Set up OIDC authentication](./105-howto-oidc-auth.md)
- [Set up LDAP authentication](./106-howto-ldap-auth.md)
- [server.yml reference](./202-reference-server-yml.md#authentication)
