import { modelsOf } from './aiConfig'

export function groupPlatformModels(profiles) {
  const grouped = new Map()
  for (const profile of profiles) {
    for (const model of modelsOf(profile)) {
      if (!grouped.has(model.id)) grouped.set(model.id, { id: model.id, name: model.name || '', sources: [] })
      const item = grouped.get(model.id)
      if (!item.name && model.name) item.name = model.name
      item.sources.push({ profile_id: profile.id, name: profile.name })
    }
  }
  return [...grouped.values()].sort((a, b) => a.id.localeCompare(b.id))
}

export function modelReferences(groups, modelIDs) {
  const selected = new Set(modelIDs)
  return groups.filter(model => selected.has(model.id)).flatMap(model => model.sources.map(source => ({ profile_id: source.profile_id, model_id: model.id })))
}
