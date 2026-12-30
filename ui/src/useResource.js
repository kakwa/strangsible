import { useCallback, useEffect, useState } from 'react'

// useResource runs an async loader whenever `deps` change or `reload()` is
// called, returning `{ data, loading, error, reload }`. Pass `null` as `loader`
// to skip fetching and reset to the idle state. Uses an AbortController so
// superseded or unmounted requests are cancelled and cannot write stale state.
export function useResource(loader, deps = []) {
  const [data, setData] = useState(null)
  const [loading, setLoading] = useState(Boolean(loader))
  const [error, setError] = useState(null)
  const [version, setVersion] = useState(0)

  const reload = useCallback(() => setVersion((n) => n + 1), [])

  useEffect(() => {
    setData(null)
    setError(null)
    if (!loader) {
      setLoading(false)
      return undefined
    }
    const controller = new AbortController()
    setLoading(true)
    Promise.resolve()
      .then(() => loader(controller.signal))
      .then((result) => {
        if (controller.signal.aborted) return
        setData(result)
        setError(null)
      })
      .catch((err) => {
        if (controller.signal.aborted || err?.name === 'AbortError') return
        setError(err?.message || String(err))
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false)
      })
    return () => controller.abort()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, version])

  return { data, loading, error, reload }
}
