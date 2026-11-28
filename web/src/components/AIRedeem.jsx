import { useEffect, useState } from 'react'
import { Check, Gift, LoaderCircle } from 'lucide-react'
import { api } from '../api'
import { AI_MEMBERSHIP_CHANGED, membershipID, membershipName, membershipValidity } from '../aiMembership'
import { useApp } from '../store.jsx'
import AIUsageRedeem from './AIUsageRedeem.jsx'

export function MembershipStatus({ membership }) {
  if (!membership) return null
  const annual = Number(membership.plan_expires_at) > 0
  return <div className="ai-member-status" aria-label="当前用户类型">
    <div><strong>{membershipName(membership.plan_id)}</strong><span>{membershipValidity(membership)}</span></div>
    {annual && <p>到期后恢复{membershipName(membership.permanent_plan_id)}，当月已用次数继续保留。</p>}
  </div>
}

export default function AIRedeem({ membership }) {
  const { user, setUser, toast: show } = useApp()
  const [code, setCode] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [success, setSuccess] = useState('')
  const [resultMembership, setResultMembership] = useState(null)
  useEffect(() => setResultMembership(null), [membership])
  const current = resultMembership || membership || user

  async function redeem(event) {
    event.preventDefault()
    if (busy || !code.trim()) return
    setBusy(true); setError(''); setSuccess('')
    try {
      const result = await api('/ai/redeem', { method: 'POST', body: { code: code.trim() } })
      setCode('')
      setResultMembership(result.membership)
      if (result.user) setUser(result.user)
      const message = `兑换成功：${membershipName(result.membership.plan_id)}，${membershipValidity(result.membership)}`
      setSuccess(message); show(message)
      window.dispatchEvent(new CustomEvent(AI_MEMBERSHIP_CHANGED, { detail: result.membership }))
    } catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  if (user.role === 'admin') return null
  return <>
  <section className="ai-redeem" aria-label="兑换升级">
    <h3><Gift size={16} /> 兑换升级</h3>
    <MembershipStatus membership={current} />
    <p className="hint">使用管理员提供的兑换码升级为 VIP、SVIP 或星耀用户，支持永久和 1 年。每码仅可使用一次，兑换不会清空本月用量。</p>
    <form className="settings-form" onSubmit={redeem}>
      <label>升级兑换码<input aria-label="升级兑换码" placeholder="输入升级兑换码" maxLength="160" autoComplete="off" autoCapitalize="characters" spellCheck={false} required value={code} onChange={event => { setCode(event.target.value); setError(''); setSuccess('') }} disabled={busy} /></label>
      <div className="settings-row"><span className="hint">{membershipID(current?.plan_id) === 'free' ? '年卡从兑换时生效，立即应用对应模型与个人月额度。' : '同类型年卡从当前到期日续 1 年，低于当前类型的兑换码不会降级。'}</span><button className="btn primary" disabled={busy || !code.trim()}>{busy ? <LoaderCircle size={15} className="spin" /> : <Gift size={15} />} {busy ? '兑换中…' : '兑换升级'}</button></div>
    </form>
    {error && <p className="ai-model-error" role="alert">{error}</p>}
    {success && <p className="ai-redeem-success" role="status"><Check size={15} /> {success}</p>}
  </section>
  <AIUsageRedeem />
  </>
}
