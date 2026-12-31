// Mock strangsible API for the Cypress e2e suite.
//
// Serves the production build in dist/ (with SPA fallback) plus fixed fixture
// data for the versioned, project-scoped API. There are deliberately no
// flat /api/* aliases: an unknown path answers 404, just like the real server
// after the API rework. Mock-only reset hooks under /api/v1/_mock/ restore
// stateful fixtures between tests.

import { createServer } from 'node:http'
import { readFile, stat } from 'node:fs/promises'
import { createHash, randomBytes } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const here = path.dirname(fileURLToPath(import.meta.url))
// `make ui-coverage` builds the instrumented app into dist-coverage so the
// regular dist/ bundle stays uninstrumented.
const dist = path.join(here, '..', '..', process.env.MOCK_DIST || 'dist')
const PORT = process.env.MOCK_PORT ? Number(process.env.MOCK_PORT) : 18090

const now = Date.now()
const webhookKeys = {}
const iso = (msAgo) => new Date(now - msAgo).toISOString()
const MIN = 60_000
const HOUR = 3_600_000
const V1 = '/api/v1'

let nextRunID = 45
let nextTaskID = 9000
const runSubscribers = new Map() // string(runID) -> Set<() => void>

function notifyRun(id) {
  const subs = runSubscribers.get(String(id))
  if (!subs) return
  for (const fn of [...subs]) fn()
}

function wantsSSE(req, url) {
  if (url.searchParams.has('sse')) {
    const raw = (url.searchParams.get('sse') || '').trim().toLowerCase()
    if (raw === '' || raw === 'true' || raw === '1') return true
    if (raw === 'false' || raw === '0') return false
    return null
  }
  return String(req.headers.accept || '')
    .toLowerCase()
    .includes('text/event-stream')
}

function isTerminalState(state) {
  return state !== 'queued' && state !== 'running'
}

function streamRun(req, res, url, id, host, includeRun) {
  const rawAfter = url.searchParams.get('after')
  const afterParam = rawAfter ? Number(rawAfter) : 0
  if (rawAfter && (!Number.isFinite(afterParam) || afterParam < 0)) {
    return json(res, 400, { error: `invalid after parameter "${rawAfter}"` })
  }
  const rawLastID = req.headers['last-event-id']
  const lastEventID = rawLastID ? Number(rawLastID) : 0
  let lastTaskID = Math.max(
    afterParam,
    Number.isFinite(lastEventID) ? lastEventID : 0,
  )

  res.writeHead(200, {
    'Content-Type': 'text/event-stream',
    'Cache-Control': 'no-cache',
    Connection: 'keep-alive',
    'X-Accel-Buffering': 'no',
  })

  let lastRunJSON = ''
  let closed = false

  const writeEvent = (event, data, eventID = '') => {
    if (closed) return
    let chunk = ''
    if (eventID) chunk += `id: ${eventID}\n`
    if (event) chunk += `event: ${event}\n`
    chunk += `data: ${JSON.stringify(data)}\n\n`
    res.write(chunk)
  }

  const key = String(id)
  const flush = () => {
    if (closed) return true
    const detail = RUN_DETAILS.get(key)
    if (!detail) {
      closed = true
      res.end()
      return true
    }
    const meta = { ...detail }
    delete meta.tasks
    if (includeRun) {
      const encoded = JSON.stringify(meta)
      if (encoded !== lastRunJSON) {
        writeEvent('run', meta)
        lastRunJSON = encoded
      }
    }
    for (const task of RUN_TASKS[key] || []) {
      const tid = Number(task.id)
      if (tid <= lastTaskID) continue
      lastTaskID = tid
      if (host && task.host !== host) continue
      writeEvent('task', task, String(task.id))
    }
    if (isTerminalState(detail.state)) {
      writeEvent('done', meta)
      closed = true
      res.end()
      return true
    }
    return false
  }

  if (flush()) return

  if (!runSubscribers.has(key)) runSubscribers.set(key, new Set())
  const listener = () => {
    if (flush()) {
      runSubscribers.get(key)?.delete(listener)
    }
  }
  runSubscribers.get(key).add(listener)
  req.on('close', () => {
    closed = true
    runSubscribers.get(key)?.delete(listener)
  })
}

const PLAYBOOKS = {
  alpha: [
    {
      name: 'web',
      playbook: 'playbooks/web.yml',
      inventory: 'inventory/hosts',
      last_status: 'ok',
      last_run_id: 42,
      last_run_at: iso(30 * MIN),
      hosts: 2,
      failed_hosts: 0,
    },
    {
      name: 'common',
      playbook: 'playbooks/common.yml',
      inventory: 'inventory/hosts',
      last_status: 'ok',
      last_run_id: 41,
      last_run_at: iso(3 * HOUR),
      hosts: 5,
      failed_hosts: 1,
    },
  ],
  beta: [
    {
      name: 'databases',
      playbook: 'playbooks/db.yml',
      inventory: 'inventory/db',
      last_status: 'failed',
      last_run_id: 44,
      last_run_at: iso(10 * MIN),
      hosts: 1,
      failed_hosts: 1,
    },
    {
      name: 'bootstrap',
      playbook: 'playbooks/bootstrap.yml',
      inventory: 'inventory/db',
    },
  ],
}

// File contents served by the playbook-file endpoint. The keys mirror the
// playbook metadata above so clicking a path in the UI has something real to
// render in the code block.
const FILE_CONTENTS = {
  'alpha/web/playbook':
    '- name: Configure web\n  hosts: webservers\n  become: true\n  tasks:\n    - name: Install nginx\n      ansible.builtin.package:\n        name: nginx\n        state: present\n',
  'alpha/web/inventory':
    '[webservers]\nweb-01 ansible_host=10.0.1.10\nweb-02 ansible_host=10.0.1.11\n',
  'alpha/common/playbook': '- name: Common setup\n  hosts: all\n  tasks: []\n',
  'alpha/common/inventory': '[all]\nweb-01\nweb-02\n',
  'beta/databases/playbook':
    '- name: Configure databases\n  hosts: databases\n  tasks: []\n',
  'beta/databases/inventory': '[databases]\ndb-01 ansible_host=10.0.2.10\n',
  'beta/bootstrap/playbook':
    '- name: Bootstrap hosts\n  hosts: all\n  tasks: []\n',
  'beta/bootstrap/inventory': '[all]\ndb-01\nadhoc-01\n',
}

const PROJECTS = [
  {
    id: 1,
    name: 'alpha',
    path: './ansible',
    playbooks: PLAYBOOKS.alpha.map((pb) => ({ name: pb.name })),
  },
  {
    id: 2,
    name: 'beta',
    path: './edge-ansible',
    playbooks: PLAYBOOKS.beta.map((pb) => ({ name: pb.name })),
  },
]

// Hosts exist only while they appear in a playbook recap; a host that stops
// being seen is pruned, so there is no "disappeared" state in the fixtures.
const HOSTS = {
  alpha: [
    {
      target: 'alpha',
      name: 'web-01',
      ip: '10.0.1.10',
      user: 'deploy',
      groups: ['webservers', 'prod'],
      first_seen_at: iso(24 * HOUR),
      last_seen_at: iso(30 * MIN),
      last_run_at: iso(30 * MIN),
      last_status: 'changed',
      last_change_at: iso(30 * MIN),
      facts: {
        ansible_hostname: 'web-01',
        ansible_os_family: 'Debian',
        ansible_default_ipv4: { address: '10.0.1.10' },
      },
    },
    {
      target: 'alpha',
      name: 'web-02',
      ip: '10.0.1.11',
      user: 'deploy',
      groups: ['webservers'],
      first_seen_at: iso(24 * HOUR),
      last_seen_at: iso(HOUR),
      last_run_at: iso(HOUR),
      last_status: 'ok',
    },
  ],
  beta: [
    {
      target: 'beta',
      name: 'db-01',
      ip: '10.0.2.20',
      groups: ['databases'],
      first_seen_at: iso(24 * HOUR),
      last_seen_at: iso(10 * MIN),
      last_run_at: iso(10 * MIN),
      last_status: 'failed',
    },
    {
      target: 'beta',
      name: 'adhoc-01',
      first_seen_at: iso(HOUR),
      last_seen_at: iso(20 * MIN),
      last_run_at: iso(20 * MIN),
      last_status: 'changed',
      last_change_at: iso(20 * MIN),
    },
  ],
}

