import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from './api'

// One reader per resource. Polling waits for completion; manual invalidation
// during a read queues one fresh read so a completed write is not missed.
export default function useResource(key, load, { enabled = true, interval = 0, immediate = true, timeout = 30000, onData, onError } = {}) {
  const callbacks = useRef({ load, onData, onError })
  callbacks.current = { load, onData, onError }
  const reader = useRef(null)
  const [sample, setSample] = useState({ key, data: null, error: '', loading: enabled && immediate })
  const reload = useCallback(() => reader.current?.key === key ? reader.current.refresh(true) : Promise.resolve(), [key])

  useEffect(() => {
    setSample({ key, data: null, error: '', loading: enabled && immediate })
    if (!enabled) return
    let disposed = false, inFlight = null, queued = null, controller = null, timer
    const schedule = () => {
      clearTimeout(timer)
      if (!disposed && interval > 0) timer = setTimeout(() => refresh(), interval)
    }
    const refresh = (force = false) => {
      if (disposed) return Promise.resolve()
      if (inFlight) {
        if (!force) return inFlight
        if (!queued) queued = inFlight.then(() => { queued = null; return refresh() })
        return queued
      }
      clearTimeout(timer)
      const request = new AbortController()
      controller = request
      let timedOut = false
      const deadline = timeout > 0 ? setTimeout(() => { timedOut = true; request.abort() }, timeout) : null
      setSample(current => ({ ...current, error: '', loading: true }))
      // Start in a microtask so even a synchronous loader failure is handled.
      inFlight = Promise.resolve().then(() => {
        if (disposed || request.signal.aborted) return
        return (callbacks.current.load || (signal => api(key, { signal })))(request.signal)
      }).then(data => {
        if (disposed || request.signal.aborted) return
        setSample({ key, data, error: '', loading: false })
        callbacks.current.onData?.(data)
        return data
      }).catch(error => {
        if (disposed || (request.signal.aborted && !timedOut)) return
        request.abort() // Stop sibling reads if a grouped request failed early.
        const failure = timedOut ? new Error('读取超时，正在等待重试') : error
        setSample(current => ({ ...current, error: failure.message, loading: false }))
        callbacks.current.onError?.(failure)
      }).finally(() => {
        clearTimeout(deadline)
        inFlight = null
        controller = null
        schedule()
      })
      return inFlight
    }
    const active = { key, refresh }
    reader.current = active
    if (immediate) refresh()
    else schedule()
    return () => {
      disposed = true
      clearTimeout(timer)
      controller?.abort()
      if (reader.current === active) reader.current = null
    }
  }, [key, enabled, interval, immediate, timeout])

  return { ...(sample.key === key ? sample : { data: null, error: '', loading: enabled && immediate }), reload }
}
