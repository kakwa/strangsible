import { useEffect, useState } from 'react'
import { IconPlayerPlay, IconRefresh, IconSearch } from '@tabler/icons-react'
import {
  ActionIcon,
  Alert,
  Badge,
  Button,
  Card,
  Group,
  Input,
  Loader,
  NativeSelect,
  Table,
  Text,
  Title,
} from '@mantine/core'
import { playbookHostPath, triggerRun } from './api'
import { TextLink } from './TextLink'
import { StatusBadge } from './StatusBadge'
import { InfiniteScrollSentinel } from './InfiniteScrollSentinel'
import { fmtAgo } from './format'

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
  const [search, setSearch] = useState(match)
  const [busy, setBusy] = useState('')
  const [runError, setRunError] = useState(null)

  useEffect(() => {
    setSearch(match)
  }, [match])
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
  const runHost = async (host) => {
    if (!project || !activePlaybook) return
    setBusy(host)
    setRunError(null)
    try {
      await triggerRun(playbookHostPath(project, activePlaybook, host, 'runs'))
      onRefresh?.()
    } catch (err) {
      setRunError(err)
    } finally {
      setBusy('')
    }
  }

  // Keep the active playbook in the link: the host view opens scoped
  // to it, matching the row-click navigation.
  const hostHref = (name) => {
    const next = new URLSearchParams()
    if (project) next.set('project', project)
    if (activePlaybook) next.set('playbook', activePlaybook)
    const query = next.toString()
    return `/hosts/${encodeURIComponent(name)}${query ? `?${query}` : ''}`
  }

  return (
    <Card withBorder style={{ overflow: 'visible' }}>
      <Group justify="space-between" mb="sm" wrap="wrap">
        <Group gap="xs" align="center">
          <Title order={4}>Hosts</Title>
          {onRefresh && (
            <ActionIcon
              variant="subtle"
              color="gray"
              aria-label="Refresh hosts"
              title="Refresh"
              onClick={onRefresh}
            >
              <IconRefresh size={16} />
            </ActionIcon>
          )}
        </Group>
        <Group gap="sm" align="center" wrap="wrap">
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
          <Input
            aria-label="Search hosts by name"
            placeholder="Search hosts by name"
            leftSection={<IconSearch size={14} />}
            value={search}
            onChange={(event) => {
              const value = event.currentTarget.value
              setSearch(value)
              onMatchChange(value)
            }}
            style={{ width: 220 }}
          />
        </Group>
      </Group>
      {listError && (
        <Alert color="red" mb="sm" title="Could not load hosts">
          {listError}
        </Alert>
      )}
      {runError && (
        <Alert
          color="red"
          mb="sm"
          title="Could not queue the run"
          onClose={() => setRunError(null)}
          closable
        >
          {runError.message}
        </Alert>
      )}
      <Table>
        <Table.Thead>
          <Table.Tr>
            <Table.Th>Host</Table.Th>
            <Table.Th>IP</Table.Th>
            <Table.Th>Groups</Table.Th>
            <Table.Th>Status</Table.Th>
            <Table.Th>Last run</Table.Th>
            <Table.Th>Last change</Table.Th>
            <Table.Th>Actions</Table.Th>
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {visible.map((h) => (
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
          ))}
          {visible.length === 0 && (
            <Table.Tr>
              <Table.Td colSpan={7}>
                {loading
                  ? 'Loading hosts…'
                  : reloading
                    ? 'Strangsible is reloading…'
                    : options.length === 0
                      ? 'No playbooks configured for this project'
                      : search.trim()
                        ? `No hosts matching “${search.trim()}”`
                        : `No hosts have runs in ${activePlaybook || 'this playbook'} yet`}
              </Table.Td>
            </Table.Tr>
          )}
        </Table.Tbody>
      </Table>
      {loadingMore && (
        <Group justify="center" py="sm">
          <Loader size="sm" aria-label="Loading more hosts" />
        </Group>
      )}
      <InfiniteScrollSentinel
        enabled={!loading}
        hasMore={hasMore}
        loading={loading || loadingMore}
        watch={hosts.length}
        onLoadMore={loadMore}
      />
    </Card>
  )
}
