import { useEffect, useId, useState } from 'react'
import { Bot, LoaderCircle, Plus, RefreshCw, Save, Trash2 } from 'lucide-react'
import { api } from '../api'
import { modelsOf, reasoningChoices } from '../aiConfig'
import useReadTask from '../useReadTask'

const providers = {
  custom: { label: '自定义', url: '', models: [] },
  openai: { label: 'OpenAI', url: 'https://api.openai.com/v1', models: ['gpt-5.2', 'gpt-5-mini', 'o4-mini'] },
  deepseek: { label: 'DeepSeek', url: 'https://api.deepseek.com/v1', models: ['deepseek-chat', 'deepseek-reasoner'] },
  qwen: { label: '通义千问', url: 'https://dashscope.aliyuncs.com/compatible-mode/v1', models: ['qwen-max', 'qwen-plus', 'qwen3-max', 'qwen3-235b-a22b'] },
  glm: { label: '智谱 GLM', url: 'https://open.bigmodel.cn/api/paas/v4', models: ['glm-5.3-flash', 'glm-5.2', 'glm-4.6', 'glm-4.5-air'] },
  kimi: { label: 'Kimi', url: 'https://api.moonshot.cn/v1', models: ['kimi-k2.5', 'moonshot-v1-128k', 'moonshot-v1-32k'] },
  gemini: { label: 'Gemini', url: 'https://generativelanguage.googleapis.com/v1beta/openai', models: ['gemini-3-pro-preview', 'gemini-2.5-pro', 'gemini-2.5-flash'] },
  claude: { label: 'Claude', url: 'https://api.anthropic.com/v1', models: ['claude-opus-4-1', 'claude-sonnet-4-5', 'claude-haiku-4-5'] },
  openrouter: { label: 'OpenRouter', url: 'https://openrouter.ai/api/v1', models: ['openai/gpt-5', 'deepseek/deepseek-r1', 'anthropic/claude-sonnet-4.5'] },
  ollama: { label: 'Ollama', url: 'http://127.0.0.1:11434/v1', models: ['qwen3', 'deepseek-r1', 'llama3.3'] },
  siliconflow: { label: '硅基流动', url: 'https://api.siliconflow.cn/v1', models: ['deepseek-ai/DeepSeek-V3', 'Qwen/Qwen3-235B-A22B', 'Pro/deepseek-ai/DeepSeek-R1'] },
  volcengine: { label: '火山引擎', url: 'https://ark.cn-beijing.volces.com/api/v3', models: ['doubao-seed-1-6-250615', 'doubao-1-5-pro-32k'] },
  minimax: { label: 'MiniMax', url: 'https://api.minimaxi.com/v1', models: ['MiniMax-M1', 'MiniMax-Text-01'] },
  hunyuan: { label: '腾讯混元', url: 'https://api.hunyuan.cloud.tencent.com/v1', models: ['hunyuan-turbos', 'hunyuan-pro'] },
  mistral: { label: 'Mistral', url: 'https://api.mistral.ai/v1', models: ['mistral-large-latest', 'magistral-medium-latest'] },
  groq: { label: 'Groq', url: 'https://api.groq.com/openai/v1', models: ['llama-3.3-70b-versatile', 'openai/gpt-oss-120b'] },
  xai: { label: 'xAI', url: 'https://api.x.ai/v1', models: ['grok-4', 'grok-3-mini'] },
}

export const emptyProfile = (scope = 'personal') => ({ id: '', name: '', url: '', models: [{ id: '', name: '', reasoning_effort: 'auto', quota: null }], api_key: '', scope })

function resolvedURL(raw) {
  try {
    const url = new URL(raw.trim())
    if (!['http:', 'https:'].includes(url.protocol)) return ''
    let path = url.pathname.replace(/\/+$/, '')
    if (!path.endsWith('/chat/completions')) path = (path || '/v1') + '/chat/completions'
    url.pathname = path
    return url.toString()
  } catch { return '' }
}

function baseURL(raw) {
  try {
    const url = new URL(raw.trim())
    url.pathname = url.pathname.replace(/\/chat\/completions\/?$/, '') || '/'
    return url.toString()
  } catch { return raw }
}

