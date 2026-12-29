import assert from 'node:assert/strict'
import test from 'node:test'
import { RpcError } from '../../runtime-sdk/index.js'
import { cursorCoreReplies } from '../herdr-core-reply.mjs'

const sessionId = 'cursor-cli-11111111-1111-4111-8111-111111111111'
const nativeId = '11111111-1111-4111-8111-111111111111'

function fakeTerminal() {
  const calls = []
  return {
    calls,
    async find(id) {
      assert.equal(id, nativeId)
      return { address: 't1', nativeId: id, createdMs: 100, pid: 200 }
    },
    async send(target, text, submitted) {
      calls.push({ target, text })
      submitted()
      return text
    },
  }
}

test('refuses empty unwrapped user_query text upfront without dispatching to terminal', async () => {
  const terminal = fakeTerminal()
  let reads = 0
  const store = { async read() { reads += 1; return { history: 'h', toSeq: 0, items: [] } } }
  const send = cursorCoreReplies(store, terminal)

  await assert.rejects(
    send({ session_id: sessionId, text: '<user_query>\n   \n</user_query>' }),
    { code: 'unsupported', data: { delivered: 'none' } },
  )
  assert.equal(reads, 0)
  assert.equal(terminal.calls.length, 0)
})

test('marks pre-dispatch store.read errors as delivered:none', async () => {
  const terminal = fakeTerminal()
  const store = {
    async read() {
      throw new RpcError('Cursor CLI transcript not found', 'not_found')
    },
  }
  const send = cursorCoreReplies(store, terminal)

  await assert.rejects(
    send({ session_id: sessionId, text: 'hello' }),
    { code: 'not_found', data: { delivered: 'none' } },
  )
  assert.equal(terminal.calls.length, 0)
})

test('ignores non-text user items during receipt confirmation and checks at deadline without throwing', async t => {
  const before = {
    history: 'h1',
    toSeq: 1,
    items: [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'first', ts: '2026-01-01T00:00:00.000Z' }],
  }
  const after = {
    history: 'h1',
    toSeq: 3,
    items: [
      ...before.items,
      { id: '2#0', seq: 2, role: 'user', kind: 'image', image: { mime: 'image/png', data: '' } },
      { id: '3#0', seq: 3, role: 'user', kind: 'text', text: 'confirmed reply', ts: '2026-01-01T00:00:01.000Z' },
    ],
  }
  let reads = 0
  const store = {
    async read() {
      reads += 1
      return reads === 1 ? before : after
    },
  }
  const send = cursorCoreReplies(store, fakeTerminal())
  await assert.doesNotReject(send({ session_id: sessionId, text: 'confirmed reply' }))
  assert.equal(reads, 2)

  // Verify final deadline read confirms a receipt written during the final sleep interval.
  let pollReads = 0
  let nowCalls = 0
  t.mock.method(Date, 'now', () => {
    nowCalls += 1
    if (nowCalls === 1) return 10_000 // until = 20_000
    if (nowCalls === 2) return 19_995 // remaining = 5ms -> sleeps 5ms
    return 20_005 // past until right after the final sleep
  })
  const lateStore = {
    async read() {
      pollReads += 1
      return pollReads <= 2 ? before : after
    },
  }
  const lateSend = cursorCoreReplies(lateStore, fakeTerminal())
  await assert.doesNotReject(lateSend({ session_id: sessionId, text: 'confirmed reply' }))
  assert.equal(pollReads, 3)
})
