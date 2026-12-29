import {
  chmodSync,
  closeSync,
  constants,
  existsSync,
  fchmodSync,
  lstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  renameSync,
  unlinkSync,
  writeFileSync,
} from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { randomBytes } from 'node:crypto'
import { homedir } from 'node:os'

export const MODELS_SCHEMA_URL = 'https://pi.dev/schemas/models.schema.json'

export const DEFAULT_MAX_TOKENS = 65536

// Pi 1.6.0 calculateCost reads model.cost.tiers and the four rate fields;
// models without a cost object throw TypeError on every completed response.
export const DEFAULT_MODEL_COST = Object.freeze({
  input: 0,
  output: 0,
  cacheRead: 0,
  cacheWrite: 0,
})

const EFFORT_LEVELS = ['low', 'medium', 'high', 'xhigh', 'max']

const ENV_REF_PATTERN = /^\$[A-Za-z_][A-Za-z0-9_]*$|^\$\{[A-Za-z_][A-Za-z0-9_]*\}$/
const ENV_NAME_PATTERN = /\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)/g
const RESERVED_PROVIDER_KEYS = new Set(['__proto__', 'constructor', 'prototype'])
const CHILD_PROVIDER_FIELDS = ['name', 'baseUrl', 'api', 'apiKey', 'authHeader', 'compat', 'models']

