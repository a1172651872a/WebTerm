import { useState } from 'react'
import { Check, Globe, LoaderCircle, Pencil, Plus, Trash2, User, X, Zap } from 'lucide-react'
import { useApp } from '../store.jsx'
import { api } from '../api'

// 快捷命令管理：个人命令人人可用，全局命令仅管理员可维护。
// 在设置页与工作台的快捷命令面板之间共享同一份后端数据。
export default function SnippetManager({ scope, items, onChanged }) {
  const { toast } = useApp()
  const [form, setForm] = useState({ name: '', command: '' })
  const [editing, setEditing] = useState(null) // 正在编辑的 snippet id
  const [busy, setBusy] = useState(false)
  const isGlobal = scope === 'global'
  const scoped = items.filter(item => item.scope === scope)

  async function submit(event) {
    event.preventDefault()
    if (busy) return
    setBusy(true)
    try {
      if (editing) {
        await api(`/snippets/${editing}`, { method: 'PUT', body: { name: form.name.trim(), command: form.command } })
        toast('快捷命令已更新')
      } else {
        await api('/snippets', { method: 'POST', body: { name: form.name.trim(), command: form.command, scope } })
        toast(isGlobal ? '全局快捷命令已发布' : '个人快捷命令已创建')
      }
      setForm({ name: '', command: '' })
      setEditing(null)
      await onChanged()
    } catch (err) { toast(err.message, true) }
    finally { setBusy(false) }
  }

  async function remove(item) {
    if (!window.confirm(`删除快捷命令“${item.name}”？`)) return
    try {
      await api(`/snippets/${item.id}`, { method: 'DELETE' })
      if (editing === item.id) { setEditing(null); setForm({ name: '', command: '' }) }
      await onChanged()
      toast('快捷命令已删除')
    } catch (err) { toast(err.message, true) }
  }

  function startEdit(item) {
    setEditing(item.id)
    setForm({ name: item.name, command: item.command })
  }

  return (
    <div className="snippet-manager">
      <div className="settings-title">
        {isGlobal ? <Globe size={18} /> : <User size={18} />}
        <div>
          <strong>{isGlobal ? '全局快捷命令' : '个人快捷命令'}</strong>
          <small>{isGlobal ? '对所有用户生效，仅管理员可维护' : '仅自己可见，可在工作台快捷命令面板中按来源筛选'}</small>
        </div>
      </div>
      <form className="snippet-form" onSubmit={submit}>
        <input value={form.name} onChange={e => setForm({ ...form, name: e.target.value })} placeholder="命令名称" maxLength="120" required aria-label="命令名称" />
        <input className="mono" value={form.command} onChange={e => setForm({ ...form, command: e.target.value })} placeholder="要执行的 Shell 命令" maxLength="2000" required aria-label="命令内容" spellCheck={false} />
        <button className="btn primary" disabled={busy || !form.name.trim() || !form.command.trim()}>
          {busy ? <LoaderCircle size={14} className="spin" /> : editing ? <Check size={14} /> : <Plus size={14} />}
          {editing ? '保存' : '添加'}
        </button>
        {editing && <button type="button" className="btn ghost" onClick={() => { setEditing(null); setForm({ name: '', command: '' }) }}><X size={14} /> 取消</button>}
      </form>
      <div className="snippet-list">
        {scoped.length === 0 && <div className="bell-empty" style={{ padding: '14px' }}>暂无{isGlobal ? '全局' : '个人'}快捷命令</div>}
        {scoped.map(item => (
          <div key={item.id} className="snippet-row">
            <Zap size={13} />
            <strong title={item.name}>{item.name}</strong>
            <code title={item.command}>{item.command}</code>
            <button className="icon-btn" title="编辑" onClick={() => startEdit(item)}><Pencil size={14} /></button>
            <button className="icon-btn danger" title="删除" onClick={() => remove(item)}><Trash2 size={14} /></button>
          </div>
        ))}
      </div>
    </div>
  )
}
