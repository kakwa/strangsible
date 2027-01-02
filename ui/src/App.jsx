import {
  lazy,
  Suspense,
  useCallback,
  useEffect,
  useMemo,
  useState,
} from 'react'
import { IconLayoutSidebar } from '@tabler/icons-react'
import {
  ActionIcon,
  Alert,
  AppShell,
  Burger,
  Center,
  Group,
  Loader,
  Stack,
  Title,
} from '@mantine/core'
import { useDebouncedValue, useDisclosure } from '@mantine/hooks'
import {
  Navigate,
  Route,
  Routes,
  useLocation,
  useNavigate,
  useSearchParams,
} from 'react-router-dom'
import { NavbarSegmented } from './NavbarSegmented'
import LoginScreen from './LoginScreen'
import { CliLoginPage } from './CliLoginPage'
import { POST_LOGIN_KEY, fetchMe, logout } from './auth'
import {
  V1,
  apiJSON,
  asArray,
  asObject,
  buildHref,
  normalizeHosts,
  normalizePlaybooks,
  projectPath,
} from './api'
import { shortRunId } from './format'
import { usePagedList } from './usePagedList'
import { useAction } from './useAction'
import { ColorSchemeToggle } from './ColorSchemeToggle'
import { Dashboard } from './Dashboard'
import { HostsList } from './HostsList'
import { HostViewRoute } from './HostView'
import { NotificationTray } from './NotificationTray'
import { PlaybookView } from './PlaybookView'
import { PlaybooksList } from './PlaybooksList'
import { RunView } from './RunView'
import { HostKeysList } from './HostKeysList'
import { SSHKeysList } from './SSHKeysList'
import { SecretsList } from './SecretsList'
import { TokensList } from './TokensList'
import { WebhookPage } from './WebhookPage'

// Elements is a large bundle; load it only when the API reference is opened.
const ApiScreen = lazy(() => import('./ApiScreen.jsx'))

// Navbar section labels mapped to their canonical paths.
// /api-spec instead of /api: the dev server proxies /api/* to the backend.
const SECTION_PATHS = {
  Dashboard: '/',
  Hosts: '/hosts',
  Playbooks: '/playbooks',
  Tokens: '/tokens',
  'SSH keys': '/ssh/keys',
  'Host keys': '/ssh/host-keys',
  Secrets: '/secrets',
  Webhooks: '/webhooks',
  API: '/api-spec',
}

const PATH_SECTIONS = Object.fromEntries(
  Object.entries(SECTION_PATHS).map(([label, path]) => [path, label]),
)

function safeDecode(s) {
  try {
    return decodeURIComponent(s)
  } catch {
    return s
  }
}

// Maps a URL path to the section and (optionally) the selected host. The
// project is a query parameter so every scoped screen is bookmarkable.
function sectionFromPath(pathname) {
  const hostMatch = pathname.match(/^\/hosts\/(.+)$/)
  if (hostMatch) {
    return { section: 'Hosts', selectedHost: safeDecode(hostMatch[1]) }
  }
  const runMatch = pathname.match(/^\/runs\/([^/]+)$/)
  if (runMatch) {
    return {
      section: `Run #${shortRunId(safeDecode(runMatch[1]))}`,
      selectedHost: null,
    }
  }
  // /playbooks/:playbook stays on the Playbooks section so the navbar keeps
  // its highlight while the run history of one playbook is displayed.
  if (/^\/playbooks\/([^/]+)$/.test(pathname)) {
    return { section: 'Playbooks', selectedHost: null }
  }
  return { section: PATH_SECTIONS[pathname] || 'Dashboard', selectedHost: null }
}

