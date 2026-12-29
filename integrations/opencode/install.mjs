#!/usr/bin/env node
// Installs the Persona plugin into an opencode config directory (docs/integrations/opencode.md "Installation"): one file in plugins/ that
// re-exports this checkout's plugin, so updating the checkout updates the plugin. opencode loads plugins/*.js of its
// config directory by itself; the shared `opencode serve` has to be restarted once to pick it up.
//
//   node integrations/opencode/install.mjs [--config-dir <dir>] [--uninstall] [--force]
//
// The default directory is $XDG_CONFIG_HOME/opencode (~/.config/opencode). A file of that name that this script did not
// write is left alone unless --force.

import { randomBytes } from 'node:crypto'
import {
  closeSync,
  constants,
  fstatSync,
  lstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  realpathSync,
  renameSync,
  unlinkSync,
  writeFileSync,
} from 'node:fs'
import { homedir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

export const MARK = '// persona-opencode-runtime: written by integrations/opencode/install.mjs'
export const SHIM = 'persona.js'

/** The shim's text: re-exports the plugin at entry. */
export function shimText(entry) {
  return `${MARK}\nexport { default } from ${JSON.stringify(pathToFileURL(entry).href)}\n`
}

function lstatOrNull(path) {
  try {
    return lstatSync(path)
  } catch (err) {
    if (err?.code === 'ENOENT' || err?.code === 'ENOTDIR') return null
    throw err
  }
}

function assertRealPluginsDir(pluginsDir) {
  const st = lstatOrNull(pluginsDir)
  if (!st) return false
  if (st.isSymbolicLink() || !st.isDirectory()) {
    throw new Error(`refusing to use non-directory or symlinked plugins directory: ${pluginsDir}`)
  }
  return true
}

function readRegularFile(file) {
  const fd = openSync(file, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0))
  try {
    if (!fstatSync(fd).isFile()) throw new Error(`refusing to read non-regular file: ${file}`)
    return readFileSync(fd, 'utf8')
  } finally {
    closeSync(fd)
  }
}

function writeShimAtomic(pluginsDir, file, text) {
  mkdirSync(pluginsDir, { recursive: true })
  assertRealPluginsDir(pluginsDir)
  const tmp = join(pluginsDir, `.${SHIM}.${process.pid}.${randomBytes(6).toString('hex')}.tmp`)
  try {
    writeFileSync(tmp, text, { flag: 'wx' })
    renameSync(tmp, file)
  } catch (err) {
    try {
      unlinkSync(tmp)
    } catch {
      // temp file may already be gone
    }
    throw err
  }
}

/**
 * Installs (or removes) the shim; returns what happened: 'installed', 'updated', 'unchanged', 'removed', 'absent', or
 * 'foreign' when a file of that name is not ours and force is off.
 */
export function install({ configDir, entry, uninstall = false, force = false }) {
  const pluginsDir = join(configDir, 'plugins')
  const file = join(pluginsDir, SHIM)
  const pluginsExists = assertRealPluginsDir(pluginsDir)
  const st = pluginsExists ? lstatOrNull(file) : null

  if (st && st.isSymbolicLink()) {
    if (!force) return 'foreign'
    if (uninstall) {
      unlinkSync(file)
      return 'removed'
    }
    writeShimAtomic(pluginsDir, file, shimText(entry))
    return 'updated'
  }
  if (st && !st.isFile()) {
    if (!force) return 'foreign'
    throw new Error(`refusing to replace non-regular file: ${file}`)
  }

  const current = st ? readRegularFile(file) : undefined
  const ours = current?.startsWith(MARK)
  if (uninstall) {
    if (current === undefined) return 'absent'
    if (!ours && !force) return 'foreign'
    unlinkSync(file)
    return 'removed'
  }
  if (current !== undefined && !ours && !force) return 'foreign'
  const text = shimText(entry)
  if (current === text) return 'unchanged'
  writeShimAtomic(pluginsDir, file, text)
  return current === undefined ? 'installed' : 'updated'
}

export function parseCliArgs(argv = process.argv.slice(2)) {
  let configDir
  let uninstall = false
  let force = false
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i]
    if (a === '--uninstall') {
      uninstall = true
    } else if (a === '--force') {
      force = true
    } else if (a === '--config-dir') {
      const next = argv[i + 1]
      if (!next || next.startsWith('--')) {
        throw new Error('--config-dir requires a directory path')
      }
      configDir = next
      i++
    } else if (a.startsWith('--config-dir=')) {
      const val = a.slice('--config-dir='.length)
      if (!val) throw new Error('--config-dir requires a directory path')
      configDir = val
    } else {
      throw new Error(`unknown argument: ${a}`)
    }
  }
  return { configDir, uninstall, force }
}

// Node loads the entry module by its real path; compare real paths so a symlinked directory still runs it (#12848).
function isEntry() {
  try {
    return !!process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))
  } catch {
    return false // no file behind argv[1]
  }
}

if (isEntry()) {
  let parsed
  try {
    parsed = parseCliArgs(process.argv.slice(2))
  } catch (err) {
    console.error(err instanceof Error ? err.message : String(err))
    process.exit(1)
  }
  const configDir = parsed.configDir ?? join(process.env.XDG_CONFIG_HOME || join(homedir(), '.config'), 'opencode')
  const entry = join(dirname(fileURLToPath(import.meta.url)), 'index.js')
  const result = install({ configDir, entry, uninstall: parsed.uninstall, force: parsed.force })
  const file = join(configDir, 'plugins', SHIM)
  switch (result) {
    case 'foreign':
      console.error(`${file} exists and is not the Persona plugin's; pass --force to replace it`)
      process.exit(1)
      break
    case 'absent':
      console.log(`nothing to remove: ${file}`)
      break
    case 'removed':
      console.log(`removed ${file}; restart opencode serve`)
      break
    default:
      console.log(`${result} ${file} -> ${entry}\nnext: restart the opencode server (opencode serve) once; its sessions then show in Persona`)
  }
}
