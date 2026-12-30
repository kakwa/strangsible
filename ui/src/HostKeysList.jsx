import {
  Alert,
  Badge,
  Button,
  Card,
  Group,
  Stack,
  Table,
  Text,
  Title,
} from '@mantine/core'
import { apiJSON, asArray, projectPath } from './api'
import { fmtTime } from './format'
import { ResourceTable } from './ResourceTable'
import { StatusBadge } from './StatusBadge'
import { useAction } from './useAction'
import { useResource } from './useResource'

// HostKeysList lists the project's host keys that still await a trust
// decision and approves or rejects them. A decided key leaves the list:
// approved keys are trusted, rejected ones are discarded, so the page reloads
// the list after every decision instead of patching the row in place.
export function HostKeysList({ project }) {
  const { busy, error: actionError, run } = useAction()
  const {
    data: keys,
    loading,
    error,
    reload,
  } = useResource(
    project
      ? (signal) =>
          apiJSON(projectPath(project, 'hostkeys'), { signal }).then(asArray)
      : null,
    [project],
  )

  const decide = (status, key) =>
    run(`${status}|${key.host}`, async () => {
      const patch = [{ op: 'replace', path: '/status', value: status }]
      if (status === 'approved' && key.fingerprint) {
        patch.push({
          op: 'replace',
          path: '/fingerprint',
          value: key.fingerprint,
        })
      }
      await apiJSON(
        projectPath(project, `hosts/${encodeURIComponent(key.host)}`),
        { method: 'PATCH', body: patch },
      )
      reload()
    })

  return (
    <Card withBorder>
      <Group gap="sm" align="center" mb="xs">
        <Title order={5}>Awaiting a decision</Title>
        {keys !== null && keys.length > 0 && (
          <Badge color="orange" variant="light">
            {keys.length}
          </Badge>
        )}
      </Group>
      <Text size="xs" c="dimmed" mb="sm">
        Unknown or changed SSH host keys are held here until you approve or
        reject them for this project.
      </Text>
      {error && (
        <Alert color="red" title="API unavailable">
          {error}
        </Alert>
      )}
      {actionError && (
        <Alert color="red" title="Could not update the host key">
          {actionError}
        </Alert>
      )}
      <ResourceTable
        mt="sm"
        columns={[
          'Host',
          'Fingerprint / key',
          'First seen',
          'Status',
          'Actions',
        ]}
        items={keys}
        loading={loading}
        hideEmpty={Boolean(error)}
        empty="No host keys awaiting a decision for this project."
        renderRow={(key) => (
          <Table.Tr key={key.host}>
            <Table.Td>{key.host}</Table.Td>
            <Table.Td>
              <Stack gap={2}>
                <Text size="xs" ff="monospace">
                  {key.fingerprint}
                </Text>
                {key.public_key && (
                  <Text
                    size="xs"
                    c="dimmed"
                    ff="monospace"
                    style={{ wordBreak: 'break-all' }}
                  >
                    {key.public_key.trim()}
                  </Text>
                )}
              </Stack>
            </Table.Td>
            <Table.Td>{fmtTime(key.first_seen)}</Table.Td>
            <Table.Td>
              <StatusBadge status={key.status || 'pending'} />
            </Table.Td>
            <Table.Td>
              <Group gap="xs" wrap="nowrap">
                <Button
                  size="xs"
                  color="green"
                  variant="light"
                  loading={busy === `approved|${key.host}`}
                  onClick={() => decide('approved', key)}
                >
                  Approve
                </Button>
                <Button
                  size="xs"
                  color="red"
                  variant="light"
                  loading={busy === `rejected|${key.host}`}
                  onClick={() => decide('rejected', key)}
                >
                  Reject
                </Button>
              </Group>
            </Table.Td>
          </Table.Tr>
        )}
      />
    </Card>
  )
}
