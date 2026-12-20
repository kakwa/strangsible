---
id: int-architecture
title: 'Architecture'
slug: /internals/architecture
---

# Architecture

## Process model

```mermaid
flowchart TB
    subgraph master["strangsible-server serve (master)"]
        direction TB
        http["config, HTTP (/api/v1, UI, Swagger)"]
        pm["project_manager: git checkout/sync/reload"]
        jm["jobmanager: worker supervision"]
        hk["housekeeping: retention, host cleanup"]
        sch["scheduler + River client"]
    end

    subgraph worker["strangsible-server worker --socket ... (× workers per project)"]
        direction TB
        cpy["embedded CPython + Ansible"]
        ssh["SSH managers (one per playbook scope)"]
        rpc["JSON-RPC over a unix socket"]
    end

    master -->|"net/rpc JSON"| worker
```

The master never runs Ansible. Each worker runs one playbook at a time, so `workers: N` allows N concurrent runs per project. The protocol is `net/rpc` JSON: `Worker.Ping` every 10 seconds and `Worker.RunPlaybook`. Two failed pings replace a worker with exponential backoff; ten consecutive failures abandon the slot. Sandboxed workers are pinned to their project.

## Jobs and persistence

A job is a `(project, playbook)` pair with cron precedence **job → project → server**. The scheduler enqueues it in [River](https://github.com/riverqueue/river); the master consumes at most N runs per project. Manual `POST .../runs` requests create the same queued record with an optional comment and `--limit`. River stores queue metadata only; the applier reads the host pattern from the run record, parses output and writes results through `store` (GORM).

| Record       | Contents                                                                     |
| ------------ | ---------------------------------------------------------------------------- |
| `Run`        | Project, playbook, comment, host limit, times, exit code, host counts, state |
| `HostRun`    | Per-run recap counts                                                         |
| `TaskResult` | Append-only per-run host × task history                                      |
| `TaskState`  | Latest state per host/task; internal                                         |
| `Host`       | Project/name/playbook/inventory identity, last status, latest facts          |

Housekeeping prunes finished runs and stale hosts with per-project overrides. Git hooks re-sync a checkout and reload `.strangsible.yml`; the scheduler picks changes up in about 10 seconds. SSH managers pool connections per playbook scope across runs.

## Secrets

Only secret names cross the master→worker RPC path. The workflow resolves them from the project's store, writes a per-run `0600` file, passes it to Ansible and then deletes it. A missing name fails the run before any task starts. Ansible receives one `strangsible_secrets` dictionary; JSON objects/arrays are passed structured.

Because `--diff` is always on, the worker anonymizes every value of every
resolved secret — the current one and the ones a rotation replaced — and each
string leaf of structured values before replying. Masking covers task
diffs/errors, facts and the 4 KiB failure tail; the full transcript is never
retained. Secret values are always encrypted at rest.

## Shutdown

`SIGINT`/`SIGTERM` stops the scheduler and maintenance loops, drains River for up to 10 minutes, stops workers, then closes the store. HTTP stops in parallel with a 5-second grace. The embedded runner blocks Ansible's SIGINT/SIGTERM handler replacement so Go keeps control. `SIGKILL` aborts immediately.
