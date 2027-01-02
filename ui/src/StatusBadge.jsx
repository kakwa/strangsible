import { Badge } from '@mantine/core'

export const STATUS_COLORS = {
  ok: 'green',
  changed: 'blue',
  failed: 'red',
  unreachable: 'orange',
  skipped: 'gray',
  ignored: 'gray',
  rescued: 'teal',
  running: 'cyan',
  approved: 'green',
  rejected: 'red',
  pending: 'orange',
}

// Task statuses offered as quick filters on the run's task list. Statuses
// outside this list still appear in the table, they just have no toggle.
export const TASK_STATUSES = [
  'ok',
  'changed',
  'failed',
  'unreachable',
  'skipped',
  'ignored',
  'rescued',
]

// Default task filter: show every status except skipped. "All" in the
// UI selects every status present in the run.
export function defaultTaskStatuses() {
  return new Set(TASK_STATUSES.filter((status) => status !== 'skipped'))
}

export function StatusBadge({ status }) {
  const color = STATUS_COLORS[status] || 'gray'
  return (
    <Badge
      color={color}
      variant="light"
      style={{ whiteSpace: 'nowrap', flexShrink: 0 }}
    >
      {status || 'unknown'}
    </Badge>
  )
}

// Run records expose a lifecycle state plus a success flag. Completed runs map
// to the same ok/failed labels used by host recaps; anything else stays visible
// as its state (queued, running, canceled).
export function runState(run) {
  if (run?.state && run.state !== 'completed') return run.state
  if (run?.success === true) return 'ok'
  if (run?.success === false) return 'failed'
  return 'unknown'
}

export function isActiveRunState(state) {
  return state === 'queued' || state === 'running'
}

// Host success rate of the latest run: green when every host succeeded,
// orange while at least 80% succeeded, red below that.
export function hostStatusColor(ok, total) {
  if (total <= 0) return 'gray'
  if (ok >= total) return 'green'
  if (ok * 5 >= total * 4) return 'orange'
  return 'red'
}