// Runs are keyed by project/playbook/host: there is no global host-run endpoint.
const HOST_RUNS = {
  'alpha/web/web-01': [
    {
      run_id: 3,
      host: 'web-01',
      playbook: 'web',
      started_at: iso(30 * MIN),
      duration_ms: 3800,
      exit_code: 0,
      success: true,
      status: 'changed',
      ok: 12,
      changed: 3,
      failed: 0,
      unreachable: 0,
      skipped: 1,
      rescued: 0,
      ignored: 0,
    },
  ],
  'alpha/common/web-01': [
    {
      run_id: 1,
      host: 'web-01',
      playbook: 'common',
      started_at: iso(3 * HOUR),
      duration_ms: 2100,
      exit_code: 0,
      success: true,
      status: 'ok',
      ok: 8,
      changed: 0,
      failed: 0,
      unreachable: 0,
      skipped: 0,
      rescued: 0,
      ignored: 0,
    },
  ],
  'alpha/web/web-02': [
    {
      run_id: 3,
      host: 'web-02',
      playbook: 'web',
      started_at: iso(30 * MIN),
      duration_ms: 3800,
      exit_code: 0,
      success: true,
      status: 'ok',
      ok: 7,
      changed: 0,
      failed: 0,
      unreachable: 0,
      skipped: 0,
      rescued: 0,
      ignored: 0,
    },
  ],
  'beta/databases/db-01': [
    {
      run_id: 4,
      host: 'db-01',
      playbook: 'databases',
      started_at: iso(10 * MIN),
      duration_ms: 5000,
      exit_code: 2,
      success: false,
      status: 'failed',
      ok: 4,
      changed: 0,
      failed: 2,
      unreachable: 0,
      skipped: 5,
      rescued: 0,
      ignored: 0,
    },
  ],
  'beta/bootstrap/db-01': [
    {
      run_id: 2,
      host: 'db-01',
      playbook: 'bootstrap',
      started_at: iso(2 * HOUR),
      duration_ms: 9000,
      exit_code: 0,
      success: true,
      status: 'changed',
      ok: 5,
      changed: 1,
      failed: 0,
      unreachable: 0,
      skipped: 0,
      rescued: 0,
      ignored: 0,
    },
  ],
  // The host is absent from the first playbook's inventory, but has runs in
  // the second one. Used to verify automatic playbook selection.
  'beta/bootstrap/adhoc-01': [
    {
      run_id: 5,
      host: 'adhoc-01',
      playbook: 'bootstrap',
      started_at: iso(20 * MIN),
      duration_ms: 4200,
      exit_code: 0,
      success: true,
      status: 'changed',
      ok: 4,
      changed: 1,
      failed: 0,
      unreachable: 0,
      skipped: 0,
      rescued: 0,
      ignored: 0,
    },
  ],
}

// The hosts endpoint carries the newest recap per playbook so clients can
// filter hosts without one run request per row. Derive it from the same run
// fixtures used by the playbook/host run endpoints.
function withLastRuns(project, hosts) {
  return hosts.map((host) => {
    const runs = []
    const prefix = `${project}/`
    for (const [key, history] of Object.entries(HOST_RUNS)) {
      if (!key.startsWith(prefix)) continue
      const [, playbook, name] = key.split('/')
      if (name !== host.name) continue
      for (const run of history) {
        runs.push({ ...run, target: project, playbook })
      }
    }
    runs.sort((a, b) => b.run_id - a.run_id)
    const lastRuns = {}
    for (const run of runs) {
      if (!lastRuns[run.playbook]) lastRuns[run.playbook] = run
    }
    return {
      ...host,
      ...(runs.length ? { last_run: runs[0] } : {}),
      ...(Object.keys(lastRuns).length ? { last_runs: lastRuns } : {}),
    }
  })
}

// Project-level runs are the records shown on the Playbooks screen. Their
// per-task results (including diffs and errors) live in RUN_TASKS below.
const PROJECT_RUNS = {
  alpha: [
    {
      id: 42,
      playbook: 'web',
      started_at: iso(30 * MIN),
      finished_at: iso(30 * MIN - 3800),
      duration_ms: 3800,
      exit_code: 0,
      success: true,
      state: 'completed',
      hosts: 2,
      failed_hosts: 0,
    },
    {
      id: 41,
      playbook: 'common',
      started_at: iso(3 * HOUR),
      finished_at: iso(3 * HOUR - 2100),
      duration_ms: 2100,
      exit_code: 2,
      success: false,
      state: 'completed',
      hosts: 5,
      failed_hosts: 1,
      error:
        'ssh connection failure: ansible-playbook exited with code 2; last output:\n' +
        '[WARNING]: Unable to parse inventory\n' +
        'fatal: [web-01]: UNREACHABLE! => {"msg": "ssh: handshake failed"}\n' +
        'PLAY RECAP *********************************************************************',
    },
  ],
  beta: [
    {
      id: 44,
      playbook: 'databases',
      started_at: iso(10 * MIN),
      finished_at: iso(10 * MIN - 5000),
      duration_ms: 5000,
      exit_code: 2,
      success: false,
      state: 'completed',
      hosts: 1,
      failed_hosts: 1,
    },
  ],
}

// Playbook-scoped run lists are derived from the project fixtures; manual
// POSTs add to these arrays so the UI immediately sees what it just queued.
const PLAYBOOK_RUNS = {}
const RUN_DETAILS = new Map()
for (const [project, runs] of Object.entries(PROJECT_RUNS)) {
  for (const run of runs) {
    const scopedKey = `${project}/${run.playbook}`
    ;(PLAYBOOK_RUNS[scopedKey] ||= []).push(run)
    RUN_DETAILS.set(String(run.id), {
      ...run,
      target: project,
      check: false,
      comment: '',
      limit: '',
    })
  }
}

// Host recaps refer to the same playbook runs, so their detail/task URLs must
// resolve too even when the project fixture has no aggregate record.
for (const [key, runs] of Object.entries(HOST_RUNS)) {
  const [project, playbook, host] = key.split('/')
  for (const run of runs) {
    if (RUN_DETAILS.has(String(run.run_id))) continue
    RUN_DETAILS.set(String(run.run_id), {
      id: run.run_id,
      target: project,
      playbook,
      started_at: run.started_at,
      finished_at: run.started_at,
      duration_ms: run.duration_ms,
      exit_code: run.exit_code,
      success: run.success,
      state: 'completed',
      hosts: 1,
      failed_hosts: run.failed,
      host,
      limit: host,
    })
  }
}

// Run 41 exercises the "no pagination in the UI" path: its detail payload must
// carry every task, not just the first API page.
const MANY_RUN_TASKS = Array.from({ length: 204 }, (_, index) => ({
  id: 4110 + index,
  run_id: 41,
  host: 'web-01',
  task: `Check service ${index + 1}`,
  status: 'ok',
  finished_at: iso(3 * HOUR),
}))

const RUN_TASKS = {
  42: [
    {
      id: 4201,
      run_id: 42,
      host: 'web-01',
      task: 'Install nginx',
      status: 'changed',
      diff: '--- before\n+++ after\n@@ -1 +1 @@\n-absent\n+present',
      finished_at: iso(30 * MIN),
    },
    {
      id: 4202,
      run_id: 42,
      host: 'web-02',
      task: 'Install nginx',
      status: 'ok',
      finished_at: iso(30 * MIN),
    },
    {
      id: 4203,
      run_id: 42,
      host: 'web-01',
      task: 'Start nginx',
      status: 'ok',
      finished_at: iso(30 * MIN),
    },
    {
      id: 4204,
      run_id: 42,
      host: 'web-01',
      task: 'Reload nginx',
      status: 'skipped',
      finished_at: iso(30 * MIN),
    },
  ],
  41: [
    {
      id: 4101,
      run_id: 41,
      host: 'web-01',
      task: 'Configure sudoers',
      status: 'failed',
      error: 'Task failed: connection closed',
      finished_at: iso(3 * HOUR),
    },
    ...MANY_RUN_TASKS,
  ],
  44: [
    {
      id: 4401,
      run_id: 44,
      host: 'db-01',
      task: 'Start PostgreSQL',
      status: 'failed',
      error: 'Task failed: database unreachable',
      finished_at: iso(10 * MIN),
    },
  ],
  4: [
    {
      id: 401,
      run_id: 4,
      host: 'db-01',
      task: 'Start PostgreSQL',
      status: 'failed',
      error: 'database unreachable',
      finished_at: iso(10 * MIN),
    },
  ],
  3: [
    {
      id: 301,
      run_id: 3,
      host: 'web-01',
      task: 'Install nginx',
      status: 'changed',
      diff: '--- before\n+++ after\n@@ -1 +1 @@\n-absent\n+present',
      finished_at: iso(30 * MIN),
    },
    {
      id: 302,
      run_id: 3,
      host: 'web-02',
      task: 'Install nginx',
      status: 'ok',
      finished_at: iso(30 * MIN),
    },
  ],
  1: [
    {
      id: 101,
      run_id: 1,
      host: 'web-01',
      task: 'Configure ntp',
      status: 'ok',
      finished_at: iso(3 * HOUR),
    },
  ],
}

