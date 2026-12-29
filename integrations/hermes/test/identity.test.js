import assert from 'node:assert/strict'
import { existsSync, lstatSync } from 'node:fs'
import { mkdir, mkdtemp, rm, symlink, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { identities } from '../lib/identity.js'

test('identities.save rejects path traversal / invalid IDs and symlinked directories or records', async (t) => {
  const base = await mkdtemp(join(tmpdir(), 'hermes-id-sec-'))
  t.after(() => rm(base, { recursive: true, force: true }))
  const home = join(base, 'home')
  const store = identities(home, () => {})

  await assert.rejects(() => store.save('../escaped', 'hermes-valid'), /invalid/i)
  await assert.rejects(() => store.save('a/b', 'hermes-valid'), /invalid/i)
  await assert.rejects(() => store.save('valid-raw', '../bad-id'), /invalid/i)
  assert.equal(existsSync(join(base, 'escaped.json')), false)

  // Symlinked persona-acp directory must be rejected on save and skipped on load.
  const externalDir = join(base, 'external')
  await mkdir(externalDir, { recursive: true })
  await writeFile(join(externalDir, 'ext1.json'), JSON.stringify({ version: 1, id: 'hermes-ext1' }))
  const linkHome = join(base, 'link-home')
  await mkdir(linkHome, { recursive: true })
  await symlink(externalDir, join(linkHome, 'persona-acp'))
  const linkedStore = identities(linkHome, () => {})
  await assert.rejects(() => linkedStore.save('sess-1', 'hermes-sess-1'), /symlink/i)
  assert.equal(existsSync(join(externalDir, 'sess-1.json')), false)
  await linkedStore.load()
  assert.equal(linkedStore.get('ext1'), undefined, 'must not read through symlinked persona-acp directory')

  // Symlinked record inside real persona-acp directory must be ignored on load, rejected on save, and untouched on remove.
  const realHome = join(base, 'real-home')
  await mkdir(join(realHome, 'persona-acp'), { recursive: true })
  await symlink(join(externalDir, 'ext1.json'), join(realHome, 'persona-acp', 'linked.json'))
  const realStore = identities(realHome, () => {})
  await realStore.load()
  assert.equal(realStore.get('linked'), undefined, 'must not follow symlinked record on load')
  await assert.rejects(() => realStore.save('linked', 'hermes-linked'), /symlink/i)
  await realStore.remove('linked')
  assert.equal(lstatSync(join(realHome, 'persona-acp', 'linked.json')).isSymbolicLink(), true)
  assert.equal(existsSync(join(externalDir, 'ext1.json')), true)
})

test('identities.load does not clobber concurrent save/remove mutations (64-seed interleaving)', async (t) => {
  const base = await mkdtemp(join(tmpdir(), 'hermes-id-race-'))
  t.after(() => rm(base, { recursive: true, force: true }))
  const home = join(base, 'home')
  const dir = join(home, 'persona-acp')
  await mkdir(dir, { recursive: true })

  let seed = 0x243f6a88
  const rand = () => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
    return seed
  }
  const keys = ['rawA', 'rawB', 'rawC']

  for (let trial = 0; trial < 64; trial++) {
    await rm(dir, { recursive: true, force: true })
    await mkdir(dir, { recursive: true })
    await writeFile(join(dir, 'rawA.json'), JSON.stringify({ version: 1, id: 'hermes-init-a' }))
    await writeFile(join(dir, 'rawB.json'), JSON.stringify({ version: 1, id: 'hermes-init-b' }))

    const store = identities(home, () => {})
    const expected = new Map([['rawA', 'hermes-init-a'], ['rawB', 'hermes-init-b']])

    const loadP = store.load()
    const ops = []
    const opCount = 2 + (rand() % 4)
    for (let i = 0; i < opCount; i++) {
      const k = keys[rand() % keys.length]
      if ((rand() & 1) === 0) {
        const nextId = `hermes-${trial}-${i}`
        expected.set(k, nextId)
        ops.push(store.save(k, nextId))
      } else {
        expected.delete(k)
        ops.push(store.remove(k))
      }
    }
    await Promise.all([loadP, ...ops])

    for (const k of keys) {
      assert.equal(store.get(k), expected.get(k), `seed trial ${trial} memory mismatch for ${k}`)
    }
    const reloaded = identities(home, () => {})
    await reloaded.load()
    for (const k of keys) {
      assert.equal(reloaded.get(k), expected.get(k), `seed trial ${trial} disk mismatch for ${k}`)
    }
  }
})
