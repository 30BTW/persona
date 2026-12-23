import { RpcError } from '../../runtime-sdk/index.js'

// The assistant environment a node supplies (caps.assistant_environment) overrides the companion's own
// variables in that conversation's dedicated worker. Windows names are case-insensitive, so `PATH`
// replaces `Path` rather than sitting next to it.
export function mergeEnv(base, extra) {
  if (!extra) return base
  const next = { ...base }
  const fold = process.platform === 'win32'
  for (const [name, value] of Object.entries(extra)) {
    if (fold) {
      for (const key of Object.keys(next)) if (key !== name && key.toUpperCase() === name.toUpperCase()) delete next[key]
    }
    next[name] = value
  }
  return next
}

const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/
const ENV_MAX = 256

// `env` on start, send and modes: an object of variable names to string values, or absent. Anything
// else is refused before it is applied, so a malformed snapshot never reaches a worker.
export function assistantEnv(value) {
  if (value === undefined || value === null) return undefined
  if (typeof value !== 'object' || Array.isArray(value)) throw new RpcError('env must be an object', 'invalid_params', { delivered: 'none' })
  const entries = Object.entries(value)
  if (entries.length > ENV_MAX) throw new RpcError('env has too many variables', 'invalid_params', { delivered: 'none' })
  const out = {}
  for (const [name, v] of entries) {
    if (!ENV_NAME.test(name) || typeof v !== 'string' || v.includes('\0')) {
      throw new RpcError('env must map variable names to strings', 'invalid_params', { delivered: 'none' })
    }
    out[name] = v
  }
  return out
}
