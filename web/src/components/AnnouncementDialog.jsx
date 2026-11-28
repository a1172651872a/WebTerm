import { useState } from 'react'
import { Check, LoaderCircle } from 'lucide-react'
import { api } from '../api'
import useResource from '../useResource'
import { Modal } from './Modals.jsx'

export function AnnouncementContent({ content }) {
  return <div className="announcement-copy">{content}</div>
}

export default function AnnouncementDialog() {
  const { data } = useResource('/announcement')
  const [closed, setClosed] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const item = data?.announcement
  if (!item || closed) return null

  async function dismissToday() {
    if (busy) return
    setBusy(true); setError('')
    try {
      await api('/announcement/dismiss-today', { method: 'POST' })
      setClosed(true)
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  return <Modal title={item.title} onClose={() => { if (!busy) setClosed(true) }} actions={<>
    <button className="btn ghost" disabled={busy} onClick={dismissToday}>{busy ? <LoaderCircle size={15} className="spin" /> : <Check size={15} />} 今日不再显示</button>
    <button className="btn primary" autoFocus disabled={busy} onClick={() => setClosed(true)}>我知道了</button>
  </>}>
    <AnnouncementContent content={item.content} />
    <p className="hint announcement-hint">关闭后，下次登录或刷新会再次显示。选择“今日不再显示”后，今天将不再提醒（北京时间）。</p>
    {error && <p className="ai-model-error" role="alert">{error}</p>}
  </Modal>
}
