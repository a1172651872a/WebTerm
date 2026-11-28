import { lazy, Suspense, useCallback, useState } from 'react'
import { LoaderCircle, SquareTerminal } from 'lucide-react'
import { useApp } from './store.jsx'
import { api } from './api'
import Login from './components/Login.jsx'
import Shell from './components/Shell.jsx'
import Workbench from './components/Workbench.jsx'
import HostsPage from './components/HostsPage.jsx'
import AuditPage from './components/AuditPage.jsx'
import SessionDock from './components/SessionDock.jsx'
import CommandPalette from './components/CommandPalette.jsx'
import { ConfirmModal, HostEditor, ToastStack } from './components/Modals.jsx'
import './ops.css'

const AIDrawer = lazy(() => import('./components/AIDrawer.jsx'))
const SettingsPage = lazy(() => import('./components/SettingsPage.jsx'))
const OperationsPage = lazy(() => import('./components/OperationsPage.jsx'))
const SharedTerminal = lazy(() => import('./components/SharedTerminal.jsx'))
const AnnouncementDialog = lazy(() => import('./components/AnnouncementDialog.jsx'))

export default function App() {
  const { user, setUser, page, toast, resetSession, paletteOpen, refreshHosts } = useApp()
  const [hostEditor, setHostEditor] = useState(undefined) // null=新建, object=编辑, undefined=关闭
  const [aiOpen, setAIOpen] = useState(false)
  const [aiLoaded, setAILoaded] = useState(false)

  const openAI = useCallback(() => { setAILoaded(true); setAIOpen(true) }, [])
  const closeAI = useCallback(() => setAIOpen(false), [])

  const saveHost = useCallback(async form => {
    const { name, address, port, username, auth_type, group, notes, password, private_key, passphrase, otp, clear_password, clear_passphrase, clear_otp, protocol, jump_host_ids, credential_id, tags, favorite, collect_mode, forward_agent, serial_config } = form
    await api(form.id ? `/hosts/${form.id}` : '/hosts', {
      method: form.id ? 'PUT' : 'POST',
      body: { name, address, port, username, auth_type, group, notes, password, private_key, passphrase, otp, clear_password, clear_passphrase, clear_otp, protocol, jump_host_ids, credential_id, tags, favorite, collect_mode, forward_agent, serial_config },
    })
    await refreshHosts()
    toast(form.id ? '主机已更新' : '主机已添加，请验证并信任 SSH 指纹')
  }, [toast, refreshHosts])

  async function logout() {
    try { await api('/auth/logout', { method: 'POST' }) } catch { /* 本地照常登出 */ }
    resetSession()
    setAILoaded(false)
    setAIOpen(false)
    setUser(null)
  }

  if (location.pathname.startsWith('/share/')) return <Suspense fallback={<div className="hint">连接共享会话…</div>}><SharedTerminal /><ToastStack /></Suspense>
  if (user === undefined) {
    return <div className="boot-screen"><span className="brand-mark"><SquareTerminal size={26} /></span><LoaderCircle className="spin" size={22} /></div>
  }
  if (!user) return <Login onLogin={setUser} />

  return (
    <>
      <Shell onAddHost={() => setHostEditor(null)} onOpenAI={openAI} onLogout={logout}>
        {/* Keep the workbench mounted while another page is visible.  Terminal
            panes own long-lived WebSocket sessions; unmounting them on a
            routine navigation would close the browser side of the session. */}
        <div className={`workbench-persistent ${page === 'workbench' ? '' : 'is-hidden'}`} aria-hidden={page !== 'workbench'}>
          <Workbench visible={page === 'workbench'} onEditHost={host => setHostEditor(host)} onOpenAI={openAI} />
        </div>
        {page === 'hosts' && <HostsPage onEditHost={host => setHostEditor(host)} onAddHost={() => setHostEditor(null)} />}
        {page === 'operations' && <Suspense fallback={<div className="hint">加载运维中心…</div>}><OperationsPage /></Suspense>}
        {page === 'audit' && <AuditPage />}
        {page === 'settings' && <Suspense fallback={<div className="hint">加载设置…</div>}><SettingsPage onPasswordChanged={() => { toast('密码已修改，请重新登录'); resetSession(); setUser(null) }} /></Suspense>}
      </Shell>
      <SessionDock />
      {paletteOpen && <CommandPalette onAddHost={() => setHostEditor(null)} onOpenAI={openAI} />}
      {hostEditor !== undefined && <HostEditor initial={hostEditor} onClose={() => setHostEditor(undefined)} onSave={saveHost} />}
      {aiLoaded && (
        <Suspense fallback={null}>
          <AIDrawer open={aiOpen} onClose={closeAI} />
        </Suspense>
      )}
      <ConfirmModal />
      <Suspense fallback={null}><AnnouncementDialog key={user.id} /></Suspense>
      <ToastStack />
    </>
  )
}
