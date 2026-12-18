import { useEffect, useState } from 'react'
import { IconPlayerPlay, IconRefresh } from '@tabler/icons-react'
import {
  ActionIcon,
  Alert,
  Button,
  Card,
  Center,
  Group,
  Loader,
  Stack,
  Table,
  Tabs,
  Text,
  Title,
} from '@mantine/core'
import { useParams, useSearchParams } from 'react-router-dom'
import { asArray, playbookHostPath, readJSON, triggerRun } from './api'
import { CodeView } from './CodeView'
import { fmtAgo, fmtTime, parseFacts } from './format'
import { StatusBadge } from './StatusBadge'
import { TextLink } from './TextLink'

// HostView reads runs from the playbook-scoped host URL. The playbook is an
// explicit selector because runs are no longer available through a global
// host endpoint. A host may be absent from the first playbook's inventory, so
// when the initial playbook has no runs we probe the other playbooks once and
// switch to the first one that has runs for this host. Per-task results live on
// the run view linked from each row.
export function HostView({
  host,
  record,
  project,
  playbooks,
  runHref,
  onBack,
  initialPlaybook = '',
}) {
  const [playbook, setPlaybook] = useState(initialPlaybook || '')
  const [runs, setRuns] = useState([])
  const [error, setError] = useState(null)
  const [manualPlaybook, setManualPlaybook] = useState(Boolean(initialPlaybook))
  const [autoChecked, setAutoChecked] = useState(false)
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState(null)
  const [notice, setNotice] = useState(null)
  const [refreshKey, setRefreshKey] = useState(0)
  const options = playbooks.map((pb) => pb.name).filter(Boolean)
  const optionsKey = options.join('\u0000')

  useEffect(() => {
    setPlaybook(initialPlaybook || '')
    setManualPlaybook(Boolean(initialPlaybook))
    setAutoChecked(false)
    setActionError(null)
    setNotice(null)
  }, [project, host, initialPlaybook])

  const runOnHost = async () => {
    setBusy(true)
    setActionError(null)
    setNotice(null)
    try {
      const result = await triggerRun(
        playbookHostPath(project, playbook, host, 'runs'),
      )
      setNotice(`Run #${result.run_id} queued on ${host}`)
      setRuns((current) => [
        {
          run_id: result.run_id,
          host,
          playbook,
          started_at: new Date().toISOString(),
          status: 'queued',
          ok: 0,
          changed: 0,
          failed: 0,
          unreachable: 0,
          skipped: 0,
        },
        ...current,
      ])
      setRefreshKey((n) => n + 1)
    } catch (err) {
      setActionError(err.message)
    } finally {
      setBusy(false)
    }
  }

  useEffect(() => {
    if (initialPlaybook && options.includes(initialPlaybook)) {
      if (playbook !== initialPlaybook) {
        setManualPlaybook(true)
        setPlaybook(initialPlaybook)
      }
      return
    }
    if (!playbook && options.length > 0) setPlaybook(options[0])
  }, [optionsKey, playbook, initialPlaybook])

  useEffect(() => {
    setRuns([])
    setError(null)
    if (!project || !playbook) return undefined
    let active = true
    const hasRuns = (name) =>
      Boolean(record?.last_runs?.[name] || record?.last_run?.playbook === name)
    const refresh = async () => {
      try {
        const res = await fetch(
          playbookHostPath(project, playbook, host, `runs?limit=10`),
        )
        if (!res.ok) throw new Error(`HTTP ${res.status}`)
        const data = asArray(await readJSON(res))
        if (!active) return
        if (
          data.length === 0 &&
          !manualPlaybook &&
          !autoChecked &&
          options.length > 1
        ) {
          let found = ''
          for (const name of options) {
            if (name === playbook) continue
            if (!active) return
            if (await hasRuns(name)) {
              found = name
              break
            }
          }
          if (!active) return
          setAutoChecked(true)
          if (found) {
            setPlaybook(found)
            return
          }
        }
        setRuns(data)
        setError(null)
      } catch (err) {
        if (active) setError(err.message)
      }
    }
    refresh()
    return () => {
      active = false
    }
  }, [
    project,
    playbook,
    host,
    manualPlaybook,
    autoChecked,
    optionsKey,
    refreshKey,
  ])

  const facts = parseFacts(record?.facts)
  const factsEmpty =
    facts === null ||
    (typeof facts === 'object' && Object.keys(facts).length === 0)
  const factsCode =
    typeof facts === 'string' ? facts : JSON.stringify(facts, null, 2)

  return (
    <Stack gap="md" h="100%" style={{ minHeight: 0 }}>
      <Card withBorder>
        <Group justify="space-between">
          <Group gap="sm" align="center">
            <Text fw="bold">{host}</Text>
            <Text size="xs" c="dimmed">
              {project}
            </Text>
            {runs[0] && (
              <>
                <StatusBadge status={runs[0].status} />
                <Text size="xs" c="dimmed">
                  last run {fmtAgo(runs[0].started_at)}
                </Text>
              </>
            )}
          </Group>
          <Text
            size="sm"
            c="dimmed"
            onClick={onBack}
            style={{ cursor: 'pointer' }}
          >
            ← back to hosts
          </Text>
        </Group>
      </Card>

      <Tabs
        defaultValue="runs"
        variant="outline"
        radius="md"
        style={{
          flex: 1,
          minHeight: 0,
          display: 'flex',
          flexDirection: 'column',
        }}
      >
        <Tabs.List>
          <Tabs.Tab value="runs">Playbook Runs</Tabs.Tab>
          <Tabs.Tab value="facts">Ansible Facts</Tabs.Tab>
        </Tabs.List>

        <Tabs.Panel value="runs" pt="md">
          <Card withBorder>
            <Group justify="space-between" mb="sm" wrap="wrap">
              <Group gap="xs" align="center" wrap="wrap">
                <Title order={5}>Playbook runs</Title>
                <ActionIcon
                  variant="subtle"
                  color="gray"
                  aria-label="Refresh host runs"
                  title="Refresh"
                  onClick={() => setRefreshKey((n) => n + 1)}
                >
                  <IconRefresh size={16} />
                </ActionIcon>
              </Group>
              <Button
                aria-label={`Run ${playbook} on ${host}`}
                size="sm"
                variant="light"
                color="blue"
                leftSection={<IconPlayerPlay size={14} />}
                loading={busy}
                disabled={!playbook}
                onClick={runOnHost}
              >
                Run on this host
              </Button>
            </Group>
            {error && (
              <Alert color="red" mb="sm" title="Could not load runs">
                {error}
              </Alert>
            )}
            {actionError && (
              <Alert color="red" mb="sm" title="Could not trigger run">
                {actionError}
              </Alert>
            )}
            {notice && (
              <Alert color="teal" mb="sm" title="Run queued">
                {notice}
              </Alert>
            )}
            <Table>
              <Table.Thead>
                <Table.Tr>
                  <Table.Th>Run</Table.Th>
                  <Table.Th>Started</Table.Th>
                  <Table.Th>Status</Table.Th>
                  <Table.Th>ok</Table.Th>
                  <Table.Th>changed</Table.Th>
                  <Table.Th>failed</Table.Th>
                  <Table.Th>unreachable</Table.Th>
                  <Table.Th>skipped</Table.Th>
                </Table.Tr>
              </Table.Thead>
              <Table.Tbody>
                {runs.map((r) => (
                  <Table.Tr key={r.run_id}>
                    <Table.Td>
                      <TextLink
                        to={runHref(r.run_id, { playbook, host })}
                        title="View tasks for this run"
                      >
                        #{r.run_id}
                      </TextLink>
                    </Table.Td>
                    <Table.Td>{fmtTime(r.started_at)}</Table.Td>
                    <Table.Td>
                      <StatusBadge status={r.status} />
                    </Table.Td>
                    <Table.Td>{r.ok}</Table.Td>
                    <Table.Td>{r.changed}</Table.Td>
                    <Table.Td>
                      <Text
                        component="span"
                        c={r.failed > 0 ? 'red' : 'inherit'}
                      >
                        {r.failed}
                      </Text>
                    </Table.Td>
                    <Table.Td>
                      <Text
                        component="span"
                        c={r.unreachable > 0 ? 'orange' : 'inherit'}
                      >
                        {r.unreachable}
                      </Text>
                    </Table.Td>
                    <Table.Td>{r.skipped}</Table.Td>
                  </Table.Tr>
                ))}
                {runs.length === 0 && (
                  <Table.Tr>
                    <Table.Td colSpan={8}>
                      {options.length === 0
                        ? 'No playbooks configured for this project'
                        : `No runs recorded for this host in ${playbook || 'this playbook'} yet`}
                    </Table.Td>
                  </Table.Tr>
                )}
              </Table.Tbody>
            </Table>
          </Card>
        </Tabs.Panel>

        <Tabs.Panel value="facts" pt="md" style={{ flex: 1, minHeight: 0 }}>
          <Card
            withBorder
            style={{
              height: '100%',
              minHeight: 0,
              display: 'flex',
              flexDirection: 'column',
            }}
          >
            {!factsEmpty ? (
              <CodeView code={factsCode} language="json" />
            ) : (
              <Text size="sm" c="dimmed">
                No Ansible facts recorded for this host
              </Text>
            )}
          </Card>
        </Tabs.Panel>
      </Tabs>
    </Stack>
  )
}

export function HostViewRoute({
  hosts,
  project,
  playbooks,
  runHref,
  loading,
  reloading,
  onBack,
}) {
  const { host } = useParams()
  const [params] = useSearchParams()
  const initialPlaybook = params.get('playbook') || ''
  if (loading || reloading) {
    return (
      <Center py="xl">
        <Loader />
      </Center>
    )
  }
  const record = hosts.find((h) => h.name === host)
  if (!record) {
    return (
      <Alert color="gray" title="Host not found">
        It may have been removed from the inventory.
      </Alert>
    )
  }
  return (
    <HostView
      host={host}
      record={record}
      project={project}
      playbooks={playbooks}
      runHref={runHref}
      onBack={onBack}
      initialPlaybook={initialPlaybook}
    />
  )
}
