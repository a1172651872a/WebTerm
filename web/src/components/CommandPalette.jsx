import { useEffect, useMemo, useRef, useState } from 'react'
import { Bot, LayoutDashboard, Moon, Plus, Search, Server, Settings2, ShieldCheck, SquareTerminal, Sun, X } from 'lucide-react'
import { useApp } from '../store.jsx'

export default function CommandPalette({ onAddHost, onOpenAI }) {
  const { hosts, setHostID, setPage, setPaletteOpen, theme, toggleTheme, user } = useApp()
  const [query, setQuery] = useState('')
  const [cursor, setCursor] = useState(0)
  const inputRef = useRef(null)
  const listRef = useRef(null)

  useEffect(() => { inputRef.current?.focus() }, [])

  const actions = useMemo(() => {
    const list = [
      { id: 'add-host', group: '操作', icon: Plus, label: '添加主机', run: () => onAddHost() },
      { id: 'ai', group: '操作', icon: Bot, label: '打开 AI 助手', run: () => onOpenAI() },
      { id: 'theme', group: '操作', icon: theme === 'dark' ? Sun : Moon, label: theme === 'dark' ? '切换为亮色主题' : '切换为暗色主题', run: () => { toggleTheme(); return false } },
      { id: 'page-workbench', group: '导航', icon: LayoutDashboard, label: '前往工作台', run: () => setPage('workbench') },
      { id: 'page-hosts', group: '导航', icon: Server, label: '前往主机管理', run: () => setPage('hosts') },
      ...(user?.role === 'admin' ? [{ id: 'page-audit', group: '导航', icon: ShieldCheck, label: '前往操作审计', run: () => setPage('audit') }] : []),
      { id: 'page-settings', group: '导航', icon: Settings2, label: '前往设置', run: () => setPage('settings') },
    ]
    return list
  }, [theme, user, onAddHost, onOpenAI, setPage, toggleTheme])

  const results = useMemo(() => {
    const q = query.trim().toLowerCase()
    const hostItems = hosts
      .filter(h => !q || `${h.name} ${h.address} ${h.group}`.toLowerCase().includes(q))
      .slice(0, q ? 8 : 5)
      .map(h => ({ id: `host-${h.id}`, group: '主机', icon: Server, label: h.name, hint: `${h.address}:${h.port}`, run: () => { setHostID(h.id); setPage('workbench') } }))
    const actionItems = actions.filter(a => !q || a.label.toLowerCase().includes(q))
    return [...hostItems, ...actionItems]
  }, [query, hosts, actions, setHostID, setPage])

  useEffect(() => { setCursor(0) }, [query])
  useEffect(() => {
    listRef.current?.querySelector('.palette-item.selected')?.scrollIntoView({ block: 'nearest' })
  }, [cursor])

  function close() { setPaletteOpen(false) }
  function runItem(item) {
    const result = item.run()
    if (result !== false) close()
  }

  function onKeyDown(event) {
    if (event.key === 'Escape') { event.preventDefault(); close() }
    else if (event.key === 'ArrowDown') { event.preventDefault(); setCursor(c => Math.min(c + 1, results.length - 1)) }
    else if (event.key === 'ArrowUp') { event.preventDefault(); setCursor(c => Math.max(c - 1, 0)) }
    else if (event.key === 'Enter') { event.preventDefault(); if (results[cursor]) runItem(results[cursor]) }
  }

  let lastGroup = ''
  return (
    <div className="palette-backdrop" onMouseDown={event => { if (event.target === event.currentTarget) close() }}>
      <div className="palette" role="dialog" aria-modal="true" aria-label="命令面板">
        <div className="palette-input">
          <Search size={17} />
          <input ref={inputRef} value={query} onChange={e => setQuery(e.target.value)} onKeyDown={onKeyDown} placeholder="搜索主机或输入操作…" aria-label="搜索主机或操作" />
          <button className="icon-btn" title="关闭 (Esc)" onClick={close}><X size={16} /></button>
        </div>
        <div className="palette-list" ref={listRef}>
          {results.length === 0 && <div className="palette-empty">没有匹配的主机或操作</div>}
          {results.map((item, index) => {
            const showGroup = item.group !== lastGroup
            lastGroup = item.group
            const Icon = item.icon
            return (
              <div key={item.id}>
                {showGroup && <div className="palette-group">{item.group}</div>}
                <button className={`palette-item ${index === cursor ? 'selected' : ''}`} onMouseEnter={() => setCursor(index)} onClick={() => runItem(item)}>
                  <span className="pi-icon"><Icon size={14} /></span>
                  {item.label}
                  {item.hint && <small className="mono">{item.hint}</small>}
                  {item.id.startsWith('host-') && <small><SquareTerminal size={11} style={{ verticalAlign: -1 }} /> 打开工作台</small>}
                </button>
              </div>
            )
          })}
        </div>
      </div>
    </div>
  )
}
