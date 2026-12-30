import { useCallback, useEffect, useState } from 'react'
import { IconKey } from '@tabler/icons-react'
import {
  Alert,
  Button,
  Card,
  Code,
  Group,
  Input,
  Stack,
  Table,
  Text,
  Title,
} from '@mantine/core'
import { createToken, fetchTokens, removeToken } from './auth'
import { asArray } from './api'
import { fmtAgo, fmtTime } from './format'

// TokensList manages the caller's global API tokens: one token works against
// every project.
export function TokensList() {
  const [tokens, setTokens] = useState(null)
  const [loadError, setLoadError] = useState(null)
  const [name, setName] = useState('')
  const [ttlHours, setTtlHours] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(null)
  const [created, setCreated] = useState(null)

  const refresh = useCallback(async () => {
    try {
      setTokens(asArray(await fetchTokens()))
      setLoadError(null)
    } catch (err) {
      setLoadError(err.message)
    }
  }, [])

  useEffect(() => {
    setTokens(null)
    setCreated(null)
    refresh()
  }, [refresh])

  const create = async (e) => {
    e.preventDefault()
    const trimmed = name.trim()
    if (!trimmed || busy) return
    setBusy(true)
    setError(null)
    try {
      setCreated(await createToken(trimmed, Number(ttlHours) || 0))
      setName('')
      setTtlHours('')
      await refresh()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  const remove = async (t) => {
    setError(null)
    try {
      await removeToken(t.name)
      if (created && created.token && created.token.name === t.name)
        setCreated(null)
      await refresh()
    } catch (err) {
      setError(err.message)
    }
  }

  if (tokens === null && loadError) {
    return (
      <Alert color="gray" title="Token management is unavailable">
        {loadError}
      </Alert>
    )
  }

  return (
    <Stack gap="md">
      <Card withBorder>
        <Title order={4} mb="xs">
          Your API tokens
        </Title>
        <Text size="sm" c="dimmed" mb="md">
          A token authenticates <Code>/api/v1</Code> requests as your account
          for every project. Send it as <Code>Authorization: Bearer ust_…</Code>{' '}
          or as an <Code>X-Strangsible-Token</Code> header.
        </Text>
        <form onSubmit={create}>
          <Group align="flex-end" gap="sm">
            <Input
              label="Name"
              placeholder="e.g. ci, laptop"
              value={name}
              onChange={(e) => setName(e.target.value)}
              style={{ maxWidth: 260 }}
            />
            <Input
              label="Lifetime (hours, optional)"
              type="number"
              min="0"
              placeholder="no expiry"
              value={ttlHours}
              onChange={(e) => setTtlHours(e.target.value)}
              style={{ maxWidth: 200 }}
            />
            <Button
              type="submit"
              leftSection={<IconKey size={14} />}
              disabled={busy || !name.trim()}
            >
              {busy ? 'Creating…' : 'Create token'}
            </Button>
          </Group>
        </form>
      </Card>

      {created && (
        <Alert
          color="teal"
          title={`Token ${created.token?.name || ''} created`}
          icon={<IconKey size={16} />}
        >
          <Group align="flex-start" gap="sm">
            <Text size="sm">
              Copy the token now — it is shown exactly once and can never be
              recovered:
            </Text>
            <Code copyable>{created.raw}</Code>
          </Group>
        </Alert>
      )}

      {error && (
        <Alert color="red" title="Token request failed">
          {error}
        </Alert>
      )}

      <Card withBorder>
        <Table>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Name</Table.Th>
              <Table.Th>Prefix</Table.Th>
              <Table.Th>Created</Table.Th>
              <Table.Th>Expires</Table.Th>
              <Table.Th>Last used</Table.Th>
              <Table.Th></Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {(tokens || []).map((t) => (
              <Table.Tr key={t.name}>
                <Table.Td>{t.name}</Table.Td>
                <Table.Td>
                  <Text size="sm" ff="monospace">
                    {t.prefix}…
                  </Text>
                </Table.Td>
                <Table.Td>
                  <Text size="sm" c="dimmed">
                    {fmtTime(t.created_at)}
                  </Text>
                </Table.Td>
                <Table.Td>
                  <Text size="sm" c="dimmed">
                    {t.expires_at ? fmtTime(t.expires_at) : 'never'}
                  </Text>
                </Table.Td>
                <Table.Td>
                  <Text size="sm" c="dimmed">
                    {t.last_used_at
                      ? `last used ${fmtAgo(t.last_used_at)}`
                      : 'never used'}
                  </Text>
                </Table.Td>
                <Table.Td>
                  <Button
                    size="xs"
                    variant="light"
                    color="red"
                    onClick={() => remove(t)}
                  >
                    Revoke
                  </Button>
                </Table.Td>
              </Table.Tr>
            ))}
            {(tokens || []).length === 0 && (
              <Table.Tr>
                <Table.Td colSpan={6}>
                  <Text size="sm" c="dimmed">
                    No tokens yet — create one above.
                  </Text>
                </Table.Td>
              </Table.Tr>
            )}
          </Table.Tbody>
        </Table>
      </Card>
    </Stack>
  )
}
