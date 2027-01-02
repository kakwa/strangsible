import { useEffect, useState } from 'react'
import { IconPlayerPlay } from '@tabler/icons-react'
import {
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
import { apiJSON, asArray, playbookHostPath, triggerRun } from './api'
import { CodeView } from './CodeView'
import { fmtAgo, fmtTime, parseFacts, shortRunId } from './format'
import { RefreshButton } from './RefreshButton'
import { ResourceTable } from './ResourceTable'
import { StatusBadge } from './StatusBadge'
import { TaskChangesTab } from './TaskChangesTab'
import { TextLink } from './TextLink'
import { useAction } from './useAction'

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
  const [notice, setNotice] = useState(null)
  const [refreshKey, setRefreshKey] = useState(0)
  const {
    busy,
    error: actionError,
    clearError: clearActionError,
    run: runAction,
  } = useAction()
  const options = playbooks.map((pb) => pb.name).filter(Boolean)
  const optionsKey = options.join('\u0000')

  useEffect(() => {
    setPlaybook(initialPlaybook || '')
    setManualPlaybook(Boolean(initialPlaybook))
    setAutoChecked(false)
    clearActionError()
    setNotice(null)
  }, [project, host, initialPlaybook, clearActionError])

  const runOnHost = () => {
    setNotice(null)
    runAction(async () => {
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
    })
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
        const data = asArray(
          await apiJSON(
            playbookHostPath(project, playbook, host, 'runs?limit=10'),
          ),
        )
        if (!active) return
        if (
          data.length === 0 &&
          !manualPlaybook &&
          !autoChecked &&
          options.length > 1
        ) {
          const found = options.find(
            (name) => name !== playbook && hasRuns(name),
          )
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
        <Stack gap="xs">
          <Text
            size="xs"
            c="dimmed"
            onClick={onBack}
            style={{ cursor: 'pointer', alignSelf: 'flex-start' }}
          >
            ← back to hosts
          </Text>
          <Group gap="sm" align="center" wrap="wrap">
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
        </Stack>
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
          <Tabs.Tab value="changes">Last Changes</Tabs.Tab>
          <Tabs.Tab value="facts">Ansible Facts</Tabs.Tab>
        </Tabs.List>

        <Tabs.Panel value="runs" pt="md">
          <Card withBorder>
            <Group justify="space-between" mb="sm" wrap="wrap">
              <Group gap="xs" align="center" wrap="wrap">
                <Title order={5}>Playbook runs</Title>
                <RefreshButton
                  label="Refresh host runs"
                  onClick={() => setRefreshKey((n) => n + 1)}
                />
              </Group>
              <Button
                aria-label={`Run ${playbook} on ${host}`}
                size="sm"
                variant="light"
                color="blue"
                leftSection={<IconPlayerPlay size={14} />}
                loading={Boolean(busy)}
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
            <ResourceTable
              minWidth={680}
              columns={[
                'Run',
                'Started',
                'Status',
                'OK',
                'Changed',
                'Failed',
                'Unreachable',
                'Skipped',
              ]}
              items={runs}
              empty={
                options.length === 0
                  ? 'No playbooks configured for this project'
                  : `No runs recorded for this host in ${playbook || 'this playbook'} yet`
              }
              renderRow={(r) => (
                <Table.Tr key={r.run_id}>
                  <Table.Td>
                    <TextLink
                      to={runHref(r.run_id, { playbook, host })}
                      title={`Run #${r.run_id}`}
                    >
                      #{shortRunId(r.run_id)}
                    </TextLink>
                  </Table.Td>
                  <Table.Td>{fmtTime(r.started_at)}</Table.Td>
                  <Table.Td>
                    <StatusBadge status={r.status} />
                  </Table.Td>
                  <Table.Td>{r.ok}</Table.Td>
                  <Table.Td>{r.changed}</Table.Td>
                  <Table.Td>
                    <Text component="span" c={r.failed > 0 ? 'red' : 'inherit'}>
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
              )}
            />
          </Card>
        </Tabs.Panel>

        <Tabs.Panel value="changes" pt="md">
          <TaskChangesTab
            project={project}
            playbook={playbook}
            host={host}
            runHref={runHref}
          />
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
  onBack,
}) {
  const { host } = useParams()
  const [params] = useSearchParams()
  const initialPlaybook = params.get('playbook') || ''
  if (loading) {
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