// Snapshots of the mutable run fixtures. Cypress shares one mock process
// across specs, so a trigger in one spec must not change the fixtures seen by
// the next one.
const clone = (value) => JSON.parse(JSON.stringify(value))
const BASE_PLAYBOOKS = clone(PLAYBOOKS)
const BASE_PLAYBOOK_RUNS = clone(PLAYBOOK_RUNS)
const BASE_HOST_RUNS = clone(HOST_RUNS)
const BASE_RUN_DETAILS = clone([...RUN_DETAILS])
const BASE_RUN_TASKS = clone(RUN_TASKS)

function resetRuns() {
  for (const [key, list] of Object.entries(BASE_PLAYBOOKS)) {
    PLAYBOOKS[key].splice(0, PLAYBOOKS[key].length, ...clone(list))
  }
  for (const key of Object.keys(PLAYBOOK_RUNS)) delete PLAYBOOK_RUNS[key]
  Object.assign(PLAYBOOK_RUNS, clone(BASE_PLAYBOOK_RUNS))
  for (const key of Object.keys(HOST_RUNS)) delete HOST_RUNS[key]
  Object.assign(HOST_RUNS, clone(BASE_HOST_RUNS))
  RUN_DETAILS.clear()
  for (const [id, detail] of BASE_RUN_DETAILS)
    RUN_DETAILS.set(id, clone(detail))
  for (const key of Object.keys(RUN_TASKS)) delete RUN_TASKS[key]
  Object.assign(RUN_TASKS, clone(BASE_RUN_TASKS))
  nextRunID = 45
  nextTaskID = 9000
  runSubscribers.clear()
}

const HOSTKEY_FIXTURES = [
  {
    project: 'alpha',
    host: '10.0.1.10',
    fingerprint: 'SHA256:mock-alpha-key',
    public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAlpha',
    status: 'pending',
    first_seen: iso(5 * MIN),
  },
  {
    project: 'beta',
    host: '10.0.2.20',
    fingerprint: 'SHA256:mock-beta-key',
    public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBeta',
    status: 'pending',
    first_seen: iso(HOUR),
  },
]
let hostkeys = HOSTKEY_FIXTURES.map((k) => ({ ...k }))

// Stored SSH private keys, per project. The material stays in the mock
// only so the fingerprint can be derived; like the real API, responses expose
// names and fingerprints only.
const SSH_KEY_FIXTURES = [
  {
    project: 'alpha',
    name: 'deploy',
    private_key:
      '-----BEGIN OPENSSH PRIVATE KEY-----\nmock-deploy-key-material\n-----END OPENSSH PRIVATE KEY-----\n',
  },
]
const mockFingerprint = (material) =>
  `SHA256:${createHash('sha256').update(material).digest('base64').replace(/=+$/, '')}`

let sshKeys = new Map() // "project" -> [{ name, fingerprint, private_key, passphrase }]

function resetSSHKeys() {
  sshKeys = new Map()
  for (const f of SSH_KEY_FIXTURES) {
    const bucket = f.project
    if (!sshKeys.has(bucket)) sshKeys.set(bucket, [])
    sshKeys
      .get(bucket)
      .push({ ...f, fingerprint: mockFingerprint(f.private_key) })
  }
}
resetSSHKeys()

// --- secrets ---------------------------------------------------------------
//
// The API never returns secret values, so the mock stores names and metadata
// only. alpha is seeded with two secrets; beta starts empty for the
// empty-state spec.
const SECRET_FIXTURES = [
  { project: 'alpha', name: 'db_creds' },
  { project: 'alpha', name: 'api_token' },
]

let secrets = new Map() // "project" -> [{ name, type, path, updated_at }]

function resetSecrets() {
  secrets = new Map()
  for (const f of SECRET_FIXTURES) {
    const bucket = f.project
    if (!secrets.has(bucket)) secrets.set(bucket, [])
    secrets.get(bucket).push({
      name: f.name,
      type: 'internal',
      path: `secret/data/projects/${f.project}/${f.name}`,
      updated_at: new Date(Date.now() - HOUR).toISOString(),
    })
  }
}
resetSecrets()

function projectExists(project) {
  return PROJECTS.some((c) => c.name === project)
}

function projectDetail(project) {
  const found = PROJECTS.find((c) => c.name === project)
  if (!found) return null
  return {
    ...found,
    playbooks: PLAYBOOKS[project] || found.playbooks,
  }
}

// --- auth ------------------------------------------------------------------
//
// With a user configured, every /api/v1/* request needs a valid session
// cookie except health, login, logout and me. The single account is
// admin/secret. User tokens are global: one token works against every project.

const SESSION_COOKIE = 'strangsible_session'
const USERS = { admin: 'secret' }
const SESSION_TTL_MS = 12 * HOUR
const sessions = new Map() // token -> { username, expires }
const TOKEN_PREFIX = 'ust_'
const tokens = new Map() // raw -> { name, owner, prefix, ... }

function parseCookies(header) {
  const out = {}
  for (const part of (header || '').split(';')) {
    const i = part.indexOf('=')
    if (i > 0)
      out[part.slice(0, i).trim()] = decodeURIComponent(
        part.slice(i + 1).trim(),
      )
  }
  return out
}

function sessionOf(req) {
  const tok = parseCookies(req.headers.cookie)[SESSION_COOKIE]
  if (!tok || !sessions.has(tok)) return null
  const s = sessions.get(tok)
  if (Date.now() > s.expires) {
    sessions.delete(tok)
    return null
  }
  return s
}

function bearerOf(req) {
  const auth = req.headers.authorization || ''
  const x = req.headers['x-strangsible-token']
  const header = x && !auth ? `Bearer ${x}` : auth
  const m = header.match(/^Bearer (.+)$/)
  return m ? m[1] : null
}

function identityOf(req) {
  const me = sessionOf(req)
  if (me) return { username: me.username }
  const raw = bearerOf(req)
  if (raw && tokens.has(raw)) {
    const t = tokens.get(raw)
    if (!t.expires_at || Date.now() < new Date(t.expires_at).getTime()) {
      t.last_used_at = new Date().toISOString()
      return { username: t.owner }
    }
  }
  return null
}

function json(res, status, body) {
  // Provide RFC 9457-style fields when an error message is present so the UI
  // (which prefers detail/title) shows the same text as the real API.
  if (body && typeof body === 'object' && body.error && !body.detail) {
    body = { ...body, detail: body.error, title: body.error }
  }
  res.writeHead(status, { 'Content-Type': 'application/json' })
  res.end(JSON.stringify(body))
}

