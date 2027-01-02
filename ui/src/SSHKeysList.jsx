import { useState } from 'react'
import {
  Alert,
  Badge,
  Button,
  Card,
  Code,
  Group,
  PasswordInput,
  Stack,
  Table,
  Text,
  TextInput,
  Textarea,
  Title,
  Tooltip,
} from '@mantine/core'
import { apiJSON, asArray, projectPath } from './api'
import { ResourceTable } from './ResourceTable'
import { useAction } from './useAction'
import { useResource } from './useResource'

// SSHKeysList stores and deletes the project's private SSH keys. The API
// returns names and fingerprints only; the key material is never sent back.
export function SSHKeysList({ project }) {
  const [name, setName] = useState('')
  const [passphrase, setPassphrase] = useState('')
  const [material, setMaterial] = useState('')
  const { busy, error: formError, run } = useAction()

  const {
    data: keys,
    loading,
    error,
    reload,
  } = useResource(
    project
      ? (signal) =>
          apiJSON(projectPath(project, 'ssh-keys'), { signal }).then(asArray)
      : null,
    [project],
  )

  const create = (event) => {
    event.preventDefault()
    run('create', async () => {
      const body = { name: name.trim(), private_key: material }
      if (passphrase) body.passphrase = passphrase
      await apiJSON(projectPath(project, 'ssh-keys'), { method: 'POST', body })
      setName('')
      setPassphrase('')
      setMaterial('')
      reload()
    })
  }

  const remove = (keyName) =>
    run(keyName, async () => {
      await apiJSON(
        projectPath(project, `ssh-keys/${encodeURIComponent(keyName)}`),
        { method: 'DELETE' },
      )
      reload()
    })

  return (
    <Stack gap="md">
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
              <TextInput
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
      <Card withBorder>
        <Title order={5} mb="sm">
          Stored keys
        </Title>
        {error && (
          <Alert color="red" title="API unavailable">
            {error}
          </Alert>
        )}
        <ResourceTable
          mt={error ? 'sm' : undefined}
          columns={['Name', 'Fingerprint', 'Actions']}
          items={keys}
          loading={loading}
          hideEmpty={Boolean(error)}
          empty="No SSH private keys stored for this project."
          renderRow={(key) => (
            <Table.Tr key={key.name}>
              <Table.Td>
                <Group gap="xs">
                  <Code>{key.name}</Code>
                  {key.from_config && (
                    <Badge size="xs" variant="light" color="gray">
                      Config
                    </Badge>
                  )}
                </Group>
              </Table.Td>
              <Table.Td>
                <Text size="xs" ff="monospace">
                  {key.fingerprint || '—'}
                </Text>
              </Table.Td>
              <Table.Td>
                {key.from_config ? (
                  <Tooltip label="Managed by configuration file">
                    <Button size="xs" color="red" variant="light" disabled>
                      Delete
                    </Button>
                  </Tooltip>
                ) : (
                  <Button
                    size="xs"
                    color="red"
                    variant="light"
                    loading={busy === key.name}
                    onClick={() => remove(key.name)}
                  >
                    Delete
                  </Button>
                )}
              </Table.Td>
            </Table.Tr>
          )}
        />
      </Card>
    </Stack>
  )
}
