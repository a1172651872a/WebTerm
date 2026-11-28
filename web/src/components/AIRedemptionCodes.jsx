import { useState } from 'react'
import { Copy, Download, Gift, LoaderCircle, RefreshCw, X } from 'lucide-react'
import { api, formatTime } from '../api'
import { AI_USER_TYPES, membershipDuration, membershipName } from '../aiMembership'
import { useApp } from '../store.jsx'
import useResource from '../useResource'

const statusName = status => ({ unused: '未使用', used: '已兑换', revoked: '已撤销' }[status] || status)

export default function AIRedemptionCodes() {
  const { toast: show } = useApp()
  const [planID, setPlanID] = useState('vip')
  const [duration, setDuration] = useState('permanent')
  const [count, setCount] = useState(1)
  const [generating, setGenerating] = useState(false)
  const [revoking, setRevoking] = useState('')
  const [generated, setGenerated] = useState([])
  const { data, error, loading, reload } = useResource('/admin/ai/redemption-codes', null, {
    onData: result => setGenerated(current => current.map(item => {
      const saved = result.items?.find(row => row.id === item.id)
      return saved ? { ...item, status: saved.status } : item
    })),
  })
  const items = data?.items || []
  const countValid = Number.isInteger(count) && count >= 1 && count <= 100
  const unusedGenerated = generated.filter(item => item.status === 'unused')
  const codeText = unusedGenerated.map(item => `${item.code}\t${membershipName(item.plan_id)}\t${membershipDuration(item.duration)}`).join('\n')

  async function generate(event) {
    event.preventDefault()
    if (generating || !countValid) return
    setGenerating(true)
    try {
      const result = await api('/admin/ai/redemption-codes', { method: 'POST', body: { plan_id: planID, duration, count } })
      setGenerated(current => [...(result.items || []), ...current])
      await reload()
      show(`已生成 ${result.items?.length || 0} 个${membershipName(planID)}${membershipDuration(duration)}兑换码`)
    } catch (err) { show(err.message, true) }
    finally { setGenerating(false) }
  }

  async function copyCodes(text = codeText) {
    try { await navigator.clipboard.writeText(text); show('兑换码已复制') }
    catch { show('浏览器未允许复制，请选中兑换码复制，或下载保存', true) }
  }

  function downloadCodes() {
    const rows = ['WebTerm 升级兑换码', '每个兑换码仅可使用一次。年卡从兑换之日起生效。', '', ...unusedGenerated.map(item => `${item.code}\t${membershipName(item.plan_id)}\t${membershipDuration(item.duration)}`)]
    const blob = new Blob(['\uFEFF', rows.join('\r\n')], { type: 'text/plain;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = `WebTerm-兑换码-${new Date().toISOString().slice(0, 10)}.txt`
    link.click()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  }

  async function revoke(item) {
    if (!window.confirm(`撤销 ${item.code_hint || item.id.slice(0, 8)} 的${membershipName(item.plan_id)}兑换码？撤销后将无法使用。`)) return
    setRevoking(item.id)
    try { await api(`/admin/ai/redemption-codes/${encodeURIComponent(item.id)}`, { method: 'DELETE' }); await reload(); show('兑换码已撤销') }
    catch (err) { show(err.message, true) }
    finally { setRevoking('') }
  }

  return <div className="admin-panel ai-redemption-admin" aria-label="升级兑换码管理">
    <h3><Gift size={16} /> 升级兑换码</h3>
    <p className="hint">选择升级类型和有效期后批量生成，每个兑换码仅可兑换一次。1 年从兑换时开始计算，同类型年卡从当前到期日续 1 年；永久码没有到期时间。</p>
    <form className="settings-form" onSubmit={generate}>
      <div className="ai-code-create-fields">
        <label>升级类型<select aria-label="兑换码升级类型" value={planID} onChange={event => setPlanID(event.target.value)} disabled={generating}>{AI_USER_TYPES.filter(item => item.id !== 'free').map(item => <option key={item.id} value={item.id}>{item.name}</option>)}</select></label>
        <label>升级有效期<select aria-label="兑换码有效期限" value={duration} onChange={event => setDuration(event.target.value)} disabled={generating}><option value="permanent">永久</option><option value="year">1 年</option></select></label>
        <label>生成数量<input aria-label="生成数量" type="number" min="1" max="100" step="1" required value={count} onChange={event => setCount(event.target.value === '' ? '' : Number(event.target.value))} disabled={generating} /></label>
        <button className="btn primary" disabled={generating || !countValid}>{generating ? <LoaderCircle className="spin" size={15} /> : <Gift size={15} />} {generating ? '生成中…' : '生成兑换码'}</button>
      </div>
    </form>
    {generated.length > 0 && <div className="ai-generated-codes" aria-label="生成结果">
      <div className="ai-code-section-head"><strong>本页已生成 {generated.length} 个兑换码</strong><span>完整兑换码仅在生成后显示，请在离开前复制或下载保存。</span></div>
      <div className="ai-generated-code-list" aria-label="新生成的兑换码">{generated.map(item => <div className="ai-generated-code" key={item.id}><div><span>{membershipName(item.plan_id)} · {membershipDuration(item.duration)}{item.status !== 'unused' ? ` · ${statusName(item.status)}` : ''}</span><code>{item.code}</code></div><button type="button" className="btn sm ghost" aria-label={`复制兑换码${item.code_hint || item.id.slice(0, 8)}`} disabled={item.status !== 'unused'} onClick={() => copyCodes(item.code)}><Copy size={13} /> 复制</button></div>)}</div>
      <div className="ai-code-actions"><button type="button" className="btn sm" disabled={!unusedGenerated.length} onClick={() => copyCodes()}><Copy size={14} /> 复制兑换码</button><button type="button" className="btn sm" disabled={!unusedGenerated.length} onClick={downloadCodes}><Download size={14} /> 下载兑换码</button></div>
      <p className="hint">批量复制和下载包含用户类型与有效期，仅导出未使用的兑换码。</p>
    </div>}
    <div className="ai-code-list-head"><strong>兑换记录</strong><button type="button" className="btn sm ghost" disabled={loading} onClick={reload}><RefreshCw size={13} className={loading ? 'spin' : ''} /> 刷新记录</button></div>
    {error && <p className="ai-model-error" role="alert">{error}</p>}
    {!items.length && <p className="hint">{loading ? '正在加载兑换码…' : error ? '兑换记录加载失败，请重试。' : '尚未生成兑换码。'}</p>}
    <div className="ai-code-list">{items.map(item => <div className="ai-code-row" key={item.id}>
      <div className="ai-code-description"><strong>{membershipName(item.plan_id)} · {membershipDuration(item.duration)}</strong><span><code>{item.code_hint || item.id.slice(0, 8)}</code><span className={`ai-code-status ${item.status}`}>{statusName(item.status)}</span></span><small>生成：{formatTime(item.created_at)}{item.created_by_name ? ` · ${item.created_by_name}` : ''}</small>{item.status === 'used' && <small>兑换：{item.redeemed_by_name || '已删除账户'} · {formatTime(item.redeemed_at)}</small>}{item.status === 'revoked' && <small>撤销：{formatTime(item.revoked_at)}</small>}</div>
      {item.status === 'unused' && <button type="button" className="btn sm ghost" aria-label={`撤销兑换码${item.code_hint || item.id.slice(0, 8)}`} disabled={Boolean(revoking)} onClick={() => revoke(item)}>{revoking === item.id ? <LoaderCircle size={14} className="spin" /> : <X size={14} />} 撤销</button>}
    </div>)}</div>
    {items.length >= 500 && <p className="hint">显示最近 500 条兑换码记录。</p>}
  </div>
}
