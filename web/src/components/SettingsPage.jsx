import { lazy, Suspense, useEffect, useRef, useState } from 'react'
const SecuritySettings = lazy(() => import('./SecuritySettings.jsx'))
const AnnouncementSettings = lazy(() => import('./AnnouncementSettings.jsx'))
import { Bell, Bot, Check, Info, KeyRound, Megaphone, Moon, Palette, Save, Sun, Users, Zap } from 'lucide-react'
import { useApp } from '../store.jsx'
import { api } from '../api'
import SnippetManager from './SnippetManager.jsx'
import { groupPlatformModels } from '../aiModelGroups'
import ConfigForm, { emptyProfile, profileConfig } from './AIConfigForm.jsx'
import { QuotaDetails } from './AIQuota.jsx'
import UserManagementSettings from './UserManagementSettings.jsx'
import AIUsageRedemptionCodes from './AIUsageRedemptionCodes.jsx'
import AIPersonalSettings from './AIPersonalSettings.jsx'
import { PlanEditor } from './AIPlanEditor.jsx'
import AIRedeem from './AIRedeem.jsx'
import AIRedemptionCodes from './AIRedemptionCodes.jsx'
import { AI_MEMBERSHIP_CHANGED, AI_USER_TYPES } from '../aiMembership'
import useResource from '../useResource'
import useMembershipExpiry from '../useMembershipExpiry'

