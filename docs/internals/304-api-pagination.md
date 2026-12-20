---
id: int-api-pagination
title: 'List responses and pagination'
slug: /internals/api-pagination
---

# List responses and pagination

All list endpoints use one envelope:

```json
{
  "data": [{ "id": 99 }, { "id": 98 }],
  "_links": {
    "limit": 2,
    "has_more": true,
    "self": "...?limit=2&match=web-",
    "first": "...?limit=2&match=web-",
    "next": "...?limit=2&match=web-&cursor=...",
    "prev": "...?limit=2&match=web-&cursor=...",
    "next_qs": { "limit": "2", "match": "web-", "cursor": "..." },
    "prev_qs": { "limit": "2", "match": "web-", "cursor": "..." }
  }
}
```

- `data` is always an array.
- `next`/`prev` and their `*_qs` maps are empty when the page does not exist.
- `cursor` is opaque base64url JSON. Pass back `next_qs`/`prev_qs` unchanged; other query parameters are preserved.
- `limit` defaults to 50 (10 for host run history), caps at 200, and rejects non-positive or non-numeric values with `400`.
- `match` is a case-insensitive substring filter applied before pagination on host and playbook listings.
- Host entries include `last_run` and `last_runs` (by playbook), so clients do not need one request per host.

Affected listings: projects, secrets, hosts, playbooks, runs, tokens, hostkeys,
playbook runs, run tasks, host runs and host run tasks. Detail endpoints return a single object.

## Manual triggers

`POST .../playbooks/{playbook}/runs` queues a full run. `POST .../playbooks/{playbook}/hosts/{host}/runs` restricts it to the URL host. Both accept optional `comment`, `check` and `limit` (host-scoped ignores `limit`) and return `202` with `run_id`.
