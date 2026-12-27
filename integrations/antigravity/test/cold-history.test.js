import assert from 'node:assert/strict'
import { test } from 'node:test'
import { page } from '../../runtime-sdk/index.js'
import { coldTailPage, createColdHistoryCache } from '../lib/cold-history.js'

test('saveTail and saveItem invalidate prior cached entry when new entry exceeds MAX_ENTRY_BYTES', () => {
  const cache = createColdHistoryCache()
  const smallItems = [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'initial' }]
  cache.saveTail('conv-tail', { history: 'h1', toSeq: 1 }, { items: smallItems, history: 'h1', toSeq: 1 })
  assert.ok(cache.get('conv-tail'), 'small tail must be cached')

  // Final step group > 8 MiB (estimateItemBytes counts string.length * 2).
  const hugeItem = { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'x'.repeat(5 * 1024 * 1024) }
  cache.saveTail('conv-tail', { history: 'h2', toSeq: 2 }, { items: [hugeItem], history: 'h2', toSeq: 2 })
  assert.equal(cache.get('conv-tail'), undefined, 'oversized saveTail must invalidate stale cached entry')

  cache.saveItem('conv-item', { history: 'h1', toSeq: 1 }, smallItems[0])
  assert.ok(cache.get('conv-item'), 'small item must be cached')
  cache.saveItem('conv-item', { history: 'h2', toSeq: 2 }, hugeItem)
  assert.equal(cache.get('conv-item'), undefined, 'oversized saveItem must invalidate stale cached entry')
})

test('coldTailPage falls back when partial tail only has tool-bearing or non-boundary user items', () => {
  const cache = createColdHistoryCache()
  // Prefix has an automated user turn (no page prompts). Tail has a user item carrying tool_use_id.
  const prefixItems = [
    { id: '1#0', seq: 1, role: 'user', kind: 'text', wake: true, text: 'prefix automated turn' },
  ]
  for (let seq = 2; seq <= 2550; seq++) {
    prefixItems.push({ id: `${seq}#0`, seq, role: 'assistant', kind: 'text', text: `work ${seq}` })
  }
  const items = [
    ...prefixItems,
    { id: '2551#0', seq: 2551, role: 'user', kind: 'text', tool_use_id: 'call_1', text: 'tool result payload' },
    { id: '2552#0', seq: 2552, role: 'assistant', kind: 'text', text: 'final reply' },
  ]
  const meta = { history: 'h-tool-user', toSeq: 2552 }
  cache.saveTail('tool-user', meta, { items, ...meta })
  const entry = cache.get('tool-user')
  assert.equal(entry.complete, false)

  // Force a small tail window (before_seq=2553 with limit=2000) where only the tool-bearing user item sits in tail,
  // while the real non-tool user turn sits in the prefix: coldTailPage must NOT serve a truncated tail.
  const syntheticPartial = {
    ...entry,
    tail: items.slice(-2),
    complete: false,
    prefixMaxSeq: 2550,
    prefixPagePrompts: 0,
    prefixPromptDistance: 0,
  }
  const expected = page(items, { turns: 1, limit: 2000 }, meta)
  const actual = coldTailPage(syntheticPartial, { turns: 1, limit: 2000 })
  if (actual !== undefined) {
    assert.deepEqual(actual, expected)
  }

  // Same check for a multi-item seq group where the boundary item carries tool_use_id and the second item does not:
  // page() only inspects user turn boundaries, so lastUser stays -1 and scans into the prefix.
  const groupedItems = [
    { id: '1#0', seq: 1, role: 'user', kind: 'text', wake: true, text: 'prefix automated turn' },
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'prefix reply' },
    { id: '3#0', seq: 3, role: 'user', kind: 'text', tool_use_id: 'call_1', text: 'tool user boundary' },
    { id: '3#1', seq: 3, role: 'user', kind: 'text', wake: true, text: 'same-seq non-boundary user item' },
    { id: '4#0', seq: 4, role: 'assistant', kind: 'text', text: 'tail reply' },
  ]
  const groupedMeta = { history: 'h-grouped', toSeq: 4 }
  const groupedEntry = {
    bytes: 1024,
    tail: groupedItems.slice(2),
    complete: false,
    history: groupedMeta.history,
    toSeq: groupedMeta.toSeq,
    minSeq: 1,
    prefixMaxSeq: 2,
    prefixPagePrompts: 0,
    prefixPromptDistance: 0,
  }
  const groupedActual = coldTailPage(groupedEntry, { turns: 1, limit: 2000 })
  if (groupedActual !== undefined) {
    assert.deepEqual(groupedActual, page(groupedItems, { turns: 1, limit: 2000 }, groupedMeta))
  }
})

test('coldTailPage after_seq does not drop items with seq > toSeq or bypass prefixMaxSeq', () => {
  const items = [
    { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'hi' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'late item past toSeq' },
  ]
  const meta = { history: 'h-after', toSeq: 10 }
  const completeEntry = {
    bytes: 512,
    tail: items,
    complete: true,
    history: meta.history,
    toSeq: meta.toSeq,
    minSeq: 1,
    prefixMaxSeq: 0,
  }
  assert.deepEqual(
    coldTailPage(completeEntry, { after_seq: 10 }),
    page(items, { after_seq: 10 }, meta),
    'complete tail must return items whose seq exceeds toSeq',
  )

  // Incomplete tail whose prefixMaxSeq exceeds after_seq must fail closed (return undefined) rather than empty.
  const incompleteEntry = {
    bytes: 512,
    tail: [items[1]],
    complete: false,
    history: meta.history,
    toSeq: meta.toSeq,
    minSeq: 1,
    prefixMaxSeq: 11,
  }
  assert.equal(
    coldTailPage(incompleteEntry, { after_seq: 10 }),
    undefined,
    'incomplete tail with prefixMaxSeq > after_seq must return undefined even when after_seq >= toSeq',
  )
})
