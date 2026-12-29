import assert from 'node:assert/strict'
import { existsSync, lstatSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, rm, symlink, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { test } from 'node:test'
import { listNativeSessions, normalizeCwd } from '../lib/catalog.js'
import { identities, modeStore } from '../lib/identity.js'

test('normalizeCwd converts UNC prefix only under the extended-length prefix', () => {
  assert.equal(normalizeCwd('\\\\?\\UNC\\server\\share\\repo'), resolve('\\\\server\\share\\repo'))
  assert.equal(normalizeCwd('UNC\\repo'), resolve('UNC\\repo'))
})

test('listNativeSessions skips empty and relative group cwds instead of resolving against process.cwd()', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-catalog-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const validCwd = join(root, 'workspace')
  const fixture = join(root, 'fake-kiro.mjs')
  const payload = [
    {
      cwd: '',
      complete: true,
      sessions: [{ sessionId: 'empty-cwd', source: 'v2', title: 'Empty', updatedAt: '2026-01-01T00:00:00Z' }],
    },
    {
      cwd: 'relative/subdir',
      complete: true,
      sessions: [{ sessionId: 'rel-cwd', source: 'v2', title: 'Relative', updatedAt: '2026-01-01T00:00:00Z' }],
    },
    {
      cwd: validCwd,
      complete: true,
      sessions: [{ sessionId: 'abs-cwd', source: 'v2', title: 'Absolute', updatedAt: '2026-01-01T00:00:00Z' }],
    },
  ]
  await writeFile(fixture, `process.stdout.write(${JSON.stringify(JSON.stringify(payload))})\n`)

  const result = await listNativeSessions({ bin: fixture, env: process.env })
  assert.equal(result.complete, true)
  assert.deepEqual(result.sessions.map((s) => s.sessionId), ['abs-cwd'])
  assert.equal(result.sessions[0].cwd, resolve(validCwd))
})

test('modeStore isolates prototype-named session IDs and ignores non-string persisted entries', async (t) => {
  const home = await mkdtemp(join(tmpdir(), 'kiro-modes-'))
  t.after(() => rm(home, { recursive: true, force: true }))

  const store = modeStore(home, () => {})
  assert.equal(store.get('toString'), undefined)
  assert.equal(store.get('constructor'), undefined)
  assert.equal(store.get('__proto__'), undefined)

  await store.set('__proto__', 'bypassPermissions')
  await store.set('constructor', 'acceptEdits')
  assert.equal(store.get('__proto__'), 'bypassPermissions')
  assert.equal(store.get('constructor'), 'acceptEdits')

  const reloaded = modeStore(home, () => {})
  await reloaded.load()
  assert.equal(reloaded.get('__proto__'), 'bypassPermissions')
  assert.equal(reloaded.get('constructor'), 'acceptEdits')
  assert.equal(reloaded.get('toString'), undefined)

  await writeFile(
    join(home, 'modes.json'),
    JSON.stringify({ valid: 'plan', numeric: 42, nested: { mode: 'bypassPermissions' }, empty: null }),
  )
  const sanitized = modeStore(home, () => {})
  await sanitized.load()
  assert.equal(sanitized.get('valid'), 'plan')
  assert.equal(sanitized.get('numeric'), undefined)
  assert.equal(sanitized.get('nested'), undefined)
  assert.equal(sanitized.get('empty'), undefined)
})

