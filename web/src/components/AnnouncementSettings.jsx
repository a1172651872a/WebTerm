import { useState } from 'react'
import { Eye, LoaderCircle, Megaphone, Save } from 'lucide-react'
import { api, formatTime } from '../api'
import { useApp } from '../store.jsx'
import useResource from '../useResource'
import { Modal } from './Modals.jsx'
import { AnnouncementContent } from './AnnouncementDialog.jsx'

export default function AnnouncementSettings() {
  const { toast: show } = useApp()
  const [form, setForm] = useState({ enabled: false, title: '系统公告', content: '', updated_at: 0 })
  const [busy, setBusy] = useState(false)
  const [saveError, setSaveError] = useState('')
  const [preview, setPreview] = useState(false)
  const { loading, error, reload } = useResource('/admin/announcement', null, {
    onData: item => setForm({ ...item, title: item.title || '系统公告' }),
  })
  const change = (key, value) => setForm(current => ({ ...current, [key]: value }))

  async function save(event) {
    event.preventDefault()
    if (busy || loading) return
    setBusy(true); setSaveError('')
    try {
      const saved = await api('/admin/announcement', { method: 'PUT', body: { enabled: form.enabled, title: form.title, content: form.content } })
      setForm(saved)
      show(saved.enabled ? '公告已保存并启用' : '公告已保存，当前为停用状态')
    } catch (err) { setSaveError(err.message) }
    finally { setBusy(false) }
  }

  return <section className="settings-section announcement-settings" aria-label="公告管理">
    <h2><Megaphone size={17} /> 公告管理</h2>
    <p className="hint">启用后，用户每次登录和刷新页面都会看到公告。每个用户可选择“今日不再显示”，次日恢复提醒；日期按北京时间计算。</p>
    {error && <p className="ai-model-error" role="alert">{error}<button className="btn sm" onClick={reload}>重试</button></p>}
    <form className="settings-form" onSubmit={save}>
      <label className="announcement-enabled"><input aria-label="启用登录公告" type="checkbox" checked={form.enabled} disabled={busy || loading || Boolean(error)} onChange={event => change('enabled', event.target.checked)} /><span>启用登录公告<small>{form.enabled ? '用户登录或刷新时显示' : '当前不向用户显示'}</small></span></label>
      <label>公告标题<input aria-label="公告标题" maxLength={100} required={form.enabled} value={form.title} disabled={busy || loading} placeholder="例如：系统维护通知" onChange={event => change('title', event.target.value)} /></label>
      <label>公告内容<textarea aria-label="公告内容" maxLength={10000} rows={10} required={form.enabled} value={form.content} disabled={busy || loading} placeholder="填写用户需要了解的信息，支持换行。" onChange={event => change('content', event.target.value)} /></label>
      <div className="settings-row"><span className="hint">{form.updated_at ? `上次保存：${formatTime(form.updated_at)}` : '尚未发布公告'}</span><div className="announcement-actions"><button type="button" className="btn" disabled={!form.title.trim() || !form.content.trim()} onClick={() => setPreview(true)}><Eye size={15} /> 预览公告</button><button className="btn primary" disabled={busy || loading || Boolean(error)}>{busy ? <LoaderCircle size={15} className="spin" /> : <Save size={15} />} 保存公告</button></div></div>
    </form>
    {saveError && <p className="ai-model-error" role="alert">{saveError}</p>}
    {preview && <Modal title={form.title} onClose={() => setPreview(false)} actions={<button className="btn primary" onClick={() => setPreview(false)}>关闭预览</button>}><AnnouncementContent content={form.content} /><p className="hint announcement-hint">这是预览，保存并启用后向用户显示。</p></Modal>}
  </section>
}
