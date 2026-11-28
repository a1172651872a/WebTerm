import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import { api } from './api'
import useResource from './useResource'

const AppContext = createContext(null)
export const useApp = () => useContext(AppContext)

const readJSON = (key, fallback) => {
  try { const raw = localStorage.getItem(key); return raw ? JSON.parse(raw) : fallback } catch { return fallback }
}

let toastSeq = 0
let alertSeq = 0

export function AppProvider({ children }) {
  const [user, setUser] = useState(undefined)
  const [theme, setThemeState] = useState(() => localStorage.getItem('webterm.theme') || 'dark')
  const [page, setPage] = useState('workbench')
  const [hosts, setHosts] = useState([])
  const [hostID, setHostID] = useState('')
  const [hostSearch, setHostSearch] = useState('')
  const [collapsedGroups, setCollapsedGroups] = useState(() => readJSON('webterm.collapsedGroups', []))
  const [hostStatus, setHostStatus] = useState({}) // hostID -> 'online' | 'error' | 'warming'
  const [terminals, setTerminals] = useState([]) // {id, hostID, name, ticket, status}
  const [activeTerminal, setActiveTerminal] = useState('')
  const [terminalSelection, setTerminalSelection] = useState('')
  const [toasts, setToasts] = useState([])
  const [confirm, setConfirm] = useState(null)
  const [alerts, setAlerts] = useState([])
  const [alertReadAt, setAlertReadAt] = useState(() => Number(localStorage.getItem('webterm.alertReadAt') || 0))
  const [thresholds, setThresholds] = useState(() => ({ cpu: 85, memory: 90, disk: 90, ...readJSON('webterm.thresholds', {}) }))
  const [paletteOpen, setPaletteOpen] = useState(false)
  // AI 任务状态：由 AIDrawer 上报，供顶栏 / 终端悬浮卡显示标志
  // null | { phase: 'running' | 'done' | 'error', text: string }
  const [aiActivity, setAIActivity] = useState(null)
  const timers = useRef({})
  const terminalsRestored = useRef(false)
  const toastTimers = useRef(new Set())
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false; toastTimers.current.forEach(clearTimeout); toastTimers.current.clear() }
  }, [])

  useEffect(() => { document.documentElement.dataset.theme = theme; localStorage.setItem('webterm.theme', theme) }, [theme])
  const setTheme = useCallback(value => setThemeState(value), [])
  const toggleTheme = useCallback(() => setThemeState(t => (t === 'dark' ? 'light' : 'dark')), [])

  const toast = useCallback((text, error = false) => {
    if (!mounted.current) return
    const id = ++toastSeq
    setToasts(list => [...list.slice(-4), { id, text, error }])
    const timer = setTimeout(() => { toastTimers.current.delete(timer); setToasts(list => list.filter(item => item.id !== id)) }, 4600)
    toastTimers.current.add(timer)
  }, [])

  const askConfirm = useCallback(config => setConfirm(config), [])
  const closeConfirm = useCallback(() => setConfirm(null), [])

  const pushAlert = useCallback((kind, title, detail) => {
    const now = Date.now()
    const key = `alert.${kind}`
    if (timers.current[key] && now - timers.current[key] < 60000) {
      setAlerts(list => list.map(item => (item.kind === kind && !item.recovered ? { ...item, at: now, detail } : item)))
      return
    }
    timers.current[key] = now
    setAlerts(list => [{ id: ++alertSeq, kind, title, detail, at: now, recovered: false }, ...list].slice(0, 60))
  }, [])

  const resolveAlert = useCallback(kind => {
    setAlerts(list => list.map(item => (item.kind === kind && !item.recovered ? { ...item, recovered: true } : item)))
    delete timers.current[`alert.${kind}`]
  }, [])

  const clearAlerts = useCallback(() => {
    setAlerts([])
    timers.current = {}
  }, [])

  const markAlertsRead = useCallback(() => {
    const now = Date.now()
    setAlertReadAt(now)
    localStorage.setItem('webterm.alertReadAt', String(now))
  }, [])

  const saveThresholds = useCallback(next => {
    setThresholds(next)
    localStorage.setItem('webterm.thresholds', JSON.stringify(next))
  }, [])

  // 分组折叠状态在侧边栏与主机管理之间共享，并跨会话保留。
  const toggleGroupCollapsed = useCallback(name => {
    setCollapsedGroups(list => {
      const next = list.includes(name) ? list.filter(item => item !== name) : [...list, name]
      try { localStorage.setItem('webterm.collapsedGroups', JSON.stringify(next)) } catch { /* 隐私模式下忽略 */ }
      return next
    })
  }, [])

  const unreadAlerts = useMemo(() => alerts.filter(a => !a.recovered && a.at > alertReadAt).length, [alerts, alertReadAt])

  const { reload: refreshHosts } = useResource(`hosts:${user?.id || ''}`, signal => api('/hosts', { signal }), {
    enabled: !!user, onError: err => toast(err.message, true), onData: response => {
      setHosts(response.items)
      setHostID(id => (id && response.items.some(h => h.id === id) ? id : response.items[0]?.id || ''))
    },
  })

  const markHostStatus = useCallback((id, status) => {
    setHostStatus(map => (map[id] === status ? map : { ...map, [id]: status }))
  }, [])

  const addTerminal = useCallback(session => {
    setTerminals(list => list.some(t => t.id === session.id) ? list : [...list, { ...session, status: 'connecting' }])
  }, [])

  const updateTerminal = useCallback((id, patch) => {
    setTerminals(list => list.map(t => (t.id === id ? { ...t, ...patch } : t)))
  }, [])

  const reorderTerminal = useCallback((id, beforeID) => {
    setTerminals(list => { const source = list.find(t => t.id === id); if (!source || id === beforeID) return list; const next = list.filter(t => t.id !== id), index = next.findIndex(t => t.id === beforeID); next.splice(index < 0 ? next.length : index, 0, source); return next })
  }, [])

  const removeTerminal = useCallback(id => {
    setTerminals(list => list.filter(t => t.id !== id))
    setActiveTerminal(current => (current === id ? '' : current))
  }, [])

  const resetSession = useCallback(() => {
    terminalsRestored.current = false
    setTerminals([])
    setActiveTerminal('')
    setTerminalSelection('')
    setAlerts([])
    setHostStatus({})
    setHosts([])
    setHostID('')
    setAIActivity(null)
  }, [])

  useEffect(() => {
    const abort = new AbortController()
    api('/auth/me', { signal: abort.signal }).then(res => { if (!abort.signal.aborted) setUser(res.user) }).catch(() => { if (!abort.signal.aborted) setUser(null) })
    return () => abort.abort()
  }, [])

  useEffect(() => {
    if (!user) return
    const events = new EventSource('/api/v1/events')
    let refreshTimer
    const changed = event => {
      let data
      try { data = JSON.parse(event.data) } catch { return }
      if (data.type === 'hosts.changed' || data.type === 'access.changed') {
        clearTimeout(refreshTimer)
        refreshTimer = setTimeout(() => refreshHosts().catch(() => {}), 200)
      }
      window.dispatchEvent(new CustomEvent('webterm-cluster-change', { detail: data }))
    }
    events.addEventListener('change', changed)
    events.addEventListener('reset', () => { refreshHosts().catch(() => {}); window.dispatchEvent(new CustomEvent('webterm-cluster-change', { detail: { type: 'reset' } })) })
    return () => { events.close(); clearTimeout(refreshTimer) }
  }, [user?.id, refreshHosts])

  useEffect(() => {
    if (!user) return
    let disposed = false
    let retryTimer, deadline, request
    const restore = async () => {
      try {
        request = new AbortController()
        deadline = setTimeout(() => request.abort(), 10000)
        const response = await api('/terminals', { signal: request.signal })
        if (disposed) return
        const counts = {}
        const metadata = readJSON(`webterm.terminalTabs.${user.id}`, [])
        const restored = response.items.map(t => { const saved = metadata.find(m => m.id === t.id); return { ...t, name: saved?.name || `${t.name} #${counts[t.hostID] = (counts[t.hostID] || 0) + 1}`, color: /^#[0-9a-f]{6}$/i.test(saved?.color || '') ? saved.color : '', status: 'reconnecting' } }).sort((a, b) => { const position = id => { const index = metadata.findIndex(m => m.id === id); return index < 0 ? 1000 : index }; return position(a.id) - position(b.id) })
        setTerminals(list => [...list, ...restored.filter(t => !list.some(item => item.id === t.id))])
        const savedID = readJSON(`webterm.activeTerminal.${user.id}`, '')
        const selected = restored.find(t => t.id === savedID) || restored[0]
        setActiveTerminal(id => id || selected?.id || '')
        if (selected) setHostID(selected.hostID)
        terminalsRestored.current = true
      } catch (err) {
        if (!disposed && err.status !== 401) retryTimer = setTimeout(restore, 3000)
      } finally { clearTimeout(deadline) }
    }
    restore()
    return () => { disposed = true; request?.abort(); clearTimeout(retryTimer); clearTimeout(deadline) }
  }, [user?.id])

  useEffect(() => {
    if (!user || !terminalsRestored.current || !activeTerminal) return
    try { localStorage.setItem(`webterm.activeTerminal.${user.id}`, JSON.stringify(activeTerminal)) } catch { /* storage unavailable */ }
  }, [user?.id, activeTerminal])

  useEffect(() => { if (user && terminalsRestored.current) { try { localStorage.setItem(`webterm.terminalTabs.${user.id}`, JSON.stringify(terminals.map(({ id, name, color }) => ({ id, name, color })))) } catch {} } }, [user?.id, terminals])

  // Ctrl+K 命令面板
  useEffect(() => {
    const onKey = event => {
      if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        setPaletteOpen(open => !open)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  const value = {
    user, setUser, theme, setTheme, toggleTheme,
    page, setPage, hosts, hostID, setHostID, hostSearch, setHostSearch,
    hostStatus, markHostStatus, refreshHosts,
    collapsedGroups, toggleGroupCollapsed,
    terminals, addTerminal, updateTerminal, removeTerminal, reorderTerminal,
    activeTerminal, setActiveTerminal, terminalSelection, setTerminalSelection,
    toasts, toast, confirm, askConfirm, closeConfirm,
    alerts, pushAlert, resolveAlert, clearAlerts, unreadAlerts, markAlertsRead,
    thresholds, saveThresholds, paletteOpen, setPaletteOpen, resetSession,
    aiActivity, setAIActivity,
  }
  return <AppContext.Provider value={value}>{children}</AppContext.Provider>
}
