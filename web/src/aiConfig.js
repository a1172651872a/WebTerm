export const modelsOf = profile => profile?.models || (profile?.model ? [{ id: profile.model, reasoning_effort: profile.reasoning_effort || 'auto', quota: null }] : [])
export const quotaLabel = quota => quota == null ? '未设置' : quota === '' ? '请填写次数' : quota === -1 ? '不限额' : quota === 0 ? '停用平台 AI' : `${quota} 次 / 月`
export const quotaSourceLabel = source => ({ model: '平台月额度', plan: '平台月额度', account: '平台月额度', personal: '个人 API', admin: '管理员' }[source] || '未配置')

export function reasoningChoices(model = '') {
  const name = model.toLowerCase()
  if (name.includes('glm-5.3') || name.includes('glm-5.2')) return [['auto', '自动'], ['low', '低'], ['high', '高'], ['max', '极致']]
  if (/glm-(4\.[567]|5(?:\.[01])?)(?:\D|$)/.test(name)) return [['auto', '自动'], ['on', '开启推理'], ['off', '关闭推理']]
  if (name.includes('deepseek')) return [['auto', '自动'], ['off', '关闭推理'], ['low', '低'], ['high', '高'], ['max', '极致']]
  if (name.includes('qwen3')) return [['auto', '自动'], ['off', '关闭推理'], ['low', '低'], ['medium', '中'], ['high', '高'], ['max', '极致']]
  if (name.includes('gpt-5') || /(^|\/)o[134](?:-|$)/.test(name)) return [['auto', '自动'], ['low', '低'], ['medium', '中'], ['high', '高'], ...(name.includes('gpt-5.2') ? [['xhigh', '极高']] : [])]
  return [['auto', '自动']]
}