export default function App() {
  // undefined: checking; null: auth on, not logged in; object: who we are.
  const [me, setMe] = useState(undefined)
  const [loadError, setLoadError] = useState(null)

  const loadMe = useCallback(async () => {
    try {
      setMe(await fetchMe())
    } catch (err) {
      setLoadError(err.message)
    }
  }, [])

  useEffect(() => {
    loadMe()
  }, [loadMe])

  if (loadError) {
    return (
      <Center h="100vh">
        <Alert color="red" title="Could not reach the server">
          {loadError}
        </Alert>
      </Center>
    )
  }
  if (me === undefined) {
    return (
      <Center h="100vh">
        <Loader />
      </Center>
    )
  }
  if (me === null) {
    return <LoginScreen onSuccess={setMe} />
  }
  // Restore /cli-login?... after an OAuth2 redirect that landed on /.
  let postLogin = null
  try {
    postLogin = window.sessionStorage.getItem(POST_LOGIN_KEY)
    if (postLogin) window.sessionStorage.removeItem(POST_LOGIN_KEY)
  } catch {
    // ignore storage errors
  }
  if (postLogin && postLogin.startsWith('/cli-login')) {
    window.location.replace(postLogin)
    return (
      <Center h="100vh">
        <Loader />
      </Center>
    )
  }
  if (window.location.pathname === '/cli-login') {
    return <CliLoginPage me={me} />
  }
  return (
    <AppInner
      me={me}
      onLogout={async () => {
        await logout()
        setMe(null)
      }}
    />
  )
}

