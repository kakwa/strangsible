import {
  lazy,
  Suspense,
  useCallback,
  useEffect,
  useMemo,
  useRef,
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
  useParams,
  useSearchParams,
} from 'react-router-dom'
import { NavbarSegmented } from './NavbarSegmented'
import LoginScreen from './LoginScreen'
import { fetchMe, logout } from './auth'
import {
  asArray,
  asObject,
  normalizeHosts,
  normalizePlaybooks,
  projectPath,
  readJSON,
} from './api'
import { usePagedList } from './usePagedList'
import { ColorSchemeToggle } from './ColorSchemeToggle'
import { Dashboard } from './Dashboard'
import { HostsList } from './HostsList'
import { HostViewRoute } from './HostView'
import { NotificationTray } from './NotificationTray'
import { PlaybookView } from './PlaybookView'
import { PlaybooksList } from './PlaybooksList'
import { RunViewRoute } from './RunView'
import { HostKeysList } from './HostKeysList'
import { SSHKeysList } from './SSHKeysList'
import { SecretsList } from './SecretsList'
import { TokensList } from './TokensList'

// Elements is a large bundle; load it only when the API reference is opened.
const ApiScreen = lazy(() => import('./ApiScreen.jsx'))

const V1 = '/api/v1'

// Maps a URL path to the section and (optionally) the selected host. The
// project is a query parameter so every scoped screen is bookmarkable.
function sectionFromPath(pathname) {
  const safeDecode = (s) => {
    try {
      return decodeURIComponent(s)
    } catch {
      return s
    }
  }
  const hostMatch = pathname.match(/^\/hosts\/(.+)$/)
  if (hostMatch) {
    return { section: 'Hosts', selectedHost: safeDecode(hostMatch[1]) }
  }
  if (pathname === '/hosts') return { section: 'Hosts', selectedHost: null }
  const runMatch = pathname.match(/^\/runs\/([^/]+)$/)
  if (runMatch) {
    return { section: `Run #${safeDecode(runMatch[1])}`, selectedHost: null }
  }
  if (pathname === '/playbooks')
    return { section: 'Playbooks', selectedHost: null }
  // /playbooks/:playbook stays on the Playbooks section so the navbar keeps
  // its highlight while the run history of one playbook is displayed.
  if (pathname.match(/^\/playbooks\/([^/]+)$/))
    return { section: 'Playbooks', selectedHost: null }
  if (pathname === '/tokens') return { section: 'Tokens', selectedHost: null }
  if (pathname === '/ssh/keys')
    return { section: 'SSH keys', selectedHost: null }
  if (pathname === '/ssh/host-keys')
    return { section: 'Host keys', selectedHost: null }
  if (pathname === '/secrets') return { section: 'Secrets', selectedHost: null }
  // /api-spec instead of /api: the dev server proxies /api/* to the backend.
  if (pathname === '/api-spec') return { section: 'API', selectedHost: null }
  return { section: 'Dashboard', selectedHost: null }
}

