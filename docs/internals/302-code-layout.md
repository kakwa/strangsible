---
id: int-code-layout
title: 'Code layout'
slug: /internals/code-layout
---

# Code layout

Go uses an MVC-style split: `api` is HTTP, `controller` is application logic, `model` is persistence. UI assets are embedded in the server binary.

```text
.
├── api/                HTTP handlers, auth middleware, routes, OpenAPI
│   └── docs/                         generated Swagger spec and OpenAPI assets
├── auth/               accounts, sessions, tokens, roles, LDAP/OAuth2
├── cmd/                CLI entrypoints
│   └── strangsible-server/              serve/worker commands, user provisioning, shutdown
├── config/             YAML loading, validation and sample files
├── controller/         application logic, one package per subsystem
│   ├── ansible_playbook_wrapper/     embedded CPython runner, output/result recording
│   ├── housekeeping/                 retention, host cleanup, rotation
│   ├── jobmanager/                   worker pool supervision
│   ├── jobprotocol/                  master/worker RPC types
│   ├── jobqueue/                     cron and River queue reconciliation
│   ├── jobworker/                    worker-side JSON-RPC
│   ├── project_manager/              git checkouts and config reload via go-git
│   ├── sandbox/                      Landlock worker isolation
│   └── ssh/                          SSH managers, certificates, host-key policies
├── docker-compose/     local dependency stack (Vault, PostgreSQL, LDAP, Keycloak, SSH)
│   ├── keycloak/                     OIDC realm configuration
│   ├── ldap/                         OpenLDAP certs and seed LDIF
│   ├── ssh/                          simulated SSH nodes and deploy key
│   └── vault/                        Vault dev-server init script
├── docs/               documentation and docs site
│   ├── internals/                    architecture, schema and API design notes
│   └── website/                      Docusaurus site
├── model/              GORM store and persistence types
├── scripts/            dev helpers (schema dump, CPython cgo flags, test deps)
├── tests/              integration tests, fixtures and demo configs
│   ├── config/                       test .strangsible.yml
│   ├── demo/                         demo project inventory and playbook
│   ├── integration/                  per-package integration suites
│   ├── sandbox/                      Landlock validation playbook
│   ├── seed/                         database seeding tool
│   ├── ssh/                          SSH test project
│   ├── stackload/                    compose-stack dataset loader
│   ├── stack-multi/                  multi-host demo project
│   ├── stack-single/                 single-host failing demo project
│   └── testutil/                     DB, Vault and JSON test helpers
├── ui/                 React + Mantine (Vite, go:embed)
│   ├── cypress/                      end-to-end tests
│   ├── public/                       static assets
│   └── src/                          React source
└── utils/              shared helpers
    ├── cipher/                       AES-GCM at-rest encryption (`strangsible:` prefix)
    ├── logging/                      zap logger and GORM logger
    ├── redact/                       secret masking
    └── vault/                        AppRole and KV/SSH helpers
```

Responsibilities:

- **`api`** handles routing, auth, request/response types, pagination and OpenAPI.
- **`jobqueue`** reconciles cron into River jobs; **`jobmanager`** supervises workers; **`jobworker`** executes a run on the worker side.
- **`ansible_playbook_wrapper`** embeds CPython/Ansible and records output and task results.
- **`project_manager`** performs git operations with go-git and reloads project config.
- **`ssh`** builds one manager per playbook scope with certificate and host-key providers.
- **`model`** is the only database layer; **`utils/vault`** is shared by vault secrets and SSH certificates.
- **`utils/cipher`** encrypts secret values and SSH key material at rest (AES-GCM, `strangsible:`-prefixed); **`model`** applies it on read and write. The key is required in `server.yml`.
- **`config`** loads and validates YAML and resolves relative paths.

See [architecture](./301-architecture.md), [database schema](./303-database-schema.md) and [API pagination](./304-api-pagination.md).
