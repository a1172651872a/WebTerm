import { useCallback, useEffect, useMemo } from 'react'

// For user-selected reads (file preview, service detail, configuration). A new
// selection supersedes the old one; leaving the view cancels only reads.
export default function useReadTask(key = '') {
  const scope = useMemo(() => ({ active: false, request: null }), [key])
  const cancel = useCallback(() => { scope.request?.abort(); scope.request = null }, [scope])
  useEffect(() => {
    scope.active = true
    return () => { scope.active = false; cancel() }
  }, [scope, cancel])
  const run = useCallback(async (load, apply, fail) => {
    if (!scope.active) return
    cancel()
    const request = new AbortController()
    scope.request = request
    try {
      const data = await load(request.signal)
      if (scope.active && scope.request === request && !request.signal.aborted) { apply?.(data); return data }
    } catch (error) {
      if (scope.active && scope.request === request && !request.signal.aborted) fail?.(error)
    } finally { if (scope.request === request) scope.request = null }
  }, [scope, cancel])
  return { run, cancel }
}
