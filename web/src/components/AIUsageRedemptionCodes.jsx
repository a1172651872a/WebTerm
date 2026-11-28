import { useState } from 'react'
import { Copy, Download, Gift, LoaderCircle, RefreshCw, X } from 'lucide-react'
import { api, formatTime } from '../api'
import { useApp } from '../store.jsx'
import useResource from '../useResource'

const statusName = status => ({ unused: '未使用', used: '已兑换', revoked: '已撤销' }[status] || status)
const validity = days => days > 0 ? `兑换后 ${days} 天有效` : '兑换后永久有效'

export default function AIUsageRedemptionCodes() {
  const { toast: show } = useApp()
  const [uses, setUses] = useState(100)
  const [days, setDays] = useState(30)
  const [expiry, setExpiry] = useState('days')
  const [count, setCount] = useState(1)
  const [generating, setGenerating] = useState(false)
  const [revoking, setRevoking] = useState('')
  const [generated, setGenerated] = useState([])
  const { data, error, loading, reload } = useResource('/admin/ai/usage-codes', null, {
    onData: result => setGenerated(current => current.map(item => {
      const saved = result.items?.find(row => row.id === item.id)
      return saved ? { ...item, status: saved.status } : item
    })),
  })
  const items = data?.items || []
  const valid = Number.isInteger(uses) && uses >= 1 && uses <= 1000000 && Number.isInteger(count) && count >= 1 && count <= 100 && (expiry === 'permanent' || Number.isInteger(days) && days >= 1 && days <= 3650)
  const unused = generated.filter(item => item.status === 'unused')
  const codeText = unused.map(item => `${item.code}\t${item.uses} 次\t${validity(item.validity_days)}`).join('\n')
  const numberValue = event => event.target.value === '' ? '' : Number(event.target.value)

  async function generate(event) {
    event.preventDefault()
    if (generating || !valid) return
    setGenerating(true)
    try {
      const result = await api('/admin/ai/usage-codes', { method: 'POST', body: { uses, validity_days: expiry === 'permanent' ? 0 : days, count } })
      setGenerated(current => [...(result.items || []), ...current])
      await reload()
      show(`已生成 ${result.items?.length || 0} 个次数兑换码，每码 ${uses} 次`)
    } catch (err) { show(err.message, true) }
    finally { setGenerating(false) }
  }
  async function copy(text = codeText) {
    try { await navigator.clipboard.writeText(text); show('次数兑换码已复制') }
    catch { show('浏览器未允许复制，请选中兑换码复制，或下载保存', true) }
  }
  function download() {
    const text = ['WebTerm AI 使用次数兑换码', '每码仅可兑换一次，有效期从兑换成功时起算。使用顺序：有期限次数（快到期先用）→ 用户原本月额度 → 永久次数。', '', codeText].join('\r\n')
    const url = URL.createObjectURL(new Blob(['\uFEFF', text], { type: 'text/plain;charset=utf-8' }))
    const link = document.createElement('a')
    link.href = url; link.download = `WebTerm-AI次数兑换码-${new Date().toISOString().slice(0, 10)}.txt`; link.click()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
  async function revoke(item) {
    if (!window.confirm(`撤销 ${item.code_hint} 的 ${item.uses} 次兑换码？撤销后将无法使用。`)) return
    setRevoking(item.id)
    try { await api(`/admin/ai/usage-codes/${encodeURIComponent(item.id)}`, { method: 'DELETE' }); await reload(); show('次数兑换码已撤销') }
    catch (err) { show(err.message, true) }
    finally { setRevoking('') }
  }

  return <div className="admin-panel ai-redemption-admin" aria-label="AI 次数兑换码管理">
    <h3><Gift size={16} /> AI 使用次数兑换码</h3>
    <p className="hint">支持生成有期限次数码和永久次数码，次数可叠加。使用顺序：有期限次数（快到期先用）→ 用户原本月额度 → 永久次数。永久次数不会到期，兑换次数不随月额度重置。</p>
    <form className="settings-form" onSubmit={generate}>
      <div className="ai-code-create-fields ai-usage-code-fields">
        <label>每码兑换次数<input aria-label="每码兑换次数" type="number" min="1" max="1000000" step="1" required value={uses} disabled={generating} onChange={event => setUses(numberValue(event))} /></label>
        <label>兑换后有效期<select aria-label="次数兑换有效期方式" value={expiry} disabled={generating} onChange={event => setExpiry(event.target.value)}><option value="days">自定义天数</option><option value="permanent">永久有效</option></select></label>
        {expiry === 'days' && <label>有效天数<input aria-label="次数兑换有效天数" type="number" min="1" max="3650" step="1" required value={days} disabled={generating} onChange={event => setDays(numberValue(event))} /></label>}
        <label>生成数量<input aria-label="次数码生成数量" type="number" min="1" max="100" step="1" required value={count} disabled={generating} onChange={event => setCount(numberValue(event))} /></label>
      </div>
      <div className="settings-row"><span className="hint">有效期从用户成功兑换时开始计算。每个兑换码仅可使用一次。</span><button className="btn primary" disabled={generating || !valid}>{generating ? <LoaderCircle size={15} className="spin" /> : <Gift size={15} />} {generating ? '生成中…' : '生成次数兑换码'}</button></div>
    </form>
    {generated.length > 0 && <div className="ai-generated-codes" aria-label="次数码生成结果">
      <div className="ai-code-section-head"><strong>本页已生成 {generated.length} 个次数兑换码</strong><span>完整兑换码仅在生成后显示，请在离开前复制或下载保存。</span></div>
      <div className="ai-generated-code-list" aria-label="新生成的次数兑换码">{generated.map(item => <div className="ai-generated-code" key={item.id}><div><span>{item.uses} 次 · {validity(item.validity_days)}{item.status !== 'unused' ? ` · ${statusName(item.status)}` : ''}</span><code>{item.code}</code></div><button type="button" className="btn sm ghost" aria-label={`复制次数兑换码${item.code_hint}`} disabled={item.status !== 'unused'} onClick={() => copy(item.code)}><Copy size={13} /> 复制</button></div>)}</div>
      <div className="ai-code-actions"><button type="button" className="btn sm" disabled={!unused.length} onClick={() => copy()}><Copy size={14} /> 复制次数兑换码</button><button type="button" className="btn sm" disabled={!unused.length} onClick={download}><Download size={14} /> 下载次数兑换码</button></div>
    </div>}
    <div className="ai-code-list-head"><strong>次数码兑换记录</strong><button type="button" className="btn sm ghost" disabled={loading} onClick={reload}><RefreshCw size={13} className={loading ? 'spin' : ''} /> 刷新记录</button></div>
    {error && <p className="ai-model-error" role="alert">{error}</p>}
    {!items.length && <p className="hint">{loading ? '正在加载次数兑换码…' : error ? '兑换记录加载失败，请重试。' : '尚未生成次数兑换码。'}</p>}
    <div className="ai-code-list">{items.map(item => <div className="ai-code-row" key={item.id}>
      <div className="ai-code-description"><strong>{item.uses} 次 · {validity(item.validity_days)}</strong><span><code>{item.code_hint}</code><span className={`ai-code-status ${item.status}`}>{statusName(item.status)}</span></span><small>生成：{formatTime(item.created_at)}{item.created_by_name ? ` · ${item.created_by_name}` : ''}</small>{item.status === 'used' && <small>兑换：{item.redeemed_by_name || '已删除账户'} · {formatTime(item.redeemed_at)}</small>}{item.status === 'revoked' && <small>撤销：{formatTime(item.revoked_at)}</small>}</div>
      {item.status === 'unused' && <button type="button" className="btn sm ghost" aria-label={`撤销次数兑换码${item.code_hint}`} disabled={Boolean(revoking)} onClick={() => revoke(item)}>{revoking === item.id ? <LoaderCircle size={14} className="spin" /> : <X size={14} />} 撤销</button>}
    </div>)}</div>
    {items.length >= 500 && <p className="hint">显示最近 500 条次数兑换码记录。</p>}
  </div>
}
