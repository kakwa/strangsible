import { Fragment, useEffect, useState } from 'react'
import {
  Alert,
  Badge,
  Button,
  Card,
  Center,
  Group,
  Loader,
  Modal,
  Stack,
  Table,
  Text,
  Title,
} from '@mantine/core'
import { useParams, useSearchParams } from 'react-router-dom'
import { asArray, readJSON, requestError, runApiPath } from './api'
import { CodeView } from './CodeView'
import { fmtDuration, fmtTime } from './format'
import {
  STATUS_COLORS,
  StatusBadge,
  TASK_STATUSES,
  defaultTaskStatuses,
  runState,
} from './StatusBadge'

// The run error starts with the diagnosis and appends the raw Ansible output.
// Keep the alert to that first line; the output belongs in the raw logs modal
// rather than expanding the page with potentially hundreds of lines.
function runErrorSummary(error) {
  const firstLine = String(error ?? '')
    .split('\n')
    .map((line) => line.trim())
    .find(Boolean)
  if (!firstLine) return 'The run failed; open the raw logs for details.'
  return firstLine.replace(/;\s*last output:\s*$/i, '')
}

// RunView shows one scoped run: aggregate metadata and every per-task result
// embedded in the run detail response. Tasks are filterable by status and
// expand in place to show their captured diff/error. The same screen handles
// playbook and host links; the host variant uses the host-scoped URLs.
export function RunView({ runID, project, playbook, host, loading, onBack }) {
  const [run, setRun] = useState(null)
  const [tasks, setTasks] = useState([])
  const [error, setError] = useState(null)
  // Inclusion-style filter: only the statuses in this set are shown.
  // Default shows actionable outcomes; "All" enables every status in the run.
  const [statusFilter, setStatusFilter] = useState(() => defaultTaskStatuses())
  const [expandedID, setExpandedID] = useState(null)
  const [rawLogsOpen, setRawLogsOpen] = useState(false)
  const scope = playbook || ''

  useEffect(() => {
    setRun(null)
    setTasks([])
    setError(null)
    setStatusFilter(defaultTaskStatuses())
    setExpandedID(null)
    setRawLogsOpen(false)
    if (loading || !project || !scope || !runID) return undefined
    let active = true

    const readRunResponse = async (res) => {
      if (res.status === 404) return { missing: true }
      if (!res.ok) return { failure: (await requestError(res)).message }
      return readJSON(res)
    }
    const refresh = async () => {
      try {
        // The detail endpoint carries every task result for the run (already
        // scoped to the host in host URLs), so there is no paged task list or
        // "load more" step here.
        const detail = await readRunResponse(
          await fetch(runApiPath(project, scope, host, runID)),
        )
        if (!active) return
        if (detail?.missing) {
          setError('Run not found')
          return
        }
        if (detail?.failure) {
          setError(detail.failure)
          return
        }
        const loadedTasks = asArray(detail?.tasks)
        setRun(detail)
        setTasks(loadedTasks)
        setStatusFilter(defaultTaskStatuses())
        setError(null)
      } catch (err) {
        if (active) setError(err.message)
      }
    }
    refresh()
    return () => {
      active = false
    }
  }, [project, scope, host, runID, loading])

  if (loading)
    return (
      <Center py="xl">
        <Loader />
      </Center>
    )
  if (error && !run) {
    return (
      <Alert color="red" title="Could not load run">
        {error}
      </Alert>
    )
  }
  if (!run)
    return (
      <Center py="xl">
        <Loader />
      </Center>
    )

  const state = runState(run)
  const okHosts =
    Number(run.hosts || 0) -
    Number(run.failed_hosts || 0) -
    Number(run.unreachable_hosts || 0)

  // Count every loaded task, including statuses outside TASK_STATUSES, so the
  // "All" button and the row counter describe the full task list.
  const statusCounts = tasks.reduce((acc, task) => {
    const status = task.status || 'unknown'
    acc[status] = (acc[status] || 0) + 1
    return acc
  }, {})
  const visibleTasks = tasks.filter((task) =>
    statusFilter.has(task.status || 'unknown'),
  )
  const loadedStatuses = Object.keys(statusCounts)
  const sameSet = (left, right) =>
    left.size === right.size && [...left].every((s) => right.has(s))
  const allSelected =
    loadedStatuses.length > 0 &&
    loadedStatuses.every((status) => statusFilter.has(status))

  const toggleStatus = (status) =>
    setStatusFilter((current) => {
      // From either broad starting point (the default set or "All"), the first
      // click isolates one status; later clicks add/remove it inclusion-style.
      // This keeps "click skipped" and "click ok + skipped" meaningful with
      // skipped hidden by default.
      const broad =
        sameSet(current, defaultTaskStatuses()) ||
        (loadedStatuses.length > 0 &&
          loadedStatuses.every((s) => current.has(s)))
      if (broad) return new Set([status])
      const next = new Set(current)
      if (next.has(status)) next.delete(status)
      else next.add(status)
      return next
    })
  const toggleExpanded = (id) =>
    setExpandedID((current) => (current === id ? null : id))

  return (
    <Stack gap="md" h="100%" style={{ minHeight: 0 }}>
      <Card withBorder>
        <Group justify="space-between" wrap="wrap">
          <Group gap="sm" wrap="wrap">
            <Title order={4}>Run #{run.id}</Title>
            <StatusBadge status={state} />
            <Badge variant="light">{run.playbook || scope}</Badge>
            {host && <Badge variant="subtle">{host}</Badge>}
            {run.check && (
              <Badge variant="light" color="blue">
                check
              </Badge>
            )}
          </Group>
          <Text
            size="sm"
            c="dimmed"
            onClick={onBack}
            style={{ cursor: 'pointer' }}
          >
            {host ? '← back to host' : '← back to playbooks'}
          </Text>
        </Group>
        <Group gap="xl" mt="md" wrap="wrap">
          <Text size="sm">Started: {fmtTime(run.started_at)}</Text>
          <Text size="sm">Duration: {fmtDuration(run.duration_ms)}</Text>
          <Text size="sm">Exit code: {run.exit_code ?? '—'}</Text>
          <Text size="sm">
            Hosts OK: {okHosts} / {run.hosts || 0}
          </Text>
          {run.comment && <Text size="sm">Comment: {run.comment}</Text>}
          {run.limit && <Text size="sm">Limit: {run.limit}</Text>}
        </Group>
      </Card>

      {run.error && (
        <>
          <Alert
            color="red"
            role="button"
            tabIndex={0}
            aria-label="Run error — open raw logs"
            aria-haspopup="dialog"
            aria-expanded={rawLogsOpen}
            onClick={() => setRawLogsOpen(true)}
            onKeyDown={(event) => {
              if (event.key === 'Enter' || event.key === ' ') {
                event.preventDefault()
                setRawLogsOpen(true)
              }
            }}
            style={{ cursor: 'pointer' }}
          >
            <Text
              size="sm"
              style={{
                minWidth: 0,
                whiteSpace: 'nowrap',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
              }}
            >
              Run error: {runErrorSummary(run.error)}
            </Text>
          </Alert>
          <Modal
            opened={rawLogsOpen}
            onClose={() => setRawLogsOpen(false)}
            title="Run error — raw logs"
            size="xl"
            centered
            transitionProps={{ duration: 0 }}
            closeButtonProps={{ 'aria-label': 'Close raw logs' }}
          >
            <CodeView
              code={run.error}
              language="text"
              style={{ maxHeight: '70vh' }}
            />
          </Modal>
        </>
      )}

      {error && (
        <Alert color="red" title="Could not refresh run">
          {error}
        </Alert>
      )}

      <Card
        withBorder
        style={{
          flex: 1,
          minHeight: 0,
          display: 'flex',
          flexDirection: 'column',
        }}
      >
        <Group justify="space-between" mb="xs">
          <Title order={5}>Tasks</Title>
          <Text size="xs" c="dimmed">
            {visibleTasks.length === tasks.length
              ? `${tasks.length} shown`
              : `${visibleTasks.length} of ${tasks.length} shown`}
          </Text>
        </Group>
        <Group gap="xs" mb="sm">
          <Button
            size="compact-xs"
            variant={allSelected ? 'filled' : 'light'}
            color="gray"
            onClick={() => setStatusFilter(new Set(Object.keys(statusCounts)))}
          >
            All ({tasks.length})
          </Button>
          {TASK_STATUSES.map((status) => (
            <Button
              key={status}
              size="compact-xs"
              variant={
                statusCounts[status] && statusFilter.has(status)
                  ? 'filled'
                  : 'light'
              }
              color={STATUS_COLORS[status] || 'gray'}
              disabled={!statusCounts[status]}
              onClick={() => toggleStatus(status)}
            >
              {status} ({statusCounts[status] || 0})
            </Button>
          ))}
        </Group>
        <div
          style={{
            flex: 1,
            minHeight: 0,
            maxHeight: '65vh',
            overflow: 'auto',
            border:
              '1px solid light-dark(var(--mantine-color-gray-3), var(--mantine-color-dark-4))',
            borderRadius: 'var(--mantine-radius-sm)',
          }}
        >
          <Table>
            <Table.Thead
              style={{
                position: 'sticky',
                top: 0,
                zIndex: 1,
                backgroundColor: 'var(--mantine-color-body)',
              }}
            >
              <Table.Tr>
                <Table.Th>Host</Table.Th>
                <Table.Th>Task</Table.Th>
                <Table.Th>Status</Table.Th>
                <Table.Th>Finished</Table.Th>
                <Table.Th>Details</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {visibleTasks.map((task) => {
                const expanded = expandedID === task.id
                return (
                  <Fragment key={task.id}>
                    <Table.Tr
                      onClick={() => toggleExpanded(task.id)}
                      style={{ cursor: 'pointer' }}
                    >
                      <Table.Td>{task.host || '—'}</Table.Td>
                      <Table.Td>{task.task || '—'}</Table.Td>
                      <Table.Td>
                        <StatusBadge status={task.status} />
                      </Table.Td>
                      <Table.Td>{fmtTime(task.finished_at)}</Table.Td>
                      <Table.Td>
                        <Button
                          size="compact-xs"
                          variant="subtle"
                          onClick={(event) => {
                            event.stopPropagation()
                            toggleExpanded(task.id)
                          }}
                        >
                          {expanded ? 'Hide' : 'Show'}
                        </Button>
                      </Table.Td>
                    </Table.Tr>
                    {expanded && (
                      <Table.Tr>
                        <Table.Td colSpan={5} p={0}>
                          <Stack
                            gap="xs"
                            p="sm"
                            style={{
                              background: 'var(--mantine-color-default)',
                            }}
                          >
                            {task.diff && (
                              <div>
                                <Text size="xs" fw={600} mb={4}>
                                  Diff
                                </Text>
                                <CodeView
                                  code={task.diff}
                                  language="diff"
                                  style={{ maxHeight: 260 }}
                                />
                              </div>
                            )}
                            {task.error && (
                              <div>
                                <Text size="xs" fw={600} mb={4} c="red">
                                  Error
                                </Text>
                                <CodeView
                                  code={task.error}
                                  language="text"
                                  style={{ maxHeight: 260 }}
                                />
                              </div>
                            )}
                            {!task.diff && !task.error && (
                              <Text size="sm" c="dimmed">
                                No diff or error was captured for this task.
                              </Text>
                            )}
                          </Stack>
                        </Table.Td>
                      </Table.Tr>
                    )}
                  </Fragment>
                )
              })}
              {visibleTasks.length === 0 && (
                <Table.Tr>
                  <Table.Td colSpan={5}>
                    {tasks.length === 0
                      ? state === 'queued'
                        ? 'Waiting for the run to start; tasks appear when Ansible finishes.'
                        : run.error
                          ? 'No per-task results were recorded; see the run error above.'
                          : 'No per-task results were recorded for this run.'
                      : 'No tasks match the selected filters.'}
                  </Table.Td>
                </Table.Tr>
              )}
            </Table.Tbody>
          </Table>
        </div>
      </Card>
    </Stack>
  )
}

export function RunViewRoute({ project, playbooks, loading, onBack }) {
  const { run } = useParams()
  const [params] = useSearchParams()
  const host = params.get('host') || ''
  const playbook =
    params.get('playbook') || playbooks.find((pb) => pb.name)?.name || ''
  return (
    <RunView
      runID={run}
      project={project}
      playbook={playbook}
      host={host}
      loading={loading}
      onBack={onBack}
    />
  )
}