// Every list route answers with the same envelope as the Go API. Cursors
// encode the offset of the page boundary (opaque to clients, like the real
// cursor), and links keep the other query parameters.
function paged(reqUrl, items, defaultLimit = 50) {
  const rawLimit = Number(reqUrl.searchParams.get('limit'))
  const limit = Math.min(rawLimit > 0 ? rawLimit : defaultLimit, 200)
  // Same semantics as the Go API: match is a case-insensitive substring on the
  // resource name, applied before paging and preserved in the page links.
  const match = reqUrl.searchParams.get('match')?.trim().toLowerCase() || ''
  const filtered = match
    ? items.filter((item) =>
        String(item?.name ?? '')
          .toLowerCase()
          .includes(match),
      )
    : items
  let cursor = null
  try {
    const decoded = Buffer.from(
      reqUrl.searchParams.get('cursor') || '',
      'base64url',
    ).toString()
    cursor = decoded ? JSON.parse(decoded) : null
  } catch {
    cursor = null
  }
  let offset =
    cursor && Number.isFinite(Number(cursor.id)) ? Number(cursor.id) : 0
  if (cursor?.dir === 'prev') offset = Math.max(0, offset - limit)
  const data = filtered.slice(offset, offset + limit)

  const makeCursor = (at, dir) =>
    Buffer.from(JSON.stringify({ id: at, ...(dir ? { dir } : {}) })).toString(
      'base64url',
    )
  const query = (at, dir) => {
    const qs = new URLSearchParams(reqUrl.searchParams)
    qs.set('limit', String(limit))
    if (at === null) qs.delete('cursor')
    else qs.set('cursor', makeCursor(at, dir))
    return qs
  }
  const qs = (q) => Object.fromEntries(q.entries())
  const origin = `${reqUrl.protocol}//${reqUrl.host}`
  const link = (q) => `${origin}${reqUrl.pathname}?${q.toString()}`
  const nextAt =
    offset + data.length < filtered.length ? offset + data.length : null
  const prevAt = offset > 0 ? offset : null
  const nextQ = query(nextAt, null)
  const prevQ = query(prevAt, prevAt === null ? null : 'prev')
  return {
    data,
    _links: {
      limit,
      has_more: nextAt !== null,
      self: `${origin}${reqUrl.pathname}${reqUrl.search}`,
      first: link(query(null, null)),
      next: nextAt === null ? '' : link(nextQ),
      prev: prevAt === null ? '' : link(prevQ),
      next_qs: qs(nextQ),
      prev_qs: qs(prevQ),
    },
  }
}

function readJSON(req, res, handle) {
  let body = ''
  req.on('data', (c) => (body += c))
  req.on('end', () => {
    let value
    try {
      value = JSON.parse(body || '{}')
    } catch {
      return json(res, 400, { error: 'invalid JSON' })
    }
    return handle(value)
  })
}

function publicToken({ owner, ...rest }) {
  return rest
}

// --- host keys -------------------------------------------------------------

// Approve or reject the key awaiting a decision for one host of a project.
// /fingerprint is a guard, not an update: a non-empty value must match the
// pending key or the decision is a conflict. Approving keeps the row (now
// out of the list); rejecting discards it, mirroring the Go store.
function patchHostKeys(req, res, project, host) {
  readJSON(req, res, (patch) => {
    if (!Array.isArray(patch))
      return json(res, 400, { error: 'JSON Patch array required' })
    let status = ''
    let fingerprint = ''
    for (const op of patch) {
      if (op?.op !== 'replace' && op?.op !== 'add') {
        return json(res, 400, { error: `unsupported operation ${op?.op}` })
      }
      if (op.path === '/status') {
        if (op.value !== 'approved' && op.value !== 'rejected') {
          return json(res, 400, {
            error: 'status must be approved or rejected',
          })
        }
        status = op.value
      } else if (op.path === '/fingerprint') {
        if (typeof op.value !== 'string' || !op.value) {
          return json(res, 400, { error: 'fingerprint must be a string' })
        }
        fingerprint = op.value
      } else {
        return json(res, 400, { error: `unknown path ${op.path}` })
      }
    }
    if (status !== 'approved' && status !== 'rejected') {
      return json(res, 400, {
        error: 'status must be "approved" or "rejected"',
      })
    }
    const key = hostkeys.find(
      (k) =>
        k.project === project && k.host === host && k.status !== 'approved',
    )
    if (!key)
      return json(res, 404, {
        error: `no host key awaiting a decision for ${host}`,
      })
    if (fingerprint && fingerprint !== key.fingerprint) {
      return json(res, 409, {
        error: 'fingerprint does not match the pending host key',
      })
    }
    if (status === 'approved') {
      key.status = 'approved'
    } else {
      hostkeys = hostkeys.filter((k) => k !== key)
    }
    return json(res, 200, { status, host })
  })
}

function playbookExists(project, playbook) {
  return (PLAYBOOKS[project] || []).some((pb) => pb.name === playbook)
}

function hostHasRun(project, playbook, host, id) {
  const key = `${project}/${playbook}/${host}`
  if ((HOST_RUNS[key] || []).some((run) => String(run.run_id) === String(id)))
    return true
  return RUN_DETAILS.get(String(id))?.limit === host
}

function triggerRun(req, res, project, playbook, host) {
  readJSON(req, res, (body) => {
    const comment = typeof body.comment === 'string' ? body.comment.trim() : ''
    const check = body.check === true
    const limit =
      host || (typeof body.limit === 'string' ? body.limit.trim() : '')
    const id = nextRunID++
    const run = {
      id,
      target: project,
      playbook,
      started_at: new Date().toISOString(),
      finished_at: null,
      duration_ms: 0,
      exit_code: 0,
      success: false,
      state: 'queued',
      hosts: 0,
      failed_hosts: 0,
      check,
      comment,
      limit,
    }
    const scopedKey = `${project}/${playbook}`
    ;(PLAYBOOK_RUNS[scopedKey] ||= []).unshift(run)
    RUN_DETAILS.set(String(id), run)
    RUN_TASKS[String(id)] = []
    if (host) {
      const hostKey = `${project}/${playbook}/${host}`
      ;(HOST_RUNS[hostKey] ||= []).unshift({
        run_id: id,
        host,
        playbook,
        started_at: run.started_at,
        duration_ms: 0,
        exit_code: 0,
        success: false,
        status: 'queued',
        ok: 0,
        changed: 0,
        failed: 0,
        unreachable: 0,
        skipped: 0,
        rescued: 0,
        ignored: 0,
      })
    }
    const meta = (PLAYBOOKS[project] || []).find((pb) => pb.name === playbook)
    if (meta) {
      meta.last_run_id = id
      meta.last_run_at = run.started_at
    }
    return json(res, 202, {
      status: 'queued',
      run_id: id,
      target: project,
      playbook,
      check,
      comment,
      limit,
    })
  })
}

// --- API -------------------------------------------------------------------

