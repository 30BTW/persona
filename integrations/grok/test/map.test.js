import assert from 'node:assert/strict'
import { test } from 'node:test'
import { blankItems, modelOptions, parseTranscript, parseTsMs, updateItems } from '../lib/map.js'

test('parseTranscript skips null and non-object JSONL records instead of throwing', () => {
  const data = [
    'null',
    '42',
    '"ignored"',
    '[]',
    JSON.stringify({
      method: 'session/update',
      params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'hello' } } },
    }),
    JSON.stringify({
      method: 'session/update',
      params: { update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'world' } } },
    }),
  ].join('\n')

  const state = parseTranscript(data, '2026-12-01T00:00:00.000Z')
  assert.deepEqual(
    state.items.map((i) => [i.role, i.kind, i.text]),
    [
      ['user', 'text', 'hello'],
      ['assistant', 'text', 'world'],
    ],
  )
})

test('modelOptions tolerates malformed catalogs and supports string or null reasoningEfforts', () => {
  assert.deepEqual(modelOptions(null, 'm1'), [])
  assert.deepEqual(modelOptions('not-an-array', 'm1'), [])

  const result = modelOptions([
    null,
    {},
    { modelId: 'm1', name: 'Model 1', _meta: { reasoningEfforts: ['high', null, { value: 'low' }, { id: 'max' }, 'unknown'], reasoningEffort: 'high' } },
    { modelId: 'm2', _meta: { reasoningEfforts: 'invalid' } },
  ], 'm1')

  assert.deepEqual(result, [
    { id: 'm1', name: 'Model 1', default: true, efforts: ['low', 'high', 'max'], default_effort: 'high' },
    { id: 'm2', name: 'm2', default: false, efforts: [], default_effort: undefined },
  ])
})

test('tool_call_update preserves prior _meta, replaces non-object rawInput, and increments rev on updates', () => {
  const state = blankItems()
  updateItems(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'tc-1',
    rawInput: ['not-an-object'],
    _meta: { 'x.ai/tool': { read_only: true } },
  })
  assert.equal(state.items.length, 1)
  assert.equal(state.items[0].tool_name, 'Tool')
  assert.deepEqual(state.items[0].tool_input, {})
  const revAfterCall = state.rev

  updateItems(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'tc-1',
    status: 'in_progress',
    title: 'read_file',
    rawInput: { file_path: '/tmp/example.txt' },
    _meta: undefined,
  })

  assert.equal(state.items[0].tool_name, 'Read')
  assert.deepEqual(state.items[0].tool_input, { file_path: '/tmp/example.txt' })
  assert.ok(state.rev > revAfterCall, 'state.rev must advance when tool_call_update mutates tool_name or tool_input')
  assert.equal(state.tools.get('tc-1')._meta?.['x.ai/tool']?.read_only, true, 'tool_call_update must preserve prior _meta')
})

test('tool_call_update preserves prior rawInput, title, kind, and nested x.ai/tool metadata', () => {
  const state = blankItems()
  updateItems(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'tc-shell',
    title: 'Run shell',
    kind: 'execute',
    rawInput: { command: 'rm -rf /tmp/demo' },
    _meta: { 'x.ai/tool': { name: 'run_terminal_command', read_only: false } },
  })

  // Intermediate progress update with empty/null rawInput, omitted title/kind, and partial x.ai/tool metadata.
  updateItems(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'tc-shell',
    status: 'in_progress',
    title: '',
    kind: undefined,
    rawInput: {},
    _meta: { 'x.ai/tool': { stage: 'running' } },
  })

  const afterEmpty = state.tools.get('tc-shell')
  assert.deepEqual(afterEmpty.rawInput, { command: 'rm -rf /tmp/demo' })
  assert.equal(afterEmpty.title, 'Run shell')
  assert.equal(afterEmpty.kind, 'execute')
  assert.deepEqual(afterEmpty._meta?.['x.ai/tool'], {
    name: 'run_terminal_command',
    read_only: false,
    stage: 'running',
  })

  // Follow-up update with explicit null rawInput and null x.ai/tool must also not wipe prior values.
  updateItems(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'tc-shell',
    status: 'in_progress',
    rawInput: null,
    _meta: { 'x.ai/tool': null },
  })

  const afterNull = state.tools.get('tc-shell')
  assert.deepEqual(afterNull.rawInput, { command: 'rm -rf /tmp/demo' })
  assert.equal(afterNull._meta?.['x.ai/tool']?.name, 'run_terminal_command')
  assert.equal(afterNull._meta?.['x.ai/tool']?.read_only, false)
})