function AppInner({ me, onLogout }) {
  const noAccess = me?.role === 'none'
  const [projects, setProjects] = useState(null)
  const [projectData, setProjectData] = useState({})
  const [error, setError] = useState(null)
  const [dataReloadKey, setDataReloadKey] = useState(0)
  const [mobileOpened, { toggle: toggleMobile, close: closeMobile }] =
    useDisclosure(false)
  const [navCollapsed, { toggle: toggleNav }] = useDisclosure(false)

  const location = useLocation()
  const navigate = useNavigate()
  const [params, setParams] = useSearchParams()
  const { section, selectedHost } = sectionFromPath(location.pathname)
  const selectedProject = params.get('project') || ''
  const current = projectData[selectedProject]
  const scopeLoaded = Boolean(current)
  const match = params.get('match') || ''
  const [debouncedMatch] = useDebouncedValue(match, 250)
  const group = params.get('group') || ''
  // The group filter options are the union of the groups on the project's
  // hosts; the full per-project host list is already loaded for the
  // dashboard counts, so no extra request is needed.
  const groupOptions = useMemo(() => {
    const set = new Set()
    for (const h of current?.hosts || []) {
      for (const g of h.groups || []) set.add(g)
    }
    return [...set].sort()
  }, [current])
  // Notification tray entries, one per project: SSH host keys awaiting a
  // decision (linking to the SSH host key management page), and hosts whose
  // last run failed or was unreachable.
  const notifications = useMemo(() => {
    const list = []
    for (const entry of Object.values(projectData)) {
      const pendingKeys = (entry.hostkeys || []).length
      if (pendingKeys > 0) {
        list.push({
          id: `ssh-hostkeys-${entry.project}`,
          kind: 'hostkeys',
          title: 'SSH host keys to validate',
          text: `${pendingKeys} host key${pendingKeys === 1 ? '' : 's'} awaiting a decision in ${entry.project}`,
          href: buildHref('/ssh/host-keys', { project: entry.project }),
        })
      }
      const failing = (entry.hosts || []).filter(
        (host) =>
          host.last_status === 'failed' || host.last_status === 'unreachable',
      )
      if (failing.length > 0) {
        list.push({
          id: `failing-hosts-${entry.project}`,
          kind: 'failingHosts',
          title: 'Failing hosts',
          text: `${failing.length} host${failing.length === 1 ? '' : 's'} failing in ${entry.project}`,
          href: buildHref('/hosts', { project: entry.project }),
        })
      }
    }
    return list
  }, [projectData])
  // The search input is the URL's `match` parameter. Keep it scoped to the
  // list page so selectors on other screens still see the whole project.
  const hostsPage = usePagedList(
    'hosts',
    selectedProject,
    location.pathname === '/hosts' ? debouncedMatch : '',
    dataReloadKey,
    group,
  )
  const playbooksPage = usePagedList(
    'playbooks',
    selectedProject,
    location.pathname === '/playbooks' ? debouncedMatch : '',
    dataReloadKey,
  )
  const hosts = hostsPage.items
  const playbooks = playbooksPage.items

  const updateParam = useCallback(
    (key, value, replace = true) => {
      setParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (value) next.set(key, value)
          else next.delete(key)
          return next
        },
        { replace },
      )
    },
    [setParams],
  )

  // /api/v1/projects is the single discovery read; it returns the flat list of
  // projects. No stats endpoint and no extra per-project listing is needed to
  // discover the scope.
  const refreshProjects = useCallback(async () => {
    if (noAccess) return
    try {
      const raw = asArray(await apiJSON(`${V1}/projects`))
      setProjects(raw.filter((p) => p?.name))
      setError(null)
    } catch (err) {
      setError(err.message)
    }
  }, [noAccess])

  useEffect(() => {
    refreshProjects()
  }, [refreshProjects])

  // Fill the URL with a valid project once the list is known, and repair stale
  // deep links (a project that no longer exists).
  useEffect(() => {
    if (!projects || projects.length === 0) return
    const valid = projects.some((p) => p.name === selectedProject)
    const project = valid ? selectedProject : projects[0].name
    if (project !== selectedProject) updateParam('project', project, true)
  }, [projects, selectedProject, updateParam])

  // Per-project data: detail, hosts, playbooks and host keys. The first
  // three are also the source of every dashboard count; there is no stats
  // endpoint at all. Host keys only feed the notification tray.
  useEffect(() => {
    if (!projects) return undefined
    let active = true
    ;(async () => {
      try {
        const entries = await Promise.all(
          projects.map(async (project) => {
            const [detail, projectHosts, projectPlaybooks, hostkeys] =
              await Promise.all([
                apiJSON(projectPath(project.name)),
                apiJSON(projectPath(project.name, 'hosts')),
                apiJSON(projectPath(project.name, 'playbooks')),
                // Host keys only feed the notification tray: a failure here
                // must not take the whole UI down.
                apiJSON(projectPath(project.name, 'hostkeys')).catch(() => []),
              ])
            return [
              project.name,
              {
                project: project.name,
                detail: asObject(detail),
                hosts: normalizeHosts(projectHosts),
                playbooks: normalizePlaybooks(projectPlaybooks),
                hostkeys: asArray(hostkeys),
              },
            ]
          }),
        )
        if (active) {
          setProjectData(Object.fromEntries(entries))
          setError(null)
        }
      } catch (err) {
        if (active) setError(err.message)
      }
    })()
    return () => {
      active = false
    }
  }, [projects, dataReloadKey])

  const setScope = (project) => {
    const next = new URLSearchParams(location.search)
    if (project) next.set('project', project)
    else next.delete('project')
    const fromHost = Boolean(next.get('host'))
    for (const key of ['playbook', 'host', 'match', 'group']) {
      next.delete(key)
    }
    // Detail views are scoped to one project's host, playbook, or run; return
    // to the parent list when switching projects instead of requesting a
    // resource that does not exist in the newly selected project.
    let targetPath = location.pathname
    if (/^\/hosts\/.+/.test(targetPath)) {
      targetPath = '/hosts'
    } else if (/^\/playbooks\/.+/.test(targetPath)) {
      targetPath = '/playbooks'
    } else if (/^\/runs\/.+/.test(targetPath)) {
      targetPath = fromHost ? '/hosts' : '/playbooks'
    }
    if (targetPath !== location.pathname) {
      navigate(buildHref(targetPath, next))
      return
    }
    setParams(next)
  }

  const setPlaybook = useCallback(
    (name, replace = false) => updateParam('playbook', name, replace),
    [updateParam],
  )
  const setMatch = useCallback(
    (value) => updateParam('match', value, true),
    [updateParam],
  )
  const setGroup = useCallback(
    (value) => updateParam('group', value, true),
    [updateParam],
  )

  // Navigation keeps the current scope so switching sections does not lose
  // the selected project.
  const withScope = (path) => `${path}${location.search || ''}`
  const runHref = (run, { playbook: pb = '', host: h = '' } = {}) =>
    buildHref(`/runs/${encodeURIComponent(run)}`, {
      project: selectedProject,
      playbook: pb,
      host: h,
    })
  const openHost = (name, playbook = '') => {
    closeMobile()
    const next = new URLSearchParams(location.search)
    if (playbook) next.set('playbook', playbook)
    navigate(buildHref(`/hosts/${encodeURIComponent(name)}`, next))
  }
  const refreshData = useCallback(() => {
    refreshProjects()
    setDataReloadKey((n) => n + 1)
  }, [refreshProjects])

  // Manual git sync for the selected project. The webhook endpoint accepts
  // session auth (no webhook key needed), records the event and refreshes the
  // applier's view, so the Sync button just reuses it.
  const { busy: syncBusy, error: syncError, run: runSync } = useAction()
  const syncProject = () => {
    if (!selectedProject) return
    runSync('sync', async () => {
      await apiJSON(projectPath(selectedProject, 'hook'), {
        method: 'POST',
        body: {},
      })
      // Reload so the fresh last_sync timestamp and any playbook changes from
      // the new checkout are reflected.
      refreshData()
    })
  }

  const goSection = (label) => {
    closeMobile()
    // Name and group filters belong to one list page; do not carry them to
    // another one.
    const next = new URLSearchParams(location.search)
    next.delete('match')
    next.delete('group')
    refreshData()
    navigate(buildHref(SECTION_PATHS[label] || '/', next))
  }

  if (projects === null && !error) {
    return (
      <Center h="100vh">
        <Loader />
      </Center>
    )
  }

  const headerTitle =
    section === 'Hosts' && selectedHost ? selectedHost : section

  return (
    <AppShell
      header={{ height: 56 }}
      navbar={{
        width: navCollapsed ? 72 : 250,
        breakpoint: 'sm',
        collapsed: { mobile: !mobileOpened },
      }}
    >
      <AppShell.Header>
        <Group h="100%" px="md" justify="space-between">
          <Group gap="sm" align="center">
            <Burger
              opened={mobileOpened}
              onClick={toggleMobile}
              hiddenFrom="sm"
              size="sm"
            />
            <ActionIcon
              variant="outline"
              color="gray"
              size="md"
              onClick={toggleNav}
              visibleFrom="sm"
              aria-label="Toggle sidebar"
              title={navCollapsed ? 'Expand sidebar' : 'Collapse sidebar'}
            >
              <IconLayoutSidebar size={20} stroke={1.5} />
            </ActionIcon>
            <Title order={4}>{headerTitle}</Title>
          </Group>
          <Group gap="sm">
            <NotificationTray notifications={notifications} />
            <ColorSchemeToggle />
          </Group>
        </Group>
      </AppShell.Header>

      <AppShell.Navbar p={0}>
        <NavbarSegmented
          active={section}
          onSection={goSection}
          projects={projects || []}
          selectedProject={selectedProject}
          onScopeChange={setScope}
          canSync={Boolean(current?.detail?.git)}
          syncing={Boolean(syncBusy)}
          onSync={syncProject}
          lastSync={current?.detail?.last_sync}
          onLogout={onLogout}
          collapsed={navCollapsed}
        />
      </AppShell.Navbar>

      <AppShell.Main style={{ height: '100vh', overflow: 'auto' }}>
        <Stack gap="lg" p="lg" h="100%" style={{ minHeight: 0 }}>
          {error && (
            <Alert color="red" title="API unavailable">
              {error}
            </Alert>
          )}
          {syncError && (
            <Alert color="red" title="Git sync failed">
              {syncError}
            </Alert>
          )}
          {noAccess ? (
            <Alert color="yellow" title="No access">
              You are signed in as <strong>{me?.username || 'unknown'}</strong>,
              but your account has no role granting access to Strangsible. Ask
              an administrator to assign you a role (or set a default role).
            </Alert>
          ) : (
            <Routes>
              <Route
                path="/"
                element={
                  <Dashboard
                    data={Object.values(projectData)}
                    onRefresh={refreshData}
                  />
                }
              />
              <Route
                path="/hosts"
                element={
                  <HostsList
                    hosts={hosts}
                    playbooks={playbooks}
                    playbook={params.get('playbook') || ''}
                    project={selectedProject}
                    onPlaybookChange={setPlaybook}
                    onHost={openHost}
                    group={group}
                    onGroupChange={setGroup}
                    groupOptions={groupOptions}
                    match={match}
                    onMatchChange={setMatch}
                    loadMore={hostsPage.loadMore}
                    hasMore={hostsPage.hasMore}
                    listError={hostsPage.error}
                    loading={
                      hostsPage.loading || playbooksPage.loading || !scopeLoaded
                    }
                    loadingMore={hostsPage.loadingMore}
                    onRefresh={refreshData}
                  />
                }
              />
              <Route
                path="/hosts/:host"
                element={
                  <HostViewRoute
                    hosts={hosts}
                    project={selectedProject}
                    playbooks={playbooks}
                    runHref={runHref}
                    loading={
                      hostsPage.loading || playbooksPage.loading || !scopeLoaded
                    }
                    onBack={() => navigate(withScope('/hosts'))}
                  />
                }
              />
              <Route
                path="/playbooks"
                element={
                  <PlaybooksList
                    project={selectedProject}
                    playbooks={playbooks}
                    runHref={runHref}
                    onNavigate={closeMobile}
                    match={match}
                    onMatchChange={setMatch}
                    loadMore={playbooksPage.loadMore}
                    hasMore={playbooksPage.hasMore}
                    listError={playbooksPage.error}
                    loading={playbooksPage.loading || !scopeLoaded}
                    loadingMore={playbooksPage.loadingMore}
                    onRefresh={refreshData}
                  />
                }
              />
              <Route
                path="/playbooks/:playbook"
                element={
                  <PlaybookView
                    runHref={runHref}
                    onBack={() => navigate(withScope('/playbooks'))}
                  />
                }
              />
              <Route
                path="/runs/:run"
                element={
                  <RunView
                    project={selectedProject}
                    playbooks={playbooks}
                    loading={playbooksPage.loading || !scopeLoaded}
                    onBack={() => {
                      const host = params.get('host')
                      const playbook = params.get('playbook')
                      if (host) {
                        navigate(
                          withScope(`/hosts/${encodeURIComponent(host)}`),
                        )
                      } else if (playbook) {
                        navigate(
                          withScope(
                            `/playbooks/${encodeURIComponent(playbook)}`,
                          ),
                        )
                      } else {
                        navigate(withScope('/playbooks'))
                      }
                    }}
                  />
                }
              />
              <Route
                path="/ssh"
                element={<Navigate to={withScope('/ssh/keys')} replace />}
              />
              <Route
                path="/ssh/keys"
                element={
                  <SSHKeysList
                    key={selectedProject}
                    project={selectedProject}
                  />
                }
              />
              <Route
                path="/ssh/host-keys"
                element={
                  <HostKeysList
                    key={selectedProject}
                    project={selectedProject}
                  />
                }
              />
              <Route
                path="/secrets"
                element={
                  <SecretsList
                    key={selectedProject}
                    project={selectedProject}
                  />
                }
              />
              <Route path="/tokens" element={<TokensList />} />
              <Route
                path="/webhooks"
                element={
                  <WebhookPage
                    key={selectedProject}
                    project={selectedProject}
                  />
                }
              />

              <Route
                path="/api-spec"
                element={
                  <Suspense
                    fallback={
                      <Center py="xl">
                        <Loader />
                      </Center>
                    }
                  >
                    <ApiScreen />
                  </Suspense>
                }
              />
              <Route
                path="*"
                element={<Navigate to={withScope('/')} replace />}
              />
            </Routes>
          )}
        </Stack>
      </AppShell.Main>
    </AppShell>
  )
}
