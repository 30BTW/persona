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

export function profileHome(env) {
  const home = env.HOME || homedir()
  const configured = env.HERMES_HOME?.trim()
  if (configured === '~') return home
  if (configured?.startsWith('~/') || configured?.startsWith('~\\')) {
    const rel = home.includes('\\') ? configured.slice(2) : configured.slice(2).replaceAll('\\', '/')
    return resolve(home, rel)
  }
  if (configured) return resolve(configured)
  return process.platform === 'win32'
    ? join(env.LOCALAPPDATA || join(home, 'AppData', 'Local'), 'hermes')
    : join(home, '.hermes')
}

// Hermes owns transcript storage. This only binds Persona's start identity to the native ACP ID.
export function identities(home, log) {
  const dir = join(home, 'persona-acp')
  const records = new Map()
  const activeLoads = new Set()
  const keyQueue = new Map()

  const serializeKey = (raw, fn) => {
    const prev = keyQueue.get(raw) ?? Promise.resolve()
    const next = prev.then(fn)
    const cleanup = next.then(() => {}, () => {}).finally(() => {
      if (keyQueue.get(raw) === cleanup) keyQueue.delete(raw)
    })
    keyQueue.set(raw, cleanup)
    return next
  }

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
          log('Ignored symlinked Hermes session identities directory')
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
              log('Ignored a non-regular Hermes session identity record')
              continue
            }
            const value = JSON.parse(await readFile(entryPath, 'utf8'))
            if (touched.has(raw)) continue
            if (value?.version === 1 && typeof value.id === 'string' && personaID.test(value.id)) {
              records.set(raw, value.id)
            } else {
              log('Ignored an invalid Hermes session identity record')
            }
          } catch {
            log('Could not read a Hermes session identity record')
          }
        }
      } finally {
        activeLoads.delete(touched)
      }
    },
    save(raw, id) {
      if (typeof raw !== 'string' || !nativeID.test(raw)) {
        return Promise.reject(new Error('Invalid Hermes native session ID'))
      }
      if (typeof id !== 'string' || !personaID.test(id)) {
        return Promise.reject(new Error('Invalid Hermes Persona session ID'))
      }
      for (const touched of activeLoads) touched.add(raw)
      return serializeKey(raw, async () => {
        await assertRealDirTarget(dir, { create: true })
        const destination = join(dir, raw + '.json')
        await assertRealFileOrAbsent(destination)
        const temporary = destination + '.' + randomUUID() + '.tmp'
        try {
          await writeFile(temporary, JSON.stringify({ version: 1, id }), { mode: 0o600, flag: 'wx' })
          await rename(temporary, destination)
        } finally {
          await rm(temporary, { force: true })
        }
        records.set(raw, id)
      })
    },
    remove(raw) {
      if (typeof raw !== 'string' || !nativeID.test(raw)) return Promise.resolve()
      for (const touched of activeLoads) touched.add(raw)
      return serializeKey(raw, async () => {
        records.delete(raw)
        if (!(await assertRealDirTarget(dir).catch(() => false))) return
        const destination = join(dir, raw + '.json')
        const st = await lstatOrNull(destination)
        if (st && !st.isSymbolicLink() && st.isFile()) {
          await rm(destination, { force: true })
        }
      })
    },
  }
}