test('parseTsMs rejects out-of-range Date timestamps and updateItems deduplicates whitespace-padded echoes', () => {
  assert.ok(Number.isNaN(parseTsMs(1.7e16)), 'microsecond-scale numbers exceed Date range and must return NaN')
  assert.ok(Number.isNaN(parseTsMs('99999999999999999')), 'out-of-range numeric strings must return NaN')
  assert.ok(Number.isNaN(parseTsMs(-9e15)), 'negative out-of-range timestamps must return NaN')
  assert.equal(parseTsMs(1700000000), 1700000000000)

  const state = { ...blankItems(), echo: { text: '  hello world\n', id: 'm1' } }
  updateItems(state, {
    sessionUpdate: 'user_message_chunk',
    content: { type: 'text', text: '<persona-context>ctx</persona-context>\n\n  hello world\n' },
  })
  assert.equal(state.items.length, 0, 'live echo matching visibleText(state.echo.text) must not duplicate user message')
})

test('tool_call and tool_call_update clip oversized tool_input while preserving rawInput for runtime gates', () => {
  const huge = 'x'.repeat(40 * 1024)

  const s1 = blankItems()
  updateItems(s1, {
    sessionUpdate: 'tool_call',
    toolCallId: 'tc-big-1',
    title: 'write_file',
    rawInput: { file_path: '/tmp/out.txt', content: huge },
  })
  const encoded1 = Buffer.byteLength(JSON.stringify(s1.items[0].tool_input), 'utf8')
  assert.ok(encoded1 <= 24 * 1024, `tool_call tool_input must be bounded to MAX_INPUT, got ${encoded1}`)
  assert.equal(s1.tools.get('tc-big-1').rawInput.content.length, huge.length, 'stored rawInput remains intact for shell gates')

  const s2 = blankItems()
  updateItems(s2, {
    sessionUpdate: 'tool_call',
    toolCallId: 'tc-big-2',
    title: 'write_file',
    rawInput: {},
  })
  updateItems(s2, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'tc-big-2',
    status: 'in_progress',
    rawInput: { file_path: '/tmp/out2.txt', content: huge },
  })
  const encoded2 = Buffer.byteLength(JSON.stringify(s2.items[0].tool_input), 'utf8')
  assert.ok(encoded2 <= 24 * 1024, `tool_call_update tool_input must be bounded to MAX_INPUT, got ${encoded2}`)
  assert.equal(s2.tools.get('tc-big-2').rawInput.content.length, huge.length, 'stored rawInput remains intact for shell gates')
})

test('user_message_chunk containing only whitespace or context blocks emits no empty user item and keeps lastText', () => {
  const state = blankItems()
  updateItems(state, {
    sessionUpdate: 'agent_message_chunk',
    content: { type: 'text', text: 'Previous assistant reply' },
  })
  assert.equal(state.lastText, 'Previous assistant reply')

  updateItems(state, {
    sessionUpdate: 'user_message_chunk',
    content: { type: 'text', text: '  <persona-context>state</persona-context>  \n' },
  }, { replay: true })
  updateItems(state, {
    sessionUpdate: 'user_message_chunk',
    content: { type: 'text', text: '   \n\t  ' },
  })

  assert.equal(state.items.length, 1, 'empty visible user chunks must not add blank user bubbles')
  assert.equal(state.lastText, 'Previous assistant reply', 'ignored empty user chunks must not erase lastText')
})
