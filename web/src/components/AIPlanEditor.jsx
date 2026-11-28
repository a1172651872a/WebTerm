import { useEffect, useRef, useState } from 'react'
import { Check, LoaderCircle } from 'lucide-react'
import { useApp } from '../store.jsx'
import { quotaLabel } from '../aiConfig'
import { groupPlatformModels, modelReferences } from '../aiModelGroups'
import { QuotaField } from './AIQuota.jsx'
import { membershipName } from '../aiMembership'

const sortedModels = models => [...models].sort((a, b) => JSON.stringify([a.model_id, a.profile_id]).localeCompare(JSON.stringify([b.model_id, b.profile_id])))

function editablePlan(plan, groups) {
  return {
    id: plan.id,
    name: membershipName(plan.id),
    quota: plan.quota ?? 0,
    models: sortedModels(modelReferences(groups, plan.restrict_models ? (plan.models || []).map(item => item.model_id) : groups.map(item => item.id))),
    restrict_models: true,
  }
}

export function PlanEditor({ plan, profiles, save }) {
  const { toast: show } = useApp()
  const groups = groupPlatformModels(profiles)
  const [draft, setDraft] = useState(() => editablePlan(plan, groups))
  const [busy, setBusy] = useState(false)
  const dirty = useRef(false)
  // A refresh may replace every object without changing this user's type.
  // Keep unsaved edits when another type or an API configuration is saved.
  const signature = JSON.stringify(editablePlan(plan, groups))
  const availability = JSON.stringify(groups.map(model => ({ id: model.id, sources: model.sources.map(source => ({ profile_id: source.profile_id })).sort((a, b) => a.profile_id.localeCompare(b.profile_id)) })))
  useEffect(() => { if (!dirty.current) setDraft(JSON.parse(signature)) }, [signature])
  useEffect(() => {
    const currentGroups = JSON.parse(availability)
    setDraft(current => {
      const models = sortedModels(modelReferences(currentGroups, current.models.map(item => item.model_id)))
      return JSON.stringify(models) === JSON.stringify(sortedModels(current.models)) ? current : { ...current, models }
    })
  }, [availability])
  const set = (key, value) => { dirty.current = true; setDraft(current => ({ ...current, [key]: value })) }
  const selected = modelID => draft.models.some(item => item.model_id === modelID)
  const toggle = (model, checked) => {
    const remaining = draft.models.filter(item => item.model_id !== model.id)
    set('models', checked ? [...remaining, ...modelReferences([model], [model.id])] : remaining)
  }
  const validQuota = Number.isInteger(draft.quota) && draft.quota >= -1 && draft.quota <= 1000000
  async function submit(event) {
    event.preventDefault()
    if (busy || !validQuota) return
    setBusy(true)
    try {
      const next = { ...draft, models: modelReferences(groups, draft.models.map(item => item.model_id)) }
      await save(next)
      dirty.current = false
      setDraft(next)
      show(`${draft.name}设置已保存`)
    } catch (err) { show(err.message, true) }
    finally { setBusy(false) }
  }
  return <section className={`ai-plan-editor ai-membership-card ai-membership-${draft.id}`} aria-label={`${draft.name}设置`}>
    <div className="ai-membership-heading"><strong>{draft.name}模型配置</strong><span>{quotaLabel(draft.quota)} · {new Set(draft.models.map(item => item.model_id)).size} 个可用模型</span></div>
    <form className="settings-form ai-plan-form" onSubmit={submit}>
      <QuotaField label={`${draft.name}额度`} value={draft.quota} onChange={value => set('quota', value)} allowInherit={false} disabled={busy} />
      <p className="hint">{draft.quota === '' ? '请填写每位用户的月额度。' : draft.quota === -1 ? `每位${draft.name}均不限平台额度。` : draft.quota === 0 ? `每位${draft.name}的平台模型额度为 0，个人 API 仍可使用。` : `每位${draft.name}每月各自享有 ${draft.quota} 次，用户之间不共享次数。`}</p>
      <div className="ai-plan-models">
        <strong>可用模型</strong>
        {groups.map(model => <label className="ai-check-label ai-model-grant" key={model.id}>
          <input type="checkbox" disabled={busy} aria-label={`${draft.name}授权模型${model.id}`} checked={selected(model.id)} onChange={event => toggle(model, event.target.checked)} />
          <span><strong>{model.name || model.id}</strong>{model.name && <small>{model.id}</small>}<small>{model.sources.length} 个 API · {model.sources.map(source => source.name).join('、')}</small></span>
        </label>)}
        {!groups.length && <p className="hint">先在“API 配置”中添加服务和模型，再为{draft.name}勾选可用模型。</p>}
        {!draft.models.length && groups.length > 0 && <p className="hint">暂未开放平台模型，个人 API 仍可使用。</p>}
      </div>
      <div className="settings-row"><span className="hint">同名模型的 API 自动分配</span><button className="btn primary" aria-label={`保存${draft.name}设置`} disabled={busy || !validQuota}>{busy ? <LoaderCircle className="spin" size={15} /> : <Check size={15} />} 保存设置</button></div>
    </form>
  </section>
}
