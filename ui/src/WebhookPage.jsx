import { useState } from 'react'
import {
  IconCheck,
  IconCopy,
  IconKey,
  IconTrash,
  IconWebhook,
} from '@tabler/icons-react'
import {
  ActionIcon,
  Alert,
  Badge,
  Button,
  Card,
  Code,
  CopyButton,
  Group,
  Stack,
  Table,
  Text,
  TextInput,
  Title,
  Tooltip,
} from '@mantine/core'
import { apiJSON, asArray, projectPath } from './api'
import { fmtTime } from './format'
import { RefreshButton } from './RefreshButton'
import { ResourceTable } from './ResourceTable'
import { useAction } from './useAction'
import { useResource } from './useResource'

// WebhookPage provides git sync webhook setup instructions for the active
// project, dedicated project-scoped webhook key management, and a table of
// recent webhook events.
export function WebhookPage({ project }) {
  const [keyName, setKeyName] = useState('')
  const [createdKey, setCreatedKey] = useState(null)
  const { busy, error: keyError, run } = useAction()

  const detailUrl = project ? projectPath(project) : null
  const { data: projectDetail } = useResource(
    detailUrl ? (signal) => apiJSON(detailUrl, { signal }) : null,
    [detailUrl],
  )

  const keysUrl = project ? projectPath(project, 'hook/keys') : null
  const {
    data: keys,
    loading: keysLoading,
    error: keysLoadError,
    reload: reloadKeys,
  } = useResource(
    keysUrl ? (signal) => apiJSON(keysUrl, { signal }).then(asArray) : null,
    [keysUrl],
  )

  const eventsUrl = project ? projectPath(project, 'hook/events') : null
  const {
    data: events,
    loading,
    error: loadError,
    reload,
  } = useResource(
    eventsUrl ? (signal) => apiJSON(eventsUrl, { signal }).then(asArray) : null,
    [eventsUrl],
  )

  if (!project) {
    return (
      <Alert color="gray" title="No project selected">
        Select a project to configure its git sync webhook.
      </Alert>
    )
  }

  const origin =
    typeof window !== 'undefined'
      ? window.location.origin
      : 'http://localhost:8080'
  const hookUrl =
    projectDetail?.webhook_url ||
    `${origin}/api/v1/projects/${encodeURIComponent(project)}/hook`
  const keyPlaceholder = createdKey?.raw || '<YOUR_WEBHOOK_KEY>'
  const curlExample = `curl -X POST "${hookUrl}" \\\n  -H "Authorization: Bearer ${keyPlaceholder}" \\\n  -H "Content-Type: application/json" \\\n  -d '{"branch": "main"}'`

  const createKey = (event) => {
    event.preventDefault()
    run('create-key', async () => {
      const name = keyName.trim() || `${project}-webhook`
      const res = await apiJSON(keysUrl, {
        method: 'POST',
        body: { name },
      })
      setCreatedKey(res)
      setKeyName('')
      reloadKeys()
    })
  }

  const deleteKey = (name) =>
    run(`delete-key:${name}`, async () => {
      await apiJSON(
        projectPath(project, `hook/keys/${encodeURIComponent(name)}`),
        { method: 'DELETE' },
      )
      if (createdKey?.key?.name === name) {
        setCreatedKey(null)
      }
      reloadKeys()
    })

  return (
    <Stack gap="md">
      <Card withBorder>
        <Group gap="xs" mb="sm">
          <IconWebhook size={18} />
          <Title order={5}>Git Sync Webhook Setup</Title>
          <Badge variant="light" color="blue">
            {project}
          </Badge>
        </Group>
        <Stack gap="sm">
          <Text size="sm" c="dimmed">
            Configure your Git provider (GitHub, GitLab, Gitea, or CI pipeline)
            to send an HTTP <Code>POST</Code> request to the endpoint below
            whenever commits are pushed. Authenticate with a project-scoped
            webhook key in the <Code>Authorization: Bearer</Code> or{' '}
            <Code>X-Strangsible-Token</Code> header.
          </Text>
          <div>
            <Group justify="space-between" mb={4}>
              <Text size="xs" fw={600}>
                Webhook URL
              </Text>
              <CopyButton value={hookUrl}>
                {({ copied, copy }) => (
                  <Button
                    size="compact-xs"
                    variant="subtle"
                    color={copied ? 'teal' : 'gray'}
                    leftSection={
                      copied ? <IconCheck size={12} /> : <IconCopy size={12} />
                    }
                    onClick={copy}
                  >
                    {copied ? 'Copied' : 'Copy'}
                  </Button>
                )}
              </CopyButton>
            </Group>
            <Code block>{hookUrl}</Code>
          </div>
          <div>
            <Group justify="space-between" mb={4}>
              <Text size="xs" fw={600}>
                Example request (curl)
              </Text>
              <CopyButton value={curlExample}>
                {({ copied, copy }) => (
                  <Button
                    size="compact-xs"
                    variant="subtle"
                    color={copied ? 'teal' : 'gray'}
                    leftSection={
                      copied ? <IconCheck size={12} /> : <IconCopy size={12} />
                    }
                    onClick={copy}
                  >
                    {copied ? 'Copied' : 'Copy'}
                  </Button>
                )}
              </CopyButton>
            </Group>
            <Code block>{curlExample}</Code>
          </div>
        </Stack>
      </Card>

      <Card withBorder>
        <Group justify="space-between" mb="sm">
          <Group gap="xs">
            <IconKey size={18} />
            <Title order={5}>Webhook Keys</Title>
            <RefreshButton label="Refresh webhook keys" onClick={reloadKeys} />
          </Group>
        </Group>
        <Text size="sm" c="dimmed" mb="sm">
          Webhook keys are scoped strictly to this project and can only trigger
          its git sync hook.
        </Text>
        <form onSubmit={createKey}>
          <Stack gap="sm" mb="md">
            {keyError && (
              <Alert color="red" title="Webhook key error">
                {keyError}
              </Alert>
            )}
            <Group align="flex-end" gap="md" wrap="wrap">
              <TextInput
                aria-label="Webhook key name"
                label="Key name"
                placeholder={`${project}-webhook`}
                value={keyName}
                onChange={(e) => setKeyName(e.currentTarget.value)}
                style={{ minWidth: 260 }}
              />
              <Button type="submit" loading={busy === 'create-key'}>
                Create webhook key
              </Button>
            </Group>
          </Stack>
        </form>
        {createdKey && (
          <Alert
            mb="md"
            color="teal"
            title={`Webhook key "${createdKey.key?.name}" created`}
          >
            <Text size="sm" mb="xs">
              Copy this key now — it will not be shown again:
            </Text>
            <Code block>{createdKey.raw}</Code>
          </Alert>
        )}
        {keysLoadError && (
          <Alert color="red" mb="sm" title="Could not load webhook keys">
            {keysLoadError}
          </Alert>
        )}
        <ResourceTable
          columns={['Name', 'Prefix', 'Created', 'Last used', '']}
          items={keys}
          loading={keysLoading}
          hideEmpty={Boolean(keysLoadError)}
          empty="No webhook keys configured for this project yet."
          renderRow={(k) => (
            <Table.Tr key={k.name}>
              <Table.Td>
                <Text size="sm" fw={500}>
                  {k.name}
                </Text>
              </Table.Td>
              <Table.Td>
                <Code>{k.prefix}…</Code>
              </Table.Td>
              <Table.Td>
                <Text size="sm" c="dimmed">
                  {fmtTime(k.created_at)}
                </Text>
              </Table.Td>
              <Table.Td>
                <Text size="sm" c="dimmed">
                  {k.last_used_at ? fmtTime(k.last_used_at) : 'Never'}
                </Text>
              </Table.Td>
              <Table.Td style={{ width: 1 }}>
                <Tooltip label="Revoke webhook key">
                  <ActionIcon
                    color="red"
                    variant="subtle"
                    aria-label={`Revoke webhook key ${k.name}`}
                    loading={busy === `delete-key:${k.name}`}
                    onClick={() => deleteKey(k.name)}
                  >
                    <IconTrash size={16} />
                  </ActionIcon>
                </Tooltip>
              </Table.Td>
            </Table.Tr>
          )}
        />
      </Card>

      <Card withBorder>
        <Group justify="space-between" mb="sm">
          <Group gap="xs">
            <Title order={5}>Last Webhook Events</Title>
            <RefreshButton label="Refresh webhook events" onClick={reload} />
          </Group>
        </Group>
        {loadError && (
          <Alert color="red" mb="sm" title="Could not load webhook events">
            {loadError}
          </Alert>
        )}
        <ResourceTable
          columns={['Time', 'Status', 'Branch', 'Revision', 'Changed', 'Error']}
          items={events}
          loading={loading}
          hideEmpty={Boolean(loadError)}
          empty="No webhook events recorded for this project yet."
          renderRow={(ev) => (
            <Table.Tr key={ev.id}>
              <Table.Td>
                <Text size="sm" c="dimmed">
                  {fmtTime(ev.created_at)}
                </Text>
              </Table.Td>
              <Table.Td>
                <Badge
                  size="sm"
                  variant="light"
                  color={ev.status === 'ok' ? 'teal' : 'red'}
                >
                  {ev.status}
                </Badge>
              </Table.Td>
              <Table.Td>
                <Code>{ev.branch || 'default'}</Code>
              </Table.Td>
              <Table.Td>
                <Text size="xs" ff="monospace">
                  {ev.rev ? ev.rev.slice(0, 12) : '—'}
                </Text>
              </Table.Td>
              <Table.Td>
                <Badge
                  size="xs"
                  variant="light"
                  color={ev.changed ? 'blue' : 'gray'}
                >
                  {ev.changed ? 'yes' : 'no'}
                </Badge>
              </Table.Td>
              <Table.Td>
                <Text size="xs" c={ev.error ? 'red' : 'dimmed'}>
                  {ev.error || '—'}
                </Text>
              </Table.Td>
            </Table.Tr>
          )}
        />
      </Card>
    </Stack>
  )
}
