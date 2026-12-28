import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { inspectSessionFile, createSessionStore, scanFirstNonEmptyLineBounded } from '../lib/rpc/store.js'

test('inspectSessionFile accepts valid pending session files under symlinked roots and ..-prefixed basenames', (t) => {
  const base = mkdtempSync(join(tmpdir(), 'persona-pi-store-paths-'))
  t.after(() => rmSync(base, { recursive: true, force: true }))

  // Create a symlinked parent pointing to a real directory (mirrors macOS /var -> /private/var
  // or a symlinked home/data directory).
  const realRoot = join(base, 'real-home')
  const linkRoot = join(base, 'link-home')
  mkdirSync(join(realRoot, 'sessions'), { recursive: true })
  symlinkSync(realRoot, linkRoot)

  const sessionsRootViaLink = join(linkRoot, 'sessions')
  const realSessionsRoot = realpathSync(sessionsRootViaLink)

  // 1) Pending file whose session directory does not exist yet, accessed through the symlinked root.
  const pendingUncreated = join(sessionsRootViaLink, 'sess-pending-1', 'chat.jsonl')
  const res1 = inspectSessionFile('sess-pending-1', pendingUncreated, sessionsRootViaLink)
  assert.equal(res1.kind, 'pending')
  assert.equal(res1.persisted, false)
  assert.equal(res1.path, join(realSessionsRoot, 'sess-pending-1', 'chat.jsonl'))

  // 2) Pending file in a nested not-yet-created subdirectory under the symlinked root.
  mkdirSync(join(realRoot, 'sessions', 'sess-pending-2'), { recursive: true })
  const pendingNested = join(sessionsRootViaLink, 'sess-pending-2', 'sub', 'chat.jsonl')
  const res2 = inspectSessionFile('sess-pending-2', pendingNested, sessionsRootViaLink)
  assert.equal(res2.kind, 'pending')
  assert.equal(res2.persisted, false)
  assert.equal(res2.path, join(realSessionsRoot, 'sess-pending-2', 'sub', 'chat.jsonl'))

  // 3) Valid file inside the session directory whose basename starts with "..".
  const dotDotId = 'sess-dotdot'
  const dotDotDir = join(realRoot, 'sessions', dotDotId)
  mkdirSync(dotDotDir, { recursive: true })
  const dotDotFile = join(dotDotDir, '..session.jsonl')
  writeFileSync(dotDotFile, `${JSON.stringify({ type: 'session', version: 3, id: dotDotId })}\n`)
  const res3 = inspectSessionFile(dotDotId, dotDotFile, sessionsRootViaLink)
  assert.equal(res3.kind, 'persisted')
  assert.equal(res3.persisted, true)
  assert.equal(res3.path, realpathSync(dotDotFile))

  // 4) Symlinked intermediate session directory escaping outside sessionsRoot is still rejected
  // even when the child subdirectory does not exist yet.
  const outside = join(base, 'outside')
  mkdirSync(outside, { recursive: true })
  symlinkSync(outside, join(realRoot, 'sessions', 'sess-escaped'))
  assert.throws(
    () => inspectSessionFile('sess-escaped', join(sessionsRootViaLink, 'sess-escaped', 'missing-sub', 'chat.jsonl'), sessionsRootViaLink),
    (err) => err.code === 'bad_request',
  )
})

test('createSessionStore refuses symlinked sessions.json and ignores symlinked session dirs during backfill', (t) => {
  const base = realpathSync(mkdtempSync(join(tmpdir(), 'persona-pi-store-sym-')))
  t.after(() => rmSync(base, { recursive: true, force: true }))

  // 1) Symlinked sessions.json pointing to an external file must be rejected instead of read/followed.
  const dataDir1 = join(base, 'data-1')
  const outsideFile = join(base, 'outside-sessions.json')
  mkdirSync(dataDir1, { recursive: true })
  writeFileSync(outsideFile, JSON.stringify([{ id: 'forged-sess', title: 'External' }]))
  symlinkSync(outsideFile, join(dataDir1, 'sessions.json'))
  assert.throws(
    () => createSessionStore({ dataDir: dataDir1 }),
    (err) => err.code === 'bad_request',
    'symlinked sessions.json must be rejected fail-closed',
  )

  // 2) Dangling symlink at sessions.json must also fail closed instead of being silently treated as empty.
  const dataDir2 = join(base, 'data-2')
  mkdirSync(dataDir2, { recursive: true })
  symlinkSync(join(base, 'does-not-exist.json'), join(dataDir2, 'sessions.json'))
  assert.throws(
    () => createSessionStore({ dataDir: dataDir2 }),
    (err) => err.code === 'bad_request',
    'dangling symlink at sessions.json must be rejected fail-closed',
  )

  // 3) Symlinked sessions/<id> directory must NOT be traversed by backfillNativeFile to poison nativeSessionFile/nativeSessionDir.
  const dataDir3 = join(base, 'data-3')
  const outsideDir = join(base, 'outside-dir')
  mkdirSync(join(dataDir3, 'sessions'), { recursive: true })
  mkdirSync(outsideDir, { recursive: true })
  writeFileSync(join(outsideDir, 'leaked.jsonl'), `${JSON.stringify({ type: 'session', version: 3, id: 'sess-sym-dir' })}\n`)
  symlinkSync(outsideDir, join(dataDir3, 'sessions', 'sess-sym-dir'))
  writeFileSync(join(dataDir3, 'sessions.json'), JSON.stringify([{ id: 'sess-sym-dir', title: 'Symlinked dir' }]))

  const store = createSessionStore({ dataDir: dataDir3 })
  const row = store.get('sess-sym-dir')
  assert.ok(row)
  assert.equal(row.nativeSessionFile, '', 'backfill must not adopt files from a symlinked session directory')
  assert.equal(row.nativeSessionDir, '', 'backfill must not record a symlinked session directory')
  assert.equal(row.nativeSessionFileError, undefined)
})

test('scanFirstNonEmptyLineBounded flushes trailing incomplete UTF-8 bytes at EOF', (t) => {
  const base = mkdtempSync(join(tmpdir(), 'persona-pi-store-utf8-'))
  t.after(() => rmSync(base, { recursive: true, force: true }))

  const sessionsRoot = join(base, 'sessions')
  const id = 'sess-utf8'
  const dir = join(sessionsRoot, id)
  mkdirSync(dir, { recursive: true })
  const file = join(dir, 'truncated.jsonl')
  // Valid JSON header followed immediately by an incomplete 2-byte UTF-8 lead byte (0xC3) with no newline.
  const headerBuf = Buffer.concat([
    Buffer.from(JSON.stringify({ type: 'session', version: 3, id }), 'utf8'),
    Buffer.from([0xc3]),
  ])
  writeFileSync(file, headerBuf)

  const scanned = scanFirstNonEmptyLineBounded(file)
  assert.ok(scanned.line.includes('\uFFFD'), 'incomplete trailing UTF-8 byte at EOF must be flushed rather than silently dropped')
  assert.throws(
    () => inspectSessionFile(id, file, sessionsRoot),
    (err) => err.code === 'bad_request',
  )
})
