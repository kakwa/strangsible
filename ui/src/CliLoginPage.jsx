import { useMemo, useState } from 'react'
import { IconCheck, IconKey, IconTerminal2 } from '@tabler/icons-react'
import {
  Alert,
  Button,
  Card,
  Center,
  Code,
  Group,
  Stack,
  Text,
  Title,
} from '@mantine/core'
import { createToken } from './auth'
import { useAction } from './useAction'

// isLocalCallback checks that the callback URL targets the loopback interface
// over plain HTTP so the page cannot be abused as an open redirect.
function isLocalCallback(raw) {
  if (!raw) return false
  try {
    const u = new URL(raw)
    if (u.protocol !== 'http:') return false
    return (
      u.hostname === '127.0.0.1' ||
      u.hostname === 'localhost' ||
      u.hostname === '[::1]'
    )
  } catch {
    return false
  }
}

function defaultCliTokenName() {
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

// CliLoginPage is the browser half of `strangsible-client login`: once the user has
// an authenticated session, it asks for confirmation, mints a short-lived API
// token, and redirects back to the CLI's loopback callback URL.
export function CliLoginPage({ me }) {
  const params = useMemo(() => new URLSearchParams(window.location.search), [])
  const callback = params.get('callback') || ''
  const state = params.get('state') || ''
  const ttlParam = Number(params.get('ttl'))
  const ttlHours = Number.isFinite(ttlParam) && ttlParam > 0 ? ttlParam : 12
  const [tokenName] = useState(
    () => (params.get('name') || '').trim() || defaultCliTokenName(),
  )
  const [done, setDone] = useState(false)
  const { busy, error, run } = useAction()

  const validCallback = isLocalCallback(callback)

  const authorize = () => {
    run('authorize', async () => {
      const created = await createToken(tokenName, ttlHours)
      setDone(true)
      const target = new URL(callback)
      target.searchParams.set('token', created.raw)
      if (state) target.searchParams.set('state', state)
      if (created.token?.name) {
        target.searchParams.set('name', created.token.name)
      }
      if (created.token?.expires_at) {
        target.searchParams.set('expires_at', created.token.expires_at)
      }
      window.location.assign(target.toString())
    })
  }

  return (
    <Center h="100vh" p="md">
      <Card withBorder w={460} maw="100%">
        <Stack gap="md" p="md">
          <Group gap="xs">
            <IconTerminal2 size={22} />
            <Title order={4}>Authorize Strangsible CLI</Title>
          </Group>

          {!validCallback ? (
            <Alert color="red" title="Invalid callback URL">
              The CLI login request is missing a valid loopback callback URL.
              Re-run <Code>strangsible-client login</Code> from your terminal.
            </Alert>
          ) : done ? (
            <Alert
              color="teal"
              icon={<IconCheck size={16} />}
              title="Authorized"
            >
              Redirecting back to your CLI… You can close this tab once the
              terminal receives the token.
            </Alert>
          ) : (
            <>
              <Text size="sm" c="dimmed">
                Signed in as <Code>{me?.username || 'current user'}</Code>.
                Authorizing will create a short-lived API token and send it to
                your local CLI.
              </Text>
              <Stack gap={4}>
                <Text size="sm">
                  <strong>Token name:</strong> <Code>{tokenName}</Code>
                </Text>
                <Text size="sm">
                  <strong>Lifetime:</strong> {ttlHours} hour
                  {ttlHours === 1 ? '' : 's'}
                </Text>
                <Text size="sm">
                  <strong>Callback:</strong> <Code>{callback}</Code>
                </Text>
              </Stack>
              {error && (
                <Alert color="red" title="Authorization failed">
                  {error}
                </Alert>
              )}
              <Button
                leftSection={<IconKey size={16} />}
                loading={busy === 'authorize'}
                onClick={authorize}
              >
                Authorize CLI
              </Button>
            </>
          )}
        </Stack>
      </Card>
    </Center>
  )
}
