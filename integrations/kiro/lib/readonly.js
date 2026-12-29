import { randomBytes } from 'node:crypto'
import { lstatSync, mkdirSync, readdirSync, readFileSync, renameSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { basename, dirname, join, resolve } from 'node:path'
import { RpcError } from '../../runtime-sdk/index.js'
import { agentsDirOf } from './policy.js'

// A read-only start (`permission_mode: "plan"`, caps.readonly) runs on its own Kiro agent that has no tool
// able to write: no file write, no shell, no MCP (neither the session's servers nor ~/.kiro/settings/mcp.json),
// no hooks, no subagents. Kiro reads the agent once when the worker starts and saves it with the session, so
// later loads restore it. The companion also refuses every permission request that is not a read.
export const READONLY_AGENT_PREFIX = 'persona-ro-'
export const READONLY_TOOLS = Object.freeze(['read', 'grep', 'glob', 'web_fetch', 'web_search', 'introspect', 'thinking'])
export const DEFAULT_READONLY_MAX_AGE_MS = 30 * 24 * 60 * 60_000
const SAFE_ID = /^[A-Za-z0-9][A-Za-z0-9_-]{0,119}$/

export function readonlyUnsupported(message) {
  return new RpcError(message, 'readonly_unsupported', { delivered: 'none' })
}

// The agent is named after the Persona session id, which exists before session/new.
export function readonlyAgentName(sessionId) {
  if (typeof sessionId !== 'string' || !SAFE_ID.test(sessionId)) {
    throw readonlyUnsupported('Invalid session id for a read-only Kiro agent')
  }
  return READONLY_AGENT_PREFIX + sessionId
}

export function readonlyAgentConfig(name) {
  return {
    name,
    description: 'Persona read-only task (no writes, no shell, no MCP)',
    prompt: 'This session is read-only. Do not try to change files, run commands or call external tools; ' +
      'report what you would change instead.',
    tools: [...READONLY_TOOLS],
    allowedTools: [],
    toolsSettings: {},
    mcpServers: {},
    includeMcpJson: false,
    resources: [],
    hooks: {},
  }
}

function pathOf(env, name) {
  if (typeof name !== 'string' || !/^persona-ro-[A-Za-z0-9][A-Za-z0-9_-]{0,119}$/.test(name)) {
    throw readonlyUnsupported('Invalid read-only Kiro agent name')
  }
  const root = resolve(agentsDirOf(env))
  const file = resolve(root, name + '.json')
  if (dirname(file) !== root || !basename(file).startsWith(READONLY_AGENT_PREFIX)) {
    throw readonlyUnsupported('Unsafe read-only agent path')
  }
  return { root, file }
}

function assertRealDirChain(root, { create = false } = {}) {
  const kiroDir = dirname(root)
  for (const dir of [kiroDir, root]) {
    const st = lstatSync(dir, { throwIfNoEntry: false })
    if (st) {
      if (st.isSymbolicLink() || !st.isDirectory()) {
        throw new Error('agents directory is not a directory')
      }
      continue
    }
    if (!create) return false
    mkdirSync(dir, { recursive: true, mode: 0o700 })
    const created = lstatSync(dir)
    if (created.isSymbolicLink() || !created.isDirectory()) {
      throw new Error('agents directory is not a directory')
    }
  }
  return true
}

// Writes the agent if it is missing or differs, otherwise marks it used. Throws readonly_unsupported.
export function ensureReadonlyAgent({ env, name, now = Date.now() }) {
  try {
    const { root, file } = pathOf(env, name)
    assertRealDirChain(root, { create: true })
    const st = lstatSync(file, { throwIfNoEntry: false })
    if (st && (st.isSymbolicLink() || !st.isFile() || st.nlink > 1)) throw new Error('unexpected entry at the agent path')
    const content = JSON.stringify(readonlyAgentConfig(name), null, 2) + '\n'
    let current
    try { current = readFileSync(file, 'utf8') } catch {}
    if (current === content) {
      const t = now / 1000
      utimesSync(file, t, t)
      return
    }
    const tmp = join(root, `.${name}.json.${process.pid}.${randomBytes(4).toString('hex')}.tmp`)
    try {
      writeFileSync(tmp, content, { encoding: 'utf8', mode: 0o600, flag: 'wx' })
      renameSync(tmp, file)
    } catch (error) {
      try { rmSync(tmp, { force: true }) } catch {}
      throw error
    }
  } catch (error) {
    throw error instanceof RpcError ? error : readonlyUnsupported(`Could not write the read-only Kiro agent: ${error.code || error.message}`)
  }
}

export function removeReadonlyAgent({ env, name }) {
  try {
    const { root, file } = pathOf(env, name)
    if (!assertRealDirChain(root)) return
    const st = lstatSync(file, { throwIfNoEntry: false })
    if (st && !st.isSymbolicLink() && st.isFile()) rmSync(file, { force: true })
  } catch {}
}

// Removes read-only agents no live session uses and nobody started a worker on for maxAgeMs.
export function sweepReadonlyAgents({ env, activeNames = new Set(), now = Date.now(), maxAgeMs = DEFAULT_READONLY_MAX_AGE_MS } = {}) {
  const removed = []
  let entries
  try {
    const root = resolve(agentsDirOf(env))
    if (!assertRealDirChain(root)) return removed
    entries = readdirSync(root, { withFileTypes: true }).map((entry) => ({ entry, path: join(root, entry.name) }))
  } catch {
    return removed
  }
  for (const { entry, path } of entries) {
    if (entry.isSymbolicLink() || !entry.isFile()) continue
    const m = entry.name.match(/^(persona-ro-[A-Za-z0-9][A-Za-z0-9_-]{0,119})\.json$/)
    if (!m || activeNames.has(m[1])) continue
    try {
      if (now - lstatSync(path).mtimeMs < maxAgeMs) continue
      rmSync(path, { force: true })
      removed.push(m[1])
    } catch {}
  }
  return removed
}
