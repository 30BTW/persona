import assert from 'node:assert/strict'
import fs, { closeSync, mkdirSync, mkdtempSync, openSync, rmSync, statSync, utimesSync, writeFileSync, writeSync } from 'node:fs'
import fsPromises from 'node:fs/promises'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import {
  hasCachedTranscript,
  lookupCachedItem,
  protectBrainDir,
  readTranscript,
  readTranscriptAsync,
  releaseColdTranscriptCaches,
  stepsToItems,
} from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const PNG = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0])

function makeStep(index, content, extra = {}) {
  return {
    step_index: index,
    type: 'PLANNER_RESPONSE',
    source: 'MODEL',
    status: 'DONE',
    created_at: `2026-12-31T08:${String(Math.floor(index / 60) % 60).padStart(2, '0')}:${String(index % 60).padStart(2, '0')}Z`,
    content,
    ...extra,
  }
}

function writeSizedTranscript(root, name, targetBytes, padLen = 2000, extraTailSteps = []) {
  const dir = join(root, name)
  const logs = join(dir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const pad = 'x'.repeat(padLen)
  const approxLine = padLen + 150
  const count = Math.max(4, Math.ceil(targetBytes / approxLine))
  const fd = openSync(file, 'w')
  try {
    let chunk = ''
    for (let i = 0; i < count; i++) {
      const step = i % 100 === 0
        ? makeStep(i, `<USER_REQUEST>\nPrompt ${name} ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT' })
        : makeStep(i, `${name}-${i}-${pad}`)
      chunk += `${JSON.stringify(step)}\n`
      if (chunk.length >= 1 << 20) {
        writeSync(fd, chunk)
        chunk = ''
      }
    }
    for (let j = 0; j < extraTailSteps.length; j++) {
      chunk += `${JSON.stringify({ ...extraTailSteps[j], step_index: count + j })}\n`
    }
    if (chunk) writeSync(fd, chunk)
  } finally {
    closeSync(fd)
  }
  const past = new Date(Date.now() - 60_000)
  utimesSync(file, past, past)
  return { dir, file, count: count + extraTailSteps.length, size: statSync(file).size }
}

function deferred() {
  let resolve
  const promise = new Promise((r) => { resolve = r })
  return { promise, resolve }
}

test('small foreground transcript reads are not head-of-line blocked when huge and medium reads saturate the general slots, and stay bounded on their fast lane', { timeout: 30_000 }, async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'agy-small-fast-lane-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))

  const huge = writeSizedTranscript(root, 'huge-17m', 17 * 1024 * 1024, 4200)
  const medium = writeSizedTranscript(root, 'medium-4m', 4 * 1024 * 1024, 2400)
  const smalls = Array.from({ length: 6 }, (_, i) => writeSizedTranscript(root, `small-${i}`, 400 * 1024, 1000))
  t.after(() => {
    releaseColdTranscriptCaches(huge.dir, 0)
    releaseColdTranscriptCaches(medium.dir, 0)
    for (const s of smalls) releaseColdTranscriptCaches(s.dir, 0)
  })
  assert.ok(huge.size > 16 * 1024 * 1024)
  assert.ok(medium.size > 2 * 1024 * 1024 && medium.size < 16 * 1024 * 1024)
  assert.ok(smalls.every((s) => s.size > 300 * 1024 && s.size < 2 * 1024 * 1024))

  const hugeEntered = deferred()
  const mediumEntered = deferred()
  const releaseSlow = deferred()
  let inFlightSmall = 0
  let peakSmall = 0
  let slowStillHeld = true

  const origReadFile = fsPromises.readFile
  const origOpen = fsPromises.open
  fsPromises.readFile = async function (p, ...args) {
    const target = String(p)
    if (target === huge.file) {
      hugeEntered.resolve()
      await releaseSlow.promise
      return origReadFile.call(this, p, ...args)
    }
    if (target === medium.file) {
      mediumEntered.resolve()
      await releaseSlow.promise
      return origReadFile.call(this, p, ...args)
    }
    if (smalls.some((s) => s.file === target)) {
      inFlightSmall++
      if (inFlightSmall > peakSmall) peakSmall = inFlightSmall
      try {
        await new Promise((r) => setTimeout(r, 20))
        return await origReadFile.call(this, p, ...args)
      } finally {
        inFlightSmall--
      }
    }
    return origReadFile.call(this, p, ...args)
  }
  fsPromises.open = async function (p, ...args) {
    const target = String(p)
    if (target === huge.file) {
      hugeEntered.resolve()
      await releaseSlow.promise
    } else if (target === medium.file) {
      mediumEntered.resolve()
      await releaseSlow.promise
    }
    return origOpen.call(this, p, ...args)
  }
  syncBuiltinESMExports()
  t.after(() => {
    releaseSlow.resolve()
    fsPromises.readFile = origReadFile
    fsPromises.open = origOpen
    syncBuiltinESMExports()
  })

  // Occupy BOTH general async read slots: 1 huge (>16 MiB) + 1 medium (~4 MiB).
  const hugePromise = readTranscriptAsync(huge.dir, true, { priority: 'high' })
  const mediumPromise = readTranscriptAsync(medium.dir, true, { priority: 'high' })
  await Promise.all([hugeEntered.promise, mediumEntered.promise])

  // While both general slots remain held, 6 concurrent foreground small reads must
  // complete immediately on the dedicated small-read fast lane (capped at concurrency 2).
  const smallResults = await Promise.all(
    smalls.map((s, idx) => readTranscriptAsync(s.dir, true, { priority: idx < 3 ? 'interactive' : 'high' })),
  )
  assert.equal(slowStillHeld, true, 'small foreground reads must finish before huge and medium reads are released')
  assert.equal(peakSmall, 2, `small fast lane concurrency must be parallel and bounded at 2 (saw ${peakSmall})`)
  for (let i = 0; i < smalls.length; i++) {
    assert.equal(smallResults[i].steps.length, smalls[i].count)
  }

  // Verify a queued low-priority small read stays blocked while general slots are full,
  // then runs immediately on the small lane when a foreground caller promotes the flight.
  const promotedSmall = writeSizedTranscript(root, 'small-promoted', 350 * 1024, 1000)
  t.after(() => releaseColdTranscriptCaches(promotedSmall.dir, 0))
  let lowResolvedBeforePromote = false
  const lowFlight = readTranscriptAsync(promotedSmall.dir, true, { priority: 'low', cold: true }).then((res) => {
    lowResolvedBeforePromote = true
    return res
  })
  await new Promise((r) => setTimeout(r, 30))
  assert.equal(lowResolvedBeforePromote, false, 'low-priority small read must not bypass general slot throttling before promotion')
  const promotedRes = await readTranscriptAsync(promotedSmall.dir, true, { priority: 'interactive' })
  assert.equal(promotedRes.steps.length, promotedSmall.count)
  assert.equal((await lowFlight).steps.length, promotedSmall.count)

  // Release the held huge and medium reads and verify both complete cleanly.
  slowStillHeld = false
  releaseSlow.resolve()
  const [hugeRes, mediumRes] = await Promise.all([hugePromise, mediumPromise])
  assert.equal(hugeRes.steps.length, huge.count)
  assert.equal(mediumRes.steps.length, medium.count)
})

test('watched large-session cache rotation evicts stale large entries before touching the protected small-file quota in transcriptCache and itemsCache', { timeout: 60_000 }, async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'agy-two-phase-quota-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))

  // Warm 4 small ordinary (tier 1) sessions well within the 16 MiB / 48 MiB small-file quota.
  const smalls = Array.from({ length: 4 }, (_, i) => writeSizedTranscript(root, `small-hot-${i}`, 500 * 1024, 1000))
  const smallKeys = []
  const smallSteps = []
  const smallItemIds = []
  t.after(() => {
    for (const s of smalls) releaseColdTranscriptCaches(s.dir, 0)
  })
  for (let i = 0; i < smalls.length; i++) {
    const tr = readTranscript(smalls[i].dir, true)
    assert.equal(hasCachedTranscript(smalls[i].file), true)
    const key = `${smalls[i].dir}|0|0|h-small-${i}`
    const mapped = stepsToItems(tr.steps, {
      brainDir: smalls[i].dir,
      full: false,
      includeMedia: false,
      cacheSlot: `${smalls[i].dir}|0|0`,
      cacheKey: key,
    })
    smallKeys.push(key)
    smallSteps.push(tr.steps)
    smallItemIds.push(mapped.items[0].id)
  }

  // (a) itemsCache rotation: 4 watched (tier 3) ~14 MiB transcripts each produce ~24+ MiB itemWeight
  // (4 x 24 MiB > 64 MiB MAX_PROTECTED_ITEMS_CACHE_BYTES). Rotating them must evict older watched
  // large snapshots instead of wiping the tier-1 small sessions in Phase 1.
  const watchedItems = Array.from({ length: 4 }, (_, i) => writeSizedTranscript(root, `watched-items-${i}`, 14 * 1024 * 1024, 6000))
  t.after(() => {
    for (const w of watchedItems) {
      protectBrainDir(w.dir, false)
      releaseColdTranscriptCaches(w.dir, 0)
    }
  })
  for (let i = 0; i < watchedItems.length; i++) {
    protectBrainDir(watchedItems[i].dir, true)
    const tr = readTranscript(watchedItems[i].dir, true)
    stepsToItems(tr.steps, {
      brainDir: watchedItems[i].dir,
      full: false,
      includeMedia: false,
      cacheSlot: `${watchedItems[i].dir}|0|0`,
      cacheKey: `${watchedItems[i].dir}|0|0|h-watched-items-${i}`,
    })
  }
  for (let i = 0; i < smalls.length; i++) {
    assert.ok(
      lookupCachedItem(smallKeys[i], smallSteps[i], smallItemIds[i], smallSteps[i].length, false),
      `small session ${i} must remain in itemsCache after watched large-session rotation`,
    )
  }
  for (const w of watchedItems) {
    protectBrainDir(w.dir, false)
    releaseColdTranscriptCaches(w.dir, 0)
  }

  // (b) transcriptCache rotation: 5 watched (tier 3) ~60 MiB transcripts (> 256 MiB MAX_TRANSCRIPT_CACHE_WEIGHT
  // combined). Rotating through all 5 must evict stale watched large transcripts without evicting
  // the protected small sessions.
  const watchedHuge = Array.from({ length: 5 }, (_, i) => writeSizedTranscript(root, `watched-huge-${i}`, 58 * 1024 * 1024, 24_000))
  t.after(() => {
    for (const w of watchedHuge) {
      protectBrainDir(w.dir, false)
      releaseColdTranscriptCaches(w.dir, 0)
    }
  })
  for (const w of watchedHuge) {
    protectBrainDir(w.dir, true)
    const tr = await readTranscriptAsync(w.dir, true, { priority: 'high' })
    assert.equal(tr.steps.length, w.count)
  }
  for (let i = 0; i < smalls.length; i++) {
    assert.equal(
      hasCachedTranscript(smalls[i].file),
      true,
      `small session ${i} must survive watched >256 MiB transcriptCache rotation`,
    )
  }
  // Confirm oldest watched huge entry was evicted while newest watched huge entry was admitted.
  assert.equal(hasCachedTranscript(watchedHuge[0].file), false, 'oldest watched huge session should be evicted to stay within 256 MiB weight cap')
  assert.equal(hasCachedTranscript(watchedHuge[watchedHuge.length - 1].file), true, 'newest watched huge session should be admitted')
})

test('session.image resolves media via checkpointIndexes without full-transcript disk rereads after full cache eviction', { timeout: 30_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-image-checkpoint-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const rawId = '51269000-0000-4000-8000-000000000001'
  const sid = `agy-${rawId}`
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const assetPath = join(brainDir, 'shot.png')
  writeFileSync(assetPath, PNG)

  // Build >16 MiB transcript with ~2200 steps (>= 4 checkpoint blocks of 512 steps)
  // and place a GENERIC media step inside block 2 (around step 1100) so it is NOT in
  // the rolling tail and must be served via checkpoint slice after full cache release.
  const file = join(logs, 'transcript_full.jsonl')
  const totalSteps = 2200
  const imageStepIdx = 1100
  const pad = 'p'.repeat(7800)
  const fd = openSync(file, 'w')
  try {
    let chunk = ''
    for (let i = 0; i < totalSteps; i++) {
      let step
      if (i === imageStepIdx) {
        step = {
          step_index: i,
          type: 'GENERIC',
          status: 'DONE',
          created_at: '2026-12-31T08:18:20Z',
          media: [{ mime_type: 'image/png', uri: 'shot.png' }],
        }
      } else if (i % 100 === 0) {
        step = makeStep(i, `<USER_REQUEST>\nPrompt ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT' })
      } else {
        step = makeStep(i, `Step ${i} ${pad}`)
      }
      chunk += `${JSON.stringify(step)}\n`
      if (chunk.length >= 1 << 20) {
        writeSync(fd, chunk)
        chunk = ''
      }
    }
    if (chunk) writeSync(fd, chunk)
  } finally {
    closeSync(fd)
  }
  const past = new Date(Date.now() - 60_000)
  utimesSync(file, past, past)
  const fileSize = statSync(file).size
  assert.ok(fileSize > 16 * 1024 * 1024, `expected >16 MiB fixture, got ${fileSize}`)

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  try {
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
      .run(rawId, 'CASCADE_RUN_STATUS_IDLE', totalSteps, 'Image Checkpoint', JSON.stringify([`file://${home}`]), '2026-12-31T08:30:00Z')
  } finally {
    db.close()
  }

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ agyBin: join(home, 'missing'), agyDir, home, socketPath: node.path, refreshMs: 0, watchPollMs: 5000, log: () => {} })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready
  await until('session listed', () => (node.last('runtime.sessions')?.sessions?.length ?? 0) >= 1, 15_000)

  // Warm items() once to seed rollingTails and checkpointIndexes (unwatched >16 MiB
  // full transcript cache is automatically released right after).
  const initial = await node.peer.call('session.items', { session_id: sid, turns: 1 })
  assert.ok(initial.items.length > 0)
  assert.equal(hasCachedTranscript(file), false, 'unwatched >16 MiB full transcript cache should be released after seeding checkpoints')

  // Fetch the exact image item ID via before_seq paging (which also uses checkpoints)
  // before resetting the read meter so session.image is measured in isolation.
  const imgPage = await node.peer.call('session.items', { session_id: sid, before_seq: imageStepIdx + 5, limit: 20 })
  const imgItem = imgPage.items.find((it) => it.kind === 'image' && it.seq === imageStepIdx + 1)
  assert.ok(imgItem?.id, 'expected image item at target seq')
  assert.equal(hasCachedTranscript(file), false, 'unwatched >16 MiB full transcript cache should remain released')

  // Meter all transcript disk reads during session.image.
  let bytesRead = 0
  let opens = 0
  const origOpen = fsPromises.open
  const origReadFile = fsPromises.readFile
  const origReadFileSync = fs.readFileSync
  fsPromises.open = async function (p, ...args) {
    const fh = await origOpen.call(this, p, ...args)
    if (String(p) === file) {
      opens++
      const origRead = fh.read.bind(fh)
      fh.read = async (...rargs) => {
        const res = await origRead(...rargs)
        bytesRead += res?.bytesRead || 0
        return res
      }
    }
    return fh
  }
  fsPromises.readFile = async function (p, ...args) {
    const data = await origReadFile.call(this, p, ...args)
    if (String(p) === file) {
      opens++
      bytesRead += Buffer.byteLength(data)
    }
    return data
  }
  fs.readFileSync = function (p, ...args) {
    const data = origReadFileSync.call(this, p, ...args)
    if (String(p) === file) {
      opens++
      bytesRead += Buffer.byteLength(data)
    }
    return data
  }
  syncBuiltinESMExports()
  t.after(() => {
    fsPromises.open = origOpen
    fsPromises.readFile = origReadFile
    fs.readFileSync = origReadFileSync
    syncBuiltinESMExports()
  })

  const img = await node.peer.call('session.image', { session_id: sid, item_id: imgItem.id })
  assert.deepEqual(img, { mime: 'image/png', data: PNG.toString('base64') })
  assert.ok(opens >= 1 && bytesRead > 0 && bytesRead < fileSize * 0.35,
    `session.image should read only the checkpoint block slice instead of the full transcript (read ${bytesRead} of ${fileSize} bytes)`)
  assert.equal(hasCachedTranscript(file), false, 'checkpoint image lookup must not reload the full >16 MiB transcript into transcriptCache')
  t.diagnostic(`session.image via checkpoint: opens=${opens}, bytesRead=${bytesRead} of ${fileSize}`)
})
