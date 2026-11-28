import { useEffect, useMemo, useRef, useState } from 'react'
import { indexedRows, queryList } from './listQuery.js'

export function useListQuery(items, options, threshold = 2000) {
  const workerRef = useRef(null)
  const sequence = useRef(0)
  const latest = useRef(null)
  const [result, setResult] = useState(null)
  const [workerFailed, setWorkerFailed] = useState(false)
  const enabled = options.enabled !== false
  const background = (enabled || options.keepWorker === true) && items.length > threshold && typeof Worker !== 'undefined' && !workerFailed
  const optionsKey = JSON.stringify(Object.fromEntries(Object.entries(options).filter(([key]) => key !== 'enabled' && key !== 'keepWorker')))
  const resourceKey = options.resourceKey || ''
  latest.current = { optionsKey, resourceKey }
  const synchronous = useMemo(() => !enabled || background ? null : queryList(items, options), [items, optionsKey, enabled, background])

  useEffect(() => {
    if (!background) return undefined
    let worker
    try {
      worker = new Worker(new URL('./listQuery.worker.js', import.meta.url), { type: 'module' })
    } catch {
      setWorkerFailed(true)
      return undefined
    }
    const state = { worker, active: true, inFlight: null, next: null, completed: null, items: null }
    const sameJob = (left, right) => left?.items === right.items && left.optionsKey === right.optionsKey && left.resourceKey === right.resourceKey
    const send = () => {
      if (!state.active || state.inFlight || !state.next) return
      const job = state.next
      state.next = null
      state.inFlight = job
      const message = { id: job.id, options: job.options }
      if (state.items !== job.items) { message.items = job.items; state.items = job.items }
      try { worker.postMessage(message) } catch { setWorkerFailed(true) }
    }
    state.enqueue = job => {
      if (sameJob(state.inFlight, job) || sameJob(state.next, job) || sameJob(state.completed, job)) return
      state.next = job
      send()
    }
    workerRef.current = state
    worker.onerror = () => { if (state.active) setWorkerFailed(true) }
    worker.onmessage = ({ data }) => {
      if (!state.active || data.id !== state.inFlight?.id) return
      const job = state.inFlight
      state.inFlight = null
      if (data.error) { setWorkerFailed(true); return }
      state.completed = job
      // New samples may arrive faster than the worker finishes. Publish the
      // completed sample for the same query, then process only the latest
      // queued sample. Dropping every intermediate result starves the UI.
      if (job.optionsKey === latest.current.optionsKey && job.resourceKey === latest.current.resourceKey) {
        setResult({ ...data.result, source: job.items, optionsKey: job.optionsKey, resourceKey: job.resourceKey })
      }
      send()
    }
    return () => { state.active = false; state.next = null; worker.terminate(); if (workerRef.current === state) workerRef.current = null }
  }, [background])

  useEffect(() => {
    const state = workerRef.current
    if (!background || !state) return undefined
    if (!enabled) { state.next = null; return undefined }
    state.enqueue({ id: ++sequence.current, items, options, optionsKey, resourceKey })
  }, [items, optionsKey, background, enabled])

  const current = (enabled || options.keepWorker === true) ? synchronous || (result?.resourceKey === resourceKey ? result : null) : null
  const source = current?.source || items
  const rows = useMemo(() => indexedRows(source, current?.rows), [source, current?.rows])
  return { ...current, items: rows, count: current?.count || 0, users: current?.users || [], pending: background && enabled && (!current || result?.optionsKey !== optionsKey || result?.source !== items) }
}
