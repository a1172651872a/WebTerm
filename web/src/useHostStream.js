import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from './api'

export default function useHostStream(path, eventName, errorEvent, interval, enabled, revision = '') {
  const [sample, setSample] = useState({ path: '', value: null, error: '', status: 'loading' })
  const reloadRef = useRef(null)
  const reload = useCallback(() => reloadRef.current?.() || Promise.resolve(), [])

  useEffect(() => {
    // 仅在切换到不同的资源（路径变化）时清空，禁用/重新启用同一路径时
    // 保留上一帧数据，避免界面在重连窗口里闪成空白。
    setSample(current => (current.path === path ? current : { path, value: null, error: '', status: 'loading' }))
    if (!enabled) return
    const controller = new AbortController()
    let disposed = false
    let inFlight = null
    let lastStreamAt = 0
    let consecutiveFailures = 0
    let stream = null

    const apply = (value, status) => {
      if (disposed) return
      // A successful 2xx response can still contain an empty object (for
      // example when a proxy/server handler returns no payload). Treat that
      // as invalid so it cannot replace a valid sample and make every card
      // render zero/`--` values. Arrays are invalid for both metrics and
      // process payloads as well.
      if (!value || typeof value !== 'object' || Array.isArray(value) || Object.keys(value).length === 0) {
        throw new Error('服务器数据格式无效')
      }
      if (eventName === 'network') {
        if (!Array.isArray(value.items) || !Number.isFinite(Number(value.captured_at)) || Number(value.captured_at) <= 0) {
          throw new Error('网络数据格式无效')
        }
        consecutiveFailures = 0
        setSample(current => {
          if (current.path === path && Number(current.value?.captured_at || 0) > Number(value.captured_at)) return current
          return { path, value, error: value.stale ? value.collection_error || '网络采集暂时中断，正在恢复' : '', status: value.stale ? 'degraded' : status }
        })
        return
      }
      // 带 items 的列表型负载（进程）如果 items 为空，同样不能覆盖
      // 上一帧：远端偶发一次空采样会让整张表瞬间清空成“暂无匹配的进程”。
      // 保留旧列表直到下一帧真正有数据，界面就不会闪空。
      if (Array.isArray(value.items) && value.items.length === 0) {
        consecutiveFailures = 0
        setSample(current => (current.path === path && current.value ? { ...current, status } : { path, value, error: '', status }))
        return
      }
      consecutiveFailures = 0
      setSample({ path, value, error: value.stale ? value.collection_error || '指标采集暂时中断，正在恢复；显示最近有效采样' : '', status: value.stale ? 'degraded' : status })
    }
    const fail = error => {
      consecutiveFailures += 1
      // Keep the last complete frame visible while the transport retries.
      // Remote SSH collection can occasionally miss one frame even though
      // the connection and the previous metrics are still healthy.
      if (consecutiveFailures < (eventName === 'network' ? 1 : 6)) return
      if (!disposed) setSample(current => ({ ...current, error: error.message || '读取服务器数据失败', status: current.value ? 'degraded' : 'error' }))
    }
    const refresh = () => {
      if (disposed) return Promise.resolve()
      if (inFlight) return inFlight
      const started = Date.now()
      inFlight = api(path, { signal: controller.signal }).then(value => {
        // A newer stream event wins over an earlier HTTP request.
        if (lastStreamAt <= started) apply(value, 'polling')
      }).catch(error => {
        if (error.name !== 'AbortError' && lastStreamAt <= started) fail(error)
      }).finally(() => { inFlight = null })
      return inFlight
    }
    reloadRef.current = refresh
    refresh()

    if (typeof EventSource !== 'undefined') {
      stream = new EventSource(`/api/v1${path}/stream?interval_ms=${interval}`)
      stream.addEventListener(eventName, event => {
        try {
          const value = JSON.parse(event.data)
          apply(value, 'live')
          lastStreamAt = Date.now()
        } catch (error) { fail(error) }
      })
      stream.addEventListener(errorEvent, event => {
        try { fail(new Error(JSON.parse(event.data).message)) } catch { fail(new Error('读取服务器数据失败')) }
      })
      // 断线时不要立刻补一次 HTTP：浏览器会自动重连 SSE，此时并发轮询
      // 只会加重视窗内的连接竞争。仅在长时间无事件时才回退到轮询。
      stream.onerror = () => {
        lastStreamAt = 0
        if (eventName === 'network' && !disposed) {
          setSample(current => ({ ...current, status: 'reconnecting' }))
        }
      }

      // SSE 首次建连可能较慢；在收到第一帧之前，用一次轻量轮询兜底，
      // 保证界面不会长时间空白。收到任一帧后即停止。
      const bootstrap = setInterval(() => {
        if (disposed || lastStreamAt > 0) { clearInterval(bootstrap); return }
        refresh()
      }, 1200)

      const timer = setInterval(() => {
        if (Date.now() - lastStreamAt >= interval * 2) refresh()
      }, interval)
      return () => {
        disposed = true
        reloadRef.current = null
        controller.abort()
        stream?.close()
        clearInterval(timer)
        clearInterval(bootstrap)
      }
    }

    const timer = setInterval(() => {
      if (Date.now() - lastStreamAt >= interval * 2) refresh()
    }, interval)
    return () => {
      disposed = true
      reloadRef.current = null
      controller.abort()
      clearInterval(timer)
    }
  }, [path, eventName, errorEvent, interval, enabled, revision])

  return { ...(sample.path === path ? sample : { value: null, error: '', status: 'loading' }), reload }
}
