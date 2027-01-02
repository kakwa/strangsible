import { useState } from 'react'
import { useParams, useSearchParams } from 'react-router-dom'
import { IconAlertCircle, IconPlayerPlay } from '@tabler/icons-react'
import {
  Alert,
  Badge,
  Button,
  Card,
  Group,
  Loader,
  Stack,
  Table,
  Tabs,
  Text,
  Title,
} from '@mantine/core'
import { apiJSON, asArray, buildHref, playbookPath, triggerRun } from './api'
import { fmtDuration, fmtTime, shortRunId } from './format'
import { RefreshButton } from './RefreshButton'
import { ResourceTable } from './ResourceTable'
import { StatusBadge, runState } from './StatusBadge'
import { TaskChangesTab } from './TaskChangesTab'
import { TextLink } from './TextLink'
import { useAction } from './useAction'
import { useResource } from './useResource'

// PlaybookView lists the recent runs of a single playbook, mirroring the
// per-host run history: the header card names the playbook and links back to
// the playbooks list, and the runs card refreshes or triggers new runs.
export function PlaybookView({ runHref, onBack }) {
  const { playbook } = useParams()
  const project = useSearchParams()[0].get('project') || ''
  const [triggered, setTriggered] = useState(null)
  const {
    busy: running,
    error: runError,
    clearError: clearRunError,
    run: runAction,
  } = useAction()

  const hostsHref = buildHref('/hosts', { project, playbook })

  const {
    data: runs,
    loading,
    error,
    reload,
  } = useResource(
    project
      ? (signal) =>
          apiJSON(playbookPath(project, playbook, 'runs?limit=10'), {
            signal,
          }).then(asArray)
      : null,
    [project, playbook],
  )

  const trigger = () =>
    runAction(async () => {
      // The run is queued server-side and appears in the list after the
      // refresh below; prepend a placeholder so the queue is visible now.
      setTriggered({
        id: `queued-${Date.now()}`,
        playbook,
        state: 'queued',
        success: false,
      })
      try {
        await triggerRun(playbookPath(project, playbook, 'runs'))
        reload()
      } catch (err) {
        setTriggered(null)
        throw err
      }
    })

  if (!project) {
    return (
      <Card withBorder padding="lg">
        <Text c="dimmed" ta="center">
          Select a project to view playbook runs
        </Text>
      </Card>
    )
  }

  const queuedRow = triggered ? (
    <Table.Tr key={triggered.id}>
      <Table.Td>
        <Text size="sm">queued…</Text>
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
        <Stack gap="xs">
          <Text
            size="xs"
            c="dimmed"
            onClick={onBack}
            style={{ cursor: 'pointer', alignSelf: 'flex-start' }}
          >
            ← back to playbooks
          </Text>
          <div>
            <Title order={4}>
              {playbook}
              <Badge variant="light" color="blue" size="lg" ml="sm">
                {project}
              </Badge>
            </Title>
            <Text size="sm" c="dimmed">
              Last runs of the <TextLink to={hostsHref}>{playbook}</TextLink>{' '}
              playbook
            </Text>
          </div>
        </Stack>
      </Card>

      {runError ? (
        <Alert
          icon={<IconAlertCircle size={16} />}
          color="red"
          variant="light"
          title="Could not trigger the run"
          onClose={clearRunError}
          closable
        >
          {runError}
        </Alert>
      ) : null}

      <Tabs defaultValue="runs" style={{ flex: 1, minHeight: 0 }}>
        <Tabs.List>
          <Tabs.Tab value="runs">Runs</Tabs.Tab>
          <Tabs.Tab value="changes">Last Changes</Tabs.Tab>
        </Tabs.List>

        <Tabs.Panel value="runs" pt="md">
          <Card withBorder padding="lg">
            <Group justify="space-between" mb="md" wrap="wrap">
              <Group gap="xs" align="center" wrap="wrap">
                <Title order={4}>Runs</Title>
                <RefreshButton label="Refresh" onClick={reload} />
              </Group>
              <Button
                aria-label={`Run ${playbook}`}
                size="sm"
                variant="light"
                color="blue"
                leftSection={<IconPlayerPlay size={14} />}
                loading={Boolean(running)}
                onClick={trigger}
              >
                Run Playbook
              </Button>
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
                {error}
              </Alert>
            ) : (
              <ResourceTable
                minWidth={820}
                verticalSpacing="sm"
                highlightOnHover
                columns={[
                  'Run',
                  'Started',
                  'Status',
                  'Duration',
                  'Hosts',
                  'Failed',
                  'Unreachable',
                  'Mode',
                ]}
                items={runs}
                prefixRows={queuedRow}
                emptyProps={{ ta: 'center' }}
                empty={
                  <Text size="sm" c="dimmed">
                    No runs for this playbook yet
                  </Text>
                }
                renderRow={(r) => (
                  <Table.Tr key={r.id}>
                    <Table.Td>
                      <TextLink
                        to={runHref(r.id, { playbook })}
                        title={`Run #${r.id}`}
                      >
                        #{shortRunId(r.id)}
                      </TextLink>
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
                      <Text
                        size="sm"
                        c={(r.failed_hosts || 0) > 0 ? 'red' : 'dimmed'}
                      >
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
                    <Table.Td>
                      {r.check ? <Badge color="gray">check</Badge> : null}
                    </Table.Td>
                  </Table.Tr>
                )}
              />
            )}
          </Card>
        </Tabs.Panel>

        <Tabs.Panel value="changes" pt="md">
          <TaskChangesTab
            project={project}
            playbook={playbook}
            runHref={runHref}
          />
        </Tabs.Panel>
      </Tabs>
    </Stack>
  )
}
