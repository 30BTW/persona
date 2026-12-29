import { test } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { existsSync, linkSync, lstatSync, mkdtempSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { install, MARK, shimText } from '../install.mjs'

test('installs a one-line shim, is idempotent, refuses a file that is not its own, uninstalls', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'ocinst-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const entry = '/opt/persona/integrations/opencode/index.js'
  assert.equal(install({ configDir: dir, entry }), 'installed')
  const file = join(dir, 'plugins', 'persona.js')
  assert.equal(readFileSync(file, 'utf8'), shimText(entry))
  assert.ok(readFileSync(file, 'utf8').includes(`export { default } from ${JSON.stringify(pathToFileURL(entry).href)}`))
  assert.equal(install({ configDir: dir, entry }), 'unchanged')
  assert.equal(install({ configDir: dir, entry: '/elsewhere/index.js' }), 'updated')
  assert.equal(install({ configDir: dir, entry, uninstall: true }), 'removed')
  assert.equal(install({ configDir: dir, entry, uninstall: true }), 'absent')
  mkdirSync(join(dir, 'plugins'), { recursive: true })
  writeFileSync(file, 'export default {}\n')
  assert.equal(install({ configDir: dir, entry }), 'foreign')
  assert.equal(install({ configDir: dir, entry, uninstall: true }), 'foreign')
  assert.equal(readFileSync(file, 'utf8'), 'export default {}\n', 'left alone')
  assert.equal(install({ configDir: dir, entry, force: true }), 'updated')
  assert.ok(readFileSync(file, 'utf8').startsWith(MARK))
})

test('plugin hot-reload stops and replaces a stale global host while reusing one host within a module load', async (t) => {
  const cfgDir = mkdtempSync(join(tmpdir(), 'occfg-'))
  const prevCfg = process.env.XDG_CONFIG_HOME
  const prevSock = process.env.PERSONA_RUNTIME_SOCKET
  process.env.XDG_CONFIG_HOME = cfgDir
  process.env.PERSONA_RUNTIME_SOCKET = join(cfgDir, 'missing.sock')
  const prevGlobal = globalThis.__personaOpencode
  t.after(() => {
    try { globalThis.__personaOpencode?.host?.stop?.() } catch {}
    if (prevGlobal === undefined) delete globalThis.__personaOpencode
    else globalThis.__personaOpencode = prevGlobal
    if (prevCfg === undefined) delete process.env.XDG_CONFIG_HOME
    else process.env.XDG_CONFIG_HOME = prevCfg
    if (prevSock === undefined) delete process.env.PERSONA_RUNTIME_SOCKET
    else process.env.PERSONA_RUNTIME_SOCKET = prevSock
    rmSync(cfgDir, { recursive: true, force: true })
  })

  const makeCtx = (directory) => ({
    location: { directory },
    session: {},
    model: { list: async () => [] },
    event: {
      async *subscribe({ signal }) {
        await new Promise((r) => signal?.addEventListener('abort', r, { once: true }))
      },
    },
  })

  let staleStopped = 0
  globalThis.__personaOpencode = { host: { stop() { staleStopped++ } } }

  const mod1 = await import('../index.js?hot_reload_test=1')
  const dispose1 = await mod1.default.setup(makeCtx('/w/one'))
  assert.equal(staleStopped, 1)
  const host1 = globalThis.__personaOpencode.host
  assert.ok(host1 && typeof host1.stop === 'function')

  // Second location in the same module reuses the same process-wide host.
  const dispose2 = await mod1.default.setup(makeCtx('/w/two'))
  assert.equal(globalThis.__personaOpencode.host, host1)

  // Hot-reloaded module instance stops the previous host and installs a fresh one.
  let host1Stopped = 0
  const origStop = host1.stop
  host1.stop = () => { host1Stopped++; origStop() }
  const mod2 = await import('../index.js?hot_reload_test=2')
  const dispose3 = await mod2.default.setup(makeCtx('/w/three'))
  assert.equal(host1Stopped, 1)
  const host2 = globalThis.__personaOpencode.host
  assert.ok(host2 && host2 !== host1)

  dispose1?.()
  dispose2?.()
  dispose3?.()
})

