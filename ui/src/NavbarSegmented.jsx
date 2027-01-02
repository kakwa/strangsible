import { useMemo } from 'react'
import {
  IconApi,
  IconBook,
  IconBook2,
  IconFingerprint,
  IconGauge,
  IconKey,
  IconLock,
  IconLogout,
  IconRefresh,
  IconServer2,
  IconWebhook,
} from '@tabler/icons-react'
import {
  Button,
  Divider,
  Group,
  NativeSelect,
  Stack,
  Text,
  Tooltip,
  UnstyledButton,
} from '@mantine/core'
import { fmtAgo, fmtTime } from './format'
import classes from './NavbarSegmented.module.css'

const sections = [
  { icon: IconGauge, label: 'Dashboard' },
  { icon: IconBook, label: 'Playbooks' },
  { icon: IconServer2, label: 'Hosts' },
  { icon: IconKey, label: 'SSH keys' },
  { icon: IconFingerprint, label: 'Host keys' },
  { icon: IconLock, label: 'Secrets' },
  { icon: IconKey, label: 'Tokens' },
  { icon: IconWebhook, label: 'Webhooks' },
  { icon: IconApi, label: 'API' },
]

export function NavbarSegmented({
  active,
  onSection,
  projects,
  selectedProject,
  onScopeChange,
  canSync = false,
  syncing = false,
  onSync,
  lastSync,
  onLogout,
  collapsed = false,
}) {
  const activeSection = active.toLowerCase()
  const projectData = useMemo(
    () => (projects || []).map((p) => ({ label: p.name, value: p.name })),
    [projects],
  )

  return (
    <nav className={classes.navbar} data-collapsed={collapsed || undefined}>
      <div>
        {projectData.length > 0 && !collapsed && (
          <Stack gap="xs">
            <NativeSelect
              aria-label="Project"
              label="Project"
              size="xs"
              value={selectedProject || projectData[0]?.value || ''}
              onChange={(event) => onScopeChange(event.currentTarget.value)}
              data={projectData}
            />
            {canSync && (
              <Group gap="xs" align="center" justify="space-between">
                <Tooltip label="Sync this project's checkout from its git upstream">
                  <Button
                    size="xs"
                    variant="light"
                    leftSection={<IconRefresh size={14} />}
                    loading={syncing}
                    onClick={onSync}
                  >
                    Sync project
                  </Button>
                </Tooltip>
                <Tooltip label={`Last sync: ${fmtTime(lastSync)}`}>
                  <Text size="xs" c="dimmed" style={{ whiteSpace: 'nowrap' }}>
                    Last sync: {lastSync ? fmtAgo(lastSync) : 'never'}
                  </Text>
                </Tooltip>
              </Group>
            )}
            <Divider mt="xs" />
          </Stack>
        )}
      </div>

      <div
        className={classes.navbarMain}
        style={{ marginTop: 'var(--mantine-spacing-md)' }}
      >
        {sections.map((item) => (
          <UnstyledButton
            key={item.label}
            className={classes.link}
            data-active={
              item.label.toLowerCase() === activeSection || undefined
            }
            aria-label={item.label}
            title={collapsed ? item.label : undefined}
            onClick={(event) => {
              event.preventDefault()
              onSection(item.label)
            }}
          >
            <item.icon className={classes.linkIcon} stroke={1.5} />
            {!collapsed && <span>{item.label}</span>}
          </UnstyledButton>
        ))}
      </div>

      <div className={classes.footer}>
        <a
          href="https://kakwa.github.io/strangsible/docs"
          target="_blank"
          rel="noopener noreferrer"
          className={classes.link}
          aria-label="Documentation"
          title={collapsed ? 'Documentation' : undefined}
        >
          <IconBook2 className={classes.linkIcon} stroke={1.5} />
          {!collapsed && <span>Documentation</span>}
        </a>
        <Divider my="xs" />
        <a
          href="#"
          className={classes.link}
          onClick={(event) => {
            event.preventDefault()
            onLogout()
          }}
        >
          <IconLogout className={classes.linkIcon} stroke={1.5} />
          {!collapsed && <span>Logout</span>}
        </a>
      </div>
    </nav>
  )
}
