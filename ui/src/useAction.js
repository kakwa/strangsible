import { useCallback, useRef, useState } from 'react'

// useAction wraps async mutations with single-flight `busy` tracking (keyed
// by an optional tag such as 'create' or a row ID) and error capture.
export function useAction() {
  const [busy, setBusy] = useState(null)
  const [error, setError] = useState(null)
  const inFlight = useRef(false)

  const clearError = useCallback(() => setError(null), [])

  const run = useCallback(async (keyOrFn, maybeFn) => {
    const [key, fn] =
      typeof keyOrFn === 'function' ? [true, keyOrFn] : [keyOrFn, maybeFn]
    if (inFlight.current) return undefined
    inFlight.current = true
    setBusy(key)
    setError(null)
    try {
      return await fn()
    } catch (err) {
      setError(err?.message || String(err))
      return undefined
    } finally {
      inFlight.current = false
      setBusy(null)
    }
  }, [])

  return { busy, error, setError, clearError, run }
}
