import { useEffect, useState } from 'react'
import {
  IconPlayerPlay,
  IconRefresh,
  IconSearch,
  IconServer2,
} from '@tabler/icons-react'
import {
  ActionIcon,
  Alert,
  Badge,
  Button,
  Card,
  Group,
  Input,
  Loader,
  Table,
  Text,
  Title,
  UnstyledButton,
  useMantineColorScheme,
} from '@mantine/core'
import { Link } from 'react-router-dom'
import { playbookFilePath, playbookPath, readJSON, triggerRun } from './api'
import { CodeView } from './CodeView'
import { InfiniteScrollSentinel } from './InfiniteScrollSentinel'
import { fmtAgo, fmtTime } from './format'
import { hostStatusColor } from './StatusBadge'
import { TextLink } from './TextLink'

export function PlaybooksList({
  project,
  playbooks,
  loading,
  hostHrefForPlaybook,
  runHref,
  onNavigate,
  match,
  onMatchChange,
  loadMore,
  hasMore,
  loadingMore,
  listError,
  onRefresh,
  reloading,
}) {
  const [selection, setSelection] = useState(null)
  const [file, setFile] = useState(null)
  const [fileError, setFileError] = useState(null)
  const [fileLoading, setFileLoading] = useState(false)
  const [busy, setBusy] = useState('')
  const [actionError, setActionError] = useState(null)
  const [notice, setNotice] = useState(null)
  const [search, setSearch] = useState(match)
  const { colorScheme } = useMantineColorScheme()
  const dark = colorScheme === 'dark'

  useEffect(() => {
    setSearch(match)
  }, [match])

  useEffect(() => {
    setSelection(null)
    setFile(null)
    setFileError(null)
    setActionError(null)
    setNotice(null)
  }, [project])

  const runPlaybook = async (playbook) => {
    setBusy(playbook)
    setActionError(null)
    setNotice(null)
    try {
      const result = await triggerRun(playbookPath(project, playbook, 'runs'))
      setNotice(`Run #${result.run_id} queued for ${playbook}`)
      onRefresh()
    } catch (err) {
      setActionError(err.message)
    } finally {
      setBusy('')
    }
  }

  useEffect(() => {
    setFile(null)
    setFileError(null)
    if (!selection || !project) {
      setFileLoading(false)
      return undefined
    }
    let active = true
    setFileLoading(true)
    ;(async () => {
      try {
        const res = await fetch(
          playbookFilePath(project, selection.playbook, selection.kind),
        )
        if (!res.ok) throw new Error(`HTTP ${res.status}`)
        const payload = await readJSON(res)
        if (!active) return
        setFile({
          path: payload?.path || selection.label,
          content: typeof payload?.content === 'string' ? payload.content : '',
        })
      } catch (err) {
        if (active) setFileError(err.message)
      } finally {
        if (active) setFileLoading(false)
      }
    })()
    return () => {
      active = false
    }
  }, [project, selection?.playbook, selection?.kind])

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
    <Card withBorder style={{ overflow: 'visible' }}>
      <Group justify="space-between" mb="sm" wrap="wrap">
        <Group gap="xs" align="center">
          <Title order={4}>Playbooks</Title>
          <ActionIcon
            variant="subtle"
            color="gray"
            aria-label="Refresh playbooks"
            title="Refresh"
            onClick={onRefresh}
          >
            <IconRefresh size={16} />
          </ActionIcon>
        </Group>
        <Group gap="sm" wrap="wrap">
          <Input
            aria-label="Search playbooks by name"
            placeholder="Search playbooks by name"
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
        <Alert color="red" mb="sm" title="Could not load playbooks">
          {listError}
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
            <Table.Th>Playbook</Table.Th>
            <Table.Th>Path</Table.Th>
            <Table.Th>Inventory</Table.Th>
            <Table.Th>Status</Table.Th>
            <Table.Th>Last run</Table.Th>
            <Table.Th>Actions</Table.Th>
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {playbooks.map((pb) => {
            const okHosts = pb.hosts - pb.failed_hosts - pb.unreachable_hosts
            return (
              <Table.Tr key={pb.name}>
                <Table.Td>
                  <TextLink
                    to={`/playbooks/${encodeURIComponent(pb.name)}${project ? `?project=${encodeURIComponent(project)}` : ''}`}
                    onClick={onNavigate}
                    title="View the last runs of this playbook"
                  >
                    {pb.name}
                  </TextLink>
                </Table.Td>
                <Table.Td>
                  {pb.playbook
                    ? fileLink(pb.name, 'playbook', pb.playbook)
                    : '—'}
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
                    (() => {
                      const unreachable = pb.last_status === 'unreachable'
                      const failed = pb.failed_hosts > 0 || unreachable
                      const color = unreachable
                        ? 'red'
                        : hostStatusColor(okHosts, pb.hosts)
                      const label = failed
                        ? `${okHosts} / ${pb.hosts} ${pb.hosts === 1 ? 'Host' : 'Hosts'}`
                        : `${okHosts} / ${pb.hosts} ${pb.hosts === 1 ? 'Host' : 'Hosts'} OK`
                      const title = unreachable
                        ? `${okHosts} of ${pb.hosts} hosts reachable`
                        : `${okHosts} of ${pb.hosts} hosts OK`
                      return (
                        <Badge color={color} variant="light" title={title}>
                          {label}
                        </Badge>
                      )
                    })()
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
                          title="View task details"
                        >
                          #{pb.last_run_id}
                        </TextLink>
                      )}
                      <Text
                        size="xs"
                        c="dimmed"
                        title={fmtTime(pb.last_run_at)}
                      >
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
                    <Button
                      component={Link}
                      to={hostHrefForPlaybook(pb.name)}
                      onClick={onNavigate}
                      aria-label={`Hosts of ${pb.name}`}
                      size="xs"
                      variant="filled"
                      style={{
                        '--button-bg': dark
                          ? 'var(--mantine-color-cyan-2)'
                          : 'var(--mantine-color-cyan-7)',
                        '--button-color': dark
                          ? 'var(--mantine-color-cyan-9)'
                          : 'var(--mantine-color-white)',
                        '--button-hover': dark
                          ? 'var(--mantine-color-cyan-3)'
                          : 'var(--mantine-color-cyan-8)',
                      }}
                      leftSection={<IconServer2 size={13} />}
                    >
                      Hosts
                    </Button>
                  </Group>
                </Table.Td>
              </Table.Tr>
            )
          })}
          {playbooks.length === 0 && (
            <Table.Tr>
              <Table.Td colSpan={6}>
                {loading
                  ? 'Loading playbooks…'
                  : reloading
                    ? 'Strangsible is reloading…'
                    : search.trim()
                      ? `No playbooks matching “${search.trim()}”`
                      : 'No playbooks configured for this project'}
              </Table.Td>
            </Table.Tr>
          )}
        </Table.Tbody>
      </Table>
      {loadingMore && (
        <Group justify="center" py="sm">
          <Loader size="sm" aria-label="Loading more playbooks" />
        </Group>
      )}
      <InfiniteScrollSentinel
        enabled={!loading}
        hasMore={hasMore}
        loading={loading || loadingMore}
        watch={playbooks.length}
        onLoadMore={loadMore}
      />

      {selection && (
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
      )}
    </Card>
  )
}
