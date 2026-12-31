import { useState } from 'react'
import { IconKey, IconWebhook } from '@tabler/icons-react'
import {
  Alert,
  Badge,
  Button,
  Card,
  Code,
  Group,
  Stack,
  Table,
  Text,
  TextInput,
  Title,
} from '@mantine/core'
import { apiJSON, asArray, projectPath } from './api'
import { fmtTime } from './format'
import { RefreshButton } from './RefreshButton'
import { ResourceTable } from './ResourceTable'
import { useAction } from './useAction'
import { useResource } from './useResource'

// WebhookPage provides git sync webhook setup instructions for the active
// project, a quick form to create a machine-role API token for the webhook,
// and a table of recent webhook events.
export function WebhookPage({ project }) {
  const [tokenName, setTokenName] = useState('')
  const [createdToken, setCreatedToken] = useState(null)
  const { busy, error: tokenError, run } = useAction()

  const detailUrl = project ? projectPath(project) : null
  const { data: projectDetail } = useResource(
    detailUrl ? (signal) => apiJSON(detailUrl, { signal }) : null,
    [detailUrl],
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
  const tokenPlaceholder = createdToken?.token || '<YOUR_API_TOKEN>'
  const curlExample = `curl -X POST "${hookUrl}" \\\n  -H "Authorization: Bearer ${tokenPlaceholder}" \\\n  -H "Content-Type: application/json" \\\n  -d '{"branch": "main"}'`

  const createToken = (event) => {
    event.preventDefault()
    run('create-token', async () => {
      const name = tokenName.trim() || `${project}-webhook`
      const res = await apiJSON('/api/v1/tokens', {
        method: 'POST',
        body: { name, role: 'machine' },
      })
      setCreatedToken(res)
      setTokenName('')
    })
  }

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
            whenever commits are pushed. Authenticate with a{' '}
            <Code>machine</Code>-role Bearer token.
          </Text>
          <div>
            <Text size="xs" fw={600} mb={4}>
              Webhook URL
            </Text>
            <Code block>{hookUrl}</Code>
          </div>
          <div>
            <Text size="xs" fw={600} mb={4}>
              Example request (curl)
            </Text>
            <Code block>{curlExample}</Code>
          </div>
        </Stack>
      </Card>

      <Card withBorder>
        <Group gap="xs" mb="sm">
          <IconKey size={18} />
          <Title order={5}>Create Webhook API Token</Title>
        </Group>
        <Text size="sm" c="dimmed" mb="sm">
          Creates a <Code>machine</Code>-role API token that can trigger git
          sync hooks without interactive login.
        </Text>
        <form onSubmit={createToken}>
          <Stack gap="sm">
            {tokenError && (
              <Alert color="red" title="Could not create token">
                {tokenError}
              </Alert>
            )}
            <Group align="flex-end" gap="md" wrap="wrap">
              <TextInput
                aria-label="Webhook token name"
                label="Token name"
                placeholder={`${project}-webhook`}
                value={tokenName}
                onChange={(e) => setTokenName(e.currentTarget.value)}
                style={{ minWidth: 260 }}
              />
              <Button type="submit" loading={busy === 'create-token'}>
                Create API token
              </Button>
            </Group>
          </Stack>
        </form>
        {createdToken && (
          <Alert
            mt="md"
            color="teal"
            title={`Token "${createdToken.name}" created`}
          >
            <Text size="sm" mb="xs">
              Copy this token now — it will not be shown again:
            </Text>
            <Code block>{createdToken.token}</Code>
          </Alert>
        )}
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