// Minimal stand-in for the swag-generated OpenAPI 3.1 document: just enough
// structure (info, tagged paths, parameters, $ref'd schemas, security
// schemes) for the API reference screen to render in the e2e suite.
const OPENAPI_SPEC = {
  openapi: '3.1.0',
  info: {
    title: 'Strangsible API',
    version: 'v1',
    description:
      'Versioned HTTP API for inspecting and administering Ansible playbook projects.',
    license: { name: 'GPL-3.0' },
  },
  servers: [{ url: '/' }],
  paths: {
    '/api/v1/health': {
      get: {
        operationId: 'get_health',
        summary: 'Liveness probe',
        tags: ['system'],
        responses: {
          200: {
            description: 'Server is up',
            content: {
              'application/json': {
                schema: { $ref: '#/components/schemas/api.statusResponse' },
              },
            },
          },
        },
      },
    },
    '/api/v1/projects/{project}/playbooks/{playbook}/files/{kind}': {
      get: {
        operationId: 'get_projects_project_playbooks_playbook_files_kind',
        summary: 'Content of a playbook or inventory file',
        tags: ['playbooks'],
        parameters: [
          {
            name: 'project',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Project name',
          },
          {
            name: 'playbook',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Playbook name',
          },
          {
            name: 'kind',
            in: 'path',
            required: true,
            schema: { type: 'string', enum: ['playbook', 'inventory'] },
            description: 'File kind',
          },
        ],
        responses: {
          200: {
            description: 'File content',
            content: {
              'application/json': {
                schema: {
                  $ref: '#/components/schemas/api.playbookFileResponse',
                },
              },
            },
          },
          401: {
            description: 'not authenticated',
            content: {
              'application/json': {
                schema: { $ref: '#/components/schemas/api.apiError' },
              },
            },
          },
        },
        security: [{ sessionCookie: [] }, { userBearer: [] }],
      },
    },
    '/api/v1/projects/{project}/playbooks/{playbook}/runs': {
      get: {
        operationId: 'get_playbooks_playbook_runs',
        summary: 'Run history of one playbook, newest first',
        tags: ['runs'],
        parameters: [
          {
            name: 'project',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Project name',
          },
          {
            name: 'playbook',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Playbook name',
          },
        ],
        responses: {
          200: {
            description: 'Runs',
            content: {
              'application/json': {
                schema: { $ref: '#/components/schemas/api.runListResponse' },
              },
            },
          },
        },
        security: [{ sessionCookie: [] }, { userBearer: [] }],
      },
      post: {
        operationId: 'post_playbooks_playbook_runs',
        summary: 'Trigger a run of one playbook',
        tags: ['runs'],
        parameters: [
          {
            name: 'project',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Project name',
          },
          {
            name: 'playbook',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Playbook name',
          },
        ],
        requestBody: {
          required: false,
          description: 'optional comment, check flag and host limit',
          content: {
            'application/json': {
              schema: { $ref: '#/components/schemas/api.runTriggerRequest' },
            },
          },
        },
        responses: {
          202: {
            description: 'Run queued',
            content: {
              'application/json': {
                schema: { $ref: '#/components/schemas/api.runTriggerResponse' },
              },
            },
          },
        },
        security: [{ sessionCookie: [] }, { userBearer: [] }],
      },
    },
    '/api/v1/projects/{project}/playbooks/{playbook}/runs/{run}': {
      get: {
        operationId: 'get_playbooks_playbook_runs_run',
        summary: 'One run of one playbook, including logs and errors',
        tags: ['runs'],
        parameters: [
          {
            name: 'project',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Project name',
          },
          {
            name: 'playbook',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Playbook name',
          },
          {
            name: 'run',
            in: 'path',
            required: true,
            schema: { type: 'integer' },
            description: 'Run ID',
          },
        ],
        responses: {
          200: {
            description: 'Run',
            content: {
              'application/json': {
                schema: { $ref: '#/components/schemas/api.runRecord' },
              },
            },
          },
        },
        security: [{ sessionCookie: [] }, { userBearer: [] }],
      },
    },
    '/api/v1/projects/{project}/playbooks/{playbook}/runs/{run}/tasks': {
      get: {
        operationId: 'get_playbooks_playbook_runs_run_tasks',
        summary: 'Task results of one playbook run',
        tags: ['runs'],
        parameters: [
          {
            name: 'project',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Project name',
          },
          {
            name: 'playbook',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Playbook name',
          },
          {
            name: 'run',
            in: 'path',
            required: true,
            schema: { type: 'integer' },
            description: 'Run ID',
          },
        ],
        responses: {
          200: {
            description: 'Tasks',
            content: {
              'application/json': {
                schema: {
                  $ref: '#/components/schemas/api.taskRunListResponse',
                },
              },
            },
          },
        },
        security: [{ sessionCookie: [] }, { userBearer: [] }],
      },
    },
    '/api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs': {
      get: {
        operationId: 'get_playbooks_playbook_hosts_host_runs',
        summary: 'Run history of one host for one playbook',
        tags: ['hosts'],
        parameters: [
          {
            name: 'project',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Project name',
          },
          {
            name: 'playbook',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Playbook name',
          },
          {
            name: 'host',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Host name',
          },
        ],
        responses: {
          200: {
            description: 'Host runs',
            content: {
              'application/json': {
                schema: {
                  $ref: '#/components/schemas/api.hostRunListResponse',
                },
              },
            },
          },
        },
        security: [{ sessionCookie: [] }, { userBearer: [] }],
      },
      post: {
        operationId: 'post_playbooks_playbook_hosts_host_runs',
        summary: 'Trigger a playbook run restricted to one host',
        tags: ['hosts'],
        parameters: [
          {
            name: 'project',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Project name',
          },
          {
            name: 'playbook',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Playbook name',
          },
          {
            name: 'host',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Host name',
          },
        ],
        requestBody: {
          required: false,
          description: 'optional comment and check flag',
          content: {
            'application/json': {
              schema: { $ref: '#/components/schemas/api.runTriggerRequest' },
            },
          },
        },
        responses: {
          202: {
            description: 'Run queued',
            content: {
              'application/json': {
                schema: { $ref: '#/components/schemas/api.runTriggerResponse' },
              },
            },
          },
        },
        security: [{ sessionCookie: [] }, { userBearer: [] }],
      },
    },
    '/api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs/{run}': {
      get: {
        operationId: 'get_playbooks_playbook_hosts_host_runs_run',
        summary: 'One run of one host for one playbook',
        tags: ['hosts'],
        parameters: [
          {
            name: 'project',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Project name',
          },
          {
            name: 'playbook',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Playbook name',
          },
          {
            name: 'host',
            in: 'path',
            required: true,
            schema: { type: 'string' },
            description: 'Host name',
          },
          {
            name: 'run',
            in: 'path',
            required: true,
            schema: { type: 'integer' },
            description: 'Run ID',
          },
        ],
        responses: {
          200: {
            description: 'Run',
            content: {
              'application/json': {
                schema: { $ref: '#/components/schemas/api.runRecord' },
              },
            },
          },
        },
        security: [{ sessionCookie: [] }, { userBearer: [] }],
      },
    },
    '/api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs/{run}/tasks':
      {
        get: {
          operationId: 'get_playbooks_playbook_hosts_host_runs_run_tasks',
          summary: 'Task results of one host-scoped run',
          tags: ['hosts'],
          parameters: [
            {
              name: 'project',
              in: 'path',
              required: true,
              schema: { type: 'string' },
              description: 'Project name',
            },
            {
              name: 'playbook',
              in: 'path',
              required: true,
              schema: { type: 'string' },
              description: 'Playbook name',
            },
            {
              name: 'host',
              in: 'path',
              required: true,
              schema: { type: 'string' },
              description: 'Host name',
            },
            {
              name: 'run',
              in: 'path',
              required: true,
              schema: { type: 'integer' },
              description: 'Run ID',
            },
          ],
          responses: {
            200: {
              description: 'Tasks',
              content: {
                'application/json': {
                  schema: {
                    $ref: '#/components/schemas/api.taskRunListResponse',
                  },
                },
              },
            },
          },
          security: [{ sessionCookie: [] }, { userBearer: [] }],
        },
      },
  },
  components: {
    securitySchemes: {
      sessionCookie: {
        type: 'apiKey',
        in: 'cookie',
        name: 'strangsible_session',
      },
      userBearer: { type: 'http', scheme: 'bearer' },
    },
    schemas: {
      'api.apiError': {
        type: 'object',
        properties: { error: { type: 'string' } },
      },
      'api.statusResponse': {
        type: 'object',
        properties: { status: { type: 'string' } },
      },
      'api.runTriggerRequest': {
        type: 'object',
        properties: {
          comment: { type: 'string' },
          check: { type: 'boolean' },
          limit: { type: 'string' },
        },
      },
      'api.runTriggerResponse': {
        type: 'object',
        properties: {
          status: { type: 'string' },
          run_id: { type: 'integer' },
          target: { type: 'string' },
          playbook: { type: 'string' },
          check: { type: 'boolean' },
          comment: { type: 'string' },
          limit: { type: 'string' },
        },
      },
      'api.runRecord': {
        type: 'object',
        properties: {
          id: { type: 'integer' },
          target: { type: 'string' },
          playbook: { type: 'string' },
          state: { type: 'string' },
          success: { type: 'boolean' },
          comment: { type: 'string' },
          limit: { type: 'string' },
          output: { type: 'string' },
        },
      },
      'api.runListResponse': {
        type: 'object',
        properties: {
          data: {
            type: 'array',
            items: { $ref: '#/components/schemas/api.runRecord' },
          },
        },
      },
      'api.hostRunListResponse': {
        type: 'object',
        properties: { data: { type: 'array', items: { type: 'object' } } },
      },
      'api.taskRunListResponse': {
        type: 'object',
        properties: { data: { type: 'array', items: { type: 'object' } } },
      },
      'api.playbookFileResponse': {
        type: 'object',
        properties: {
          playbook: { type: 'string' },
          kind: { type: 'string' },
          path: { type: 'string' },
          content: { type: 'string' },
        },
      },
    },
  },
}

