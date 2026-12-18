import { useEffect, useState } from 'react'
import {
  Alert,
  Badge,
  Button,
  Card,
  Center,
  Group,
  Loader,
  Stack,
  Table,
  Text,
  Title,
} from '@mantine/core'
import { asArray, projectPath, readJSON, requestError } from './api'
import { fmtTime } from './format'
import { StatusBadge } from './StatusBadge'

// HostKeysList lists the project's host keys that still await a trust
// decision and approves or rejects them. A decided key leaves the list:
// approved keys are trusted, rejected ones are discarded, so the page reloads
// the list after every decision instead of patching the row in place.
export function HostKeysList({ project }) {
  const [keys, setKeys] = useState(null)
  const [error, setError] = useState(null)
  const [actionError, setActionError] = useState(null)
  const [busy, setBusy] = useState(null)
  const [refresh, setRefresh] = useState(0)

  useEffect(() => {
    setKeys(null)
    setError(null)
    if (!project) return undefined
    let active = true
    const load = async () => {
      try {
        const res = await fetch(projectPath(project, 'hostkeys'))
        if (!res.ok) throw new Error(`HTTP ${res.status}`)
        if (active) {
          setKeys(asArray(await readJSON(res)))
          setError(null)
        }
      } catch (err) {
        if (active) setError(err.message)
      }
    }
    load()
    return () => {
      active = false
    }
  }, [project, refresh])

  const decide = async (status, key) => {
    setActionError(null)
    setBusy(`${status}|${key.host}`)
    try {
      const patch = [{ op: 'replace', path: '/status', value: status }]
      if (status === 'approved' && key.fingerprint) {
        patch.push({
          op: 'replace',
          path: '/fingerprint',
          value: key.fingerprint,
        })
      }
      const res = await fetch(
        projectPath(project, `hosts/${encodeURIComponent(key.host)}`),
        {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(patch),
        },
      )
      if (!res.ok) throw await requestError(res)
      setRefresh((n) => n + 1)
    } catch (err) {
      setActionError(err.message)
    } finally {
      setBusy(null)
    }
  }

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
      <Table mt="sm">
        <Table.Thead>
          <Table.Tr>
            <Table.Th>Host</Table.Th>
            <Table.Th>Fingerprint / key</Table.Th>
            <Table.Th>First seen</Table.Th>
            <Table.Th>Status</Table.Th>
            <Table.Th>Actions</Table.Th>
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {keys === null && (
            <Table.Tr>
              <Table.Td colSpan={5}>
                <Center py="md">
                  <Loader size="sm" />
                </Center>
              </Table.Td>
            </Table.Tr>
          )}
          {keys !== null &&
            keys.map((key) => (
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
            ))}
          {keys !== null && keys.length === 0 && !error && (
            <Table.Tr>
              <Table.Td colSpan={5}>
                No host keys awaiting a decision for this project.
              </Table.Td>
            </Table.Tr>
          )}
        </Table.Tbody>
      </Table>
    </Card>
  )
}
