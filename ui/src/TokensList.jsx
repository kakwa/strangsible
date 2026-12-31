import { useState } from 'react'
import {
  IconCheck,
  IconCopy,
  IconKey,
  IconTerminal2,
} from '@tabler/icons-react'
import {
  Alert,
  Button,
  Card,
  Code,
  CopyButton,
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
import { ResourceTable } from './ResourceTable'
import { useAction } from './useAction'
import { useResource } from './useResource'

function defaultSnippetTokenName() {
  const now = new Date()
  const pad = (n) => String(n).padStart(2, '0')
  const stamp = [
    now.getUTCFullYear(),
    pad(now.getUTCMonth() + 1),
    pad(now.getUTCDate()),
    '-',
    pad(now.getUTCHours()),
    pad(now.getUTCMinutes()),
    pad(now.getUTCSeconds()),
  ].join('')
  return `cli-${stamp}`
}

function shellQuote(value) {
  return `'${String(value).replace(/'/g, `'\\''`)}'`
}

function buildEnvSnippet(rawToken) {
  const origin = window.location.origin
  return [
    `export STRANGSIBLE_URL=${shellQuote(origin)}`,
    `export STRANGSIBLE_TOKEN=${shellQuote(rawToken)}`,
  ].join('\n')
}

// TokensList manages the caller's global API tokens: one token works against
// every project.
export function TokensList() {
  const [name, setName] = useState('')
  const [ttlHours, setTtlHours] = useState('')
  const [created, setCreated] = useState(null)
  const [snippetCopied, setSnippetCopied] = useState(false)
  const { busy, error, run } = useAction()

  const {
    data: tokens,
    loading,
    error: loadError,
    reload,
  } = useResource((signal) => fetchTokens(signal).then(asArray), [])

  const create = (e) => {
    e.preventDefault()
    const trimmed = name.trim()
    if (!trimmed) return
    run('create', async () => {
      setSnippetCopied(false)
      setCreated(await createToken(trimmed, Number(ttlHours) || 0))
      setName('')
      setTtlHours('')
      reload()
    })
  }

  const generateAndCopySnippet = () => {
    const tokenName = name.trim() || defaultSnippetTokenName()
    const ttl = Number(ttlHours) > 0 ? Number(ttlHours) : 12
    run('snippet', async () => {
      setSnippetCopied(false)
      setCreated(null)
      const res = await createToken(tokenName, ttl)
      setName('')
      setTtlHours('')
      reload()
      const snippet = buildEnvSnippet(res.raw)
      if (navigator.clipboard?.writeText) {
        try {
          await navigator.clipboard.writeText(snippet)
          setSnippetCopied(true)
          return
        } catch {
          // Clipboard permission may be denied; fall back to displaying the token below.
        }
      }
      setCreated(res)
    })
  }

  const remove = (t) =>
    run(t.name, async () => {
      await removeToken(t.name)
      if (created?.token?.name === t.name) setCreated(null)
      reload()
    })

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
              disabled={Boolean(busy) || !name.trim()}
            >
              {busy === 'create' ? 'Creating…' : 'Create token'}
            </Button>
            <Button
              type="button"
              variant="light"
              color={snippetCopied ? 'teal' : undefined}
              leftSection={
                snippetCopied ? (
                  <IconCheck size={14} />
                ) : (
                  <IconTerminal2 size={14} />
                )
              }
              disabled={Boolean(busy)}
              onClick={generateAndCopySnippet}
            >
              {busy === 'snippet'
                ? 'Generating…'
                : snippetCopied
                  ? 'Env snippet copied'
                  : 'Generate & copy env snippet (12h)'}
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
          <Stack gap="sm">
            <Group align="center" gap="sm">
              <Text size="sm">
                Copy the token now — it is shown exactly once and can never be
                recovered:
              </Text>
              <Code copyable>{created.raw}</Code>
            </Group>
            <Stack gap={6}>
              <Group justify="space-between" align="center">
                <Text size="sm" fw={500}>
                  Shell environment snippet
                </Text>
                <CopyButton value={buildEnvSnippet(created.raw)}>
                  {({ copied, copy }) => (
                    <Button
                      size="xs"
                      variant="light"
                      color={copied ? 'teal' : 'gray'}
                      leftSection={
                        copied ? (
                          <IconCheck size={14} />
                        ) : (
                          <IconCopy size={14} />
                        )
                      }
                      onClick={copy}
                    >
                      {copied ? 'Copied' : 'Copy env snippet'}
                    </Button>
                  )}
                </CopyButton>
              </Group>
              <Code block>{buildEnvSnippet(created.raw)}</Code>
            </Stack>
          </Stack>
        </Alert>
      )}

      {error && (
        <Alert color="red" title="Token request failed">
          {error}
        </Alert>
      )}

      <Card withBorder>
        <ResourceTable
          columns={['Name', 'Prefix', 'Created', 'Expires', 'Last used', '']}
          items={tokens}
          loading={loading}
          empty={
            <Text size="sm" c="dimmed">
              No tokens yet — create one above.
            </Text>
          }
          renderRow={(t) => (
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
          )}
        />
      </Card>
    </Stack>
  )
}