test('install rejects symlinked plugins dir, guards dangling/live symlinks and hardlinks without touching external targets', (t) => {
  const base = mkdtempSync(join(tmpdir(), 'ocinst-sec-'))
  t.after(() => rmSync(base, { recursive: true, force: true }))
  const entry = '/opt/persona/integrations/opencode/index.js'

  // 1. Dangling symlink at plugins/persona.js must never create the external target.
  const cfgDangling = join(base, 'cfg-dangling')
  const externalNew = join(base, 'should-not-be-created.js')
  mkdirSync(join(cfgDangling, 'plugins'), { recursive: true })
  const danglingShim = join(cfgDangling, 'plugins', 'persona.js')
  symlinkSync(externalNew, danglingShim)
  assert.equal(install({ configDir: cfgDangling, entry }), 'foreign')
  assert.equal(existsSync(externalNew), false, 'dangling symlink target must not be created')
  assert.equal(install({ configDir: cfgDangling, entry, uninstall: true }), 'foreign')
  assert.equal(lstatSync(danglingShim).isSymbolicLink(), true, 'uninstall without force keeps foreign symlink')
  assert.equal(install({ configDir: cfgDangling, entry, force: true }), 'updated')
  assert.equal(existsSync(externalNew), false, 'force install must replace symlink atomically without creating target')
  assert.equal(lstatSync(danglingShim).isSymbolicLink(), false)
  assert.equal(readFileSync(danglingShim, 'utf8'), shimText(entry))

  // 2. Live symlink pointing to an external file (even containing MARK) is treated as foreign and never modified.
  const cfgLive = join(base, 'cfg-live')
  const externalMarked = join(base, 'external-marked.js')
  const externalOriginal = `${MARK}\nexport default { external: true }\n`
  writeFileSync(externalMarked, externalOriginal)
  mkdirSync(join(cfgLive, 'plugins'), { recursive: true })
  const liveShim = join(cfgLive, 'plugins', 'persona.js')
  symlinkSync(externalMarked, liveShim)
  assert.equal(install({ configDir: cfgLive, entry }), 'foreign')
  assert.equal(install({ configDir: cfgLive, entry, uninstall: true }), 'foreign')
  assert.equal(readFileSync(externalMarked, 'utf8'), externalOriginal)
  assert.equal(install({ configDir: cfgLive, entry, force: true }), 'updated')
  assert.equal(lstatSync(liveShim).isSymbolicLink(), false)
  assert.equal(readFileSync(externalMarked, 'utf8'), externalOriginal, 'force install must not overwrite external symlink target')
  rmSync(liveShim)
  symlinkSync(externalMarked, liveShim)
  assert.equal(install({ configDir: cfgLive, entry, uninstall: true, force: true }), 'removed')
  assert.equal(existsSync(externalMarked), true, 'force uninstall removes only the symlink, not its target')

  // 3. Hardlinked persona.js is updated atomically without mutating the other link.
  const cfgHard = join(base, 'cfg-hard')
  const externalHard = join(base, 'external-hard.js')
  writeFileSync(externalHard, externalOriginal)
  mkdirSync(join(cfgHard, 'plugins'), { recursive: true })
  const hardShim = join(cfgHard, 'plugins', 'persona.js')
  linkSync(externalHard, hardShim)
  assert.equal(install({ configDir: cfgHard, entry }), 'updated')
  assert.equal(readFileSync(hardShim, 'utf8'), shimText(entry))
  assert.equal(readFileSync(externalHard, 'utf8'), externalOriginal, 'atomic rename must not mutate external hardlink')

  // 4. Symlinked plugins/ directory is rejected for both install and uninstall.
  const cfgLinkDir = join(base, 'cfg-linkdir')
  const externalDir = join(base, 'external-dir')
  mkdirSync(cfgLinkDir, { recursive: true })
  mkdirSync(externalDir, { recursive: true })
  writeFileSync(join(externalDir, 'persona.js'), externalOriginal)
  symlinkSync(externalDir, join(cfgLinkDir, 'plugins'))
  assert.throws(() => install({ configDir: cfgLinkDir, entry }), /symlink|plugins directory/i)
  assert.throws(() => install({ configDir: cfgLinkDir, entry, uninstall: true, force: true }), /symlink|plugins directory/i)
  assert.equal(readFileSync(join(externalDir, 'persona.js'), 'utf8'), externalOriginal)
})

test('CLI rejects missing or flag-shaped --config-dir values without touching default config or cwd', (t) => {
  const base = mkdtempSync(join(tmpdir(), 'ocinst-cli-'))
  t.after(() => rmSync(base, { recursive: true, force: true }))
  const script = fileURLToPath(new URL('../install.mjs', import.meta.url))
  const fakeXdg = join(base, 'xdg')

  for (const args of [['--config-dir'], ['--config-dir', '--uninstall'], ['--config-dir=']]) {
    let failed = false
    try {
      execFileSync(process.execPath, [script, ...args], {
        cwd: base,
        env: { ...process.env, XDG_CONFIG_HOME: fakeXdg },
        stdio: 'pipe',
      })
    } catch (err) {
      failed = err.status === 1
    }
    assert.equal(failed, true, `expected exit code 1 for args: ${args.join(' ')}`)
  }
  assert.equal(existsSync(join(fakeXdg, 'opencode', 'plugins', 'persona.js')), false)
  assert.equal(existsSync(join(base, '--uninstall')), false)
})
