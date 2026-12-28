import { randomUUID } from 'node:crypto'
import { lstat, mkdir, readFile, readdir, rename, rm, writeFile } from 'node:fs/promises'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'

export const nativeID = /^[a-zA-Z0-9_-]{1,120}$/
export const personaID = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/

async function lstatOrNull(path) {
  try {
    return await lstat(path)
  } catch (error) {
    if (error?.code === 'ENOENT' || error?.code === 'ENOTDIR') return null
    throw error
  }
}

async function assertRealDirTarget(dir, { create = false } = {}) {
  let cursor = resolve(dir)
  while (true) {
    const st = await lstatOrNull(cursor)
    if (st) {
      if (st.isSymbolicLink() || !st.isDirectory()) {
        throw new Error(`Refusing symlink or non-directory path: ${cursor}`)
      }
      break
    }
    const up = dirname(cursor)
    if (up === cursor) break
    cursor = up
  }
  if (!create) {
    const st = await lstatOrNull(dir)
    if (!st) return false
    if (st.isSymbolicLink() || !st.isDirectory()) {
      throw new Error(`Refusing symlink or non-directory path: ${dir}`)
    }
    return true
  }
  await mkdir(dir, { recursive: true, mode: 0o700 })
  const st = await lstatOrNull(dir)
  if (!st || st.isSymbolicLink() || !st.isDirectory()) {
    throw new Error(`Refusing symlink or non-directory path: ${dir}`)
  }
  return true
}

async function assertRealFileOrAbsent(file) {
  const st = await lstatOrNull(file)
  if (!st) return null
  if (st.isSymbolicLink() || !st.isFile() || st.nlink > 1) {
    throw new Error(`Refusing symlink, hardlink, or non-regular file: ${file}`)
  }
  return st
}

export function stateHome(env) {
  const configured = env.KIRO_PERSONA_STATE?.trim()
  if (configured) return resolve(configured)
  return join(env.USERPROFILE || env.HOME || homedir(), '.persona', 'kiro-runtime')
}

// The permission mode last set on each native session (`modes.json`), so a companion restart does not reset it:
// a send that carries no mode keeps the session on it. Kept for every session, started here or discovered.
export function modeStore(home, log) {
  const file = join(home, 'modes.json')
  const modes = new Map()
  const activeLoads = new Set()
  let writing = Promise.resolve()
  const write = () => {
    writing = writing.then(async () => {
      await assertRealDirTarget(home, { create: true })
      await assertRealFileOrAbsent(file)
      const text = JSON.stringify(Object.fromEntries(modes))
      const temporary = file + '.' + randomUUID() + '.tmp'
      try {
        await writeFile(temporary, text, { mode: 0o600, flag: 'wx' })
        await rename(temporary, file)
      } finally {
        await rm(temporary, { force: true })
      }
    }).catch(() => log('Could not save a Kiro session permission mode'))
    return writing
  }
  return {
    get: (raw) => modes.get(raw),
    saved: () => writing,
    load() {
      const touched = new Set()
      activeLoads.add(touched)
      const task = writing.then(async () => {
        try {
          if (!(await assertRealDirTarget(home))) return
          const st = await assertRealFileOrAbsent(file)
          if (!st) return
          const value = JSON.parse(await readFile(file, 'utf8'))
          if (value && typeof value === 'object' && !Array.isArray(value)) {
            for (const key of [...modes.keys()]) {
              if (!touched.has(key) && !Object.hasOwn(value, key)) modes.delete(key)
            }
            for (const [key, mode] of Object.entries(value)) {
              if (!touched.has(key) && typeof mode === 'string') modes.set(key, mode)
            }
          }
        } catch (error) {
          if (error.code !== 'ENOENT') log('Could not read the Kiro session permission modes')
        } finally {
          activeLoads.delete(touched)
        }
      })
      writing = task.catch(() => {})
      return task
    },
    set(raw, mode) {
      if (!raw || typeof mode !== 'string') return writing
      for (const touched of activeLoads) touched.add(raw)
      if (modes.get(raw) === mode && activeLoads.size === 0) return writing
      modes.set(raw, mode)
      return write()
    },
    remove(raw) {
      if (!raw) return writing
      for (const touched of activeLoads) touched.add(raw)
      const deleted = modes.delete(raw)
      if (!deleted && activeLoads.size === 0) return writing
      return write()
    },
  }
}

// Kiro owns transcript storage. This only binds Persona's start identity to the native ACP ID.
export function identities(home, log) {
  const dir = join(home, 'identities')
  const records = new Map()
  const activeLoads = new Set()
  return {
    get: (raw) => records.get(raw),
    async load() {
      const touched = new Set()
      activeLoads.add(touched)
      try {
        let dirExists
        try {
          dirExists = await assertRealDirTarget(dir)
        } catch {
          log('Ignored symlinked Kiro session identities directory')
          return
        }
        if (!dirExists) return
        const files = await readdir(dir).catch((error) => {
          if (error.code === 'ENOENT') return []
          throw error
        })
        for (const file of files) {
          if (!file.endsWith('.json')) continue
          const raw = file.slice(0, -5)
          if (!nativeID.test(raw) || touched.has(raw)) continue
          const entryPath = join(dir, file)
          try {
            const st = await lstatOrNull(entryPath)
            if (!st || st.isSymbolicLink() || !st.isFile()) {
              log('Ignored a non-regular Kiro session identity record')
              continue
            }
            const value = JSON.parse(await readFile(entryPath, 'utf8'))
            if (touched.has(raw)) continue
            if (value?.version === 1 && typeof value.id === 'string' && personaID.test(value.id)) {
              // Older records are `{version: 1, id}`; the assistant flag was added later and is optional.
              records.set(raw, { id: value.id, assistant: value.assistant === true, readonly: value.readonly === true })
            } else {
              log('Ignored an invalid Kiro session identity record')
            }
          } catch {
            log('Could not read a Kiro session identity record')
          }
        }
      } finally {
        activeLoads.delete(touched)
      }
    },
    async save(raw, id, { assistant = false, readonly = false } = {}) {
      if (typeof raw !== 'string' || !nativeID.test(raw)) {
        throw new Error('Invalid Kiro native session ID')
      }
      if (typeof id !== 'string' || !personaID.test(id)) {
        throw new Error('Invalid Kiro Persona session ID')
      }
      for (const touched of activeLoads) touched.add(raw)
      await assertRealDirTarget(dir, { create: true })
      const destination = join(dir, raw + '.json')
      await assertRealFileOrAbsent(destination)
      const temporary = destination + '.' + randomUUID() + '.tmp'
      try {
        // Keeping version 1 means an older companion still reads the record; the assistant
        // flag is additive and only written when it is true.
        await writeFile(temporary, JSON.stringify({
          version: 1, id, ...(assistant ? { assistant: true } : {}), ...(readonly ? { readonly: true } : {}),
        }), {
          mode: 0o600, flag: 'wx',
        })
        await rename(temporary, destination)
      } finally {
        await rm(temporary, { force: true })
      }
      records.set(raw, { id, assistant: assistant === true, readonly: readonly === true })
    },
    async remove(raw) {
      if (typeof raw !== 'string' || !nativeID.test(raw)) return
      for (const touched of activeLoads) touched.add(raw)
      records.delete(raw)
      if (!(await assertRealDirTarget(dir).catch(() => false))) return
      const destination = join(dir, raw + '.json')
      const st = await lstatOrNull(destination)
      if (st && !st.isSymbolicLink() && st.isFile()) {
        await rm(destination, { force: true })
      }
    },
  }
}
