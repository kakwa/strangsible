import { useCallback, useEffect, useRef, useState } from 'react'
import {
  apiJSON,
  asObject,
  normalizeHosts,
  normalizePlaybooks,
  projectPath,
} from './api'

const PAGE_SIZE = 50

async function fetchPage(url, resource) {
  const page = await apiJSON(url)
  return {
    items:
      resource === 'hosts' ? normalizeHosts(page) : normalizePlaybooks(page),
    links: asObject(page?._links),
  }
}

// usePagedList walks a project list endpoint with the cursors advertised by
// the API. `match` is sent to the server so filtering happens before paging;
// local state keeps every page loaded so far until the scope or filter changes.
export function usePagedList(
  resource,
  project,
  match,
  externalReloadKey = 0,
  group = '',
) {
  const [items, setItems] = useState([])
  const [links, setLinks] = useState(null)
  const [loading, setLoading] = useState(false)
  const [loadingMore, setLoadingMore] = useState(false)
  const [error, setError] = useState(null)
  const inFlight = useRef(false)

  useEffect(() => {
    setItems([])
    setLinks(null)
    setError(null)
    if (!project) {
      setLoading(false)
      return undefined
    }
    let active = true
    setLoading(true)
    const qs = new URLSearchParams({ limit: String(PAGE_SIZE) })
    const needle = match.trim()
    if (needle) qs.set('match', needle)
    const groupFilter = group.trim()
    if (resource === 'hosts' && groupFilter) qs.set('group', groupFilter)
    ;(async () => {
      try {
        const page = await fetchPage(
          `${projectPath(project, resource)}?${qs}`,
          resource,
        )
        if (!active) return
        setItems(page.items)
        setLinks(page.links)
        setError(null)
      } catch (err) {
        if (active) setError(err.message)
      } finally {
        if (active) setLoading(false)
      }
    })()
    return () => {
      active = false
    }
  }, [resource, project, match, group, externalReloadKey])

  const loadMore = useCallback(async () => {
    // The ref guards against repeated scroll events racing the state update;
    // links.next is the API's opaque cursor URL.
    if (!links?.next || inFlight.current) return
    inFlight.current = true
    setLoadingMore(true)
    try {
      const page = await fetchPage(links.next, resource)
      setItems((current) => {
        const seen = new Set(current.map((item) => item.name))
        const merged = [...current]
        for (const item of page.items) {
          if (seen.has(item.name)) continue
          seen.add(item.name)
          merged.push(item)
        }
        return merged
      })
      setLinks(page.links)
      setError(null)
    } catch (err) {
      setError(err.message)
    } finally {
      inFlight.current = false
      setLoadingMore(false)
    }
  }, [links?.next, resource])

  return {
    items,
    loading,
    loadingMore,
    error,
    loadMore,
    hasMore: Boolean(links?.has_more && links?.next),
  }
}
