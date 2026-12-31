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

- [Set up Base Strangsible Server](./101-howto-server-setup.md): the real
  `server.yml`: database (PostgreSQL or SQLite), auth, workers, retention, TLS.
- [Set up an Ansible project](./102-howto-project-setup.md): register a
  project and declare its playbooks.
- [Authentication overview](./103-howto-auth.md): login backends, roles and
  group-to-role mapping.
- [Set up local authentication](./104-howto-local-auth.md): create and manage
  local login accounts.
- [Set up OIDC authentication](./105-howto-oidc-auth.md): OAuth2/OIDC login
  with group-to-role mapping.
- [Set up LDAP authentication](./106-howto-ldap-auth.md): LDAP login with
  group-to-role mapping.
- [SSH set up](./107-howto-ssh.md): shared options and the four SSH guides.
- [Set up static SSH host keys](./109-howto-ssh-host-keys.md): manual approval,
  `known_hosts`, TOFU (`auto`), and `insecure` modes.
- [Set up SSH host certificates](./108-howto-ssh-host-certificates.md):
  pre-signed host certificates using a host CA.
- [Set up SSH static deploy keys](./110-howto-ssh-static-deploy-keys.md):
  project keys, agent and password auth.
- [Set up SSH short-lived certificates](./111-howto-ssh-short-lived-certificates.md):
  user certificates from an internal CA.
- [Manage secrets](./112-howto-secrets.md): store secrets and reference
  them in project configuration.
- [Leverage playbook facts](./113-howto-facts.md): share stored per-host
  facts across runs with `external_facts`, with worked examples.
- [Troubleshoot sandboxing](./114-howto-sandbox-troubleshooting.md): Landlock
  worker isolation and its allowlist parameters.

## Deployment Examples

- [Demo setup](./000-demo-setup.md): the smallest possible Strangsible: one
  server, one project and a playbook that pushes a file into `/tmp/`.
- [Toward a production setup](./002-base-prod-setup.md): real-world example
  with packages, PostgreSQL, GitHub integration, multi-project configuration,
  and SSH certificates.

## Reference

- [Command line](./201-reference-cli.md): `strangsible-server` help, serve and
  local user management.
- [server.yml](./202-reference-server-yml.md): every server
  configuration key: settings, database, encryption, auth, roles, sandbox,
  retention.
- [project.yml](./203-reference-project-yml.md): project list,
  paths, template vars, git sync, retention, SSH keys.
- [.strangsible.yml](./204-reference-strangsible-yml.md): playbooks,
  schedules, run options, templating.
- [SSH](./205-reference-ssh.md): transport options and
  host-key policies.
- [Secrets](./206-reference-secrets.md): endpoints and request
  fields.
- [HTTP API](./207-reference-api.md): interactive Stoplight reference
  rendered from the OpenAPI document.
- [List responses and pagination](./internals/304-api-pagination.md): list
  envelope and cursors.
- [API error model](./999-problems.md): RFC 9457 problem documents and their
  type URLs.

## Internals

- [Architecture](./internals/301-architecture.md): processes, jobs, secrets,
  shutdown.
- [Code layout](./internals/302-code-layout.md): package map.
- [Database schema](./internals/303-database-schema.md): tables and
  relationships.
- [Development](./internals/305-development.md): Makefile targets and the
  Podman/Docker dev dependency stack.

## HTTP API

The versioned API lives under `/api/v1` and powers both the web UI and
external integrations. Its interactive reference is rendered with Stoplight
Elements from the OpenAPI document generated with `make swag`: see the
[HTTP API reference](./207-reference-api.md).

Strangsible is GPL-3.0-or-later; see [LICENSE](https://github.com/kakwa/strangsible/blob/main/LICENSE).
