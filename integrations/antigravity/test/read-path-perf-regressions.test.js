import assert from 'node:assert/strict'
import fs, { appendFileSync, mkdirSync, mkdtempSync, rmSync, statSync, writeFileSync } from 'node:fs'
import fsPromises from 'node:fs/promises'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode } from '../../runtime-sdk/testing/fake-node.js'
import {
  boundNavAnswerText,
  extractNavItems,
  missingNativeTailFromMeta,
  navExtractIndexProse,
} from '../lib/navigation-prose.js'
import { stepsToItems } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

test('missingNativeTailFromMeta uses denseEnd so contiguous >32-step growth stays O(1) while gaps still surface', () => {
  const recent = Array.from({ length: 32 }, (_, i) => 120 + i)
  const contiguousMeta = { count: 152, denseEnd: 152, recentIndices: recent }
  // summary_behind: native.step_count (100) is far behind recentIndices[0] (120),
  // but denseEnd (152) proves every index 0..99 is present.
  assert.deepEqual(missingNativeTailFromMeta(contiguousMeta, 100), [])
  assert.deepEqual(missingNativeTailFromMeta(contiguousMeta, 152), [])
  // Missing steps beyond denseEnd are still detected.
  assert.deepEqual(missingNativeTailFromMeta(contiguousMeta, 155), [152, 153, 154])

  // Real gap at step 50: denseEnd stops at 50, so stale recentIndices conservatively flags [92].
  const gappedMeta = { count: 151, denseEnd: 50, recentIndices: recent }
  assert.deepEqual(missingNativeTailFromMeta(gappedMeta, 100), [92])

  // Gap inside the recentIndices window is reported precisely.
  const tailGapMeta = { count: 151, denseEnd: 148, recentIndices: recent.filter((n) => n !== 148) }
  assert.deepEqual(missingNativeTailFromMeta(tailGapMeta, 150), [148])
})

test('boundNavAnswerText and extractNavItems keep compact 512-char excerpts without losing prose behind markup', () => {
  const leadMarkup = '<system-reminder>' + 'noise '.repeat(120) + '</system-reminder>\n```js\n' + 'x = 1;\n'.repeat(80) + '```\n'
  const proseBody = 'Final summary explains the exact fix and measured latency improvement.'
  const raw = leadMarkup + proseBody
  const prose = navExtractIndexProse(raw)
  assert.equal(prose, proseBody)
  const bounded = boundNavAnswerText(raw, prose, 512)
  assert.ok(bounded.length <= 512)
  assert.equal(navExtractIndexProse(bounded), proseBody)

  // Surrogate pair straddling index 511 stays well-formed.
  const emojiRaw = 'a'.repeat(511) + '🙂'.repeat(40)
  const emojiBounded = boundNavAnswerText(emojiRaw, navExtractIndexProse(emojiRaw), 512)
  assert.ok(emojiBounded.isWellFormed())
  assert.ok(emojiBounded.length <= 512)

  // extractNavItems caps stored assistant answer text to <= 512 chars and stops after >= 400 prose chars per turn.
  const items = [
    { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'question' },
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'First answer sentence. '.repeat(200) },
    { id: '3#0', seq: 3, role: 'assistant', kind: 'text', text: 'Second answer should be skipped once turnAnswerChars >= 400.' },
  ]
  const ext = extractNavItems(items)
  assert.equal(ext.answers.length, 1)
  assert.ok(ext.answers[0].text.length <= 512)
})

test('stepsToItems deferred assistant preview preserves sentinel, interrupted turns, and checkpoint parity', () => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-05T10:00:00Z', content: 'hi' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: '2026-12-05T10:00:01Z', content: 'First   reply\nwith   spaces   ' + 'x'.repeat(300) },
    { step_index: 2, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: '2026-12-05T10:00:02Z', content: 'BOTMUX_NOTHING_TO_SEND' },
    { step_index: 3, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-05T10:00:03Z', content: 'next' },
    { step_index: 4, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: '2026-12-05T10:00:04Z', content: 'Answer   before\t\ninterrupt' },
    { step_index: 5, type: 'ERROR_MESSAGE', status: 'DONE', created_at: '2026-12-05T10:00:05Z', content: 'user cancelled the request' },
  ]
  const full = stepsToItems(steps, { full: false, captureStateAt: 3, captureEndState: true })
  assert.equal(full.lastText, 'Answer before interrupt')
  assert.equal(full.capturedState.lastText, 'First reply with spaces ' + 'x'.repeat(176) + '…')

  const resumed = stepsToItems(steps.slice(3), {
    full: false,
    stepOffset: 3,
    resumeState: full.capturedState,
    resumeItems: full.capturedItems,
  })
  assert.equal(resumed.lastText, full.lastText)
  assert.deepEqual(resumed.items.map((it) => it.id), full.items.map((it) => it.id))
})

function makeLine(index, type, content, extra = {}) {
  return JSON.stringify({
    step_index: index,
    type,
    source: type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL',
    status: 'DONE',
    created_at: `2026-12-05T10:${String(Math.floor(index / 60) % 60).padStart(2, '0')}:${String(index % 60).padStart(2, '0')}Z`,
    content,
    ...extra,
  }) + '\n'
}

