import { IconActivity, IconBook, IconServer } from '@tabler/icons-react'
import {
  Card,
  Group,
  SimpleGrid,
  Stack,
  Table,
  Text,
  ThemeIcon,
  Title,
} from '@mantine/core'
import { fmtAgo, playbookNames } from './format'
import { RefreshButton } from './RefreshButton'
import { ResourceTable } from './ResourceTable'

function Stat({ label, value, icon: Icon, children }) {
  return (
    <Card withBorder>
      <Group gap="sm" align="center">
        <ThemeIcon size={40} variant="light" color="blue">
          <Icon size={20} stroke={1.5} />
        </ThemeIcon>
        <div>
          <Text size="xs" c="dimmed" fw={700} tt="uppercase">
            {label}
          </Text>
          <Text size="xl" fw={700}>
            {value}
          </Text>
        </div>
      </Group>
      {children}
    </Card>
  )
}

// The dashboard has no stats endpoint to call: every number is counted from
// the project detail plus that project's hosts and playbooks lists.
export function Dashboard({ data, onRefresh }) {
  const entries = data || []
  const allHosts = entries.flatMap((e) => e.hosts || [])
  const allPlaybooks = entries.flatMap((e) => e.playbooks || [])
  // A playbook whose latest run could not reach any of its hosts is a
  // problem state as far as the overview is concerned.
  const failed = allPlaybooks.filter(
    (pb) => pb.last_status === 'failed' || pb.last_status === 'unreachable',
  ).length
  const lastRuns = allPlaybooks
    .map((pb) => pb.last_run_at)
    .filter(Boolean)
    .sort()
  const namesOf = (entry) => {
    const fromDetail = playbookNames(entry.detail)
    return fromDetail.length
      ? fromDetail
      : (entry.playbooks || []).map((pb) => pb.name).filter(Boolean)
  }
  const names = entries.flatMap(namesOf)

  return (
    <Stack gap="md">
      <div id="dash-overview">
        <SimpleGrid cols={{ base: 2, md: 4 }} gap="md">
          <Stat label="Hosts" value={allHosts.length} icon={IconServer} />
          <Stat label="Playbooks" value={allPlaybooks.length} icon={IconBook}>
            <Text size="xs" c="dimmed" mt="xs">
              {names.join(', ') || '—'}
            </Text>
          </Stat>
          <Stat label="Projects" value={entries.length} icon={IconServer}>
            <Text size="xs" c="dimmed" mt="xs">
              {entries.map((e) => e.project).join(', ') || '—'}
            </Text>
          </Stat>
          <Stat label="Failed playbooks" value={failed} icon={IconActivity}>
            <Text size="xs" c="dimmed" mt="xs">
              last run {fmtAgo(lastRuns[lastRuns.length - 1])}
            </Text>
          </Stat>
        </SimpleGrid>
      </div>

      <Card withBorder id="dash-projects">
        <Group justify="space-between" mb="sm">
          <Title order={4}>Projects</Title>
          {onRefresh && (
            <RefreshButton label="Refresh projects" onClick={onRefresh} />
          )}
        </Group>
        <ResourceTable
          columns={['Project', 'Hosts', 'Playbooks', 'Configured playbooks']}
          items={entries}
          empty="No projects configured"
          renderRow={(e) => (
            <Table.Tr key={e.project}>
              <Table.Td>{e.project}</Table.Td>
              <Table.Td>{(e.hosts || []).length}</Table.Td>
              <Table.Td>{(e.playbooks || []).length}</Table.Td>
              <Table.Td>{namesOf(e).join(', ') || '—'}</Table.Td>
            </Table.Tr>
          )}
        />
      </Card>
    </Stack>
  )
}
