import { Fragment, useEffect, useRef, useState } from 'react'
import {
  ActionIcon,
  Alert,
  Badge,
  Button,
  Card,
  Center,
  CopyButton,
  Group,
  Loader,
  Modal,
  Stack,
  Table,
  Text,
  Title,
  Tooltip,
} from '@mantine/core'
import {
  IconArrowDown,
  IconCheck,
  IconCopy,
  IconDownload,
} from '@tabler/icons-react'
import { useParams, useSearchParams } from 'react-router-dom'
import {
  apiJSON,
  asArray,
  parseJSON,
  readJSON,
  requestError,
  runApiPath,
  runStreamPath,
} from './api'
import { CodeView } from './CodeView'
import { fmtDuration, fmtTime, shortRunId } from './format'
import {
  STATUS_COLORS,
  StatusBadge,
  TASK_STATUSES,
  defaultTaskStatuses,
  isActiveRunState,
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
export function RunView({ project, playbooks, loading, onBack }) {
  const { run: runID } = useParams()
  const [params] = useSearchParams()
  const host = params.get('host') || ''
  const scope =
    params.get('playbook') || playbooks.find((pb) => pb.name)?.name || ''
  const [run, setRun] = useState(null)
  const [tasks, setTasks] = useState([])
  const [error, setError] = useState(null)
  // Inclusion-style filter: only the statuses in this set are shown.
  // Default shows actionable outcomes; "All" enables every status in the run
  // (including statuses that stream in later).
  const [statusFilter, setStatusFilter] = useState(() => defaultTaskStatuses())
  const [allMode, setAllMode] = useState(false)
  const [expandedID, setExpandedID] = useState(null)
  const [rawLogsOpen, setRawLogsOpen] = useState(false)
  const [streaming, setStreaming] = useState(false)
  const [follow, setFollow] = useState(true)
  const [canceling, setCanceling] = useState(false)
  const [cancelError, setCancelError] = useState(null)
  const tasksContainerRef = useRef(null)
  const programmaticScrollRef = useRef(false)

  useEffect(() => {
    setRun(null)
    setTasks([])
    setError(null)
    setStatusFilter(defaultTaskStatuses())
    setAllMode(false)
    setExpandedID(null)
    setRawLogsOpen(false)
    setStreaming(false)
    setFollow(true)
    setCanceling(false)
    setCancelError(null)
    if (loading || !project || !scope || !runID) return undefined
    let active = true
    let source = null

    const readRunResponse = async (res) => {
      if (res.status === 404) return { missing: true }
      if (!res.ok) return { failure: (await requestError(res)).message }
      return readJSON(res)
    }

    const startStream = (afterID) => {
      if (typeof EventSource === 'undefined') return
      const url = runStreamPath(project, scope, host, runID, afterID)
      source = new EventSource(url)
      setStreaming(true)

      const mergeRun = (event) => {
        if (!active || !event.data) return
        try {
          const next = parseJSON(event.data)
          if (next && typeof next === 'object') {
            setRun((prev) =>
              prev
                ? { ...prev, ...next, current_task: next.current_task || '' }
                : next,
            )
          }
        } catch {
          // Ignore malformed event payloads so the stream stays alive.
        }
      }

      source.addEventListener('run', mergeRun)
      source.addEventListener('task', (event) => {
        if (!active || !event.data) return
        try {
          const task = parseJSON(event.data)
          if (!task || typeof task !== 'object') return
          setTasks((prev) => {
            if (
              task.id !== undefined &&
              prev.some((existing) => String(existing.id) === String(task.id))
            ) {
              return prev
            }
            return [...prev, task]
          })
        } catch {
          // Ignore malformed event payloads so the stream stays alive.
        }
      })
      source.addEventListener('done', (event) => {
        mergeRun(event)
        if (active) setStreaming(false)
        source?.close()
      })
      source.addEventListener('error', () => {
        if (active && source?.readyState === EventSource.CLOSED) {
          setStreaming(false)
        }
      })
    }

    const refresh = async () => {
      try {
        // Fetch the current snapshot first (so 404 and RFC 9457 error bodies
        // are reported accurately), then attach an SSE stream when the run is
        // still queued or running so new task results appear as they happen.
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
        setAllMode(false)
        setError(null)
        if (isActiveRunState(detail?.state)) {
          const lastID =
            loadedTasks.length > 0
              ? loadedTasks[loadedTasks.length - 1]?.id
              : ''
          startStream(lastID)
        }
      } catch (err) {
        if (active) setError(err.message)
      }
    }
    refresh()
    return () => {
      active = false
      source?.close()
    }
  }, [project, scope, host, runID, loading])

  const state = run ? runState(run) : ''
  const isLive = Boolean(run && (streaming || isActiveRunState(state)))
  const visibleTasksCount = allMode
    ? tasks.length
    : tasks.filter((task) => statusFilter.has(task.status || 'unknown')).length

  useEffect(() => {
    if (!isLive || !follow) return
    const el = tasksContainerRef.current
    if (!el) return
    programmaticScrollRef.current = true
    el.scrollTop = el.scrollHeight
  }, [isLive, follow, visibleTasksCount, run?.current_task, state])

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
  const loadedStatuses = Object.keys(statusCounts)
  const sameSet = (left, right) =>
    left.size === right.size && [...left].every((s) => right.has(s))
  const allSelected =
    allMode ||
    (loadedStatuses.length > 0 &&
      loadedStatuses.every((status) => statusFilter.has(status)))
  const visibleTasks = allMode
    ? tasks
    : tasks.filter((task) => statusFilter.has(task.status || 'unknown'))

  const toggleStatus = (status) => {
    // From either broad starting point (the default set or "All"), the first
    // click isolates one status; later clicks add/remove it inclusion-style.
    // This keeps "click skipped" and "click ok + skipped" meaningful with
    // skipped hidden by default.
    const broad =
      allMode ||
      sameSet(statusFilter, defaultTaskStatuses()) ||
      (loadedStatuses.length > 0 &&
        loadedStatuses.every((s) => statusFilter.has(s)))
    if (broad) {
      setAllMode(false)
      setStatusFilter(new Set([status]))
      return
    }
    setStatusFilter((current) => {
      const next = new Set(current)
      if (next.has(status)) next.delete(status)
      else next.add(status)
      return next
    })
  }
  const toggleExpanded = (id) =>
    setExpandedID((current) => (current === id ? null : id))

  const downloadRawLogs = () => {
    const blob = new Blob([String(run.error ?? '')], {
      type: 'text/plain;charset=utf-8',
    })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = `run-${run.id}-raw-logs.log`
    document.body.appendChild(link)
    link.click()
    link.remove()
    URL.revokeObjectURL(url)
  }

  const cancelRun = async () => {
    setCanceling(true)
    setCancelError(null)
    try {
      const updated = await apiJSON(runApiPath(project, scope, host, runID), {
        method: 'PATCH',
        body: [{ op: 'replace', path: '/state', value: 'cancelled' }],
      })
      if (updated && typeof updated === 'object') {
        setRun((prev) =>
          prev ? { ...prev, ...updated, current_task: '' } : updated,
        )
      }
      setStreaming(false)
    } catch (err) {
      setCancelError(err?.message || 'Could not cancel run')
    } finally {
      setCanceling(false)
    }
  }

  return (
    <Stack gap="md" h="100%" style={{ minHeight: 0 }}>
      <Card withBorder>
        <Stack gap="xs">
          <Text
            size="xs"
            c="dimmed"
            onClick={onBack}
            style={{ cursor: 'pointer', alignSelf: 'flex-start' }}
          >
            {host ? '← back to host' : '← back to playbooks'}
          </Text>
          <Group justify="space-between" wrap="wrap">
            <Group gap="sm" wrap="wrap">
              <Title order={4} title={run.id}>
                Run #{shortRunId(run.id)}
              </Title>
              <CopyButton value={String(run.id)}>
                {({ copied, copy }) => (
                  <Tooltip
                    label={copied ? 'Copied run ID' : 'Copy full run ID'}
                  >
                    <ActionIcon
                      size="sm"
                      variant="subtle"
                      color={copied ? 'teal' : 'gray'}
                      aria-label="Copy full run ID"
                      onClick={copy}
                    >
                      {copied ? (
                        <IconCheck size={14} />
                      ) : (
                        <IconCopy size={14} />
                      )}
                    </ActionIcon>
                  </Tooltip>
                )}
              </CopyButton>
              <StatusBadge status={state} />
              {streaming && (
                <Badge variant="dot" color="blue">
                  live
                </Badge>
              )}
              <Badge variant="light">{run.playbook || scope}</Badge>
              {host && <Badge variant="subtle">{host}</Badge>}
              {run.check && (
                <Badge variant="light" color="blue">
                  check
                </Badge>
              )}
            </Group>
            <Group gap="sm">
              {run.error && (
                <Button
                  size="xs"
                  variant="light"
                  leftSection={<IconDownload size={14} />}
                  onClick={downloadRawLogs}
                >
                  Download raw logs
                </Button>
              )}
              {isActiveRunState(state) && (
                <Button
                  size="xs"
                  color="red"
                  variant="light"
                  loading={canceling}
                  onClick={cancelRun}
                >
                  Cancel run
                </Button>
              )}
            </Group>
          </Group>
        </Stack>
        <Group gap="xl" mt="md" wrap="wrap">
          <Text size="sm">Started: {fmtTime(run.started_at)}</Text>
          <Text size="sm">Duration: {fmtDuration(run.duration_ms)}</Text>
          <Text size="sm">Exit code: {run.exit_code ?? '—'}</Text>
          <Text size="sm">
            Hosts OK:{' '}
            {Number(run.hosts || 0) > 0 ? `${okHosts} / ${run.hosts}` : '—'}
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

      {cancelError && (
        <Alert color="red" title="Could not cancel run">
          {cancelError}
        </Alert>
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
          <Group gap="xs">
            {isLive && (
              <Button
                size="compact-xs"
                variant={follow ? 'filled' : 'light'}
                color={follow ? 'blue' : 'gray'}
                leftSection={<IconArrowDown size={14} />}
                aria-pressed={follow}
                onClick={() => {
                  setFollow((prev) => {
                    const next = !prev
                    if (next && tasksContainerRef.current) {
                      programmaticScrollRef.current = true
                      tasksContainerRef.current.scrollTop =
                        tasksContainerRef.current.scrollHeight
                    }
                    return next
                  })
                }}
              >
                {follow ? 'Following' : 'Follow'}
              </Button>
            )}
            <Text size="xs" c="dimmed">
              {visibleTasks.length === tasks.length
                ? `${tasks.length} shown`
                : `${visibleTasks.length} of ${tasks.length} shown`}
            </Text>
          </Group>
        </Group>
        <Group gap="xs" mb="sm">
          <Button
            size="compact-xs"
            variant={allSelected ? 'filled' : 'light'}
            color="gray"
            onClick={() => {
              setAllMode(true)
              setStatusFilter(new Set(Object.keys(statusCounts)))
            }}
          >
            All ({tasks.length})
          </Button>
          {TASK_STATUSES.map((status) => (
            <Button
              key={status}
              size="compact-xs"
              variant={
                statusCounts[status] && (allMode || statusFilter.has(status))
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
          ref={tasksContainerRef}
          onScroll={(event) => {
            if (!isLive) return
            if (programmaticScrollRef.current) {
              programmaticScrollRef.current = false
              return
            }
            const el = event.currentTarget
            const nearBottom =
              el.scrollHeight - el.scrollTop - el.clientHeight <= 24
            setFollow((prev) => (prev === nearBottom ? prev : nearBottom))
          }}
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
              {isActiveRunState(state) && (
                <Table.Tr data-testid="running-task-row">
                  <Table.Td>
                    <Text size="sm" c="dimmed">
                      {host || '—'}
                    </Text>
                  </Table.Td>
                  <Table.Td>
                    <Group gap="xs" wrap="nowrap">
                      <Loader size="xs" aria-label="Task running" />
                      <Text
                        size="sm"
                        c={run.current_task ? undefined : 'dimmed'}
                      >
                        {run.current_task ||
                          (state === 'queued'
                            ? 'Waiting for run to start…'
                            : 'Running next task…')}
                      </Text>
                    </Group>
                  </Table.Td>
                  <Table.Td>
                    <StatusBadge status={state} />
                  </Table.Td>
                  <Table.Td>
                    <Text size="sm" c="dimmed">
                      —
                    </Text>
                  </Table.Td>
                  <Table.Td />
                </Table.Tr>
              )}
              {visibleTasks.length === 0 && !isActiveRunState(state) && (
                <Table.Tr>
                  <Table.Td colSpan={5}>
                    {tasks.length === 0
                      ? run.error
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
