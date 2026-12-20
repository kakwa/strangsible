import { useEffect, useState } from 'react'
import { IconLock } from '@tabler/icons-react'
import {
  Alert,
  Button,
  Card,
  Code,
  Center,
  Group,
  Input,
  Loader,
  PasswordInput,
  Stack,
  Table,
  Text,
  Title,
} from '@mantine/core'
import { asArray, projectPath, readJSON, requestError } from './api'
import { fmtTime } from './format'

// SecretsList is project-scoped: it stores and deletes the secret values
// that playbooks reference through the `secrets:` list in .strangsible.yml.
// The API never returns values: the view only confirms the identity of a
// stored secret and manages the rows in the list.
export function SecretsList({ project }) {
  const [secrets, setSecrets] = useState(null)
  const [loadError, setLoadError] = useState(null)
  const [name, setName] = useState('')
  const [value, setValue] = useState('')
  const [busy, setBusy] = useState(null) // 'create' | a deleted name
  const [error, setError] = useState(null)
  const [created, setCreated] = useState(null) // { name }
  const [refresh, setRefresh] = useState(0)

  const base = project ? projectPath(project, 'secrets') : null

  useEffect(() => {
    setSecrets(null)
    // `created` survives refreshes: create/delete bump `refresh`, and
    // clearing it here would wipe the confirmation alert in the same tick it
    // was set. It is only reset when the project changes (or the secret is
    // deleted, see `remove`).
    if (!base) {
      setCreated(null)
      return undefined
    }
    let active = true
    const load = async () => {
      try {
        const res = await fetch(base)
        if (!res.ok) throw new Error(`HTTP ${res.status}`)
        if (active) {
          setSecrets(asArray(await readJSON(res)))
          setLoadError(null)
        }
      } catch (err) {
        if (active) setLoadError(err.message)
      }
    }
    load()
    return () => {
      active = false
    }
  }, [base, refresh])

  const create = async (event) => {
    event.preventDefault()
    if (!base || busy) return
    setBusy('create')
    setError(null)
    try {
      const res = await fetch(base, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: name.trim(), values: [value] }),
      })
      if (!res.ok) throw await requestError(res)
      setCreated({ name: name.trim() })
      setName('')
      setValue('')
      setRefresh((n) => n + 1)
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(null)
    }
  }

  const remove = async (secretName) => {
    if (!base || busy) return
    setBusy(secretName)
    setError(null)
    try {
      const res = await fetch(`${base}/${encodeURIComponent(secretName)}`, {
        method: 'DELETE',
      })
      if (!res.ok) throw await requestError(res)
      if (created && created.name === secretName) setCreated(null)
      setRefresh((n) => n + 1)
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(null)
    }
  }

  if (!project) {
    return (
      <Alert color="gray" title="No project selected">
        Select a project to manage its secrets.
      </Alert>
    )
  }

  return (
    <Stack gap="md">
      <Card withBorder>
        <Title order={5} mb="sm">
          Store a secret
        </Title>
        <form onSubmit={create}>
          <Stack gap="sm">
            {error && (
              <Alert color="red" title="Request failed">
                {error}
              </Alert>
            )}
            <Group align="flex-end" gap="md" wrap="wrap">
              <Input
                aria-label="Secret name"
                label="Name"
                placeholder="db_creds"
                value={name}
                onChange={(event) => setName(event.currentTarget.value)}
                autoComplete="off"
                name="secret-name"
                style={{ minWidth: 200 }}
              />
              <PasswordInput
                aria-label="Secret value"
                label="Value"
                placeholder="the secret value"
                value={value}
                onChange={(event) => setValue(event.currentTarget.value)}
                autoComplete="new-password"
                name="secret-value"
                style={{ minWidth: 320, flex: 1 }}
              />
              <Button
                type="submit"
                loading={busy === 'create'}
                disabled={!name.trim() || !value || busy}
              >
                Store
              </Button>
            </Group>
          </Stack>
        </form>
      </Card>

      {created && (
        <Alert
          color="teal"
          title={`Secret ${created.name} stored`}
          icon={<IconLock size={16} />}
        >
          <Text size="sm">
            The API never returns secret values, so the value you entered cannot
            be read back.
          </Text>
        </Alert>
      )}

      <Card withBorder>
        <Title order={5} mb="sm">
          Stored secrets
        </Title>
        {loadError && (
          <Alert color="red" title="API unavailable">
            {loadError}
          </Alert>
        )}
        <Table mt={loadError ? 'sm' : undefined}>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Name</Table.Th>
              <Table.Th>Updated</Table.Th>
              <Table.Th>Actions</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {secrets === null && (
              <Table.Tr>
                <Table.Td colSpan={3}>
                  <Center py="md">
                    <Loader size="sm" />
                  </Center>
                </Table.Td>
              </Table.Tr>
            )}
            {secrets !== null &&
              secrets.map((secret) => (
                <Table.Tr key={secret.name}>
                  <Table.Td>
                    <Code>{secret.name}</Code>
                  </Table.Td>
                  <Table.Td>
                    <Text size="sm" c="dimmed">
                      {fmtTime(secret.updated_at)}
                    </Text>
                  </Table.Td>
                  <Table.Td>
                    <Group gap="xs">
                      <Button
                        size="xs"
                        variant="light"
                        color="red"
                        loading={busy === secret.name}
                        disabled={busy !== null}
                        onClick={() => remove(secret.name)}
                      >
                        Delete
                      </Button>
                    </Group>
                  </Table.Td>
                </Table.Tr>
              ))}
            {secrets !== null && secrets.length === 0 && !loadError && (
              <Table.Tr>
                <Table.Td colSpan={3}>
                  No secrets stored for this project.
                </Table.Td>
              </Table.Tr>
            )}
          </Table.Tbody>
        </Table>
      </Card>
    </Stack>
  )
}
