import { IconRefresh } from '@tabler/icons-react'
import { ActionIcon } from '@mantine/core'

export function RefreshButton({ label = 'Refresh', onClick, color = 'gray' }) {
  return (
    <ActionIcon
      variant="subtle"
      color={color}
      aria-label={label}
      title="Refresh"
      onClick={onClick}
    >
      <IconRefresh size={16} />
    </ActionIcon>
  )
}
