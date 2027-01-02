import { useEffect, useState } from 'react'
import { IconLock } from '@tabler/icons-react'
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
  Title,
  Tooltip,
} from '@mantine/core'
import { apiJSON, asArray, projectPath } from './api'
import { fmtTime } from './format'
import { ResourceTable } from './ResourceTable'
import { useAction } from './useAction'
import { useResource } from './useResource'

// SecretsList is project-scoped: it stores and deletes the secret values
// that playbooks reference through the `secrets:` list in .strangsible.yml.
// The API never returns values: the view only confirms the identity of a
// stored secret and manages the rows in the list.
export function SecretsList({ project }) {
  const [name, setName] = useState('')
  const [value, setValue] = useState('')
  const [created, setCreated] = useState(null) // { name }
  const { busy, error, run } = useAction()

  const base = project ? projectPath(project, 'secrets') : null

  const {
    data: secrets,
    loading,
    error: loadError,
    reload,
  } = useResource(
    base ? (signal) => apiJSON(base, { signal }).then(asArray) : null,
    [base],
  )

  // `created` survives refreshes: create/delete call `reload()`, and clearing
  // it on every load would wipe the confirmation alert immediately. Reset it
  // only when the project clears (or the secret is deleted).
  useEffect(() => {
    if (!base) setCreated(null)
  }, [base])

  const create = (event) => {
    event.preventDefault()
    if (!base) return
    run('create', async () => {
      const trimmed = name.trim()
      await apiJSON(base, {
        method: 'POST',
        body: { name: trimmed, values: [value] },
      })
      setCreated({ name: trimmed })
      setName('')
      setValue('')
      reload()
    })
  }

  const remove = (secretName) => {
    if (!base) return
    run(secretName, async () => {
      await apiJSON(`${base}/${encodeURIComponent(secretName)}`, {
        method: 'DELETE',
      })
      if (created && created.name === secretName) setCreated(null)
      reload()
    })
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
              <TextInput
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
                disabled={!name.trim() || !value || Boolean(busy)}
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
        <ResourceTable
          mt={loadError ? 'sm' : undefined}
          columns={['Name', 'Updated', 'Actions']}
          items={secrets}
          loading={loading}
          hideEmpty={Boolean(loadError)}
          empty="No secrets stored for this project."
          renderRow={(secret) => (
            <Table.Tr key={secret.name}>
              <Table.Td>
                <Group gap="xs">
                  <Code>{secret.name}</Code>
                  {secret.from_config && (
                    <Badge size="xs" variant="light" color="gray">
                      Config
                    </Badge>
                  )}
                </Group>
              </Table.Td>
              <Table.Td>
                <Text size="sm" c="dimmed">
                  {fmtTime(secret.updated_at)}
                </Text>
              </Table.Td>
              <Table.Td>
                <Group gap="xs">
                  {secret.from_config ? (
                    <Tooltip label="Managed by configuration file">
                      <Button size="xs" variant="light" color="red" disabled>
                        Delete
                      </Button>
                    </Tooltip>
                  ) : (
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
                  )}
                </Group>
              </Table.Td>
            </Table.Tr>
          )}
        />
      </Card>
    </Stack>
  )
}
