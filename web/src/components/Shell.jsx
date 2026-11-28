import { useMemo, useState, useEffect, useRef, useCallback } from 'react'
import {
  Bell, Bot, Check, ChevronRight, CircleAlert, Folder, LayoutDashboard, LoaderCircle, LogOut, Menu, Moon,
  Plus, Search, Server, Settings2, ShieldCheck, SquareTerminal, Sun, Trash2, X,
} from 'lucide-react'
import { useApp } from '../store.jsx'
import { timeAgo } from '../api'
import { preloadTerminal } from '../terminalModule.js'

const pageTitles = { workbench: '工作台', hosts: '主机管理', audit: '操作审计', settings: '设置', operations: '运维中心' }

function BellPanel({ onClose }) {
  const { alerts, markAlertsRead, clearAlerts } = useApp()
  const ref = useRef(null)
  useEffect(() => {
    markAlertsRead()
    const onDown = event => { if (ref.current && !ref.current.contains(event.target)) onClose() }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [onClose, markAlertsRead])
  return (
    <div className="bell-panel" ref={ref}>
      <div className="bell-panel-head">
        <span>状态告警</span>
        <button className="btn ghost sm" onClick={clearAlerts}><Trash2 size={13} /> 清空</button>
      </div>
      <div className="bell-panel-body">
        {alerts.length === 0 && <div className="bell-empty">暂无告警，系统运行正常</div>}
        {alerts.map(item => (
          <div key={item.id} className={`alert-item ${item.recovered ? 'recovered' : ''}`}>
            <Bell size={14} />
            <div><strong>{item.title}</strong><div>{item.detail}</div><small>{item.recovered ? '已恢复 · ' : ''}{timeAgo(item.at)}</small></div>
          </div>
        ))}
      </div>
    </div>
  )
}

export default function Shell({ children, onAddHost, onOpenAI, onLogout }) {
  const {
    user, page, setPage, hosts, hostID, setHostID, hostSearch, setHostSearch,
    hostStatus, terminals, theme, toggleTheme, unreadAlerts, setPaletteOpen,
    collapsedGroups, toggleGroupCollapsed, aiActivity,
  } = useApp()
  const [mobileMenu, setMobileMenu] = useState(false)
  const [bellOpen, setBellOpen] = useState(false)

  // 搜索时自动展开全部命中的分组，否则匹配到的主机会被折叠状态藏起来。
  const searching = hostSearch.trim() !== ''
  const isCollapsed = useCallback(
    name => !searching && collapsedGroups.includes(name),
    [searching, collapsedGroups],
  )

  const filteredHosts = useMemo(() => hosts.filter(h => `${h.name} ${h.address} ${h.group}`.toLowerCase().includes(hostSearch.toLowerCase())), [hosts, hostSearch])
  const hostGroups = useMemo(() => {
    const groups = new Map()
    filteredHosts.forEach(host => {
      const name = host.group?.trim() || '未分组'
      if (!groups.has(name)) groups.set(name, [])
      groups.get(name).push(host)
    })
    return [...groups.entries()]
      .sort(([a], [b]) => (a === '未分组' ? 1 : b === '未分组' ? -1 : a.localeCompare(b, 'zh-CN')))
      .map(([name, items]) => ({ name, items }))
  }, [filteredHosts])

  const go = target => { setPage(target); setMobileMenu(false) }
  const openHost = id => { setHostID(id); setPage('workbench'); setMobileMenu(false) }

  return (
    <div className="app-shell">
      {mobileMenu && <div className="mobile-shade" onClick={() => setMobileMenu(false)} />}
      <aside className={`sidebar ${mobileMenu ? 'open' : ''}`}>
        <div className="sidebar-brand">
          <span className="brand-mark"><SquareTerminal size={19} strokeWidth={2.4} /></span>
          <span>WebTerm</span>
          <button className="icon-btn" title="关闭导航" onClick={() => setMobileMenu(false)}><X size={18} /></button>
        </div>
        <nav className="main-nav">
          <button className={page === 'workbench' ? 'active' : ''} onClick={() => go('workbench')}><LayoutDashboard size={17} /> 工作台</button>
          <button className={page === 'hosts' ? 'active' : ''} onClick={() => go('hosts')}><Server size={17} /> 主机管理 <span className="nav-count">{hosts.length}</span></button>
          <button className={page === 'operations' ? 'active' : ''} onClick={() => go('operations')}><SquareTerminal size={17} /> 运维中心</button>
          {(user.role === 'admin' || user.permissions?.includes('audit.view')) && <button className={page === 'audit' ? 'active' : ''} onClick={() => go('audit')}><ShieldCheck size={17} /> 操作审计</button>}
          <button className={page === 'settings' ? 'active' : ''} onClick={() => go('settings')}><Settings2 size={17} /> 设置</button>
        </nav>
        <div className="sidebar-label"><span>主机列表</span><button className="icon-btn" style={{ width: 22, height: 22 }} title="添加主机" onClick={onAddHost}><Plus size={15} /></button></div>
        <div className="sidebar-search"><Search size={14} /><input value={hostSearch} onChange={e => setHostSearch(e.target.value)} placeholder="搜索主机" aria-label="搜索主机" /></div>
        <div className="sidebar-hosts">
          {hostGroups.map(group => {
            const closed = isCollapsed(group.name)
            return (
              <div key={group.name} className={`host-group ${closed ? 'collapsed' : ''}`}>
                <button type="button" className="host-group-title" onClick={() => toggleGroupCollapsed(group.name)}
                  aria-expanded={!closed} title={closed ? `展开「${group.name}」` : `折叠「${group.name}」`}>
                  <ChevronRight className="group-caret" size={12} />
                  <span className="group-name"><Folder size={11} />{group.name}</span>
                  <small>{group.items.length}</small>
                </button>
                {!closed && group.items.map(h => {
                  const status = hostStatus[h.id]
                  const live = terminals.some(t => t.hostID === h.id)
                  return (
                    <button key={h.id} className={`sidebar-host ${hostID === h.id && page === 'workbench' ? 'selected' : ''}`} onMouseEnter={preloadTerminal} onFocus={preloadTerminal} onClick={() => openHost(h.id)}>
                      <span className={`host-avatar ${h.fingerprint ? 'trusted' : ''}`}><Server size={15} /></span>
                      <span className="host-copy"><strong>{h.name}</strong><small>{h.address}</small></span>
                      <span className={`dot ${status === 'online' ? 'ok' : status === 'error' ? 'danger' : live ? 'ok pulse' : ''}`} title={status === 'online' ? '连接正常' : status === 'error' ? '连接异常' : h.fingerprint ? '指纹已信任' : '待信任指纹'} />
                    </button>
                  )
                })}
              </div>
            )
          })}
          {filteredHosts.length === 0 && <div className="sidebar-empty">暂无主机</div>}
        </div>
        <div className="sidebar-bottom">
          <div className="user-avatar">{user.username.slice(0, 1).toUpperCase()}</div>
          <div className="sidebar-user"><strong>{user.username}</strong><small>{user.role === 'admin' ? '管理员' : '普通用户'}</small></div>
          <button className="icon-btn" title="退出登录" onClick={onLogout}><LogOut size={17} /></button>
        </div>
      </aside>

      <div className="main-area">
        <header className="topbar">
          <button className="icon-btn mobile-menu" title="打开导航" onClick={() => setMobileMenu(true)}><Menu size={19} /></button>
          <div className="crumb">WebTerm <ChevronRight size={13} /> <strong>{pageTitles[page] || ''}</strong></div>
          <div className="topbar-actions">
            <button className="kbd-hint" onClick={() => setPaletteOpen(true)} title="命令面板"><Search size={13} /> 快速操作 <kbd>Ctrl K</kbd></button>
            <div className="bell-wrap">
              <button className={`icon-btn ${bellOpen ? 'active' : ''}`} title="状态告警" onClick={() => setBellOpen(open => !open)}>
                <Bell size={18} />
                {unreadAlerts > 0 && <span className="bell-badge">{unreadAlerts > 99 ? '99+' : unreadAlerts}</span>}
              </button>
              {bellOpen && <BellPanel onClose={() => setBellOpen(false)} />}
            </div>
            <button className="icon-btn" title={theme === 'dark' ? '切换为亮色主题' : '切换为暗色主题'} onClick={toggleTheme}>{theme === 'dark' ? <Sun size={18} /> : <Moon size={18} />}</button>
            <button className={`btn sm ai-trigger ${aiActivity?.phase || ''}`} onClick={onOpenAI}
              title={aiActivity?.text || '打开 AI 助手'} aria-busy={aiActivity?.phase === 'running' ? 'true' : undefined}>
              {aiActivity?.phase === 'running' ? <LoaderCircle className="spin" size={16} />
                : aiActivity?.phase === 'done' ? <Check size={16} />
                : aiActivity?.phase === 'error' ? <CircleAlert size={16} />
                : <Bot size={16} />}
              <span className="btn-text">{aiActivity?.text || 'AI 助手'}</span>
              {aiActivity?.phase === 'running' && <span className="ai-busy-ping" aria-hidden="true" />}
              {aiActivity?.phase === 'done' && <span className="ai-done-ping" aria-hidden="true" />}
            </button>
            <button className="btn primary sm" onClick={onAddHost}><Plus size={16} /> <span className="btn-text">添加主机</span></button>
          </div>
        </header>
        {children}
      </div>
    </div>
  )
}
