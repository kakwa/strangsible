---
id: howto-ssh-host-keys
title: 'Set up static SSH host keys'
---

# Set up static SSH host keys

Before connecting, Strangsible verifies the host's SSH host key. For fleet-scale
deployments, see [SSH host certificates](./108-howto-ssh-host-certificates.md)
(`ca` policy). This page covers static host key policies: manual approval
(`api`), `known_hosts`, TOFU (`auto`, trust on first use), and `insecure`.

## Acceptance policies

The `host_key_policy` option decides what happens when an SSH host key is
unknown or changes:

| Policy          | Behavior                                                                                         |
| --------------- | ------------------------------------------------------------------------------------------------ |
| `api` (default) | Unknown SSH host keys become pending and block the connection; changed keys are rejected.        |
| `known_hosts`   | Strict check against the `known_hosts_file` of the referenced `ssh.host_cas` entry (`host_key`). |
| `ca`            | Trust SSH host certificates signed by the `ca_files` of the referenced entry (`host_key`).       |
| `auto`          | Trust on first use (TOFU): trust the first SSH host key, reject later changes.                   |
| `insecure`      | Accept any SSH host key; development only.                                                       |

Trust decisions live in the database, per project, and are shared by all its
playbooks. The `known_hosts` and `ca` policies require `host_key`; the other
policies reject it.

## Manual approval in the UI

With the default `api` policy, unknown SSH host keys become pending and block
the connection until approved. Approve or reject them in the UI, or through the
API:

```text
GET   /api/v1/projects/{project}/hostkeys
PATCH /api/v1/projects/{project}/hosts/{host}
```

The PATCH body is JSON Patch; set `status` to `approved` or `rejected`. An
optional `fingerprint` must match the pending key. Changed keys are rejected.
