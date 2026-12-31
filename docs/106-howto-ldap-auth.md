---
id: howto-ldap-auth
title: 'Set up LDAP authentication'
---

# Set up LDAP authentication

This guide enables LDAP login for Strangsible and maps directory groups to
Strangsible roles.

For full list of ldap parameters, check [server.yml reference](./202-reference-server-yml.md#ldap).

## 1. Enable the LDAP backend

```yaml
auth:
  ldap:
    enabled: true
    url: ldaps://ldap.example.com
    base_dn: ou=people,dc=example,dc=com
```

`url` and `base_dn` are required. `base_dn` is where user entries are searched.

`url` accepts `ldap://` or `ldaps://`.

If your directory refuses anonymous reads, bind with a service account before
searching:

```yaml
auth:
  ldap:
    # ...
    bind_dn: cn=service,dc=example,dc=com
    bind_password: <password>
```

For an `ldaps://` URL with a private CA:

```yaml
auth:
  ldap:
    # ...
    ca_file: /etc/ssl/certs/ldap-ca.pem
```

(`skip_tls_verify: true` exists but is development-only.)

## 2. Resolve groups

Group resolution is what makes group-to-role mapping possible.

Set the base DN of the group entries and the attribute that lists their members:

```yaml
auth:
  ldap:
    # ...
    group_base_dn: ou=groups,dc=example,dc=com
    group_user_attr: member # attribute on group entries listing member DNs
```

Leaving `group_base_dn` empty disables group (and group-role) resolution.

The search filter for user entries defaults to `(uid=%s)`; override it with
`user_filter` when your directory uses another attribute:

```yaml
auth:
  ldap:
    # ...
    user_filter: (sAMAccountName=%s) # example: Active Directory
```

## 3. Map groups to roles

Strangsible roles, in increasing privilege: `viewer`, `machine`, `user`,
`secret-manager`, `admin` (see [Roles](./202-reference-server-yml.md#roles)).

Map the groups Strangsible resolved in ldap to roles:

```yaml
auth:
  roles:
    default: viewer # identities matching no mapping get this role
    groups:
      strangsible-admins: admin
      strangsible-ops: secret-manager
      strangsible-users: user
```

Individual projects can raise roles for specific groups on top of this global
mapping with a `roles` block in their [project.yml](./203-reference-project-yml.md)
entry; project mappings only ever raise the role, never lower it.
