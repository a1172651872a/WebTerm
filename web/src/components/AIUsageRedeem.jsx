import { useState } from 'react'
import { Check, Gift, LoaderCircle } from 'lucide-react'
import { api, formatTime } from '../api'
import { AI_MEMBERSHIP_CHANGED } from '../aiMembership'
import { useApp } from '../store.jsx'
import useResource from '../useResource'

export default function AIUsageRedeem() {
  const { toast: show } = useApp()
  const [code, setCode] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [success, setSuccess] = useState('')
  const { data, loading, error: loadError, reload } = useResource('/ai/usage-grants')
  const grants = data?.items || []

  async function redeem(event) {
    event.preventDefault()
    if (busy || !code.trim()) return
    setBusy(true); setError(''); setSuccess('')
    try {
      const result = await api('/ai/redeem-usage', { method: 'POST', body: { code: code.trim() } })
      setCode('')
      const message = `已兑换 ${result.grant.total} 次 AI 使用次数，${result.grant.expires_at > 0 ? `${formatTime(result.grant.expires_at)} 到期` : '永久有效'}`
      setSuccess(message); show(message)
      await reload()
      window.dispatchEvent(new CustomEvent(AI_MEMBERSHIP_CHANGED))
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  return <section className="ai-redeem" aria-label="兑换 AI 使用次数">
    <h3><Gift size={16} /> 兑换 AI 使用次数</h3>
    <p className="hint">次数可叠加在原本月额度之上。使用顺序：有期限次数（快到期先用）→ 用户原本月额度 → 永久次数。</p>
    <div className="ai-member-status"><div><strong>兑换次数余额</strong><span>{loading ? '加载中…' : `${data?.bonus_remaining || 0} 次`}</span></div>{!loading && <p>有期限 {data?.bonus_expiring_remaining || 0} 次 · 永久 {data?.bonus_permanent_remaining || 0} 次</p>}{Number(data?.bonus_next_expiry) > 0 && <p>最近一笔到期时间：{formatTime(data.bonus_next_expiry)}</p>}</div>
    {loadError && <p className="ai-model-error" role="alert">{loadError}<button type="button" className="btn sm" onClick={reload}>重试</button></p>}
    {grants.length > 0 && <details className="ai-usage-grants"><summary>查看各笔次数与有效期</summary>{grants.map(grant => <div key={grant.id}><strong>剩余 {grant.remaining} / {grant.total} 次</strong><span>{grant.expires_at > 0 ? `${formatTime(grant.expires_at)} 到期` : '永久有效'}</span></div>)}</details>}
    <form className="settings-form" onSubmit={redeem}>
      <label>次数兑换码<input aria-label="次数兑换码" placeholder="输入 AI 使用次数兑换码" maxLength="160" autoComplete="off" autoCapitalize="characters" spellCheck={false} required value={code} disabled={busy} onChange={event => { setCode(event.target.value); setError(''); setSuccess('') }} /></label>
      <div className="settings-row"><span className="hint">有效期从兑换成功时起算，不受月额度重置影响。</span><button className="btn primary" disabled={busy || !code.trim()}>{busy ? <LoaderCircle size={15} className="spin" /> : <Gift size={15} />} {busy ? '兑换中…' : '兑换使用次数'}</button></div>
    </form>
    {error && <p className="ai-model-error" role="alert">{error}</p>}
    {success && <p className="ai-redeem-success" role="status"><Check size={15} /> {success}</p>}
  </section>
}
