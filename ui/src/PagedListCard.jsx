import { useEffect, useState } from 'react'
import { IconSearch } from '@tabler/icons-react'
import { Alert, Card, Group, Input, Loader, Title } from '@mantine/core'
import { InfiniteScrollSentinel } from './InfiniteScrollSentinel'
import { RefreshButton } from './RefreshButton'

// PagedListCard provides the shared card shell for server-paged list views:
// title + refresh button, optional filter controls, debounced-URL search input,
// error/status alerts, table body, loading-more spinner, and scroll sentinel.
export function PagedListCard({
  title,
  refreshLabel,
  onRefresh,
  searchLabel,
  match,
  onMatchChange,
  controls = null,
  listError,
  errorTitle,
  alerts = null,
  loading,
  loadingMore,
  loadingMoreLabel,
  hasMore,
  loadMore,
  watch,
  children,
  footer = null,
}) {
  const [search, setSearch] = useState(match)

  useEffect(() => {
    setSearch(match)
  }, [match])

  return (
    <Card withBorder style={{ overflow: 'visible' }}>
      <Group justify="space-between" mb="sm" wrap="wrap">
        <Group gap="xs" align="center">
          <Title order={4}>{title}</Title>
          {onRefresh && (
            <RefreshButton label={refreshLabel} onClick={onRefresh} />
          )}
        </Group>
        <Group gap="sm" align="center" wrap="wrap">
          {controls}
          <Input
            aria-label={searchLabel}
            placeholder={searchLabel}
            leftSection={<IconSearch size={14} />}
            value={search}
            onChange={(event) => {
              const value = event.currentTarget.value
              setSearch(value)
              onMatchChange(value)
            }}
            style={{ width: 250, maxWidth: '100%' }}
          />
        </Group>
      </Group>
      {listError && (
        <Alert color="red" mb="sm" title={errorTitle}>
          {listError}
        </Alert>
      )}
      {alerts}
      {children}
      {loadingMore && (
        <Group justify="center" py="sm">
          <Loader size="sm" aria-label={loadingMoreLabel} />
        </Group>
      )}
      <InfiniteScrollSentinel
        enabled={!loading}
        hasMore={hasMore}
        loading={loading || loadingMore}
        watch={watch}
        onLoadMore={loadMore}
      />
      {footer}
    </Card>
  )
}