// PlaybookViewRoute reads the playbook name from the URL so the page can be
// deep-linked and bookmarked like the other single-item screens.
function PlaybookViewRoute({ runHref, onBack }) {
  const { playbook } = useParams()
  const params = useSearchParams()[0]
  const project = params.get('project') || ''
  return (
    <PlaybookView
      project={project}
      playbook={playbook}
      runHref={runHref}
      onBack={onBack}
    />
  )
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
          href: `/ssh/host-keys?project=${encodeURIComponent(entry.project)}`,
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
          href: `/hosts?project=${encodeURIComponent(entry.project)}`,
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

  // /api/v1/projects is the single discovery read; it returns the flat list of
  // projects. No stats endpoint and no extra per-project listing is needed to
  // discover the scope.
  const refreshProjects = useCallback(async () => {
    if (noAccess) return
    try {
      const res = await fetch(`${V1}/projects`)
      if (!res.ok) throw new Error(`HTTP ${res.status}`)
      const raw = asArray(await readJSON(res))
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
    if (project === selectedProject) return
    const next = new URLSearchParams(params)
    if (project) next.set('project', project)
    else next.delete('project')
    setParams(next, { replace: true })
  }, [projects, params, selectedProject, setParams])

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
            const [detailRes, hostsRes, playbooksRes, hostkeysRes] =
              await Promise.all([
                fetch(projectPath(project.name)),
                fetch(projectPath(project.name, 'hosts')),
                fetch(projectPath(project.name, 'playbooks')),
                fetch(projectPath(project.name, 'hostkeys')),
              ])
            if (!detailRes.ok || !hostsRes.ok || !playbooksRes.ok) {
              throw new Error(
                `HTTP ${detailRes.status}/${hostsRes.status}/${playbooksRes.status}`,
              )
            }
            return [
              project.name,
              {
                project: project.name,
                detail: asObject(await detailRes.json()),
                hosts: normalizeHosts(await hostsRes.json()),
                playbooks: normalizePlaybooks(await playbooksRes.json()),
                // Host keys only feed the notification tray: a failure here
                // must not take the whole UI down, so an unusable answer is
                // an empty list.
                hostkeys: hostkeysRes.ok
                  ? asArray(await readJSON(hostkeysRes))
                  : [],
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
    const next = new URLSearchParams(params)
    if (project) next.set('project', project)
    else next.delete('project')
    next.delete('playbook')
    next.delete('host')
    next.delete('match')
    next.delete('group')
    setParams(next)
  }

  const setPlaybook = useCallback(
    (name, replace = false) => {
      setParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (name) next.set('playbook', name)
          else next.delete('playbook')
          return next
        },
        { replace },
      )
    },
    [setParams],
  )

  const setMatch = useCallback(
    (value) => {
      setParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (value) next.set('match', value)
          else next.delete('match')
          return next
        },
        { replace: true },
      )
    },
    [setParams],
  )

  const setGroup = useCallback(
    (value) => {
      setParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (value) next.set('group', value)
          else next.delete('group')
          return next
        },
        { replace: true },
      )
    },
    [setParams],
  )

  // Navigation keeps the current scope so switching sections does not lose
  // the selected project.
  const withScope = (path) => `${path}${location.search || ''}`
  const runHref = (run, { playbook: pb = '', host: h = '' } = {}) => {
    const next = new URLSearchParams()
    if (selectedProject) next.set('project', selectedProject)
    if (pb) next.set('playbook', pb)
    if (h) next.set('host', h)
    const query = next.toString()
    return `/runs/${encodeURIComponent(run)}${query ? `?${query}` : ''}`
  }
  const openHost = (name, playbook = '') => {
    closeMobile()
    const next = new URLSearchParams(location.search)
    if (playbook) next.set('playbook', playbook)
    const query = next.toString()
    navigate(`/hosts/${encodeURIComponent(name)}${query ? `?${query}` : ''}`)
  }
  const refreshData = useCallback(() => {
    refreshProjects()
    setDataReloadKey((n) => n + 1)
  }, [refreshProjects])

  // /health reports "reloading" while the initial project sync is in flight:
  // poll only while it does, and re-fetch once it flips back to "ok".
  const [reloading, setReloading] = useState(false)
  const wasReloading = useRef(false)
  useEffect(() => {
    let active = true
    let timer = null
    const check = async () => {
      try {
        const res = await fetch(`${V1}/health`)
        const body = res.ok ? await readJSON(res) : null
        if (!active) return
        const syncing = body?.status === 'reloading'
        setReloading(syncing)
        if (!syncing && wasReloading.current) refreshData()
        wasReloading.current = syncing
        if (syncing) timer = setTimeout(check, 2000)
      } catch {
        if (active && wasReloading.current) timer = setTimeout(check, 2000)
      }
    }
    check()
    return () => {
      active = false
      if (timer) clearTimeout(timer)
    }
  }, [refreshData])

  const goSection = (label) => {
    closeMobile()
    // Name and group filters belong to one list page; do not carry them to
    // another one.
    const next = new URLSearchParams(location.search)
    next.delete('match')
    next.delete('group')
    const query = next.toString()
    const target = (path) => `${path}${query ? `?${query}` : ''}`
    refreshData()
    if (label === 'Hosts') navigate(target('/hosts'))
    else if (label === 'Playbooks') navigate(target('/playbooks'))
    else if (label === 'Tokens') navigate(target('/tokens'))
    else if (label === 'SSH keys') navigate(target('/ssh/keys'))
    else if (label === 'Host keys') navigate(target('/ssh/host-keys'))
    else if (label === 'Secrets') navigate(target('/secrets'))
    else if (label === 'API') navigate(target('/api-spec'))
    else navigate(target('/'))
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
        width: navCollapsed ? 72 : 300,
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
          {reloading && (
            <Alert color="blue" title="Strangsible is reloading">
              The server is syncing its project data; the lists fill in
              automatically once the sync finishes.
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
                    reloading={reloading}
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
                    reloading={reloading}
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
                    reloading={reloading}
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
                  <PlaybookViewRoute
                    runHref={runHref}
                    onBack={() => navigate(withScope('/playbooks'))}
                  />
                }
              />
              <Route
                path="/runs/:run"
                element={
                  <RunViewRoute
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
