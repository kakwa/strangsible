import { useEffect, useState } from 'react'
import {
  Alert,
  Button,
  Card,
  Center,
  Code,
  Group,
  Input,
  Loader,
  PasswordInput,
  Stack,
  Table,
  Text,
  Textarea,
  Title,
} from '@mantine/core'
import { asArray, projectPath, readJSON, requestError } from './api'

// SSHKeysList stores and deletes the project's private SSH keys. The API
// returns names and fingerprints only; the key material is never sent back.
export function SSHKeysList({ project }) {
  const [keys, setKeys] = useState(null)
  const [error, setError] = useState(null)
  const [name, setName] = useState('')
  const [passphrase, setPassphrase] = useState('')
  const [material, setMaterial] = useState('')
  const [formError, setFormError] = useState(null)
  const [busy, setBusy] = useState(null) // 'create' or the name being deleted
  const [refresh, setRefresh] = useState(0)

  useEffect(() => {
    setKeys(null)
    setError(null)
    if (!project) return undefined
    let active = true
    const load = async () => {
      try {
        const res = await fetch(projectPath(project, 'ssh-keys'))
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

  const create = async (event) => {
    event.preventDefault()
    setFormError(null)
    setBusy('create')
    try {
      const body = { name: name.trim(), private_key: material }
      if (passphrase) body.passphrase = passphrase
      const res = await fetch(projectPath(project, 'ssh-keys'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      })
      if (!res.ok) throw await requestError(res)
      setName('')
      setPassphrase('')
      setMaterial('')
      setRefresh((n) => n + 1)
    } catch (err) {
      setFormError(err.message)
    } finally {
      setBusy(null)
    }
  }

  const remove = async (keyName) => {
    setFormError(null)
    setBusy(keyName)
    try {
      const res = await fetch(
        projectPath(project, `ssh-keys/${encodeURIComponent(keyName)}`),
        { method: 'DELETE' },
      )
      if (!res.ok) throw await requestError(res)
      setRefresh((n) => n + 1)
    } catch (err) {
      setFormError(err.message)
    } finally {
      setBusy(null)
    }
  }

  return (
    <Stack gap="md">
      <Card withBorder>
        <Title order={5} mb="sm">
          Stored keys
        </Title>
        {error && (
          <Alert color="red" title="API unavailable">
            {error}
          </Alert>
        )}
        <Table mt={error ? 'sm' : undefined}>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Name</Table.Th>
              <Table.Th>Fingerprint</Table.Th>
              <Table.Th>Actions</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {keys === null && (
              <Table.Tr>
                <Table.Td colSpan={3}>
                  <Center py="md">
                    <Loader size="sm" />
                  </Center>
                </Table.Td>
              </Table.Tr>
            )}
            {keys !== null &&
              keys.map((key) => (
                <Table.Tr key={key.name}>
                  <Table.Td>
                    <Code>{key.name}</Code>
                  </Table.Td>
                  <Table.Td>
                    <Text size="xs" ff="monospace">
                      {key.fingerprint || '—'}
                    </Text>
                  </Table.Td>
                  <Table.Td>
                    <Button
                      size="xs"
                      color="red"
                      variant="light"
                      loading={busy === key.name}
                      onClick={() => remove(key.name)}
                    >
                      Delete
                    </Button>
                  </Table.Td>
                </Table.Tr>
              ))}
            {keys !== null && keys.length === 0 && !error && (
              <Table.Tr>
                <Table.Td colSpan={3}>
                  No SSH private keys stored for this project.
                </Table.Td>
              </Table.Tr>
            )}
          </Table.Tbody>
        </Table>
      </Card>
      <Card withBorder>
        <Title order={5} mb="sm">
          Store a key
        </Title>
        <form onSubmit={create}>
          <Stack gap="sm">
            {formError && (
              <Alert color="red" title="Could not store or delete the key">
                {formError}
              </Alert>
            )}
            <Group align="flex-end" gap="md" wrap="wrap">
              <Input
                aria-label="Key name"
                label="Name"
                placeholder="deploy"
                value={name}
                onChange={(event) => setName(event.currentTarget.value)}
                autoComplete="off"
                name="ssh-key-name"
                style={{ minWidth: 200 }}
              />
              <PasswordInput
                aria-label="Key passphrase"
                label="Passphrase (optional)"
                value={passphrase}
                onChange={(event) => setPassphrase(event.currentTarget.value)}
                autoComplete="new-password"
                name="ssh-key-passphrase"
                style={{ minWidth: 200 }}
              />
            </Group>
            <Textarea
              aria-label="Private key material"
              label="Private key"
              placeholder={'-----BEGIN OPENSSH PRIVATE KEY-----'}
              value={material}
              onChange={(event) => setMaterial(event.currentTarget.value)}
              autosize
              minRows={4}
              ff="monospace"
            />
            <Group>
              <Button
                type="submit"
                loading={busy === 'create'}
                disabled={!name.trim() || !material.trim()}
              >
                Store key
              </Button>
            </Group>
          </Stack>
        </form>
      </Card>
    </Stack>
  )
}
