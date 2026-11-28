import { quotaSourceLabel } from '../aiConfig'
import { formatTime } from '../api'
import { membershipValidity } from '../aiMembership'

export function QuotaField({ label, value, onChange, inheritLabel = '继承下一级', allowInherit = true, disabled = false }) {
  const mode = value == null && allowInherit ? 'inherit' : value === -1 ? 'unlimited' : value === 0 ? 'disabled' : 'limited'
  return <div className="ai-quota-field">
    <label>{label}<select aria-label={`${label}方式`} value={mode} disabled={disabled} onChange={event => onChange(event.target.value === 'inherit' ? null : event.target.value === 'unlimited' ? -1 : event.target.value === 'disabled' ? 0 : 100)}>
      {allowInherit && <option value="inherit">{inheritLabel}</option>}<option value="limited">每月指定次数</option><option value="unlimited">不限额</option><option value="disabled">停用平台 AI</option>
    </select></label>
    {mode === 'limited' && <label>次 / 月<input type="number" aria-label={`${label}次数`} min="1" max="1000000" step="1" required value={value ?? 100} disabled={disabled} onChange={event => onChange(event.target.value === '' ? '' : Number(event.target.value))} /></label>}
  </div>
}

export function QuotaDetails({ usage, membership }) {
  if (!usage) return null
  const independent = usage.source === 'personal' || usage.source === 'admin'
  const monthlyRemaining = usage.monthly_remaining ?? usage.remaining
  const hasBonus = !independent && Number(usage.bonus_remaining) > 0
  return <div className={`ai-quota-details ${!usage.unlimited && usage.remaining === 0 ? 'exhausted' : ''}`} aria-label="当前模型用量">
    <div><strong>{independent ? quotaSourceLabel(usage.source) : usage.plan_name || '平台 AI'}</strong><b>{usage.unlimited ? '不限额' : hasBonus ? `可用总次数 ${usage.remaining}` : `剩余 ${usage.remaining} / ${usage.quota} 次`}</b></div>
    {usage.source === 'personal' ? <p>个人 API 不占用平台额度，由服务商计费。</p>
      : usage.source === 'admin' ? <p>管理员独立使用全部平台模型，不受用户额度限制。</p>
      : <p>{usage.period} · 月额度剩余 {monthlyRemaining === -1 ? '不限量' : monthlyRemaining} 次{hasBonus ? ` · 兑换次数剩余 ${usage.bonus_remaining} 次` : ''}</p>}
    {!independent && <p>本月请求 {usage.used} 次 · 月额度已用 {usage.monthly_used ?? usage.used} 次{usage.bonus_used > 0 ? ` · 已用兑换次数 ${usage.bonus_used} 次` : ''}</p>}
    {hasBonus && <><p>有期限次数 {usage.bonus_expiring_remaining || 0} 次 · 永久次数 {usage.bonus_permanent_remaining || 0} 次{usage.bonus_next_expiry > 0 ? ` · 最近到期 ${formatTime(usage.bonus_next_expiry)}` : ''}</p><p>有期限次数 → 原本月额度 → 永久次数</p></>}
    {!independent && membership && <p>{membershipValidity(membership)}</p>}
    {!independent && <details><summary>用量说明</summary><p>额度按账户独立计算，所有平台模型共用本月次数，切换用户类型不会清空用量。月额度每月 UTC 1 日（北京时间 08:00）重置。先扣有期限兑换次数（快到期先用），再扣用户原本的月额度，最后扣永久次数。兑换次数不随月额度重置；永久次数不会到期，月额度不限量时不扣永久次数。</p><p>问答每次请求计 1 次，自动任务每轮模型请求计 1 次；工具调用不计次，上游请求失败退回对应次数。个人 API 不占用平台额度。</p></details>}
  </div>
}
