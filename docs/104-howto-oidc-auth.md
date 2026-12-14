---
id: howto-oidc-auth
title: 'Set up OIDC authentication'
---

# Set up OIDC authentication

This guide presents how to enable OAuth2/OIDC login for Strangsible.

Check [server.yml reference](./202-reference-server-yml.md#oauth2--oidc) for a complete list of available setting

## 1. Enable the OAuth2 backend

```yaml
auth:
  oauth2:
    enabled: true
    client_id: strangsible
    client_secret: <client-secret>
    auth_url: https://idp.example.com/realms/main/protocol/openid-connect/auth
    token_url: https://idp.example.com/realms/.../token
    user_info_url: https://idp.example.com/.../userinfo
    redirect_url: https://strangsible.example.com/api/v1/login/oauth2/callback
```

`client_id`, `client_secret`, the three provider endpoints and `redirect_url`
are required. The example URLs are Keycloak's; substitute your provider's equivalents.

`redirect_url` must point at this server's callback endpoint:
`https://<your-strangsible-host>/api/v1/login/oauth2/callback`.

Register exactly that URI on the client (Keycloak: _Valid redirect URIs_).

## 2. Register a confidential client

In your provider, create an OAuth2/OIDC client for Strangsible:

- **Flow:** authorization code (confidential client - Strangsible exchanges the
  code with its `client_secret`).
- **Redirect URI:** the callback URL from step 1.
- **Scopes:** at least `openid`, `profile` and `email`; Strangsible requests
  `openid profile email` by default (`scopes` overrides the list).

## 3. Map username and groups

Strangsible reads the username from the userinfo response — `preferred_username`
by default, falling back to `sub`. Override with `username_claim` when your
provider uses another claim:

```yaml
auth:
  oauth2:
    # ...
    username_claim: email # example: use emails as usernames
```

Group-based role mapping needs a claim carrying the user's groups. It may hold
a JSON list or a single comma-separated string; leaving it empty disables group
resolution:

```yaml
auth:
  oauth2:
    # ...
    groups_claim: groups
```

For a private CA on the provider's TLS connection, point Strangsible at it instead
of disabling verification:

```yaml
auth:
  oauth2:
    # ...
    ca_file: /etc/ssl/certs/idp-ca.pem
```

(`skip_tls_verify: true` exists but is development-only.)

## 4. Map groups to roles

Strangsible roles, in increasing privilege: `viewer`, `machine`, `user`,
`secret-manager`, `admin` (see [Roles](./202-reference-server-yml.md#roles)).

Map the groups from the claim to roles:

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