function handleApi(req, res, url) {
  const p = url.pathname

  if (req.method === 'GET' && p === `${V1}/health`) {
    return json(res, 200, { status: 'ok' })
  }
  if (req.method === 'GET' && p === `${V1}/openapi.json`) {
    return json(res, 200, OPENAPI_SPEC)
  }
  if (req.method === 'POST' && p === `${V1}/login`) {
    return readJSON(req, res, (creds) => {
      if (
        typeof creds.username !== 'string' ||
        USERS[creds.username] !== creds.password
      ) {
        return json(res, 401, { error: 'invalid username or password' })
      }
      const token = randomBytes(32).toString('hex')
      sessions.set(token, {
        username: creds.username,
        expires: Date.now() + SESSION_TTL_MS,
      })
      res.writeHead(200, {
        'Content-Type': 'application/json',
        'Set-Cookie': `${SESSION_COOKIE}=${token}; Path=/; HttpOnly; SameSite=Lax; Max-Age=43200`,
      })
      return res.end(
        JSON.stringify({ authenticated: true, username: creds.username }),
      )
    })
  }
  if (req.method === 'POST' && p === `${V1}/logout`) {
    const tok = parseCookies(req.headers.cookie)[SESSION_COOKIE]
    if (tok) sessions.delete(tok)
    res.writeHead(200, {
      'Content-Type': 'application/json',
      'Set-Cookie': `${SESSION_COOKIE}=; Path=/; Max-Age=0`,
    })
    return res.end(JSON.stringify({ status: 'logged out' }))
  }
  if (req.method === 'GET' && p === `${V1}/me`) {
    const me = identityOf(req)
    if (!me) return json(res, 401, { error: 'not authenticated' })
    return json(res, 200, { authenticated: true, username: me.username })
  }
  // Public: the sign-in screen asks which backends are enabled before any
  // session exists. The mock models a local-only deployment (see USERS); the
  // auth spec stubs other combinations with cy.intercept.
  if (req.method === 'GET' && p === `${V1}/login/methods`) {
    return json(res, 200, { methods: ['local'] })
  }

  const me = identityOf(req)
  if (!me) return json(res, 401, { error: 'not authenticated' })

  // Mock-only hooks for stateful fixtures.
  if (p.startsWith(`${V1}/_mock/`)) {
    if (req.method === 'POST' && p === `${V1}/_mock/reset-hostkeys`) {
      hostkeys = HOSTKEY_FIXTURES.map((k) => ({ ...k }))
      resetSSHKeys()
      return json(res, 200, { status: 'reset' })
    }
    if (req.method === 'POST' && p === `${V1}/_mock/reset-tokens`) {
      for (const [raw, t] of tokens)
        if (t.owner === me.username) tokens.delete(raw)
      return json(res, 200, { status: 'reset' })
    }
    if (req.method === 'POST' && p === `${V1}/_mock/reset-runs`) {
      resetRuns()
      return json(res, 200, { status: 'reset' })
    }
    if (req.method === 'POST' && p === `${V1}/_mock/reset-secrets`) {
      resetSecrets()
      return json(res, 200, { status: 'reset' })
    }
    const mockRunAction = p.match(
      /^\/api\/v1\/_mock\/runs\/([^/]+)\/(task|state)$/,
    )
    if (req.method === 'POST' && mockRunAction) {
      const id = decodeURIComponent(mockRunAction[1])
      const action = mockRunAction[2]
      const detail = RUN_DETAILS.get(id)
      if (!detail) return json(res, 404, { error: 'unknown run' })
      return readJSON(req, res, (body) => {
        if (action === 'task') {
          const task = {
            id: body.id ?? nextTaskID++,
            run_id: detail.id,
            host: body.host || 'web-01',
            task: body.task || 'Unnamed task',
            status: body.status || 'ok',
            ...(body.diff ? { diff: body.diff } : {}),
            ...(body.error ? { error: body.error } : {}),
            finished_at: body.finished_at || new Date().toISOString(),
          }
          ;(RUN_TASKS[id] ||= []).push(task)
          notifyRun(id)
          return json(res, 201, task)
        }
        Object.assign(detail, body)
        notifyRun(id)
        return json(res, 200, detail)
      })
    }
    return json(res, 404, { error: `unknown mock hook ${p}` })
  }

  // Flat project discovery endpoint used by the org-less UI.
  if (req.method === 'GET' && p === `${V1}/projects`) {
    return json(res, 200, paged(url, PROJECTS))
  }

  const projectDetailMatch = p.match(/^\/api\/v1\/projects\/([^/]+)$/)
  if (req.method === 'GET' && projectDetailMatch) {
    const project = decodeURIComponent(projectDetailMatch[1])
    const detail = projectDetail(project)
    if (!detail) return json(res, 404, { error: `unknown project ${project}` })
    return json(res, 200, detail)
  }

  // Project secrets: list, create, detail, update and delete. The API never
  // returns values, so the mock keeps names and metadata only; PUT appends
  // values server-side, like the real endpoint.
  const secretResource = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/secrets(?:\/([^/]+))?$/,
  )
  if (secretResource) {
    const project = decodeURIComponent(secretResource[1])
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    const name = secretResource[2]
      ? decodeURIComponent(secretResource[2])
      : null
    if (!name && req.method === 'GET') {
      return json(res, 200, paged(url, secrets.get(project) || []))
    }
    if (!name) {
      // Create: reject empty or invalid names, missing values and duplicates
      // like the API.
      return readJSON(req, res, (body) => {
        const secretName = typeof body.name === 'string' ? body.name.trim() : ''
        if (!secretName || !/^[A-Za-z0-9._-]+$/.test(secretName)) {
          return json(res, 400, { error: 'invalid secret name' })
        }
        if (!Array.isArray(body.values) || body.values.length === 0) {
          return json(res, 400, { error: 'at least one value is required' })
        }
        const bucket = secrets.get(project) || []
        if (bucket.some((s) => s.name === secretName)) {
          return json(res, 409, { error: 'secret name already exists' })
        }
        const secret = {
          name: secretName,
          type: 'internal',
          path: `secret/data/projects/${project}/${secretName}`,
          updated_at: new Date().toISOString(),
        }
        if (!secrets.has(project)) secrets.set(project, [])
        secrets.get(project).push(secret)
        return json(res, 201, secret)
      })
    }
    const bucket = secrets.get(project) || []
    const index = bucket.findIndex((s) => s.name === name)
    if (req.method === 'PUT') {
      // Update: the new values are appended server-side; the response only
      // carries identity and the new timestamp.
      if (index === -1) return json(res, 404, { error: 'unknown secret' })
      return readJSON(req, res, (body) => {
        if (!Array.isArray(body.values) || body.values.length === 0) {
          return json(res, 400, { error: 'at least one value is required' })
        }
        bucket[index] = {
          ...bucket[index],
          updated_at: new Date().toISOString(),
        }
        return json(res, 200, bucket[index])
      })
    }
    if (req.method === 'DELETE') {
      if (index === -1) return json(res, 404, { error: 'unknown secret' })
      bucket.splice(index, 1)
      res.writeHead(204)
      return res.end()
    }
    if (req.method === 'GET') {
      if (index === -1) return json(res, 404, { error: 'unknown secret' })
      return json(res, 200, bucket[index])
    }
    return json(res, 405, { error: 'method not allowed' })
  }

  // Raw playbook/inventory sources. Only configured paths are exposed; the
  // mock mirrors the real endpoint's playbook-name-based lookup.
  const playbookFile = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/playbooks\/([^/]+)\/files\/(playbook|inventory)$/,
  )
  if (playbookFile && req.method === 'GET') {
    const project = decodeURIComponent(playbookFile[1])
    const playbook = decodeURIComponent(playbookFile[2])
    const kind = playbookFile[3]
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    const meta = (PLAYBOOKS[project] || []).find((pb) => pb.name === playbook)
    if (!meta) return json(res, 404, { error: `unknown playbook ${playbook}` })
    const filePath = kind === 'playbook' ? meta.playbook : meta.inventory
    const content = FILE_CONTENTS[`${project}/${playbook}/${kind}`] ?? ''
    return json(res, 200, { playbook, kind, path: filePath, content })
  }

  // Playbook-scoped runs: list, manual trigger, detail and per-task results.
  const playbookRun = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/playbooks\/([^/]+)\/runs(?:\/([^/]+)(?:\/(tasks))?)?$/,
  )
  if (playbookRun) {
    const project = decodeURIComponent(playbookRun[1])
    const playbook = decodeURIComponent(playbookRun[2])
    const id = playbookRun[3] ? decodeURIComponent(playbookRun[3]) : null
    const tasks = playbookRun[4] === 'tasks'
    if (!projectExists(project) || !playbookExists(project, playbook)) {
      return json(res, 404, {
        error: `unknown playbook ${project}/${playbook}`,
      })
    }
    if (!id && req.method === 'POST') {
      return triggerRun(req, res, project, playbook, null)
    }
    const detail = id ? RUN_DETAILS.get(id) : null
    const inScope =
      detail && detail.target === project && detail.playbook === playbook
    if (!id && req.method === 'GET') {
      return json(
        res,
        200,
        paged(url, PLAYBOOK_RUNS[`${project}/${playbook}`] || []),
      )
    }
    if (inScope && req.method === 'GET' && tasks) {
      const sse = wantsSSE(req, url)
      if (sse === null)
        return json(res, 400, { error: 'invalid sse parameter' })
      if (sse) return streamRun(req, res, url, id, '', false)
      return json(res, 200, paged(url, RUN_TASKS[id] || []))
    }
    if (inScope && req.method === 'GET') {
      const sse = wantsSSE(req, url)
      if (sse === null)
        return json(res, 400, { error: 'invalid sse parameter' })
      if (sse) return streamRun(req, res, url, id, '', true)
      return json(res, 200, { ...detail, tasks: RUN_TASKS[id] || [] })
    }
    return json(res, id ? 404 : 405, {
      error: id ? 'unknown run' : 'method not allowed',
    })
  }

  // Project-level runs.
  const projectRun = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/runs(?:\/([^/]+))?$/,
  )
  if (projectRun) {
    const project = decodeURIComponent(projectRun[1])
    if (!projectExists(project)) {
      return json(res, 404, { error: 'unknown project' })
    }
    const runs = PROJECT_RUNS[project] || []
    if (req.method === 'GET' && !projectRun[2]) {
      return json(res, 200, paged(url, runs))
    }
    if (req.method === 'GET' && projectRun[2]) {
      const id = decodeURIComponent(projectRun[2])
      const run =
        runs.find((r) => String(r.id) === id) ||
        (RUN_DETAILS.get(id)?.target === project ? RUN_DETAILS.get(id) : null)
      if (!run) return json(res, 404, { error: 'unknown run' })
      const sse = wantsSSE(req, url)
      if (sse === null)
        return json(res, 400, { error: 'invalid sse parameter' })
      if (sse) return streamRun(req, res, url, id, '', true)
      return json(res, 200, { ...run, tasks: RUN_TASKS[id] || [] })
    }
    return json(res, 405, { error: 'method not allowed' })
  }

  const hostResource = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/playbooks\/([^/]+)\/hosts\/([^/]+)\/runs(?:\/([^/]+)(?:\/(tasks))?)?$/,
  )
  if (hostResource) {
    const project = decodeURIComponent(hostResource[1])
    if (!projectExists(project)) {
      return json(res, 404, { error: 'unknown project' })
    }
    const playbook = decodeURIComponent(hostResource[2])
    const host = decodeURIComponent(hostResource[3])
    const id = hostResource[4] ? decodeURIComponent(hostResource[4]) : null
    const tasks = hostResource[5] === 'tasks'
    const key = `${project}/${playbook}/${host}`
    if (!id && req.method === 'POST') {
      return triggerRun(req, res, project, playbook, host)
    }
    if (!id && req.method === 'GET') {
      return json(res, 200, paged(url, HOST_RUNS[key] || [], 10))
    }
    const detail = id ? RUN_DETAILS.get(id) : null
    const inScope =
      detail &&
      detail.target === project &&
      detail.playbook === playbook &&
      hostHasRun(project, playbook, host, id)
    if (inScope && req.method === 'GET' && tasks) {
      const sse = wantsSSE(req, url)
      if (sse === null)
        return json(res, 400, { error: 'invalid sse parameter' })
      if (sse) return streamRun(req, res, url, id, host, false)
      return json(
        res,
        200,
        paged(
          url,
          (RUN_TASKS[id] || []).filter((t) => t.host === host),
        ),
      )
    }
    if (inScope && req.method === 'GET') {
      const sse = wantsSSE(req, url)
      if (sse === null)
        return json(res, 400, { error: 'invalid sse parameter' })
      if (sse) return streamRun(req, res, url, id, host, true)
      return json(res, 200, {
        ...detail,
        tasks: (RUN_TASKS[id] || []).filter((task) => task.host === host),
      })
    }
    return json(res, id ? 404 : 405, {
      error: id ? 'unknown run or host' : 'method not allowed',
    })
  }

  // Project-scoped SSH host keys: the keys awaiting a decision, and the
  // per-host approve/reject target.
  const hostkeyList = p.match(/^\/api\/v1\/projects\/([^/]+)\/hostkeys$/)
  if (hostkeyList) {
    const project = decodeURIComponent(hostkeyList[1])
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    if (req.method === 'GET') {
      return json(
        res,
        200,
        paged(
          url,
          hostkeys
            .filter((k) => k.project === project && k.status !== 'approved')
            .map(({ project: _c, ...pub }) => pub),
        ),
      )
    }
    return json(res, 405, { error: 'method not allowed' })
  }

  const hostkeyDecision = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/hosts\/([^/]+)$/,
  )
  if (hostkeyDecision) {
    const project = decodeURIComponent(hostkeyDecision[1])
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    if (req.method === 'PATCH') {
      return patchHostKeys(
        req,
        res,
        project,
        decodeURIComponent(hostkeyDecision[2]),
      )
    }
    return json(res, 405, { error: 'method not allowed' })
  }

  // Project-scoped webhook keys.
  const hookKeys = p.match(/^\/api\/v1\/projects\/([^/]+)\/hook\/keys$/)
  if (hookKeys) {
    const project = decodeURIComponent(hookKeys[1])
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    const list = (webhookKeys[project] ||= [])
    if (req.method === 'GET') {
      return json(res, 200, paged(url, list))
    }
    if (req.method === 'POST') {
      return readJSON(req, res, (body) => {
        const name = (body.name || '').trim()
        if (!name) return json(res, 400, { error: 'key name is required' })
        if (list.some((k) => k.name === name)) {
          return json(res, 409, {
            error: `webhook key "${name}" already exists`,
          })
        }
        const raw = `whk_${randomBytes(16).toString('hex')}`
        const key = {
          name,
          prefix: raw.slice(0, 12),
          created_at: new Date().toISOString(),
          last_used_at: null,
        }
        list.push(key)
        return json(res, 201, { key, raw })
      })
    }
    return json(res, 405, { error: 'method not allowed' })
  }

  const hookKeyItem = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/hook\/keys\/([^/]+)$/,
  )
  if (hookKeyItem && req.method === 'DELETE') {
    const project = decodeURIComponent(hookKeyItem[1])
    const name = decodeURIComponent(hookKeyItem[2])
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    const list = (webhookKeys[project] ||= [])
    const idx = list.findIndex((k) => k.name === name)
    if (idx === -1)
      return json(res, 404, { error: `unknown webhook key ${name}` })
    list.splice(idx, 1)
    return json(res, 200, { status: 'deleted' })
  }

  // Project-scoped webhook events.
  const hookEvents = p.match(/^\/api\/v1\/projects\/([^/]+)\/hook\/events$/)
  if (hookEvents && req.method === 'GET') {
    const project = decodeURIComponent(hookEvents[1])
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    return json(
      res,
      200,
      paged(url, [
        {
          id: 2,
          branch: 'main',
          rev: 'abc1234567890def',
          changed: true,
          status: 'ok',
          created_at: new Date().toISOString(),
        },
        {
          id: 1,
          branch: 'dev',
          rev: '',
          changed: false,
          status: 'error',
          error: 'git fetch failed',
          created_at: new Date(Date.now() - 60000).toISOString(),
        },
      ]),
    )
  }

  // Playbook / host task changes.
  const pbChanges = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/playbooks\/([^/]+)(?:\/hosts\/([^/]+))?\/changes$/,
  )
  if (pbChanges && req.method === 'GET') {
    const project = decodeURIComponent(pbChanges[1])
    const host = pbChanges[3] ? decodeURIComponent(pbChanges[3]) : ''
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    const taskFilter = (url.searchParams.get('task') || '').toLowerCase()
    const baseTime = Date.now()
    let items = [
      {
        id: 103,
        run_id: '00000000-0000-0000-0000-000000000003',
        project,
        host: host || 'web1.example.com',
        task: 'Install nginx',
        status: 'changed',
        diff: '+nginx',
        finished_at: new Date(baseTime).toISOString(),
      },
      {
        id: 102,
        run_id: '00000000-0000-0000-0000-000000000002',
        project,
        host: host || 'web1.example.com',
        task: 'Install nginx',
        status: 'changed',
        diff: '+nginx',
        finished_at: new Date(baseTime - 60000).toISOString(),
      },
      {
        id: 101,
        run_id: '00000000-0000-0000-0000-000000000001',
        project,
        host: host || 'web2.example.com',
        task: 'Install nginx',
        status: 'changed',
        diff: '+nginx',
        finished_at: new Date(baseTime - 120000).toISOString(),
      },
      {
        id: 100,
        run_id: '00000000-0000-0000-0000-000000000001',
        project,
        host: host || 'web2.example.com',
        task: 'Configure firewall',
        status: 'changed',
        diff: '+ufw',
        finished_at: new Date(baseTime - 180000).toISOString(),
      },
    ]
    if (taskFilter) {
      items = items.filter((i) => i.task.toLowerCase().includes(taskFilter))
    }
    return json(res, 200, paged(url, items))
  }

  // Project-scoped SSH private keys: list, store, delete.
  const sshKey = p.match(
    /^\/api\/v1\/projects\/([^/]+)\/ssh-keys(?:\/([^/]+))?$/,
  )
  if (sshKey) {
    const project = decodeURIComponent(sshKey[1])
    const keyName = sshKey[2] ? decodeURIComponent(sshKey[2]) : null
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }
    const bucket = project
    const stored = sshKeys.get(bucket) || []
    if (req.method === 'GET' && !keyName) {
      return json(
        res,
        200,
        paged(
          url,
          stored.map(({ name, fingerprint }) => ({ name, fingerprint })),
        ),
      )
    }
    if (req.method === 'POST' && !keyName) {
      return readJSON(req, res, (body) => {
        const name = typeof body.name === 'string' ? body.name.trim() : ''
        const material =
          typeof body.private_key === 'string' ? body.private_key : ''
        const passphrase =
          typeof body.passphrase === 'string' ? body.passphrase : ''
        if (!name || !material)
          return json(res, 400, { error: 'name and private_key are required' })
        if (stored.some((k) => k.name === name)) {
          return json(res, 409, { error: `key "${name}" already exists` })
        }
        if (!sshKeys.has(bucket)) sshKeys.set(bucket, [])
        const rec = {
          name,
          private_key: material,
          passphrase,
          fingerprint: mockFingerprint(material),
        }
        sshKeys.get(bucket).push(rec)
        return json(res, 201, { name, fingerprint: rec.fingerprint })
      })
    }
    if (req.method === 'DELETE' && keyName) {
      const list = sshKeys.get(bucket)
      const idx = list ? list.findIndex((k) => k.name === keyName) : -1
      if (idx === -1)
        return json(res, 404, { error: `key "${keyName}" not found` })
      list.splice(idx, 1)
      res.writeHead(204)
      return res.end()
    }
    return json(res, 405, { error: 'method not allowed' })
  }

  // Global API tokens: self-service for the caller's own credentials, which
  // work against every project.
  const tokenDel = p.match(/^\/api\/v1\/tokens\/([^/]+)$/)
  if (p === `${V1}/tokens` || tokenDel) {
    if (p === `${V1}/tokens` && req.method === 'GET') {
      const mine = [...tokens.values()]
        .filter(
          (t) =>
            t.owner === me.username &&
            (!t.expires_at || Date.now() < new Date(t.expires_at).getTime()),
        )
        .sort((a, b) => a.name.localeCompare(b.name))
      return json(res, 200, paged(url, mine.map(publicToken)))
    }
    if (p === `${V1}/tokens` && req.method === 'POST') {
      return readJSON(req, res, (body) => {
        const name = typeof body.name === 'string' ? body.name.trim() : ''
        if (!name) return json(res, 400, { error: 'name is required' })
        const dup = [...tokens.values()].some(
          (t) => t.owner === me.username && t.name === name,
        )
        if (dup)
          return json(res, 409, { error: `token "${name}" already exists` })
        const raw = TOKEN_PREFIX + randomBytes(32).toString('hex')
        const rec = {
          name,
          owner: me.username,
          prefix: raw.slice(0, TOKEN_PREFIX.length + 8),
          created_at: new Date().toISOString(),
          last_used_at: null,
        }
        const ttl = Number(body.ttl_hours) || 0
        if (ttl > 0)
          rec.expires_at = new Date(Date.now() + ttl * HOUR).toISOString()
        tokens.set(raw, rec)
        return json(res, 201, { raw, token: publicToken(rec) })
      })
    }
    if (tokenDel && req.method === 'DELETE') {
      const name = decodeURIComponent(tokenDel[1])
      for (const [raw, t] of tokens) {
        if (t.owner === me.username && t.name === name) {
          tokens.delete(raw)
          res.writeHead(204)
          return res.end()
        }
      }
      return json(res, 404, { error: `token "${name}" not found` })
    }
    return json(res, 405, { error: 'method not allowed' })
  }

  const sub = p.match(/^\/api\/v1\/projects\/([^/]+)\/([^/]+(?:\/[^/]+)?)$/)
  if (sub) {
    const project = decodeURIComponent(sub[1])
    const resource = sub[2]
    if (!projectExists(project)) {
      return json(res, 404, { error: `unknown project ${project}` })
    }

    if (req.method === 'GET' && resource === 'hosts') {
      return json(
        res,
        200,
        paged(url, withLastRuns(project, HOSTS[project] || [])),
      )
    }
    if (req.method === 'GET' && resource === 'playbooks') {
      return json(res, 200, paged(url, PLAYBOOKS[project] || []))
    }
    if (req.method === 'POST' && resource === 'hook') {
      return json(res, 200, { status: 'ok' })
    }
  }

  return json(res, 404, { error: `unknown API route ${p}` })
}

const TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.ico': 'image/x-icon',
  '.json': 'application/json',
  '.map': 'application/json',
  '.woff2': 'font/woff2',
}

async function serveStatic(req, res, url) {
  let file = path.normalize(path.join(dist, decodeURIComponent(url.pathname)))
  if (!file.startsWith(dist)) {
    res.writeHead(403)
    return res.end()
  }
  try {
    const st = await stat(file)
    if (st.isDirectory()) file = path.join(file, 'index.html')
  } catch {
    // SPA fallback: unknown paths (e.g. /hosts/web-01) serve the app shell.
    file = path.join(dist, 'index.html')
  }
  try {
    const data = await readFile(file)
    res.writeHead(200, {
      'Content-Type': TYPES[path.extname(file)] || 'application/octet-stream',
    })
    res.end(data)
  } catch {
    res.writeHead(404)
    res.end('not found')
  }
}

createServer((req, res) => {
  const url = new URL(req.url, `http://127.0.0.1:${PORT}`)
  if (url.pathname.startsWith(`${V1}/`)) {
    return handleApi(req, res, url)
  }
  // Flat /api/* aliases were removed entirely; never serve the SPA shell for
  // a request that looks like an old API route.
  if (url.pathname.startsWith('/api/')) {
    res.writeHead(404, { 'Content-Type': 'application/json' })
    return res.end(
      JSON.stringify({ error: `unknown API route ${url.pathname}` }),
    )
  }
  return serveStatic(req, res, url)
}).listen(PORT, '127.0.0.1', () => {
  console.log(
    `mock strangsible server on http://127.0.0.1:${PORT} (serving ${dist})`,
  )
})
