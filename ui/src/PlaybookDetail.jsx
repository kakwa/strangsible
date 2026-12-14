import { useCallback, useEffect, useState } from 'react'
import {
  IconAlertCircle,
  IconPlayerPlay,
  IconRefresh,
  IconServer2,
} from '@tabler/icons-react'
import {
  ActionIcon,
  Alert,
  Badge,
  Button,
  Card,
  Group,
  Loader,
  Stack,
  Table,
  Text,
  Title,
} from '@mantine/core'
import { Link } from 'react-router-dom'
import { asArray, playbookPath, readJSON, triggerRun } from './api'
import { fmtDuration, fmtTime } from './format'
import { StatusBadge, runState } from './StatusBadge'

// PlaybookDetail lists the recent runs of a single playbook, mirroring the
// per-host run history: the header card names the playbook and links back to
// its filtered hosts page, and the runs card refreshes or triggers new runs.
export function PlaybookDetail({ project, playbook, runHref }) {
  const [runs, setRuns] = useState(null)
  const [error, setError] = useState(null)
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [refreshKey, setRefreshKey] = useState(0)
  const [triggered, setTriggered] = useState(null)
  const [runError, setRunError] = useState(null)
  const [running, setRunning] = useState(false)

  const hostsHref = project
    ? `/hosts?project=${encodeURIComponent(project)}&playbook=${encodeURIComponent(playbook)}`
    : `/hosts?playbook=${encodeURIComponent(playbook)}`

  useEffect(() => {
    if (!project) return
    const controller = new AbortController()
    const refresh = refreshing
    if (refresh) setRefreshing(true)
    else setLoading(true)
    setError(null)
    fetch(playbookPath(project, playbook, 'runs?limit=10'), {
      signal: controller.signal,
    })
      .then(async (res) => {
        const payload = await readJSON(res)
        if (!controller.signal.aborted) {
          // readJSON quotes long integer literals so run ids survive the JS
          // number precision limit; keep them strings throughout.
          setRuns(asArray(payload))
        }
      })
      .catch((err) => {
        if (err.name !== 'AbortError' && !controller.signal.aborted) {
          setError(err)
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoading(false)
          setRefreshing(false)
        }
      })
    return () => controller.abort()
  }, [project, playbook, refreshKey, refreshing])

  const onRefresh = useCallback(() => {
    setRefreshKey((n) => n + 1)
  }, [])

  const trigger = useCallback(async () => {
    setRunning(true)
    setRunError(null)
    try {
      // The run is queued server-side and appears in the list after the
      // refresh below; prepend a placeholder so the queue is visible now.
      setTriggered({
        id: `queued-${Date.now()}`,
        playbook,
        state: 'queued',
        success: false,
      })
      await triggerRun(playbookPath(project, playbook, 'runs'))
      setRefreshKey((n) => n + 1)
    } catch (err) {
      setTriggered(null)
      setRunError(err)
    } finally {
      setRunning(false)
    }
  }, [project, playbook])

  if (!project) {
    return (
      <Card withBorder padding="lg">
        <Text c="dimmed" ta="center">
          Select a project to view playbook runs
        </Text>
      </Card>
    )
  }

  const rows = (runs || []).map((r) => (
    <Table.Tr key={r.id}>
      <Table.Td>
        <Link to={runHref(r.id, { playbook })}>
          <Text fw="bold">#{r.id}</Text>
        </Link>
      </Table.Td>
      <Table.Td>
        <Text size="sm">{fmtTime(r.started_at)}</Text>
      </Table.Td>
      <Table.Td>
        <StatusBadge status={runState(r)} />
      </Table.Td>
      <Table.Td>
        <Text size="sm">{fmtDuration(r.duration_ms)}</Text>
      </Table.Td>
      <Table.Td>{r.hosts ?? '—'}</Table.Td>
      <Table.Td>
        <Text size="sm" c={(r.failed_hosts || 0) > 0 ? 'red' : 'dimmed'}>
          {r.failed_hosts ?? 0}
        </Text>
      </Table.Td>
      <Table.Td>
        <Text
          size="sm"
          c={(r.unreachable_hosts || 0) > 0 ? 'orange' : 'dimmed'}
        >
          {r.unreachable_hosts ?? 0}
        </Text>
      </Table.Td>
      <Table.Td>{r.check ? <Badge color="gray">check</Badge> : null}</Table.Td>
    </Table.Tr>
  ))

  const queuedRow = triggered ? (
    <Table.Tr key={triggered.id}>
      <Table.Td>
        <Text fw="bold">queued…</Text>
      </Table.Td>
      <Table.Td colSpan={7} ta="center">
        <Text size="sm" c="dimmed">
          Run queued for {playbook}
        </Text>
      </Table.Td>
    </Table.Tr>
  ) : null

  return (
    <Stack gap="md">
      {/* Header card: which playbook these runs belong to. */}
      <Card withBorder padding="lg">
        <Group justify="space-between">
          <div>
            <Title order={4}>
              {playbook}
              <Badge variant="light" color="blue" size="lg" ml="sm">
                {project}
              </Badge>
            </Title>
            <Text size="sm" c="dimmed">
              Last runs of the{' '}
              <Text span component={Link} to={hostsHref} fw="bold" c="blue">
                {playbook}
              </Text>{' '}
              playbook
            </Text>
          </div>
          <Group>
            <Button
              onClick={trigger}
              loading={running}
              leftSection={<IconPlayerPlay size={16} />}
            >
              Run
            </Button>
            <Button
              component={Link}
              to={hostsHref}
              variant="light"
              leftSection={<IconServer2 size={16} />}
            >
              Hosts
            </Button>
          </Group>
        </Group>
      </Card>

      {runError ? (
        <Alert
          icon={<IconAlertCircle size={16} />}
          color="red"
          variant="light"
          title="Could not trigger the run"
          onClose={() => setRunError(null)}
          closable
        >
          {runError.message}
        </Alert>
      ) : null}

      <Card withBorder padding="lg" style={{ flex: 1, minHeight: 0 }}>
        <Group justify="space-between" mb="md">
          <Title order={4}>Runs</Title>
          <Group gap="xs">
            <ActionIcon
              variant="subtle"
              onClick={onRefresh}
              aria-label="Refresh"
            >
              <IconRefresh size={16} />
            </ActionIcon>
          </Group>
        </Group>
        {loading ? (
          <Group justify="center" py="xl">
            <Loader />
          </Group>
        ) : error ? (
          <Alert
            icon={<IconAlertCircle size={16} />}
            color="red"
            variant="light"
            title="Could not load the run history"
          >
            {error.message}
          </Alert>
        ) : (
          <Table.ScrollContainer minWidth={820}>
            <Table verticalSpacing="sm" highlightOnHover>
              <Table.Thead>
                <Table.Tr>
                  <Table.Th>Run</Table.Th>
                  <Table.Th>Started</Table.Th>
                  <Table.Th>Status</Table.Th>
                  <Table.Th>Duration</Table.Th>
                  <Table.Th>Hosts</Table.Th>
                  <Table.Th>Failed</Table.Th>
                  <Table.Th>Unreachable</Table.Th>
                  <Table.Th>Mode</Table.Th>
                </Table.Tr>
              </Table.Thead>
              <Table.Tbody>
                {queuedRow}
                {rows.length ? (
                  rows
                ) : (
                  <Table.Tr>
                    <Table.Td colSpan={8} ta="center">
                      <Text size="sm" c="dimmed">
                        No runs for this playbook yet
                      </Text>
                    </Table.Td>
                  </Table.Tr>
                )}
              </Table.Tbody>
            </Table>
          </Table.ScrollContainer>
        )}
      </Card>
    </Stack>
  )
}
