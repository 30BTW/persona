import { createHash } from 'node:crypto'
import { RpcError } from '../../runtime-sdk/index.js'

const nonempty = value => typeof value === 'string' && value.length > 0
const modelIdPattern = /^~?[a-z\d][a-z\d._/:@\[\]-]*$/i

export function parseDshModels(raw) {
  const grouped = Array.isArray(raw?.groups)
  const selected = grouped ? raw.default : undefined
  const items = grouped ? raw.groups : Array.isArray(raw) ? raw : raw && typeof raw === 'object'
    ? Object.entries(raw).map(([provider, value]) => Array.isArray(value) ? { provider, models: value } : { provider, ...value })
    : []
  const list = []
  const seen = new Set()
  function add(provider, providerName, model) {
    if (!model || (!model.id && !model.name)) return
    const id = String(model.id ?? model.name)
    const key = JSON.stringify([provider, id])
    if (seen.has(key)) return
    seen.add(key)
    const isDefault = selected ? selected.provider === provider && selected.model === id : model.default === true
    const entry = { provider, providerName, id, name: String(model.name ?? model.id), default: isDefault }
    const efforts = model.reasoning?.efforts
    if (Array.isArray(efforts)) {
      entry.efforts = [...new Set(efforts.map(e => e?.id).filter(nonempty))]
      const configured = isDefault ? selected?.reasoningEffort : undefined
      const declared = model.reasoning.defaultEffort
      if (entry.efforts.includes(configured)) entry.defaultEffort = configured
      else if (entry.efforts.includes(declared)) entry.defaultEffort = declared
    }
    list.push(entry)
  }
  for (const item of items) {
    if (!item) continue
    if (Array.isArray(item.models)) {
      const provider = String(item.provider ?? item.id ?? item.name ?? 'dsh')
      const providerName = String(item.name ?? item.label ?? provider)
      for (const model of item.models) add(provider, providerName, model)
    } else {
      const provider = String(item.provider ?? item.group ?? 'dsh')
      add(provider, String(item.providerName ?? item.groupName ?? provider), item)
    }
  }

  // Persona routes by model ID, not by the optional provider field. Keep old IDs where unique.
  const counts = new Map()
  for (const m of list) counts.set(m.id, (counts.get(m.id) ?? 0) + 1)
  for (const m of list) {
    if (counts.get(m.id) === 1) continue
    let wireId = `${m.provider}/${m.id}`
    // A native ID can contain this prefix, or a combined ID can exceed Persona's wire limit.
    if (counts.has(wireId) || wireId.length > 200 || !modelIdPattern.test(wireId)) {
      const base = `dsh-${createHash('sha256').update(JSON.stringify([m.provider, m.id])).digest('hex').slice(0, 24)}`
      wireId = base
      for (let i = 1; counts.has(wireId); i++) wireId = `${base}-${i}`
    }
    counts.set(wireId, 1)
    m.wireId = wireId
  }
  return list
}

export function wireDshModel(entry) {
  const { id, wireId, name, provider, providerName, efforts, defaultEffort } = entry
  return {
    id: wireId ?? id,
    name: wireId ? `${name} (${providerName})` : name,
    provider,
    default: entry.default === true,
    ...(efforts?.length ? { efforts, effort_options: efforts.map(id => ({ id })) } : {}),
    ...(defaultEffort ? { default_effort: defaultEffort } : {}),
  }
}

export function launchersOfDshModels(parsedModels, defaultLauncher = 'dsh', agent = 'dsh', options = {}) {
  if (!parsedModels?.length) return []
  function launcher(name, models) {
    const rows = models.map(wireDshModel)
    return { name, agent, model: (rows.find(m => m.default) ?? rows[0]).name, models: rows }
  }
  const result = [launcher(defaultLauncher, parsedModels)]
  if (options !== true && options?.exposeProviderLaunchers !== true) return result
  const byProvider = new Map()
  for (const m of parsedModels) {
    if (!byProvider.has(m.provider)) byProvider.set(m.provider, [])
    byProvider.get(m.provider).push(m)
  }
  for (const [provider, models] of byProvider) {
    if (provider !== defaultLauncher) result.push(launcher(provider, models))
  }
  return result
}

function findModel(model, launcher, models, defaultLauncher, strict = false) {
  const byWire = models.find(m => m.wireId === model)
  if (byWire) return byWire
  const fromProvider = (m, provider) => m.provider === provider || m.providerName === provider
  const matching = (rows, name) => {
    const ids = rows.filter(m => m.id === name)
    return ids.length ? ids : rows.filter(m => m.name === name)
  }
  const local = launcher && launcher !== defaultLauncher && launcher !== 'dsh'
    ? matching(models.filter(m => fromProvider(m, launcher)), model) : []
  // Treat a literal slash-bearing native ID as an ID before interpreting a provider prefix.
  const direct = local.length ? local : matching(models, model)
  if (direct.length) {
    if (direct.length === 1) return direct[0]
    const preferred = direct.find(m => m.default)
    return preferred ?? (strict ? undefined : direct[0])
  }
  const cut = model.search(/[:/]/)
  if (cut < 1 || cut === model.length - 1) return
  const provider = model.slice(0, cut)
  const id = model.slice(cut + 1)
  const exact = models.filter(m => m.provider === provider)
  const qualified = matching(exact.length ? exact : models.filter(m => m.providerName === provider), id)
  return qualified.length === 1 ? qualified[0] : models.length ? undefined : { provider, id }
}

export function resolveDshModel(modelInput, launcherInput, parsedModels, defaultLauncher = 'dsh') {
  const model = String(modelInput || '').trim()
  if (!model) return null
  const entry = findModel(model, launcherInput, Array.isArray(parsedModels) ? parsedModels : [], defaultLauncher)
  return entry && { provider: entry.provider, model: entry.id }
}

export function selectDshModel({ provider, model, effort, launcher }, parsedModels, defaultLauncher = 'dsh') {
  const requested = String(model || '').trim()
  const reasoningEffort = String(effort ?? '').trim()
  if (!requested && !reasoningEffort) return null
  const entry = requested
    ? provider ? parsedModels.find(m => m.provider === provider && m.id === requested)
      : findModel(requested, launcher, parsedModels, defaultLauncher, Boolean(reasoningEffort))
    : parsedModels.find(m => m.default && (!launcher || launcher === defaultLauncher || launcher === 'dsh'
      || m.provider === launcher || m.providerName === launcher))
  if (!entry) throw new RpcError(requested ? `Unknown or ambiguous DSH model "${requested}"`
    : 'No default DSH model is available for reasoning effort', 'bad_request')
  if (reasoningEffort && !entry.efforts?.includes(reasoningEffort)) {
    throw new RpcError(`DSH model "${entry.id}" does not support reasoning effort "${reasoningEffort}"`, 'bad_request')
  }
  return { provider: entry.provider, model: entry.id, ...(reasoningEffort ? { reasoningEffort } : {}) }
}
