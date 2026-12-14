# Docker Compose test stack

## Test stack composition

TODO

## Test stack credentials

Keycloak/OIDC:
| Username         | Password         | Strangsible role    |
| ---------------- | ---------------- | ---------------- |
| `admin`          | `admin`          | `admin`          |
| `secret-manager` | `secret-manager` | `secret-manager` |
| `user`           | `user`           | `user`           |
| `machine`        | `machine`        | `machine`        |
| `viewer`         | `viewer`         | `viewer`         |

Other Creds:
| Service                               | Login                                        | Notes                                                                                      |
| ------------------------------------- | -------------------------------------------- | ------------------------------------------------------------------------------------------ |
| Strangsible UI                           | _(none, auth disabled)_                      | with `tests/server.yml`; use `tests/server-oauth.yml` for Keycloak login                   |
| Vault (dev)                           | token `root`                                 | AppRole credentials printed by `make start-deps`                                           |
| PostgreSQL                            | `postgres` / _(no password, trust auth)_     | `postgres://postgres@127.0.0.1:5432/strangsible`                                              |
| LDAP                                  | admin `cn=admin,dc=example,dc=com` / `admin` | service user `uid=strangsible,ou=people,dc=example,dc=com` / `strangsible`                       |
| Keycloak (admin)                      | `admin` / `admin`                            | <http://127.0.0.1:10443> (console)                                                         |
| Keycloak (test users)                 | see table above (password = username)        | OIDC users mapped to Strangsible roles (`oauth` realm, client `strangsible` / `strangsible-secret`) |
| SSH nodes (node-1..node-4, 2201-2204) | `abc` / `node-1-password`..`node-4-password` | shared key in `docker-compose/ssh/` (loaded by `tests/stackload`)                          |
