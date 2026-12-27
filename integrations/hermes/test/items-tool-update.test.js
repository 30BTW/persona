import assert from 'node:assert/strict'
import { test } from 'node:test'
import { applyUpdate, permissionTool, toolName, transcript } from '../lib/items.js'

test('tool_call_update resolves tool_name when kind arrives without title', () => {
  const state = transcript()
  applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId: 't1' }, false)
  assert.equal(state.items[0].tool_name, 'Tool')

  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 't1',
    kind: 'execute',
    rawInput: { command: 'pwd' },
  }, false)
  assert.equal(state.items[0].tool_name, 'Bash')

  applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId: 't2', title: 'Run shell' }, false)
  assert.equal(state.items[1].tool_name, 'Run shell')
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 't2',
    kind: 'execute',
  }, false)
  assert.equal(state.items[1].tool_name, 'Bash')
})

test('tool_call_update does not clobber existing rawInput with tool output or locations', () => {
  const state = transcript()
  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'cmd-1',
    kind: 'execute',
    rawInput: { command: 'echo "$ hello"' },
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'cmd-1',
    status: 'completed',
    content: [{ type: 'text', text: '$ hello' }],
    locations: [{ path: '/tmp/output.txt' }],
  }, false)

  assert.equal(state.items.length, 2)
  assert.deepEqual(state.items[0].tool_input, { command: 'echo "$ hello"' })
  assert.equal(state.items[1].kind, 'tool_result')
  assert.equal(state.items[1].text, '$ hello')

  // When rawInput arrives on an intermediate in_progress update, a subsequent completion update with
  // locations must keep that rawInput intact.
  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'cmd-2',
    kind: 'execute',
    rawInput: {},
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'cmd-2',
    status: 'in_progress',
    rawInput: { command: 'ls -la' },
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'cmd-2',
    status: 'completed',
    locations: [{ path: '/tmp/work' }],
    rawOutput: 'ok',
  }, false)
  assert.deepEqual(state.items[2].tool_input, { command: 'ls -la' })
})

test('tool metadata ignores blank and non-string fields and preserves resolved names', () => {
  for (const blank of ['', '   ', null, 42]) {
    assert.equal(toolName({ kind: blank, title: ' grep ' }), 'Grep')
    assert.equal(toolName({ kind: blank, title: blank }), 'Tool')
    const state = transcript()
    const toolCallId = 't'
    applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId, kind: ' execute ', title: ' Run ' }, false)
    const update = { sessionUpdate: 'tool_call_update', toolCallId, kind: blank, title: blank }
    assert.equal(applyUpdate(state, update, false), undefined)
    const tracked = state.activeTools.get(toolCallId)
    assert.equal(tracked.kind, 'execute')
    assert.equal(tracked.title, 'Run')
    assert.equal(tracked.item.tool_name, 'Bash')

    applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId, kind: blank, title: ' grep ' }, false)
    applyUpdate(state, { ...update, status: 'completed', title: 'Found matches' }, false)
    assert.equal(state.items[1].tool_name, 'Grep')
  }
})

test('only changed tool names and inputs return the original tool_use', () => {
  const state = transcript()
  const toolCallId = 't'
  applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId }, false)
  const refine = (fields) => applyUpdate(state, { sessionUpdate: 'tool_call_update', toolCallId, ...fields }, false)
  const item = state.items[0]
  assert.equal(refine({ title: ' grep ' }), item)
  assert.equal(item.tool_name, 'Grep')
  assert.equal(refine({ rawInput: { options: { a: 1, b: 2 } } }), item)
  assert.equal(refine({ kind: 'search', rawInput: { options: { b: 2, a: 1 } } }), undefined)
  assert.equal(refine({ status: 'in_progress', rawInput: {} }), undefined)
  assert.equal(refine({ status: 'completed', rawInput: { pattern: 'example' } }), item)
  assert.deepEqual(item.tool_input, { pattern: 'example' })
  assert.equal(state.items[1].kind, 'tool_result')
})

test('permissionTool preserves resolved tool_name and rawInput and clips merged inputs', () => {
  const state = transcript()
  applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId: 't-grep', title: 'grep', rawInput: { pattern: 'needle' } }, false)
  const grepTracked = state.activeTools.get('t-grep')
  // A descriptive permission summary without kind must not downgrade an already-resolved title-based tool_name.
  assert.deepEqual(
    permissionTool({ toolCallId: 't-grep', title: 'Search workspace', locations: [{ path: '/tmp/out' }] }, grepTracked),
    { tool_name: 'Grep', tool_input: { pattern: 'needle' }, summary: 'Search workspace' },
  )

  // A synthetic fallback input (locations without rawInput) is replaced when permission supplies structured rawInput.
  applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId: 't-loc', kind: 'read', locations: [{ path: 'a.txt' }] }, false)
  const locTracked = state.activeTools.get('t-loc')
  assert.deepEqual(
    permissionTool({ toolCallId: 't-loc', rawInput: { path: 'a.txt', line: 10 } }, locTracked),
    { tool_name: 'Read', tool_input: { path: 'a.txt', line: 10 }, summary: undefined },
  )

  // Merging large tracked rawInput and permission rawInput re-applies clipInput to stay within the 24 KiB cap.
  applyUpdate(state, {
    sessionUpdate: 'tool_call', toolCallId: 't-big', kind: 'execute',
    rawInput: { command: 'a'.repeat(18_000) },
  }, false)
  const bigTracked = state.activeTools.get('t-big')
  const merged = permissionTool({ toolCallId: 't-big', rawInput: { extra: 'b'.repeat(18_000) } }, bigTracked)
  assert.ok(Buffer.byteLength(JSON.stringify(merged.tool_input), 'utf8') <= 24 * 1024)
})
