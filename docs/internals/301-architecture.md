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
        pm["projects: git checkout/sync/reload"]
        jm["worker/pool: worker supervision"]
        hk["housekeeping: retention, host cleanup"]
        sch["queue: scheduler + River client"]
    end

    subgraph worker["strangsible-server worker --socket ... (× workers per project)"]
        direction TB
        cpy["embedded CPython + Ansible"]
        ssh["SSH managers (one per playbook scope)"]
        rpc["HTTP/NDJSON over a unix socket"]
    end

    master -->|"HTTP/NDJSON stream"| worker
```

The master never runs Ansible. Each worker runs one playbook at a time, so `workers: N` allows N concurrent runs per project. The master and worker talk over a unix socket using HTTP (`GET /ping` every 10 seconds and `POST /run`, which streams newline-delimited JSON task outcomes as each task finishes followed by the final run result). Two failed pings replace a worker with exponential backoff; ten consecutive failures abandon the slot. Sandboxed workers are pinned to their project.

## Jobs and persistence

A job is a `(project, playbook)` pair with cron precedence **job → project → server**. The scheduler enqueues it in [River](https://github.com/riverqueue/river); the master consumes at most N runs per project. Manual `POST .../runs` requests create the same queued record with an optional comment and `--limit`. River stores queue metadata only; the applier reads the host pattern from the run record, persists each task result to `store` (GORM) as it streams back from the worker, and finalizes the run recap when Ansible finishes. Run and task endpoints can stream live updates over Server-Sent Events (`?sse=true` or `Accept: text/event-stream`).

| Record       | Contents                                                                     |
| ------------ | ---------------------------------------------------------------------------- |
| `Run`        | Project, playbook, comment, host limit, times, exit code, host counts, state |
| `HostRun`    | Per-run recap counts                                                         |
| `TaskResult` | Append-only per-run host × task history                                      |
| `TaskState`  | Latest state per host/task; internal                                         |
| `Host`       | Project/name/playbook/inventory identity, last status, latest facts          |

Housekeeping prunes finished runs and stale hosts with per-project overrides. Git hooks re-sync a checkout and reload `.strangsible.yml`; the scheduler picks changes up in about 10 seconds. SSH managers pool connections per playbook scope across runs.

## Secrets

Secrets are resolved when a project configuration is loaded or reloaded:
`{{ .Secrets.<name> }}` in the templated fields of `.strangsible.yml`
substitutes the secret's current value from the store. A missing secret is a
load error. Both the master and the worker resolve them from the store on
their side; values never cross the master→worker RPC path and are not written
to disk by the run workflow. Secret values are always encrypted at rest.

## Shutdown

`SIGINT`/`SIGTERM` stops the scheduler and maintenance loops, drains River for up to 10 minutes, stops workers, then closes the store. HTTP stops in parallel with a 5-second grace. The embedded runner blocks Ansible's SIGINT/SIGTERM handler replacement so Go keeps control. `SIGKILL` aborts immediately.
