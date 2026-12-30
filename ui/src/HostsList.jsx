import { useEffect } from 'react'
import { IconPlayerPlay } from '@tabler/icons-react'
import {
  Alert,
  Badge,
  Button,
  Group,
  NativeSelect,
  Table,
  Text,
} from '@mantine/core'
import { buildHref, playbookHostPath, triggerRun } from './api'
import { fmtAgo } from './format'
import { PagedListCard } from './PagedListCard'
import { ResourceTable } from './ResourceTable'
import { StatusBadge } from './StatusBadge'
import { TextLink } from './TextLink'
import { useAction } from './useAction'

export function HostsList({
  hosts,
  playbooks,
  playbook,
  project,
  onPlaybookChange,
  onHost,
  group,
  onGroupChange,
  groupOptions,
  match,
  onMatchChange,
  loadMore,
  hasMore,
  loading,
  loadingMore,
  listError,
  onRefresh,
  reloading,
}) {
  const { busy, error: runError, clearError: clearRunError, run } = useAction()
  const options = playbooks.map((pb) => pb.name).filter(Boolean)
  const optionsKey = options.join('\u0000')
  // Resolve the active playbook synchronously once playbooks arrive so the
  // list, links, and row clicks never render unfiltered or drop `playbook=`
  // before the URL sync effect runs.
  const activePlaybook =
    playbook && options.includes(playbook) ? playbook : options[0] || ''
  // last_runs ships with each host, so selecting a playbook no longer needs
  // one run-history request per row.
  const visible = activePlaybook
    ? hosts.filter((h) =>
        Boolean(
          h.last_runs?.[activePlaybook] ||
          h.last_run?.playbook === activePlaybook,
        ),
      )
    : []

  // Auto-select the first playbook when none (or an unknown one) is active.
  // Only auto-select while the browser is actually on the hosts list so a
  // late effect run cannot rewrite the URL after navigating away.
  useEffect(() => {
    if (options.length === 0) return
    if (window.location.pathname !== '/hosts') return
    if (!playbook || !options.includes(playbook)) {
      onPlaybookChange(options[0], true)
    }
  }, [optionsKey, playbook, onPlaybookChange])

  // Queue a run for one host of the selected playbook; the row's own click
  // handler must not fire, so the button stops propagation.
  const runHost = (host) => {
    if (!project || !activePlaybook) return
    run(host, async () => {
      await triggerRun(playbookHostPath(project, activePlaybook, host, 'runs'))
      onRefresh?.()
    })
  }

  // Keep the active playbook in the link: the host view opens scoped
  // to it, matching the row-click navigation.
  const hostHref = (name) =>
    buildHref(`/hosts/${encodeURIComponent(name)}`, {
      project,
      playbook: activePlaybook,
    })

  return (
    <PagedListCard
      title="Hosts"
      refreshLabel="Refresh hosts"
      onRefresh={onRefresh}
      searchLabel="Search hosts by name"
      match={match}
      onMatchChange={onMatchChange}
      listError={listError}
      errorTitle="Could not load hosts"
      loading={loading}
      loadingMore={loadingMore}
      loadingMoreLabel="Loading more hosts"
      hasMore={hasMore}
      loadMore={loadMore}
      watch={hosts.length}
      controls={
        <>
          <Text
            component="label"
            htmlFor="hosts-playbook-select"
            size="sm"
            fw={500}
          >
            Playbook
          </Text>
          <NativeSelect
            id="hosts-playbook-select"
            aria-label="Playbook"
            data={options}
            value={activePlaybook}
            onChange={(event) => onPlaybookChange(event.currentTarget.value)}
            disabled={options.length === 0}
            style={{ minWidth: 220 }}
          />
          {groupOptions.length > 0 && (
            <NativeSelect
              id="hosts-group-select"
              aria-label="Group"
              label="Group"
              data={groupOptions}
              value={group}
              onChange={(event) => onGroupChange(event.currentTarget.value)}
              clearable
              clearableLabel="All groups"
              searchable
              style={{ minWidth: 180 }}
            />
          )}
        </>
      }
      alerts={
        runError && (
          <Alert
            color="red"
            mb="sm"
            title="Could not queue the run"
            onClose={clearRunError}
            closable
          >
            {runError}
          </Alert>
        )
      }
    >
      <ResourceTable
        columns={[
          'Host',
          'IP',
          'Groups',
          'Status',
          'Last run',
          'Last change',
          'Actions',
        ]}
        items={visible}
        empty={
          loading
            ? 'Loading hosts…'
            : reloading
              ? 'Strangsible is reloading…'
              : options.length === 0
                ? 'No playbooks configured for this project'
                : match.trim()
                  ? `No hosts matching “${match.trim()}”`
                  : `No hosts have runs in ${activePlaybook || 'this playbook'} yet`
        }
        renderRow={(h) => (
          <Table.Tr
            key={h.name}
            onClick={() => onHost(h.name, activePlaybook)}
            style={{ cursor: 'pointer' }}
          >
            <Table.Td>
              <TextLink
                to={hostHref(h.name)}
                onClick={(event) => event.stopPropagation()}
              >
                {h.name}
              </TextLink>
            </Table.Td>
            <Table.Td>{h.ip || '—'}</Table.Td>
            <Table.Td>
              <Group gap={4} wrap="wrap">
                {(h.groups || []).map((g) => (
                  <Badge key={g} size="xs" variant="subtle">
                    {g}
                  </Badge>
                ))}
              </Group>
            </Table.Td>
            <Table.Td>
              <StatusBadge status={h.last_status} />
            </Table.Td>
            <Table.Td>
              {fmtAgo(
                (activePlaybook ? h.last_runs?.[activePlaybook] : null)
                  ?.started_at ||
                  h.last_run?.started_at ||
                  h.last_run_at,
              )}
            </Table.Td>
            <Table.Td>
              {h.last_change_at ? fmtAgo(h.last_change_at) : '—'}
            </Table.Td>
            <Table.Td>
              <Button
                aria-label={`Run ${activePlaybook} on ${h.name}`}
                size="xs"
                variant="light"
                color="blue"
                leftSection={<IconPlayerPlay size={13} />}
                loading={busy === h.name}
                disabled={!activePlaybook}
                onClick={(event) => {
                  event.stopPropagation()
                  runHost(h.name)
                }}
              >
                Run
              </Button>
            </Table.Td>
          </Table.Tr>
        )}
      />
    </PagedListCard>
  )
}
