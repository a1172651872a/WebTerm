import { SquareTerminal, X } from 'lucide-react'
import { useApp } from '../store.jsx'
import { api } from '../api'
import { renameTerminal, colorTerminal, dragTerminal, dropTerminal } from '../terminalTabs'

export default function SessionDock() {
  const { terminals, hostID, setHostID, setPage, activeTerminal, setActiveTerminal, removeTerminal, updateTerminal, reorderTerminal, toast } = useApp()
  if (terminals.length === 0) return null

  async function close(id, event) {
    event.stopPropagation()
    try { await api(`/terminals/${id}`, { method: 'DELETE' }) } catch (err) { if (!err.message.includes('不存在')) toast(err.message, true) }
    removeTerminal(id)
  }

  function jump(session) {
    setHostID(session.hostID)
    setPage('workbench')
    setActiveTerminal(session.id)
  }

  return (
    <div className="session-dock">
      {terminals.map(t => (
        <button key={t.id} className={`dock-item ${t.id === activeTerminal ? 'active' : ''}`} onClick={() => jump(t)} title={`${t.name} · 双击重命名，右键设置颜色，拖动排序`} style={{ borderTop: t.color ? `2px solid ${t.color}` : undefined }} draggable onDragStart={e => dragTerminal(t.id, e)} onDragOver={e => e.preventDefault()} onDrop={e => dropTerminal(t.id, reorderTerminal, e)} onDoubleClick={() => renameTerminal(t, updateTerminal)} onContextMenu={e => colorTerminal(t, updateTerminal, e)}>
          <SquareTerminal size={13} />
          <span className={`dot ${t.status === 'connected' ? 'ok' : t.status === 'closed' || t.status === 'error' ? 'danger' : 'warn pulse'}`} />
          {t.name}
          <span className="dock-close" role="button" title="关闭终端" onClick={e => close(t.id, e)}><X size={11} /></span>
        </button>
      ))}
    </div>
  )
}