test('identities.save rejects path traversal / invalid IDs and symlinked directories or records', async (t) => {
  const base = await mkdtemp(join(tmpdir(), 'kiro-id-sec-'))
  t.after(() => rm(base, { recursive: true, force: true }))
  const home = join(base, 'state')
  const store = identities(home, () => {})

  await assert.rejects(() => store.save('../escaped', 'kiro-valid'), /invalid/i)
  await assert.rejects(() => store.save('a/b', 'kiro-valid'), /invalid/i)
  await assert.rejects(() => store.save('valid-raw', '../bad-id'), /invalid/i)
  assert.equal(existsSync(join(base, 'escaped.json')), false)

  // Symlinked identities/ directory must be rejected on save and skipped on load.
  const externalDir = join(base, 'external')
  await mkdir(externalDir, { recursive: true })
  await writeFile(join(externalDir, 'ext1.json'), JSON.stringify({ version: 1, id: 'kiro-ext1' }))
  const linkHome = join(base, 'link-state')
  await mkdir(linkHome, { recursive: true })
  await symlink(externalDir, join(linkHome, 'identities'))
  const linkedStore = identities(linkHome, () => {})
  await assert.rejects(() => linkedStore.save('sess-1', 'kiro-sess-1'), /symlink/i)
  assert.equal(existsSync(join(externalDir, 'sess-1.json')), false)
  await linkedStore.load()
  assert.equal(linkedStore.get('ext1'), undefined, 'must not load through symlinked identities dir')

  // Symlinked identity record inside real identities/ dir must be ignored by load and rejected by save.
  const realHome = join(base, 'real-state')
  await mkdir(join(realHome, 'identities'), { recursive: true })
  await symlink(join(externalDir, 'ext1.json'), join(realHome, 'identities', 'linked.json'))
  const realStore = identities(realHome, () => {})
  await realStore.load()
  assert.equal(realStore.get('linked'), undefined, 'must not follow symlinked record on load')
  await assert.rejects(() => realStore.save('linked', 'kiro-linked'), /symlink/i)
  assert.equal(lstatSync(join(realHome, 'identities', 'linked.json')).isSymbolicLink(), true)
})

test('modeStore rejects symlinked home/modes.json and preserves concurrent set/remove across load (64-seed interleaving)', async (t) => {
  const base = await mkdtemp(join(tmpdir(), 'kiro-mode-race-'))
  t.after(() => rm(base, { recursive: true, force: true }))

  // 1. Symlinked home or modes.json must not write into external target.
  const extDir = join(base, 'ext-home')
  await mkdir(extDir, { recursive: true })
  const linkHome = join(base, 'home-link')
  await symlink(extDir, linkHome)
  const logs = []
  const linkedModes = modeStore(linkHome, (m) => logs.push(m))
  await linkedModes.set('s1', 'plan')
  assert.equal(existsSync(join(extDir, 'modes.json')), false, 'must not write modes.json through symlinked home')

  const fileHome = join(base, 'file-home')
  await mkdir(fileHome, { recursive: true })
  const extFile = join(base, 'outside-modes.json')
  await writeFile(extFile, '{"untouched":"yes"}')
  await symlink(extFile, join(fileHome, 'modes.json'))
  const fileLinkedModes = modeStore(fileHome, () => {})
  await fileLinkedModes.load()
  assert.equal(fileLinkedModes.get('untouched'), undefined, 'must not read through symlinked modes.json')
  await fileLinkedModes.set('s2', 'acceptEdits')
  assert.equal(await readFile(extFile, 'utf8'), '{"untouched":"yes"}', 'must not overwrite symlinked modes.json target')

  // 2. Bounded deterministic 64-seed interleaving of concurrent load() with set()/remove().
  const raceHome = join(base, 'race-home')
  await mkdir(raceHome, { recursive: true })
  let seed = 0x9e3779b9
  const rand = () => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
    return seed
  }
  const keys = ['sA', 'sB', 'sC']
  const modeValues = ['default', 'plan', 'acceptEdits', 'bypassPermissions']

  for (let trial = 0; trial < 64; trial++) {
    const initial = { sA: 'default', sB: 'plan' }
    await writeFile(join(raceHome, 'modes.json'), JSON.stringify(initial))
    const store = modeStore(raceHome, () => {})
    const expected = new Map(Object.entries(initial))

    const loadP = store.load()
    const ops = []
    const opCount = 2 + (rand() % 4)
    for (let i = 0; i < opCount; i++) {
      const k = keys[rand() % keys.length]
      if ((rand() & 1) === 0) {
        const m = modeValues[rand() % modeValues.length]
        expected.set(k, m)
        ops.push(store.set(k, m))
      } else {
        expected.delete(k)
        ops.push(store.remove(k))
      }
    }
    await Promise.all([loadP, ...ops])
    await store.saved()

    for (const k of keys) {
      assert.equal(store.get(k), expected.get(k), `seed trial ${trial} mismatch for ${k}`)
    }
    const persisted = JSON.parse(await readFile(join(raceHome, 'modes.json'), 'utf8'))
    for (const k of keys) {
      assert.equal(persisted[k], expected.get(k), `seed trial ${trial} disk mismatch for ${k}`)
    }
  }
})