test('active watched session stays O(delta) across >32 appends during summary_behind and stalled cutChecks', { timeout: 30_000 }, async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'agy-read-path-reg-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const agyDir = join(root, 'agy')
  const rawId = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
  const logs = join(agyDir, 'brain', rawId, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const initSteps = 300
  let buf = ''
  for (let i = 0; i < initSteps; i++) {
    buf += i % 10 === 0
      ? makeLine(i, 'USER_INPUT', `Turn ${i / 10} prompt ` + 'p'.repeat(400))
      : makeLine(i, 'PLANNER_RESPONSE', `Step ${i} reply ` + 'r'.repeat(1800))
  }
  writeFileSync(file, buf)
  const st0 = statSync(file, { bigint: true })
  const fileSize = Number(st0.size)
  const origNow = Date.now
  let nowMs = Math.max(Number(st0.mtimeMs), Number(st0.ctimeMs)) + 5_000
  Date.now = () => nowMs
  t.after(() => { Date.now = origNow })

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(
    rawId, 'CASCADE_RUN_STATUS_IDLE', initSteps, 'Summary Behind Session', '[]', '2026-12-05T10:05:00Z',
  )
  db.close()

  // Stalling fake CLI so maybeReconcileNativeCut stays pending past cutWaitMs.
  const fakeCli = join(root, 'fake-agy.mjs')
  writeFileSync(fakeCli, '#!/usr/bin/env node\nsetInterval(() => {}, 60_000)\n', { mode: 0o755 })

  const origReadFile = fsPromises.readFile
  const origOpen = fsPromises.open
  let readFiles = 0
  let bytesRead = 0
  fsPromises.readFile = async function (p, ...args) {
    const out = await origReadFile.call(this, p, ...args)
    if (typeof p === 'string' && p === file) {
      readFiles++
      bytesRead += Buffer.isBuffer(out) ? out.length : Buffer.byteLength(String(out))
    }
    return out
  }
  fsPromises.open = async function (p, ...args) {
    const fh = await origOpen.call(this, p, ...args)
    if (typeof p === 'string' && p === file) {
      const origRead = fh.read.bind(fh)
      fh.read = async function (...rargs) {
        const res = await origRead(...rargs)
        if (res?.bytesRead > 0) bytesRead += res.bytesRead
        return res
      }
    }
    return fh
  }
  syncBuiltinESMExports()
  t.after(() => {
    fsPromises.readFile = origReadFile
    fsPromises.open = origOpen
    syncBuiltinESMExports()
  })

  const node = await startFakeNode(t)
  const rt = createAgyRuntime({
    agyDir,
    home: root,
    socketPath: node.path,
    agyBin: fakeCli,
    cutWaitMs: 60,
    refreshMs: 0,
    maxSessions: 0,
    orphanSweep: false,
    log: () => {},
  })
  t.after(() => rt.stop())
  rt.start()
  await node.ready

  const pid = `agy-${rawId}`
  await node.peer.call('session.watch', { session_id: pid, active: true })

  // Seed rollingTail, navHighlightIndex, and checkpointIndex once.
  const seed = await node.peer.call('session.items', { session_id: pid, after_seq: initSteps - 5, lazy_images: true })
  assert.equal(seed.to_seq, initSteps)

  // Warm highlights&meta_only must not trigger any full-file read.
  readFiles = 0
  bytesRead = 0
  const nav0 = await node.peer.call('session.items', { session_id: pid, highlights: true, meta_only: true, user_inputs: true, compact_events: true })
  assert.equal(nav0.user_inputs_compact, true)
  assert.equal(readFiles, 0)
  assert.equal(bytesRead, 0)

  // Append 40 steps (> 32 recentIndices window!) while summary_db stays stuck at initSteps.
  readFiles = 0
  bytesRead = 0
  for (let k = 0; k < 40; k++) {
    const idx = initSteps + k
    appendFileSync(file, makeLine(idx, k % 5 === 0 ? 'USER_INPUT' : 'PLANNER_RESPONSE', `Live append ${idx} ` + 'z'.repeat(200)))
    const st = statSync(file, { bigint: true })
    nowMs = Math.max(nowMs + 100, Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 2_000)
    const res = await node.peer.call('session.items', { session_id: pid, after_seq: idx, lazy_images: true })
    assert.equal(res.to_seq, idx + 1)
    assert.ok(res.items.length >= 1)
  }
  // At most 1 fallback on the first append while cutCheck starts within cutWaitMs;
  // all subsequent appends (including past +32) must stay O(delta).
  assert.ok(readFiles <= 1, `expected <=1 full read across 40 appends during summary_behind, got ${readFiles}`)
  assert.ok(bytesRead < fileSize * 2, `expected O(delta) total bytes read, got ${bytesRead} vs fileSize ${fileSize}`)

  // Highlights&meta_only and mid-file after_seq stay O(delta) with zero full-file rereads.
  readFiles = 0
  bytesRead = 0
  const navAfter = await node.peer.call('session.items', { session_id: pid, highlights: true, meta_only: true, user_inputs: true, compact_events: true })
  assert.equal(navAfter.to_seq, initSteps + 40)
  assert.equal(navAfter.user_inputs_compact, true)
  const mid = await node.peer.call('session.items', { session_id: pid, after_seq: 100, lazy_images: true })
  assert.ok(mid.items.length > 0 && mid.items[0].seq > 100)
  assert.equal(readFiles, 0)
  assert.ok(bytesRead < fileSize / 2, `expected incremental/checkpoint read, got ${bytesRead}`)

  const stats = rt._debugStats()
  assert.equal(stats.nativeCutCheckCount, 1, 'stalled native cut check must be in flight during summary_behind')
  assert.equal(stats.navHighlightCount, 1)
  assert.equal(stats.navHighlightBytes, stats.navHighlightActualBytes)
  assert.equal(stats.rollingTailCount, 1)
  assert.equal(stats.rollingTailBytes, stats.rollingTailActualBytes)
})