function isFullURL(raw) {
  try { return new URL(raw.trim()).pathname.replace(/\/+$/, '').endsWith('/chat/completions') }
  catch { return false }
}

export const profileConfig = (profile, scope) => (profile ? { ...profile, models: modelsOf(profile), api_key: '', scope } : emptyProfile(scope))

export default function ConfigForm({ title, scope, config, setConfig, profiles, onSelect, onNew, onDelete, onSaved, show }) {
  const [busy, setBusy] = useState(false)
  const [discovering, setDiscovering] = useState(false)
  const [models, setModels] = useState([])
  const [provider, setProvider] = useState('custom')
  const [addressMode, setAddressMode] = useState('base')
  const set = (key, value) => setConfig(current => ({ ...current, [key]: value }))
  const listID = useId()
  const configuredModels = config.models || []
  const discovery = useReadTask(`${scope}:${config.id}:${config.url}`)
  useEffect(() => { setModels([]); setDiscovering(false) }, [scope, config.id, config.url])
  const updateModel = (index, patch) => set('models', configuredModels.map((model, i) => i === index ? { ...model, ...patch } : model))
  const addModel = (id = '') => {
    if (id && configuredModels.some(model => model.id === id)) { show('该模型已在此配置中'); return }
    set('models', [...configuredModels, { id, name: '', reasoning_effort: 'auto', quota: null }])
  }

  useEffect(() => {
    const normalized = baseURL(config.url || '').replace(/\/$/, '')
    setProvider(Object.entries(providers).find(([, item]) => item.url === normalized)?.[0] || 'custom')
  }, [config.url])

  async function save(event) {
    event.preventDefault()
    if (busy) return
    setBusy(true)
    try {
      const result = await api(scope === 'global' ? '/ai/global' : '/ai/config', {
        method: 'PUT',
        body: { id: config.id, name: config.name, url: config.url, models: configuredModels.map(({ id, name, reasoning_effort }) => ({ id, name, reasoning_effort, quota: null })), api_key: config.api_key, ...(scope === 'personal' ? { source: 'personal' } : {}) },
      })
      await onSaved(result)
      show(`${title}已保存`)
    } catch (err) { show(err.message, true) }
    finally { setBusy(false) }
  }

  async function discover() {
    setDiscovering(true)
    await discovery.run(signal => api('/ai/models', { method: 'POST', signal, body: { scope, profile_id: config.id, url: config.url, api_key: config.api_key } }), result => {
      setModels(result.models || [])
      show(result.models.length ? `已获取 ${result.models.length} 个模型，可添加到当前配置` : '接口未返回可用模型，请手动填写')
      setDiscovering(false)
    }, err => { show(err.message, true); setDiscovering(false) })
  }

  function changeProvider(value) {
    setProvider(value)
    const next = providers[value]
    if (next.url) { set('url', next.url); setAddressMode('base') }
    if (!configuredModels[0]?.id && next.models?.length) updateModel(0, { id: next.models[0], reasoning_effort: 'auto' })
  }

  function changeAddressMode(mode) {
    setAddressMode(mode)
    if (!config.url) return
    set('url', mode === 'full' ? resolvedURL(config.url) || config.url : baseURL(config.url))
  }

  const preview = resolvedURL(config.url)
  const selectedAddressMode = isFullURL(config.url || '') ? 'full' : addressMode
  const modelOptions = [...new Set([...(providers[provider]?.models || []), ...models])]
  return (
    <form className="settings-form" aria-label={title} onSubmit={save}>
      <div className="settings-title"><Bot size={18} /><div><strong>{title}</strong><small>填写服务地址、密钥和模型，支持 OpenAI 兼容服务</small></div></div>
      <div className="profile-toolbar">
        <label>已保存配置
          <select aria-label={`${title}选择`} value={config.id || ''} onChange={event => onSelect(event.target.value)} disabled={busy}>
            <option value="">新配置（未保存）</option>
            {profiles.map(profile => <option key={profile.id} value={profile.id}>{profile.name} · {modelsOf(profile).length} 个模型</option>)}
          </select>
        </label>
        <div className="profile-toolbar-actions">
          <button type="button" className="btn" onClick={onNew} disabled={busy}><Plus size={14} /> 新建</button>
          {config.id && onDelete && <button type="button" className="icon-btn danger" title="删除当前配置" onClick={() => onDelete(config.id)} disabled={busy}><Trash2 size={15} /></button>}
        </div>
      </div>
      <label>配置名称<input required maxLength="80" value={config.name || ''} onChange={e => set('name', e.target.value)} placeholder={scope === 'global' ? '例如：公司 GLM' : '例如：我的 DeepSeek'} /></label>
      <label>服务商<select value={provider} onChange={e => changeProvider(e.target.value)}>{Object.entries(providers).map(([id, item]) => <option key={id} value={id}>{item.label}</option>)}</select></label>
      <div className="field-label">地址类型</div>
      <div className="segmented">
        <button type="button" className={selectedAddressMode === 'base' ? 'selected' : ''} onClick={() => changeAddressMode('base')}>基础地址</button>
        <button type="button" className={selectedAddressMode === 'full' ? 'selected' : ''} onClick={() => changeAddressMode('full')}>完整地址</button>
      </div>
      <label>请求地址<input type="url" required value={config.url || ''} onChange={e => set('url', e.target.value)} placeholder={selectedAddressMode === 'base' ? 'https://api.example.com/v1' : 'https://api.example.com/v1/chat/completions'} /></label>
      {preview && <div className="endpoint-preview"><span>实际请求地址</span><code>{preview}</code></div>}
      <label>API 密钥<input type="password" value={config.api_key || ''} onChange={e => set('api_key', e.target.value)} placeholder={config.has_key ? '已保存，留空保持不变' : 'sk-...（本地服务可留空）'} autoComplete="off" /></label>
      <div className="ai-model-list-heading"><strong>模型清单 · {configuredModels.length} / 50</strong><div><button type="button" className="btn" onClick={discover} disabled={discovering || !config.url}>{discovering ? <LoaderCircle size={14} className="spin" /> : <RefreshCw size={14} />} 获取模型</button><button type="button" className="btn" onClick={() => addModel()} disabled={configuredModels.length >= 50}><Plus size={14} /> 添加模型</button></div></div>
      <datalist id={listID}>{modelOptions.map(model => <option key={model} value={model} />)}</datalist>
      {modelOptions.length > 0 && <select aria-label="添加预设或已发现模型" value="" onChange={e => addModel(e.target.value)} disabled={configuredModels.length >= 50}><option value="">添加预设或已发现模型</option>{modelOptions.map(model => <option key={model} value={model}>{model}</option>)}</select>}
      <div className="ai-config-models">{configuredModels.map((model, index) => <div className="ai-config-model" key={index}>
        <div className="ai-model-fields"><label>模型 ID<input aria-label={`模型 ${index + 1} ID`} required maxLength="200" value={model.id} list={listID} onChange={e => updateModel(index, { id: e.target.value, reasoning_effort: 'auto' })} placeholder="服务商模型 ID" /></label>
          <label>显示名称<input aria-label={`模型 ${index + 1} 显示名称`} maxLength="80" value={model.name || ''} onChange={e => updateModel(index, { name: e.target.value })} placeholder="可选" /></label>
          <label>思考配置<select aria-label={`模型 ${index + 1} 思考配置`} value={model.reasoning_effort || 'auto'} onChange={e => updateModel(index, { reasoning_effort: e.target.value })}>{reasoningChoices(model.id).map(([value, label]) => <option key={value} value={value}>{label}</option>)}</select></label>
          <button type="button" className="icon-btn danger" title={`移除模型 ${index + 1}`} aria-label={`移除模型 ${index + 1}`} disabled={configuredModels.length === 1} onClick={() => set('models', configuredModels.filter((_, i) => i !== index))}><Trash2 size={15} /></button>
        </div>
      </div>)}</div>
      <div className="settings-row"><span className="hint">密钥在服务器加密保存，永不明文返回</span><button className="btn primary" disabled={busy || !config.name.trim()}>{busy ? <LoaderCircle size={15} className="spin" /> : <Save size={15} />} 保存配置</button></div>
    </form>
  )
}
