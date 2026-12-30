// Shared API path builders and response parsing for every screen. The only
// API layout is the versioned, project-scoped one: there are no flat aliases
// and no global hosts/runs/stats/playbooks endpoints.

export const V1 = '/api/v1'

export function projectPath(project, resource = '') {
  const base = `${V1}/projects/${encodeURIComponent(project)}`
  return resource ? `${base}/${resource}` : base
}

export function playbookPath(project, playbook, resource = '') {
  const base = `${projectPath(project)}/playbooks/${encodeURIComponent(playbook)}`
  return resource ? `${base}/${resource}` : base
}

export function playbookHostPath(project, playbook, host, resource = '') {
  const base = `${playbookPath(project, playbook)}/hosts/${encodeURIComponent(host)}`
  return resource ? `${base}/${resource}` : base
}

export function playbookFilePath(project, playbook, kind) {
  return `${playbookPath(project, playbook)}/files/${encodeURIComponent(kind)}`
}

// Run details are always scoped by playbook, and optionally by host. The host
// form also works for a queued manual run because that run stores the host as
// its Ansible limit.
export function runApiPath(project, playbook, host, run) {
  const suffix = `runs/${encodeURIComponent(run)}`
  return host
    ? playbookHostPath(project, playbook, host, suffix)
    : playbookPath(project, playbook, suffix)
}

export function runStreamPath(project, playbook, host, run, after) {
  const query = { sse: 'true' }
  if (after !== undefined && after !== null && String(after) !== '') {
    query.after = String(after)
  }
  return buildHref(runApiPath(project, playbook, host, run), query)
}

export function buildHref(path, query) {
  if (!query) return path
  const params =
    query instanceof URLSearchParams ? query : new URLSearchParams()
  if (!(query instanceof URLSearchParams)) {
    for (const [k, v] of Object.entries(query)) {
      if (v) params.set(k, v)
    }
  }
  const qs = params.toString()
  return qs ? `${path}?${qs}` : path
}

// Run IDs are uint64 nanosecond timestamps (about 1.8e18), far beyond
// Number.MAX_SAFE_INTEGER. JSON.parse would round them and links would point
// at a different, nonexistent run. Quote long unsigned integer literals while
// leaving strings, negative numbers, and floats/exponents untouched.
function parseJSONWithStringIDs(text) {
  const safe = text.replace(
    /"(?:\\.|[^"\\])*"|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)/g,
    (match, num) =>
      num && num.length > 15 && /^\d+$/.test(num) ? `"${num}"` : match,
  )
  return JSON.parse(safe)
}

export function parseJSON(text) {
  return text ? parseJSONWithStringIDs(text) : null
}

export async function readJSON(res) {
  return parseJSON(await res.text())
}

export async function requestError(res) {
  try {
    const body = await readJSON(res)
    // Errors are RFC 9457 problem documents: prefer detail, then title,
    // then the bare status code.
    if (body?.detail) return new Error(body.detail)
    if (body?.title) return new Error(body.title)
  } catch {
    // Non-JSON error body: fall back to the status code.
  }
  return new Error(`HTTP ${res.status}`)
}

export async function apiJSON(url, { body, headers, ...init } = {}) {
  const res = await fetch(url, {
    ...init,
    headers:
      body !== undefined
        ? { 'Content-Type': 'application/json', ...headers }
        : headers,
    body:
      body !== undefined && typeof body !== 'string'
        ? JSON.stringify(body)
        : body,
  })
  if (!res.ok) throw await requestError(res)
  if (res.status === 204) return null
  return readJSON(res)
}

export function triggerRun(url, comment) {
  return apiJSON(url, {
    method: 'POST',
    body: comment ? { comment } : {},
  })
}

// List endpoints answer with { data: [...], _links: {...} }. Accept a bare
// array too so a stale mock or cached response cannot take down the UI.
export function asArray(value) {
  if (Array.isArray(value)) return value
  if (
    value !== null &&
    typeof value === 'object' &&
    Array.isArray(value.data)
  ) {
    return value.data
  }
  return []
}

export function asObject(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
    ? value
    : {}
}

export function normalizeHosts(value) {
  const byName = new Map()
  for (const h of asArray(value)) {
    if (!h?.name) continue
    // Hosts are scoped to one project now, but keep the last record of a
    // duplicate name instead of rendering two identical rows.
    byName.set(h.name, h)
  }
  return [...byName.values()]
}

export function normalizePlaybooks(value) {
  const list = Array.isArray(value)
    ? value
    : Array.isArray(value?.data)
      ? value.data
      : Object.values(asObject(value)).flatMap((pbs) => asArray(pbs))
  return list.map((pb) => {
    if (typeof pb === 'string') return { name: pb, playbook: '', inventory: '' }
    const hosts = Number(pb?.hosts)
    const failedHosts = Number(pb?.failed_hosts)
    const unreachableHosts = Number(pb?.unreachable_hosts)
    return {
      name: pb?.name ?? '',
      playbook: pb?.playbook ?? '',
      inventory: pb?.inventory ?? '',
      last_status: pb?.last_status ?? '',
      // Keep IDs as strings: they are uint64 timestamps and would be rounded
      // by Number(), producing a link to a different run.
      last_run_id: pb?.last_run_id ? String(pb.last_run_id) : '',
      last_run_at: pb?.last_run_at ?? null,
      hosts: Number.isFinite(hosts) ? hosts : 0,
      failed_hosts: Number.isFinite(failedHosts) ? failedHosts : 0,
      unreachable_hosts: Number.isFinite(unreachableHosts)
        ? unreachableHosts
        : 0,
    }
  })
}
