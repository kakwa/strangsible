import { Fragment, useMemo, useState } from 'react'
import { IconSearch } from '@tabler/icons-react'
import {
  Alert,
  Badge,
  Button,
  Card,
  Code,
  Group,
  Loader,
  Stack,
  Table,
  Text,
  TextInput,
  Title,
} from '@mantine/core'
import { apiJSON, asArray, playbookHostPath, playbookPath } from './api'
import { CodeView } from './CodeView'
import { fmtTime } from './format'
import { RefreshButton } from './RefreshButton'
import { TextLink } from './TextLink'
import { useResource } from './useResource'

// groupIdenticalChanges groups changes that share the same task name and diff
// so identical repeated changes can be collapsed into: first, second, "more [N]".
function groupIdenticalChanges(items) {
  const groups = []
  const byKey = new Map()
  for (const item of items) {
    const key = `${item.task || ''}\u0000${item.diff || ''}`
    let group = byKey.get(key)
    if (!group) {
      group = { key, items: [] }
      byKey.set(key, group)
      groups.push(group)
    }
    group.items.push(item)
  }
  return groups
}

// TaskChangesTab displays recent changed tasks for a playbook or a single host,
// with server-side task name filtering and UI collapsing of identical changes.
export function TaskChangesTab({ project, playbook, host = '', runHref }) {
  const [taskInput, setTaskInput] = useState('')
  const [taskFilter, setTaskFilter] = useState('')
  const [expanded, setExpanded] = useState({})
  const [expandedRowID, setExpandedRowID] = useState(null)

  const toggleRow = (id) =>
    setExpandedRowID((current) => (current === id ? null : id))

  const path = useMemo(() => {
    if (!project || !playbook) return null
    const params = new URLSearchParams({ limit: '100' })
    if (taskFilter.trim()) params.set('task', taskFilter.trim())
    const suffix = `changes?${params.toString()}`
    return host
      ? playbookHostPath(project, playbook, host, suffix)
      : playbookPath(project, playbook, suffix)
  }, [project, playbook, host, taskFilter])

  const {
    data: changes,
    loading,
    error,
    reload,
  } = useResource(
    path ? (signal) => apiJSON(path, { signal }).then(asArray) : null,
    [path],
  )

  const groups = useMemo(() => groupIdenticalChanges(changes || []), [changes])

  const toggleGroup = (key) =>
    setExpanded((prev) => ({ ...prev, [key]: !prev[key] }))

  const applyFilter = (event) => {
    event.preventDefault()
    setTaskFilter(taskInput)
  }

  const colCount = host ? 4 : 5

  return (
    <Card withBorder>
      <Group justify="space-between" mb="sm" wrap="wrap" gap="sm">
        <Group gap="xs" align="center" wrap="wrap">
          <Title order={5}>Last task changes</Title>
          <RefreshButton label="Refresh task changes" onClick={reload} />
        </Group>
        <form onSubmit={applyFilter}>
          <Group gap="xs" wrap="nowrap">
            <TextInput
              aria-label="Filter by task name"
              placeholder="Filter by task name…"
              size="xs"
              leftSection={<IconSearch size={14} />}
              value={taskInput}
              onChange={(e) => setTaskInput(e.currentTarget.value)}
              style={{ minWidth: 220 }}
            />
            <Button type="submit" size="xs" variant="light">
              Filter
            </Button>
            {taskFilter && (
              <Button
                size="xs"
                variant="subtle"
                color="gray"
                onClick={() => {
                  setTaskInput('')
                  setTaskFilter('')
                }}
              >
                Clear
              </Button>
            )}
          </Group>
        </form>
      </Group>

      {error && (
        <Alert color="red" mb="sm" title="Could not load task changes">
          {error}
        </Alert>
      )}

      {loading ? (
        <Group justify="center" py="xl">
          <Loader size="sm" />
        </Group>
      ) : groups.length === 0 ? (
        <Text size="sm" c="dimmed" py="md" ta="center">
          {taskFilter
            ? `No task changes matching "${taskFilter}"`
            : 'No task changes recorded yet'}
        </Text>
      ) : (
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
          <Table highlightOnHover>
            <Table.Thead
              style={{
                position: 'sticky',
                top: 0,
                zIndex: 1,
                backgroundColor: 'var(--mantine-color-body)',
              }}
            >
              <Table.Tr>
                <Table.Th>Run</Table.Th>
                {!host && <Table.Th>Host</Table.Th>}
                <Table.Th>Task</Table.Th>
                <Table.Th>Changed at</Table.Th>
                <Table.Th>Details</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {groups.map((group) => {
                const isExpanded = Boolean(expanded[group.key])
                const visible = isExpanded
                  ? group.items
                  : group.items.slice(0, 2)
                const hiddenCount = group.items.length - visible.length
                return (
                  <Fragment key={group.key}>
                    {visible.map((item) => {
                      const hasDiff = Boolean(item.diff)
                      const rowExpanded = expandedRowID === item.id
                      return (
                        <Fragment key={item.id}>
                          <Table.Tr
                            onClick={
                              hasDiff ? () => toggleRow(item.id) : undefined
                            }
                            style={hasDiff ? { cursor: 'pointer' } : undefined}
                          >
                            <Table.Td
                              onClick={(event) => event.stopPropagation()}
                            >
                              <TextLink
                                to={runHref(item.run_id, {
                                  playbook,
                                  host: item.host || host,
                                })}
                              >
                                #{item.run_id}
                              </TextLink>
                            </Table.Td>
                            {!host && (
                              <Table.Td>
                                <Code>{item.host}</Code>
                              </Table.Td>
                            )}
                            <Table.Td>
                              <Text size="sm">{item.task}</Text>
                            </Table.Td>
                            <Table.Td>
                              <Text size="sm" c="dimmed">
                                {fmtTime(item.finished_at)}
                              </Text>
                            </Table.Td>
                            <Table.Td>
                              {hasDiff ? (
                                <Button
                                  size="compact-xs"
                                  variant="subtle"
                                  onClick={(event) => {
                                    event.stopPropagation()
                                    toggleRow(item.id)
                                  }}
                                >
                                  {rowExpanded ? 'Hide' : 'Show'}
                                </Button>
                              ) : (
                                <Text size="xs" c="dimmed">
                                  —
                                </Text>
                              )}
                            </Table.Td>
                          </Table.Tr>
                          {rowExpanded && hasDiff && (
                            <Table.Tr>
                              <Table.Td colSpan={colCount} p={0}>
                                <Stack
                                  gap="xs"
                                  p="sm"
                                  style={{
                                    background: 'var(--mantine-color-default)',
                                  }}
                                >
                                  <div>
                                    <Text size="xs" fw={600} mb={4}>
                                      Diff
                                    </Text>
                                    <CodeView
                                      code={item.diff}
                                      language="diff"
                                      style={{ maxHeight: 260 }}
                                    />
                                  </div>
                                </Stack>
                              </Table.Td>
                            </Table.Tr>
                          )}
                        </Fragment>
                      )
                    })}
                    {group.items.length > 2 && (
                      <Table.Tr key={`${group.key}-more`}>
                        <Table.Td colSpan={colCount}>
                          <Button
                            size="compact-xs"
                            variant="subtle"
                            color="gray"
                            onClick={() => toggleGroup(group.key)}
                          >
                            {isExpanded ? 'show less' : `more [${hiddenCount}]`}
                          </Button>
                          {!isExpanded && (
                            <Badge
                              size="xs"
                              variant="light"
                              color="gray"
                              ml="xs"
                            >
                              {group.items.length} identical
                            </Badge>
                          )}
                        </Table.Td>
                      </Table.Tr>
                    )}
                  </Fragment>
                )
              })}
            </Table.Tbody>
          </Table>
        </div>
      )}
    </Card>
  )
}
