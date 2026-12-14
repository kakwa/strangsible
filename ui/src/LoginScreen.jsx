import { useEffect, useState } from 'react'
import {
  Alert,
  Button,
  Card,
  Center,
  Divider,
  Group,
  Loader,
  SegmentedControl,
  Stack,
  TextInput,
  Title,
} from '@mantine/core'
import { fetchLoginMethods, login, startOAuth2Login } from './auth'

// LoginScreen is shown when the server enforces UI authentication and no
// valid session cookie is present. onSuccess receives the me response from
// the login endpoint. What the screen offers is decided by the server's
// enabled backends (GET /api/v1/login/methods): a username/password form for
// local or ldap, a redirect button for oauth2.
export default function LoginScreen({ onSuccess }) {
  const [methods, setMethods] = useState(undefined) // undefined: loading
  const [backend, setBackend] = useState('local')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    // The OAuth2 callback lands back on the app root with ?login_error=1
    // when the sign-in failed; surface it, then drop the parameter.
    const params = new URLSearchParams(window.location.search)
    if (params.has('login_error')) {
      setError('Sign in failed')
      params.delete('login_error')
      const query = params.toString()
      window.history.replaceState(
        {},
        '',
        query ? `?${query}` : window.location.pathname,
      )
    }
    fetchLoginMethods()
      .then((m) => {
        setMethods(m)
        setBackend(m.includes('local') ? 'local' : 'ldap')
        if (m.length === 0)
          setError('No login backend is enabled on the server')
      })
      .catch((err) => setError(err.message))
  }, [])

  const submit = async (e) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      onSuccess(await login(username, password, backend))
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  if (methods === undefined) {
    return (
      <Center h="100vh">
        <Loader />
      </Center>
    )
  }

  const hasLocal = methods.includes('local')
  const hasLDAP = methods.includes('ldap')
  const hasOAuth2 = methods.includes('oauth2')
  const showForm = hasLocal || hasLDAP

  return (
    <Center h="100vh" p="md">
      <Card withBorder w={380} maw="100%">
        <Stack gap="md" p="lg">
          <Center>
            <img
              src="/favicon.svg"
              alt="Strangsible logo"
              style={{ height: 112, width: 'auto' }}
            />
          </Center>
          <Title order={3} ta="center">
            strangsible
          </Title>
          {error && (
            <Alert color="red" title="Sign in failed">
              {error}
            </Alert>
          )}
          {showForm && (
            <form onSubmit={submit}>
              <Stack gap="md">
                {hasLocal && hasLDAP && (
                  <SegmentedControl
                    data={[
                      { value: 'local', label: 'Local account' },
                      { value: 'ldap', label: 'LDAP' },
                    ]}
                    value={backend}
                    onChange={setBackend}
                    fullWidth
                  />
                )}
                <TextInput
                  label="Username"
                  value={username}
                  onChange={(e) => setUsername(e.currentTarget.value)}
                  autoFocus
                  required
                />
                <TextInput
                  label="Password"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.currentTarget.value)}
                  required
                />
                <Button type="submit" loading={busy} disabled={busy}>
                  Sign in
                </Button>
              </Stack>
            </form>
          )}
          {showForm && hasOAuth2 && <Divider label="or" />}
          {hasOAuth2 && (
            <Group justify="center">
              <Button variant="light" onClick={startOAuth2Login}>
                Sign in with OAuth2
              </Button>
            </Group>
          )}
        </Stack>
      </Card>
    </Center>
  )
}