export default function SettingsPage({ onPasswordChanged }) {
  const { user, toast: show, theme, setTheme, thresholds, saveThresholds } = useApp()
  const [globalConfig, setGlobalConfig] = useState(() => emptyProfile('global'))
  const [globalProfiles, setGlobalProfiles] = useState([])
  const [source, setSource] = useState('global')
  const [activeID, setActiveID] = useState('')
  const [usage, setUsage] = useState(null)
  const [membership, setMembership] = useState(null)
  const [plans, setPlans] = useState([])
  const [passwords, setPasswords] = useState({ old_password: '', new_password: '', repeat: '' })
  const [thresholdForm, setThresholdForm] = useState(thresholds)
  const [snippets, setSnippets] = useState([])
  const admin = user.role === 'admin'

  const { reload: loadSnippets } = useResource('/snippets', null, { onData: r => setSnippets(r.items || []), onError: err => show(err.message, true) })

  function applyConfig(data) {
    const globalItems = data.global_profiles || []
    setGlobalProfiles(globalItems)
    setMembership(data.membership || null)
    setSource(data.source || 'global'); setActiveID(data.active_config_id || ''); setUsage(data.usage || data.active_usage || null)
  }

  const { reload } = useResource('/ai/config', null, { onData: applyConfig, onError: err => show(err.message, true) })
  useMembershipExpiry(membership, reload, !admin)
  const { reload: reloadAdmin, loading: adminLoading, error: adminError } = useResource('/admin/ai/plans', null, { enabled: admin, onData: result => setPlans(result.items || []), onError: err => show(err.message, true) })
  useEffect(() => {
    const refresh = () => { reload(); if (admin) reloadAdmin() }
    window.addEventListener(AI_MEMBERSHIP_CHANGED, refresh)
    return () => window.removeEventListener(AI_MEMBERSHIP_CHANGED, refresh)
  }, [reload, reloadAdmin, admin])

  async function savePlan(plan) {
    const result = await api(`/admin/ai/plans/${plan.id}`, { method: 'PUT', body: { quota: plan.quota, restrict_models: true, models: plan.models } })
    await reloadAdmin()
    await reload()
    return result
  }
  async function refreshAI() { await reload(); await reloadAdmin() }
  async function deleteProfile(id) {
    if (!window.confirm('删除这个 API 配置？此 API 中的模型将不再作为平台模型来源。')) return
    try {
      await api(`/ai/global/${id}`, { method: 'DELETE' })
      setGlobalConfig(emptyProfile('global'))
      await refreshAI()
      show('API 配置已删除')
    } catch (err) { show(err.message, true) }
  }
  async function changePassword(event) {
    event.preventDefault()
    if (passwords.new_password !== passwords.repeat) { show('两次输入的新密码不一致', true); return }
    try { await api('/auth/password', { method: 'PUT', body: { old_password: passwords.old_password, new_password: passwords.new_password } }); onPasswordChanged() }
    catch (err) { show(err.message, true) }
  }

  const platformModels = groupPlatformModels(globalProfiles)

  const [settingsTab, setSettingsTab] = useState('appearance')
  const [licenseText, setLicenseText] = useState('')
  const [noticeText, setNoticeText] = useState('')
  const [licenseLoading, setLicenseLoading] = useState(false)
  const licenseRequest = useRef(null)
  useEffect(() => () => licenseRequest.current?.abort(), [])

  async function loadLicense() {
    licenseRequest.current?.abort()
    const controller = new AbortController()
    licenseRequest.current = controller
    setLicenseLoading(true)
    try {
      const responses = await Promise.all(['/LICENSE', '/NOTICE'].map(url => fetch(url, { signal: controller.signal })))
      if (responses.some(response => !response.ok || !response.headers.get('content-type')?.startsWith('text/plain'))) throw new Error('当前构建未提供正确的许可文本')
      const [license, notice] = await Promise.all(responses.map(response => response.text()))
      if (!license.includes('Apache License') || !notice.startsWith('WebTerm')) throw new Error('许可文件内容无效')
      if (controller.signal.aborted) return
      setLicenseText(license)
      setNoticeText(notice)
      show('许可文本已加载')
    } catch (error) { if (error.name !== 'AbortError') show(error.message, true) }
    finally { if (!controller.signal.aborted) setLicenseLoading(false) }
  }

  const settingsNav = [
    { id: 'appearance', label: '外观主题', icon: Palette },
    { id: 'alerts', label: '告警阈值', icon: Bell },
    { id: 'commands', label: '快捷命令', icon: Zap },
    { id: 'ai', label: 'AI 助手', icon: Bot },
    ...(admin ? [{ id: 'users', label: '用户管理', icon: Users }, { id: 'announcement', label: '公告管理', icon: Megaphone }] : []),
    { id: 'password', label: '账户密码', icon: KeyRound },
    { id: 'security', label: '安全与权限', icon: KeyRound },
    { id: 'about', label: '关于与许可', icon: Info },
  ]

  return (
    <main className="settings-page">
      <div className="section-heading"><div><div className="eyebrow">偏好设置</div><h1>设置</h1><p>外观、告警阈值、AI 服务与账户安全。</p></div></div>
      <div className="settings-layout">
        <nav className="settings-nav">
          {settingsNav.map(item => (
            <button key={item.id} className={settingsTab === item.id ? 'active' : ''} onClick={() => setSettingsTab(item.id)}>
              <item.icon size={16} /> {item.label}
            </button>
          ))}
        </nav>
        <div className="settings-content">

      {settingsTab === 'security' && <Suspense fallback={<span className="hint">加载安全设置…</span>}><SecuritySettings /></Suspense>}
      {settingsTab === 'announcement' && admin && <Suspense fallback={<span className="hint">加载公告管理…</span>}><AnnouncementSettings /></Suspense>}

      {settingsTab === 'about' && (
      <section className="settings-section">
        <h2><Info size={17} /> 关于与开源许可</h2>
        <p className="hint">WebTerm 的发布许可和第三方依赖说明随前端一起提供，服务器离线运行时也可以查看。</p>
        <div className="ops-toolbar"><button className="btn" disabled={licenseLoading} onClick={loadLicense}>{licenseLoading ? '加载中…' : '加载许可全文'}</button><a className="btn ghost" href="/NOTICE" target="_blank" rel="noreferrer">第三方声明</a></div>
        {(licenseText || noticeText) && <div className="ops-grid"><pre className="ops-output">{licenseText}</pre><pre className="ops-output">{noticeText}</pre></div>}
      </section>
      )}

      {settingsTab === 'appearance' && (
      <section className="settings-section">
        <h2><Palette size={17} /> 外观主题</h2>
        <div className="theme-cards">
          <button className={`theme-card ${theme === 'dark' ? 'selected' : ''}`} onClick={() => setTheme('dark')}>
            <span className="theme-swatch dark" /><span><Moon size={14} style={{ verticalAlign: -2 }} /> 深空暗色 {theme === 'dark' && <Check size={14} style={{ color: 'var(--accent)', verticalAlign: -2 }} />}</span>
          </button>
          <button className={`theme-card ${theme === 'light' ? 'selected' : ''}`} onClick={() => setTheme('light')}>
            <span className="theme-swatch light" /><span><Sun size={14} style={{ verticalAlign: -2 }} /> 明亮浅色 {theme === 'light' && <Check size={14} style={{ color: 'var(--accent)', verticalAlign: -2 }} />}</span>
          </button>
        </div>
      </section>
      )}

      {settingsTab === 'alerts' && (
      <section className="settings-section">
        <h2><Bell size={17} /> 状态告警阈值</h2>
        <form className="settings-form" onSubmit={event => { event.preventDefault(); saveThresholds({ cpu: Number(thresholdForm.cpu), memory: Number(thresholdForm.memory), disk: Number(thresholdForm.disk) }); show('告警阈值已保存') }}>
          <div className="threshold-grid">
            <label>CPU 使用率<div className="th-input"><input type="number" min="1" max="100" value={thresholdForm.cpu} onChange={e => setThresholdForm({ ...thresholdForm, cpu: e.target.value })} /> %</div></label>
            <label>内存使用率<div className="th-input"><input type="number" min="1" max="100" value={thresholdForm.memory} onChange={e => setThresholdForm({ ...thresholdForm, memory: e.target.value })} /> %</div></label>
            <label>根分区使用率<div className="th-input"><input type="number" min="1" max="100" value={thresholdForm.disk} onChange={e => setThresholdForm({ ...thresholdForm, disk: e.target.value })} /> %</div></label>
          </div>
          <div className="settings-row"><span className="hint">指标超过阈值时，顶栏铃铛与工作台将实时告警（60 秒冷却）</span><button className="btn primary"><Save size={15} /> 保存阈值</button></div>
        </form>
      </section>
      )}

      {settingsTab === 'commands' && (
      <section className="settings-section">
        <h2><Zap size={17} /> 快捷命令</h2>
        <div style={{ display: 'grid', gap: 22 }}>
          <SnippetManager scope="personal" items={snippets} onChanged={loadSnippets} />
          {admin && <SnippetManager scope="global" items={snippets} onChanged={loadSnippets} />}
        </div>
      </section>
      )}

      {settingsTab === 'ai' && (
      <section className="settings-section">
        <h2><Bot size={17} /> AI 助手</h2>
        <p className="ai-policy-note">{admin ? '管理员可使用全部全局模型，且不受平台额度限制。下方免费、VIP、SVIP 和星耀用户的设置仅对普通用户生效。' : '使用管理员为你的用户类型开放的模型，也可以添加自己的 API 配置。'}</p>
        {!admin && <AIRedeem membership={membership} />}
        {!admin && <div className="admin-panel ai-available-models">
          <h3>可用平台模型</h3>
          <QuotaDetails usage={usage} membership={membership} />
          <div className="ai-model-catalog">{platformModels.map(model => <div className="ai-model-catalog-item" key={model.id}><strong>{model.name || model.id}</strong>{model.name && <small>{model.id}</small>}<small>{model.sources.length} 个 API 来源</small></div>)}</div>
          {!platformModels.length && <p className="hint">管理员尚未为你的用户类型开放平台模型，可添加自己的 API 配置。</p>}
        </div>}
        <details className="ai-personal-section" open={!admin}>
          <summary><strong>个人自定义 API</strong><span>添加 / 管理自己的 API 配置</span></summary>
          <AIPersonalSettings onChanged={applyConfig} activeSource={source} activeProfileID={activeID} />
        </details>
        {admin && <div className="ai-admin-sections">
          <div className="admin-panel">
            <h3>API 配置</h3>
            <p className="hint">每个 API 可自定义名称、服务地址和模型。同一模型配置多个 API 时，会自动分配来源，遇到服务错误或上游额度不足时切换。</p>
            <details className="ai-global-settings" open={!globalProfiles.length}>
              <summary>添加 / 管理 API 配置 · {globalProfiles.length} 个 API</summary>
              <ConfigForm title="API 配置" scope="global" config={globalConfig} setConfig={setGlobalConfig} profiles={globalProfiles}
                onSelect={id => setGlobalConfig(profileConfig(globalProfiles.find(item => item.id === id), 'global'))}
                onNew={() => setGlobalConfig(emptyProfile('global'))} onDelete={deleteProfile}
                onSaved={async result => { setGlobalConfig(profileConfig(result, 'global')); await refreshAI() }} show={show} />
            </details>
          </div>
          <div className="admin-panel">
            <h3>用户模型与额度</h3>
            <p className="hint">分别为免费、VIP、SVIP 和星耀用户分配模型与月额度。每位用户单独计算月用量、互不共享次数，个人 API 不受平台额度限制。</p>
            <div className="ai-membership-grid">{AI_USER_TYPES.map(({ id, name }) => {
              const plan = plans.find(item => item.id === id)
              return plan ? <PlanEditor key={id} plan={plan} profiles={globalProfiles} save={savePlan} /> : <section className="ai-plan-editor ai-membership-card" aria-label={`${name}设置`} key={id}>
                <div className="ai-membership-heading"><strong>{name}模型配置</strong></div>
                <p className={adminLoading ? 'hint' : 'ai-model-error'}>{adminLoading ? '正在加载用户类型…' : adminError || `服务尚未返回${name}设置，请更新服务后重试。`}</p>
                <button type="button" className="btn sm" disabled={adminLoading} onClick={reloadAdmin}>重新加载</button>
              </section>
            })}</div>
          </div>
          <AIRedemptionCodes />
          <AIUsageRedemptionCodes />
        </div>}
      </section>
      )}

      {settingsTab === 'users' && admin && <UserManagementSettings />}

      {settingsTab === 'password' && (
      <section className="settings-section">
        <h2><KeyRound size={17} /> 账户密码</h2>
        <form className="settings-form" onSubmit={changePassword}>
          <label>当前密码<input type="password" required value={passwords.old_password} onChange={e => setPasswords({ ...passwords, old_password: e.target.value })} autoComplete="current-password" /></label>
          <label>新密码<input type="password" minLength="10" required value={passwords.new_password} onChange={e => setPasswords({ ...passwords, new_password: e.target.value })} autoComplete="new-password" /></label>
          <label>重复新密码<input type="password" minLength="10" required value={passwords.repeat} onChange={e => setPasswords({ ...passwords, repeat: e.target.value })} autoComplete="new-password" /></label>
          <div className="settings-row"><span className="hint">至少 10 位，修改后所有设备需要重新登录</span><button className="btn primary"><KeyRound size={15} /> 修改密码</button></div>
        </form>
      </section>
      )}

        </div>
      </div>
    </main>
  )
}
