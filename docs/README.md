---
id: index
title: 'Documentation'
slug: /
---

# Documentation

This documentation follows the [Diátaxis](https://diataxis.fr/) framework:
practical guides to get started and solve specific goals, exhaustive reference
information, and an understanding of how Strangsible works under the hood.

## Strangsible Setup

- [Demo setup](./000-demo-setup.md) — the smallest possible Strangsible: one
  server, one project and a playbook that pushes a file into `/tmp/`.
- [Set up Base Strangsible Server](./101-howto-server-setup.md) — the real
  `server.yml`: database (PostgreSQL or SQLite), auth, workers, retention, TLS.
- [Set up an Ansible project](./102-howto-project-setup.md) — register a
  project and declare its playbooks.
- [Authentication overview](./103-howto-auth.md) — login backends, roles and
  group-to-role mapping.
- [Set up local authentication](./103-howto-local-auth.md) — create and manage
  local login accounts.
- [Set up OIDC authentication](./104-howto-oidc-auth.md) — OAuth2/OIDC login
  with group-to-role mapping.
- [Set up LDAP authentication](./105-howto-ldap-auth.md) — LDAP login with
  group-to-role mapping.
- [SSH overview](./106-howto-ssh.md) — the built-in transport, shared options
  and the three SSH guides.
- [Set up SSH host keys](106-howto-ssh-host-keys.md) - pre-signed certificates, manual
  approval, acceptance policies.
- [Set up SSH static deploy keys](107-howto-ssh-static-deploy-keys.md) - project keys, agent and
  password auth.
- [Set up SSH short-lived certificates](108-howto-ssh-short-lived-certificates.md) - user certificates
  from an internal CA or Vault.
- [Manage secrets](./109-howto-secrets.md) — store, rotate and consume
  secrets from playbooks.
- [Set up Vault secrets](./110-howto-vault-secrets.md) — Vault/OpenBao KV v2
  backend for secret values.
- [Leverage playbook facts](./111-howto-facts.md) — share stored per-host
  facts across runs with `external_facts`, with worked examples.
- [Troubleshoot sandboxing](./112-howto-sandbox-troubleshooting.md) — Landlock
  worker isolation and its allowlist parameters.

## Reference

- [Command line](./201-reference-cli.md) — `strangsible-server` help, serve and
  local user management.
- [server.yml](./202-reference-server-yml.md) — every server
  configuration key: settings, database, encryption, auth, roles, sandbox,
  retention, vault.
- [project.yml](./203-reference-project-yml.md) — project list,
  paths, template vars, git sync, retention, SSH keys.
- [.strangsible.yml](./204-reference-strangsible-yml.md) — playbooks,
  schedules, run options, templating.
- [SSH](./205-reference-ssh.md) — transport options and
  host-key policies.
- [Secrets](./206-reference-secrets.md) — endpoints, request fields and
  rotation settings.
- [HTTP API](./207-reference-api.md) — interactive Stoplight reference
  rendered from the OpenAPI document.
- [API error model](./999-problems.md) — RFC 9457 problem documents and their
  type URLs.

## Internals

- [Architecture](./internals/301-architecture.md) — processes, jobs, secrets,
  shutdown.
- [Code layout](./internals/302-code-layout.md) — package map.
- [Database schema](./internals/303-database-schema.md) — tables and
  relationships.
- [List responses and pagination](./internals/304-api-pagination.md) — list
  envelope and cursors.
- [Secret rotation](./internals/305-secret-rotation.md) — companions and
  lifecycle.

## HTTP API

The versioned API lives under `/api/v1` and powers both the web UI and
external integrations. Its interactive reference is rendered with Stoplight
Elements from the OpenAPI document generated with `make swag` — see the
[HTTP API reference](./207-reference-api.md).

Strangsible is GPL-3.0-or-later; see [LICENSE](https://github.com/kakwa/strangsible/blob/main/LICENSE).