function isPlainObject(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function hasOwn(object, key) {
  return object !== null && typeof object === 'object' && Object.hasOwn(object, key)
}

function collectEnvNames(value, names, seen) {
  if (typeof value === 'string') {
    for (const match of value.matchAll(ENV_NAME_PATTERN)) {
      const name = match[1] || match[2]
      if (name && !seen.has(name)) {
        seen.add(name)
        names.push(name)
      }
    }
    return
  }
  if (Array.isArray(value)) {
    for (const item of value) collectEnvNames(item, names, seen)
    return
  }
  if (isPlainObject(value)) {
    for (const child of Object.values(value)) collectEnvNames(child, names, seen)
  }
}

export function projectProviderForChild(provider, {
  baseUrl = undefined,
  apiKey = undefined,
  includeHeaders = false,
} = {}) {
  if (!isPlainObject(provider)) {
    throw invalidConfig('provider config must be an object')
  }
  const projected = Object.create(null)
  const fields = includeHeaders ? [...CHILD_PROVIDER_FIELDS, 'headers'] : CHILD_PROVIDER_FIELDS
  for (const field of fields) {
    if (hasOwn(provider, field) && provider[field] !== undefined) {
      projected[field] = provider[field]
    }
  }
  // Model-level custom headers are rejected by normalizeProviderConfig, but
  // strip them here too so an unnormalized caller can never smuggle them into
  // child files in the header-free projection.
  if (!includeHeaders && Array.isArray(provider.models)) {
    projected.models = provider.models.map((model) => {
      if (!isPlainObject(model) || !hasOwn(model, 'headers')) return model
      const stripped = { ...model }
      delete stripped.headers
      return stripped
    })
  }
  if (baseUrl !== undefined) projected.baseUrl = baseUrl
  if (apiKey !== undefined) projected.apiKey = apiKey
  return projected
}

export function projectProvidersForChild(providers, options = {}) {
  if (!isPlainObject(providers)) {
    throw invalidConfig('providerConfig must contain a providers object')
  }
  const projected = Object.create(null)
  for (const [providerId, provider] of Object.entries(providers)) {
    if (RESERVED_PROVIDER_KEYS.has(providerId)) {
      throw invalidConfig(`reserved provider key "${providerId}" is not allowed`)
    }
    projected[providerId] = projectProviderForChild(provider, options)
  }
  return projected
}

function deepClone(value) {
  return JSON.parse(JSON.stringify(value))
}

function positiveInteger(value) {
  return Number.isInteger(value) && value > 0 ? value : undefined
}

function invalidConfig(message) {
  const error = new Error(message)
  error.code = 'invalid_provider_config'
  return error
}

function validCostRate(value) {
  return typeof value === 'number' && Number.isFinite(value) ? value : 0
}

export function normalizeModelCost(cost) {
  const source = isPlainObject(cost) ? cost : {}
  const normalized = {
    input: validCostRate(source.input),
    output: validCostRate(source.output),
    cacheRead: validCostRate(source.cacheRead),
    cacheWrite: validCostRate(source.cacheWrite),
  }
  if (Array.isArray(source.tiers)) {
    normalized.tiers = deepClone(source.tiers)
  }
  return normalized
}

export function effortsForModel(modelSpec) {
  if (!modelSpec || modelSpec.reasoning !== true) return []
  const map = modelSpec.thinkingLevelMap
  return EFFORT_LEVELS.filter((level) => {
    if (level === 'xhigh' || level === 'max') {
      return Object.hasOwn(map ?? {}, level) && map[level] != null
    }
    return map?.[level] !== null
  })
}

function packResolved(providerId, modelId, spec) {
  return {
    provider: providerId,
    modelId: spec.id || modelId,
    fullId: `${providerId}/${spec.id || modelId}`,
    spec,
    efforts: effortsForModel(spec),
  }
}

export function resolveModelSpec(providerConfig, rawModel, { preferredProvider } = {}) {
  const providers = providerConfig?.providers
  if (!providers || typeof rawModel !== 'string' || rawModel.length === 0) return null

  const slash = rawModel.indexOf('/')
  let providerId
  let modelId
  if (slash >= 0 && hasOwn(providers, rawModel.slice(0, slash))) {
    providerId = rawModel.slice(0, slash)
    modelId = rawModel.slice(slash + 1)
  } else {
    // Bare ids may themselves contain slashes, e.g. "namespace/model-name".
    modelId = rawModel
  }

  if (providerId) {
    const provider = providers[providerId]
    const spec = provider?.models?.find((model) => model?.id === modelId)
    return spec ? packResolved(providerId, modelId, spec) : null
  }

  const matches = []
  for (const [pid, provider] of Object.entries(providers)) {
    for (const spec of provider?.models ?? []) {
      if (spec?.id === modelId) matches.push([pid, spec])
    }
  }
  if (matches.length === 0) return null
  const preferred =
    (typeof preferredProvider === 'string' && matches.find(([pid]) => pid === preferredProvider)) ||
    matches[0]
  return packResolved(preferred[0], modelId, preferred[1])
}

export function validateEffort(spec, effort) {
  return typeof effort === 'string' && effortsForModel(spec).includes(effort)
}

function findCatalogDefault(providerConfig) {
  const providers = providerConfig?.providers
  if (!isPlainObject(providers)) return null
  let first = null
  for (const [providerId, provider] of Object.entries(providers)) {
    if (!isPlainObject(provider) || !Array.isArray(provider.models)) continue
    for (const spec of provider.models) {
      if (!isPlainObject(spec) || typeof spec.id !== 'string') continue
      const resolved = packResolved(providerId, spec.id, spec)
      if (spec.default === true) return resolved
      if (!first) first = resolved
    }
  }
  return first
}

export function buildLauncherModels(providerConfig, { defaultModel, preferredProvider } = {}) {
  const resolvedDefault = defaultModel
    ? resolveModelSpec(providerConfig, defaultModel, { preferredProvider })
    : findCatalogDefault(providerConfig)
  const defaultFullId = resolvedDefault?.fullId ?? null

  const launcherModels = []
  for (const [providerId, provider] of Object.entries(providerConfig?.providers ?? {})) {
    for (const spec of provider?.models ?? []) {
      if (!spec || typeof spec.id !== 'string') continue
      const fullId = `${providerId}/${spec.id}`
      const entry = {
        id: fullId,
        name: typeof spec.name === 'string' && spec.name ? spec.name : spec.id,
        default: fullId === defaultFullId,
        efforts: effortsForModel(spec),
      }
      if (typeof spec.defaultEffort === 'string' && entry.efforts.includes(spec.defaultEffort)) {
        entry.default_effort = spec.defaultEffort
      }
      launcherModels.push(entry)
    }
  }
  return launcherModels
}

export function extractProviderEnvNames(providerConfig, providerId) {
  const providers = providerConfig?.providers
  if (!providers || typeof providers !== 'object') return []

  const ids =
    providerId !== undefined && providerId !== null
      ? [providerId]
      : Object.keys(providers)

  const names = []
  const seen = new Set()
  for (const id of ids) {
    if (!hasOwn(providers, id)) continue
    const provider = providers[id]
    if (!isPlainObject(provider)) continue
    collectEnvNames(provider.apiKey, names, seen)
    collectEnvNames(provider.headers, names, seen)
    if (Array.isArray(provider.models)) {
      for (const model of provider.models) {
        if (isPlainObject(model)) collectEnvNames(model.headers, names, seen)
      }
    }
  }
  return names
}

export function assertSafeApiKey(apiKey) {
  if (typeof apiKey !== 'string' || apiKey.length === 0) {
    const error = new Error('models.json apiKey must be a non-empty $ENV_VAR reference')
    error.code = 'unsafe_api_key'
    throw error
  }
  if (!ENV_REF_PATTERN.test(apiKey.trim())) {
    const error = new Error('Refusing to write a literal apiKey: use a $ENV_VAR reference')
    error.code = 'unsafe_api_key'
    throw error
  }
  // A pure $VAR/${VAR} reference names an environment variable, never a
  // literal secret; variable names themselves may contain words like BEARER.
  return true
}

function assertSafeProviderConfig(providerConfig) {
  const providers = providerConfig?.providers
  if (!providers || typeof providers !== 'object') {
    throw invalidConfig('providerConfig must contain a providers object')
  }
  for (const [providerId, provider] of Object.entries(providers)) {
    if (RESERVED_PROVIDER_KEYS.has(providerId)) {
      throw invalidConfig(`reserved provider key "${providerId}" is not allowed`)
    }
    if (isPlainObject(provider) && hasOwn(provider, 'apiKey')) {
      assertSafeApiKey(provider.apiKey)
    }
  }
}

function agentDirFromEnv(env, agentDir) {
  if (typeof agentDir === 'string' && agentDir.length > 0) return agentDir
  const configured = typeof env.PI_CODING_AGENT_DIR === 'string' ? env.PI_CODING_AGENT_DIR.trim() : ''
  if (configured === '~') return homedir()
  if (configured.startsWith('~/') || configured.startsWith('~\\')) {
    return join(homedir(), ...configured.slice(2).split(/[\\/]+/).filter(Boolean))
  }
  return configured || join(homedir(), '.pi', 'agent')
}

function readModelsFile(file) {
  let raw
  try {
    raw = readFileSync(file, 'utf8')
  } catch (error) {
    const wrapped = new Error(`cannot read models config ${file}: ${error?.message ?? error}`)
    wrapped.code = 'models_file_unreadable'
    throw wrapped
  }
  let parsed
  try {
    parsed = JSON.parse(raw)
  } catch (error) {
    const errorType = error?.name === 'SyntaxError' ? 'SyntaxError' : 'JSON parse error'
    const wrapped = new Error(`invalid JSON in models config ${file}: ${errorType}`)
    wrapped.code = 'invalid_models_file'
    throw wrapped
  }
  return normalizeProviderConfig(parsed)
}

export function normalizeProviderConfig(rawConfig, { maxTokens } = {}) {
  if (!isPlainObject(rawConfig) || !isPlainObject(rawConfig.providers)) {
    throw invalidConfig('providerConfig must be an object with a providers object')
  }

  const tokenLimit = positiveInteger(maxTokens)
  const providers = Object.create(null)
  for (const [providerId, rawProvider] of Object.entries(rawConfig.providers)) {
    if (RESERVED_PROVIDER_KEYS.has(providerId)) {
      throw invalidConfig(`reserved provider key "${providerId}" is not allowed`)
    }
    if (!isPlainObject(rawProvider)) {
      throw invalidConfig(`provider "${providerId}" must be an object`)
    }
    const provider = deepClone(rawProvider)
    if (hasOwn(provider, 'apiKey')) assertSafeApiKey(provider.apiKey)
    if (!Array.isArray(provider.models)) {
      throw invalidConfig(`provider "${providerId}" must contain a models array`)
    }
    provider.models = provider.models.map((model, index) => {
      if (!isPlainObject(model)) {
        throw invalidConfig(`provider "${providerId}" model ${index} must be an object`)
      }
      if (typeof model.id !== 'string' || model.id.trim().length === 0) {
        throw invalidConfig(`provider "${providerId}" model ${index} must have a non-empty string id`)
      }
      if (hasOwn(model, 'headers') && model.headers !== undefined) {
        throw invalidConfig(
          `provider "${providerId}" model "${model.id}" custom headers are not supported; configure headers at the provider level`,
        )
      }
      const normalizedModel = deepClone(model)
      normalizedModel.cost = normalizeModelCost(model.cost)
      if (tokenLimit !== undefined && !positiveInteger(normalizedModel.maxTokens)) {
        normalizedModel.maxTokens = tokenLimit
      }
      return normalizedModel
    })
    providers[providerId] = provider
  }

  const config = deepClone(rawConfig)
  config.providers = providers
  if (typeof config.$schema !== 'string' || config.$schema.length === 0) {
    config.$schema = MODELS_SCHEMA_URL
  }
  return config
}

export function loadProviderConfig({
  providerConfig,
  modelsFile,
  agentDir,
  env = process.env,
} = {}) {
  if (providerConfig !== undefined && providerConfig !== null) {
    return normalizeProviderConfig(providerConfig)
  }
  if (typeof modelsFile === 'string' && modelsFile.length > 0) {
    return readModelsFile(modelsFile)
  }
  const dir = agentDirFromEnv(env ?? process.env, agentDir)
  const defaultFile = join(dir, 'models.json')
  if (!existsSync(defaultFile)) {
    return { $schema: MODELS_SCHEMA_URL, providers: Object.create(null) }
  }
  return readModelsFile(defaultFile)
}

function unsafeAgentDir(message) {
  const error = new Error(message)
  error.code = 'unsafe_agent_dir'
  return error
}

function lstatOrNull(path) {
  try {
    return lstatSync(path)
  } catch (error) {
    if (error?.code === 'ENOENT' || error?.code === 'ENOTDIR') return null
    throw error
  }
}

function assertSafeAgentDirTarget(agentDir) {
  let cursor = resolve(agentDir)
  while (true) {
    const st = lstatOrNull(cursor)
    if (st) {
      if (st.isSymbolicLink() || !st.isDirectory()) {
        throw unsafeAgentDir(`refusing to write runtime agent directory through symlink or non-directory: ${cursor}`)
      }
      return
    }
    const up = dirname(cursor)
    if (up === cursor) return
    cursor = up
  }
}

export function writeRuntimeAgentDir({ agentDir, providerConfig } = {}) {
  if (typeof agentDir !== 'string' || agentDir.length === 0) {
    throw new TypeError('writeRuntimeAgentDir requires an agentDir path')
  }
  assertSafeProviderConfig(providerConfig)
  const normalizedConfig = normalizeProviderConfig(providerConfig)

  assertSafeAgentDirTarget(agentDir)
  mkdirSync(agentDir, { recursive: true, mode: 0o700 })
  const dirStat = lstatOrNull(agentDir)
  if (!dirStat || dirStat.isSymbolicLink() || !dirStat.isDirectory()) {
    throw unsafeAgentDir(`refusing to use symlink or non-directory agentDir: ${agentDir}`)
  }
  chmodSync(agentDir, 0o700)

  const target = join(agentDir, 'models.json')
  const targetStat = lstatOrNull(target)
  if (targetStat && (targetStat.isSymbolicLink() || !targetStat.isFile() || targetStat.nlink > 1)) {
    throw unsafeAgentDir(`refusing to overwrite symlink, hardlink, or non-regular file: ${target}`)
  }

  const tmp = join(
    agentDir,
    `.models.json.${process.pid}.${randomBytes(6).toString('hex')}.tmp`,
  )
  let fd
  try {
    fd = openSync(
      tmp,
      constants.O_WRONLY | constants.O_CREAT | constants.O_EXCL | (constants.O_NOFOLLOW ?? 0),
      0o600,
    )
    writeFileSync(fd, `${JSON.stringify(normalizedConfig, null, 2)}\n`, 'utf8')
    fchmodSync(fd, 0o600)
    closeSync(fd)
    fd = undefined
    renameSync(tmp, target)
  } catch (error) {
    if (fd !== undefined) {
      try {
        closeSync(fd)
      } catch {
        // ignore close failure during cleanup
      }
    }
    try {
      unlinkSync(tmp)
    } catch {
      // temp file may already be gone
    }
    throw error
  }
  return target
}
