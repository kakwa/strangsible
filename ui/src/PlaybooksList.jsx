import { useEffect, useState } from 'react'
import { IconPlayerPlay } from '@tabler/icons-react'
import {
  Alert,
  Badge,
  Button,
  Card,
  Group,
  Loader,
  Table,
  Text,
  Title,
  UnstyledButton,
} from '@mantine/core'
import {
  apiJSON,
  buildHref,
  playbookFilePath,
  playbookPath,
  triggerRun,
} from './api'
import { CodeView } from './CodeView'
import { fmtAgo, fmtTime, shortRunId } from './format'
import { PagedListCard } from './PagedListCard'
import { ResourceTable } from './ResourceTable'
import { hostStatusColor } from './StatusBadge'
import { TextLink } from './TextLink'
import { useAction } from './useAction'
import { useResource } from './useResource'

export function PlaybooksList({
  project,
  playbooks,
  loading,
  runHref,
  onNavigate,
  match,
  onMatchChange,
  loadMore,
  hasMore,
  loadingMore,
  listError,
  onRefresh,
}) {
  const [selection, setSelection] = useState(null)
  const [notice, setNotice] = useState(null)
  const {
    busy,
    error: actionError,
    clearError: clearActionError,
    run,
  } = useAction()

  useEffect(() => {
    setSelection(null)
    clearActionError()
    setNotice(null)
  }, [project, clearActionError])

  const runPlaybook = (playbook) => {
    setNotice(null)
    run(playbook, async () => {
      const result = await triggerRun(playbookPath(project, playbook, 'runs'))
      setNotice(`Run #${result.run_id} queued for ${playbook}`)
      onRefresh()
    })
  }

  const {
    data: file,
    loading: fileLoading,
    error: fileError,
  } = useResource(
    selection && project
      ? async (signal) => {
          const payload = await apiJSON(
            playbookFilePath(project, selection.playbook, selection.kind),
            { signal },
          )
          return {
            path: payload?.path || selection.label,
            content:
              typeof payload?.content === 'string' ? payload.content : '',
          }
        }
      : null,
    [project, selection?.playbook, selection?.kind],
  )

  // An inline host inventory is passed straight to Ansible with -i; it has no
  // file on disk to display, so leave it as plain text in the table.
  const isDirectHostInventory = (value) => /,\s*$/.test((value || '').trim())

  const fileLink = (playbook, kind, label) => {
    const active = selection?.playbook === playbook && selection?.kind === kind
    return (
      <UnstyledButton
        onClick={() => setSelection(active ? null : { playbook, kind, label })}
        aria-expanded={active}
        style={{ cursor: active ? 'zoom-out' : 'zoom-in' }}
      >
        <Text
          size="sm"
          ff="monospace"
          c="blue"
          style={{ textDecoration: 'underline', cursor: 'inherit' }}
        >
          {label}
        </Text>
      </UnstyledButton>
    )
  }

  return (
    <PagedListCard
      title="Playbooks"
      refreshLabel="Refresh playbooks"
      onRefresh={onRefresh}
      searchLabel="Search playbooks by name"
      match={match}
      onMatchChange={onMatchChange}
      listError={listError}
      errorTitle="Could not load playbooks"
      loading={loading}
      loadingMore={loadingMore}
      loadingMoreLabel="Loading more playbooks"
      hasMore={hasMore}
      loadMore={loadMore}
      watch={playbooks.length}
      alerts={
        <>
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
        </>
      }
      footer={
        selection && (
          <Card
            withBorder
            mt="md"
            style={{
              flex: 1,
              minHeight: 0,
              display: 'flex',
              flexDirection: 'column',
            }}
          >
            <Group justify="space-between" mb="sm" wrap="wrap">
              <Group gap="sm" wrap="wrap">
                <Title order={5}>{selection.label}</Title>
                <Text size="xs" c="dimmed">
                  {selection.playbook}
                </Text>
              </Group>
              <Button
                variant="subtle"
                size="compact-sm"
                onClick={() => setSelection(null)}
              >
                Close
              </Button>
            </Group>
            {fileError && (
              <Alert color="red" mb="sm" title="Could not load file">
                {fileError}
              </Alert>
            )}
            {fileLoading ? (
              <Loader size="sm" aria-label="Loading file" />
            ) : (
              <CodeView
                code={file?.content ?? ''}
                path={file?.path ?? selection.label}
              />
            )}
          </Card>
        )
      }
    >
      <ResourceTable
        minWidth={720}
        columns={[
          'Playbook',
          'Path',
          'Inventory',
          'Status',
          'Last run',
          'Actions',
        ]}
        items={playbooks}
        empty={
          loading
            ? 'Loading playbooks…'
            : match.trim()
              ? `No playbooks matching “${match.trim()}”`
              : 'No playbooks configured for this project'
        }
        renderRow={(pb) => {
          const totalHosts = Number(pb.hosts || 0)
          const okHosts = totalHosts - pb.failed_hosts - pb.unreachable_hosts
          const unreachable = pb.last_status === 'unreachable'
          const failed = pb.failed_hosts > 0 || unreachable
          const color =
            totalHosts === 0
              ? pb.last_status === 'failed' || unreachable
                ? 'red'
                : 'gray'
              : unreachable
                ? 'red'
                : hostStatusColor(okHosts, totalHosts)
          const hostUnit = totalHosts === 1 ? 'Host' : 'Hosts'
          const statusLabel =
            totalHosts === 0
              ? pb.last_status === 'failed'
                ? 'Failed'
                : unreachable
                  ? 'Unreachable'
                  : '—'
              : failed
                ? `${okHosts} / ${totalHosts} ${hostUnit}`
                : `${okHosts} / ${totalHosts} ${hostUnit} OK`
          const statusTitle =
            totalHosts === 0
              ? pb.last_status === 'failed'
                ? 'Run failed before host recap'
                : 'No host recap'
              : unreachable
                ? `${okHosts} of ${totalHosts} hosts reachable`
                : `${okHosts} of ${totalHosts} hosts OK`

          return (
            <Table.Tr key={pb.name}>
              <Table.Td>
                <TextLink
                  to={buildHref(`/playbooks/${encodeURIComponent(pb.name)}`, {
                    project,
                  })}
                  onClick={onNavigate}
                  title="View the last runs of this playbook"
                >
                  {pb.name}
                </TextLink>
              </Table.Td>
              <Table.Td>
                {pb.playbook ? fileLink(pb.name, 'playbook', pb.playbook) : '—'}
              </Table.Td>
              <Table.Td>
                {pb.inventory ? (
                  isDirectHostInventory(pb.inventory) ? (
                    <Text size="sm" ff="monospace">
                      {pb.inventory}
                    </Text>
                  ) : (
                    fileLink(pb.name, 'inventory', pb.inventory)
                  )
                ) : (
                  '—'
                )}
              </Table.Td>
              <Table.Td>
                {pb.last_run_at ? (
                  <Badge
                    color={color}
                    variant="light"
                    title={statusTitle}
                    style={{ whiteSpace: 'nowrap', flexShrink: 0 }}
                  >
                    {statusLabel}
                  </Badge>
                ) : (
                  <Text size="xs" c="dimmed">
                    never run
                  </Text>
                )}
              </Table.Td>
              <Table.Td>
                {pb.last_run_at ? (
                  <Group gap="xs" wrap="nowrap">
                    {pb.last_run_id && (
                      <TextLink
                        to={runHref(pb.last_run_id, { playbook: pb.name })}
                        onClick={onNavigate}
                        title={`Run #${pb.last_run_id}`}
                      >
                        #{shortRunId(pb.last_run_id)}
                      </TextLink>
                    )}
                    <Text size="xs" c="dimmed" title={fmtTime(pb.last_run_at)}>
                      {fmtAgo(pb.last_run_at)}
                    </Text>
                  </Group>
                ) : (
                  '—'
                )}
              </Table.Td>
              <Table.Td>
                <Group gap="xs" wrap="nowrap">
                  <Button
                    aria-label={`Run ${pb.name}`}
                    size="xs"
                    variant="light"
                    color="blue"
                    leftSection={<IconPlayerPlay size={13} />}
                    loading={busy === pb.name}
                    onClick={() => runPlaybook(pb.name)}
                  >
                    Run
                  </Button>
                </Group>
              </Table.Td>
            </Table.Tr>
          )
        }}
      />
    </PagedListCard>
  )
}
