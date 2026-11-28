import { useState } from 'react'
import { LoaderCircle } from 'lucide-react'
import { api } from '../api'
import { useApp } from '../store.jsx'
import useResource from '../useResource'
import ConfigForm, { emptyProfile, profileConfig } from './AIConfigForm.jsx'

export default function AIPersonalSettings({ onChanged, enabled = true, activeSource, activeProfileID }) {
  const { toast: show } = useApp()
  const [config, setConfig] = useState(emptyProfile())
  const [profiles, setProfiles] = useState([])
  const [activeID, setActiveID] = useState('')
  const [loaded, setLoaded] = useState(false)
  const [activating, setActivating] = useState(false)
  const currentID = activeSource == null ? activeID : activeSource === 'personal' ? activeProfileID : ''

  function apply(data) {
    const items = data.personal_profiles || []
    setProfiles(items)
    setActiveID(data.source === 'personal' ? data.active_config_id || '' : '')
    setConfig(current => profileConfig(items.find(item => item.id === (data.source === 'personal' ? data.active_config_id : current.id)) || items[0], 'personal'))
    setLoaded(true)
  }

  const { loading, error, reload } = useResource('/ai/config', null, { enabled, onData: apply, onError: err => show(err.message, true) })

  async function saved(data) {
    apply(data)
    await onChanged?.(data)
  }

  async function remove(id) {
    if (!window.confirm('删除这个个人 API 配置？')) return
    try {
      await api(`/ai/config/${id}`, { method: 'DELETE' })
      const data = await reload()
      if (data) await onChanged?.(data)
      show('个人 API 配置已删除')
    } catch (err) { show(err.message, true) }
  }

  async function activate() {
    setActivating(true)
    try {
      await saved(await api('/ai/config', { method: 'PUT', body: { source: 'personal', profile_id: config.id } }))
      show('已使用此个人 API 配置')
    } catch (err) { show(err.message, true) }
    finally { setActivating(false) }
  }

  if (!loaded) return <div className="ai-personal-settings">{loading ? <p className="hint"><LoaderCircle size={15} className="spin" /> 正在加载个人 API 配置…</p> : <div className="ai-model-error">{error || '暂时无法读取个人配置'}<button type="button" className="btn sm" onClick={reload}>重试</button></div>}</div>

  return <div className="ai-personal-settings">
    <p className="hint">添加自己的服务地址、API 密钥和模型，仅自己可见。个人 API 不受平台用量限制，服务商额度仍适用。</p>
    <ConfigForm title="个人 API 配置" scope="personal" config={config} setConfig={setConfig} profiles={profiles}
      onSelect={id => setConfig(profileConfig(profiles.find(item => item.id === id), 'personal'))}
      onNew={() => setConfig(emptyProfile())} onDelete={remove} onSaved={saved} show={show} />
    {config.id && <div className="profile-activate">
      <span>{currentID === config.id ? '当前正在使用此个人配置' : '可将此配置设为 AI 助手的默认配置'}</span>
      <button type="button" className="btn sm" onClick={activate} disabled={activating || currentID === config.id}>{activating ? '正在切换…' : '使用此配置'}</button>
    </div>}
  </div>
}
