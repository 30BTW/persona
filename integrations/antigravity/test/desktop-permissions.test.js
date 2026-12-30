import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createDesktopRuntime } from '../lib/desktop.js'

const ID = '11111111-2222-4333-8444-555555555555', CHILD = '11111111-2222-4333-8444-666666666666'
const PROJECT = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee', OTHER_PROJECT = 'aaaaaaaa-bbbb-4ccc-8ddd-ffffffffffff'
const session_id = `desktop-agy-${ID}`
const P = name => `AGENT_PERMISSION_PRESET_${name}`
const FLAGS = ['permission-v2', 'enable-conversation-scoped-permissions']
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
const notFound = method => Object.assign(new Error(`Antigravity ${method} returned HTTP 404`), { httpStatus: 404 })

// A Desktop with one conversation, whose settings live where the real one keeps them. `before` and `after` run around each
// request; `conv` is what its ConversationService says of the conversation, which it only has when that is set.
async function desktop(t, opts = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-modes-'))
  const d = { flags: FLAGS, global: P('DEFAULT'), admin: {}, project: undefined, annotations: {}, writes: [], drops: false, old: false, ...opts }
  const summary = (annotations, meta = {}) => ({ trajectoryId: 't', status: 'CASCADE_RUN_STATUS_IDLE', stepCount: 1,
    lastModifiedTime: new Date().toISOString(), annotations: { ...annotations }, trajectoryMetadata: { projectId: d.projectId ?? (d.project ? PROJECT : 'outside-of-project'), ...meta }, ...d.traj })
  const answer = async (method, params) => {
    if (d.fail?.[method]) throw d.fail[method]
    switch (method) {
      case 'GetAllCascadeTrajectories': return { trajectorySummaries: {
        [ID]: summary(d.annotations), ...d.child ? { [CHILD]: summary({}, { parentConversationId: ID }) } : {}, ...d.others } }
      case 'GetCascadeTrajectorySteps': return { steps: [{ type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE' }] }
      case 'GetMendelFlags': if (d.old) throw notFound(method)
        return { experimentConfig: { experiments: FLAGS.map(keyString => ({ keyString, ...d.flags.includes(keyString) ? {} : { disabled: true } })) } }
      case 'GetPermissionSettings': if (d.old) throw notFound(method); return { globalPreset: d.global }
      case 'FetchAdminControls': return d.admin
      case 'ReadProjects': d.asked = params.ids; return d.projects ?? { projects: params.ids.map(id => ({ id, settings: d.project })) }
      case 'UpdateConversationAnnotations':
        d.writes.push(params)
        if (!d.drops) Object.assign(d.annotations, params.annotations)
        if (d.annotations.permissionPreset === P('UNSPECIFIED')) delete d.annotations.permissionPreset // as Desktop 2.43.1 does
        return {}
    }
    return {}
  }
  const call = async (_, method, params) => {
    await d.before?.(method, params)
    const result = await answer(method, params)
    await d.after?.(method, params)
    return result
  }
  const conversation = () => ({ id: ID, metadata: {}, state: { runState: 'RUN_STATE_IDLE' }, ...d.conv, annotations: { ...d.conv.annotations } })
  const conversationCall = async (_, method) => method === 'ListConversations' ? { conversations: d.unlisted ? [] : [conversation()] }
    : method === 'GetConversation' ? { conversation: conversation() } : {}
  const node = await startFakeNode(t, { strict: true })
  const runtime = createDesktopRuntime({ ...d.profile ? { home: dir } : { dir }, socketPath: node.path, refreshMs: 0,
    discover: async () => d.profile ? { dir: join(dir, d.profile) } : {}, call, ...d.conv ? { conversationCall } : {} })
  t.after(() => { runtime.stop(); rmSync(dir, { recursive: true, force: true }) })
  runtime.start?.()
  await node.ready
  d.dir = dir
  d.set = (permission_mode, extra = {}) => node.peer.call('session.modes', { session_id, permission_mode, ...extra })
  d.row = async (id = session_id) => {
    const lists = node.all('runtime.sessions').length
    runtime.sessionsChanged(0)
    await until('a new list', () => node.all('runtime.sessions').length > lists)
    return node.last('runtime.sessions').sessions.find(s => s.session_id === id)
  }
  d.last = (id = session_id) => node.last('runtime.sessions')?.sessions.find(s => s.session_id === id)
  d.presets = () => d.writes.map(w => w.annotations.permissionPreset)
  return d
}

test('a Desktop conversation switches to Turbo and back to the preset it had', async t => {
  for (const [name, own, back] of [
    ['its own preset', P('AUTO'), P('AUTO')],
    ['no preset of its own', undefined, P('UNSPECIFIED')],
  ]) await t.test(name, async t => {
    const d = await desktop(t, { annotations: own ? { permissionPreset: own } : {} })
    let row = await d.row()
    assert.equal(row.permission_mode, 'default')
    assert.deepEqual(row.capabilities.permission_modes, ['default', 'bypassPermissions'])
    assert.equal((await d.set('bypassPermissions')).permission_mode, 'bypassPermissions')
    assert.deepEqual(d.writes[0], { cascadeId: ID, annotations: { permissionPreset: P('TURBO') }, mergeAnnotations: true })
    assert.equal((await d.row()).permission_mode, 'bypassPermissions')
    assert.equal((await d.set('default')).permission_mode, 'default')
    assert.deepEqual(d.presets(), [P('TURBO'), back])
    assert.equal(d.annotations.permissionPreset, own)
    assert.equal((await d.row()).permission_mode, 'default')
  })
})

test('a mode the conversation already runs in writes nothing', async t => {
  const d = await desktop(t)
  await d.set('default')
  d.annotations.permissionPreset = P('TURBO')
  await d.set('bypassPermissions')
  assert.deepEqual(d.writes, [])
})

test('leaving Turbo never lands in Turbo or in a preset nobody knows it had', async t => {
  const inherited = await desktop(t, { global: P('TURBO') })
  assert.equal((await inherited.row()).permission_mode, 'bypassPermissions', 'the global preset shows on a conversation without its own')
  await inherited.set('default')
  assert.deepEqual(inherited.presets(), [P('REQUEST_REVIEW')])

  const chosenInDesktop = await desktop(t, { annotations: { permissionPreset: P('TURBO') } })
  await chosenInDesktop.set('default')
  assert.deepEqual(chosenInDesktop.presets(), [P('REQUEST_REVIEW')])

  // Persona's switch, then a change in Desktop: the preset from before the first one no longer counts.
  const changed = await desktop(t, { annotations: { permissionPreset: P('AUTO') } })
  await changed.set('bypassPermissions')
  await sleep(5)
  changed.annotations.permissionPreset = P('REQUEST_REVIEW')
  await changed.row()
  changed.annotations.permissionPreset = P('TURBO')
  await changed.set('default')
  assert.deepEqual(changed.presets(), [P('TURBO'), P('REQUEST_REVIEW')])
})

test('the project preset counts before the global one, in its older form too', async t => {
  for (const [project, global, mode] of [
    [{ permissionPreset: P('TURBO') }, P('DEFAULT'), 'bypassPermissions'],
    [{ autoExecutionPolicy: 'CASCADE_COMMANDS_AUTO_EXECUTION_EAGER' }, P('DEFAULT'), 'bypassPermissions'],
    [{ sandboxMode: true }, P('TURBO'), 'default'],
    [{}, P('TURBO'), 'bypassPermissions'],
  ]) assert.equal((await (await desktop(t, { project, global })).row()).permission_mode, mode, JSON.stringify(project))
})

test('a change Desktop does not report back is an error', async t => {
  const d = await desktop(t, { drops: true })
  await assert.rejects(d.set('bypassPermissions'), { code: 'modes_unsupported', data: { reason: 'desktop_modes_not_applied' } })
  assert.equal((await d.row()).permission_mode, 'default')
})

test('a Desktop that cannot switch one conversation offers no mode and says why', async t => {
  for (const [name, opts, reason] of [
    ['an older version', { old: true }, 'desktop_modes_outdated'],
    ['the feature is off', { flags: ['permission-v2'] }, 'desktop_modes_outdated'],
    ['the organization caps it', { admin: { adminControlsApplicable: true, agentControls: { maxPermissionPreset: P('DEFAULT') } } }, 'desktop_modes_managed'],
    ['the organization locks it', { admin: { adminControlsApplicable: true, agentControls: { permissionPresetLocked: true } } }, 'desktop_modes_managed'],
  ]) await t.test(name, async t => {
    const d = await desktop(t, opts), row = await d.row()
    assert.deepEqual(row.capabilities, { modes: false })
    assert.equal(row.permission_mode, undefined)
    await assert.rejects(d.set('bypassPermissions'), { code: 'modes_unsupported', data: { reason } })
    assert.deepEqual(d.writes, [])
  })
  const silent = await desktop(t, { fail: { GetPermissionSettings: new Error('timed out') } })
  assert.deepEqual((await silent.row()).capabilities, { modes: false })
  await assert.rejects(silent.set('bypassPermissions'), /timed out/)
  assert.deepEqual(silent.writes, [])
})

test('other modes, other settings, sub-agents and archived conversations are refused before any write', async t => {
  const d = await desktop(t, { child: true })
  for (const mode of ['acceptEdits', 'plan', 'auto', '', undefined]) await assert.rejects(d.set(mode), { code: 'modes_unsupported' })
  for (const extra of [{ model: 'm' }, { effort: 'high' }, { assistant: true }, { guest_policy: {} }, { inbox_policy: {} }]) {
    await assert.rejects(d.set('bypassPermissions', extra), { code: 'modes_unsupported' })
  }
  assert.deepEqual((await d.row(`desktop-agy-${CHILD}`)).capabilities, { modes: false })
  await assert.rejects(d.set('bypassPermissions', { session_id: `desktop-agy-${CHILD}` }), { code: 'modes_unsupported' })
  d.annotations.archived = true
  await assert.rejects(d.set('bypassPermissions'), { code: 'cancelled' })
  assert.deepEqual(d.writes, [])
})

test('changes asked for at once run one after another, and the last one stays', async t => {
  for (const [modes, writes] of [
    [['bypassPermissions', 'default'], [P('TURBO'), P('AUTO')]],
    [['bypassPermissions', 'default', 'bypassPermissions'], [P('TURBO'), P('AUTO'), P('TURBO')]],
  ]) for (const slow of ['UpdateConversationAnnotations', 'GetPermissionSettings', 'GetAllCascadeTrajectories']) await t.test(`${modes} with a slow ${slow}`, async t => {
    let left = 1
    const d = await desktop(t, { annotations: { permissionPreset: P('AUTO') } })
    d.before = async method => { if (method === slow && left-- > 0) await sleep(40) }
    const replies = await Promise.all(modes.map(mode => d.set(mode)))
    assert.deepEqual(replies.map(r => r.permission_mode), modes)
    assert.deepEqual(d.presets(), writes)
    assert.equal(d.annotations.permissionPreset, writes.at(-1))
  })
  await t.test('one that fails does not hold up the next', async t => {
    const d = await desktop(t, { annotations: { permissionPreset: P('AUTO') }, drops: true })
    d.after = method => { if (method === 'UpdateConversationAnnotations') d.failed = true; else if (d.failed) d.drops = false }
    const [first, second] = await Promise.allSettled([d.set('bypassPermissions'), d.set('bypassPermissions')])
    assert.equal(first.reason?.data?.reason, 'desktop_modes_not_applied')
    assert.equal(second.value?.permission_mode, 'bypassPermissions')
  })
})

test('a connection lost after the write keeps the preset to go back to', async t => {
  const reset = Object.assign(new Error('read ECONNRESET'), { code: 'ECONNRESET' })
  const loseAfterWrite = d => {
    let state = 'armed'
    d.before = method => { if (state === 'written' && method === 'GetAllCascadeTrajectories') { state = 'lost'; throw reset } }
    d.after = method => { if (state === 'armed' && method === 'UpdateConversationAnnotations') state = 'written' }
    return () => assert.equal(state, 'lost')
  }
  await t.test('on the way to Turbo', async t => {
    const d = await desktop(t, { annotations: { permissionPreset: P('AUTO') } }), lost = loseAfterWrite(d)
    assert.equal((await d.set('bypassPermissions')).permission_mode, 'bypassPermissions')
    lost()
    await d.set('default')
    assert.equal(d.annotations.permissionPreset, P('AUTO'))
  })
  await t.test('and forgets it on the way back', async t => {
    const d = await desktop(t, { annotations: { permissionPreset: P('AUTO') } })
    await d.set('bypassPermissions')
    const lost = loseAfterWrite(d)
    assert.equal((await d.set('default')).permission_mode, 'default')
    lost()
    d.annotations.permissionPreset = P('TURBO') // chosen in Desktop
    await d.set('default')
    assert.equal(d.annotations.permissionPreset, P('REQUEST_REVIEW'))
  })
})

test('a conversation whose row is a sub-agent is refused, wherever Desktop says so', async t => {
  const transcript = d => {
    const logs = join(d.dir, 'brain', ID, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript.jsonl'), JSON.stringify({ step_index: 0, source: 'SYSTEM', type: 'SYSTEM_MESSAGE', content: `[Message] sender=${CHILD} look this up` }) + '\n')
  }
  const summaryDb = d => {
    const db = new DatabaseSync(join(d.dir, 'conversation_summaries.db'))
    db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT, parent_conversation_id TEXT, nesting_depth INTEGER, agent_name TEXT)')
    db.prepare('INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?,?,?)').run(ID, 'CASCADE_RUN_STATUS_IDLE', 0, 0, 1, '', '[]', new Date().toISOString(), '', 1, 'research')
    db.close()
  }
  for (const [name, opts, prepare] of [
    ['the conversation is internal', { conv: { isInternal: true } }],
    ['the conversation is nested', { conv: { nestingDepth: 1 } }],
    ['the conversation has a parent', { conv: { metadata: { parentConversationId: CHILD } } }],
    ['the trajectory has a parent', { traj: { parentConversationId: CHILD } }],
    ['the summary is nested', {}, summaryDb],
    ['the transcript opens with an Agent', {}, transcript],
  ]) await t.test(name, async t => {
    const d = await desktop(t, opts)
    prepare?.(d)
    const row = await d.row()
    assert.equal(row.is_subagent, true)
    assert.deepEqual(row.capabilities, { modes: false })
    await assert.rejects(d.set('bypassPermissions'), { code: 'modes_unsupported' })
    assert.deepEqual(d.writes, [])
  })
})

test('a conversation archived in Desktop is refused before Persona has listed it so', async t => {
  for (const mode of ['bypassPermissions', 'default']) await t.test(`to ${mode}`, async t => {
    const d = await desktop(t, { conv: { annotations: { archived: true } } })
    await assert.rejects(d.set(mode), { code: 'cancelled' })
    assert.deepEqual(d.writes, [])
  })
  await t.test('archived meanwhile, in the mode it already has', async t => {
    const d = await desktop(t, { conv: {} })
    d.after = async method => {
      if (method !== 'FetchAdminControls' || d.conv.annotations) return
      d.conv.annotations = { archived: true }
      await d.row()
    }
    await assert.rejects(d.set('default'), { code: 'cancelled' })
  })
})

test('a Desktop that moves to another profile is neither written to nor remembered', async t => {
  await t.test('during a change', async t => {
    const d = await desktop(t, { profile: 'one' })
    await d.row()
    d.after = async method => {
      if (method !== 'FetchAdminControls' || d.profile === 'two') return
      d.profile = 'two'
      await d.row()
    }
    await assert.rejects(d.set('bypassPermissions'), { code: 'cancelled' })
    assert.deepEqual(d.writes, [])
  })
  await t.test('between changes', async t => {
    const d = await desktop(t, { profile: 'one', annotations: { permissionPreset: P('AUTO') } })
    await d.row()
    await d.set('bypassPermissions')
    Object.assign(d, { profile: 'two', global: P('TURBO') })
    delete d.annotations.permissionPreset
    assert.equal((await d.row()).permission_mode, 'bypassPermissions', 'the settings of the profile before are not reused')
    await d.set('default')
    assert.equal(d.annotations.permissionPreset, P('REQUEST_REVIEW'))
  })
})

test('a Desktop slow to say its settings holds no list up, and its answer reaches the rows', async t => {
  const d = await desktop(t, { project: { permissionPreset: P('DEFAULT') } })
  assert.equal((await d.row()).permission_mode, 'default')
  let release
  const held = new Promise(resolve => { release = resolve })
  d.before = method => method === 'GetPermissionSettings' ? held : undefined
  Object.assign(d, { project: { permissionPreset: P('TURBO') }, projectId: OTHER_PROJECT })
  const row = await Promise.race([d.row(), sleep(1000)])
  assert.ok(row, 'the list waited for the settings')
  assert.equal(row.permission_mode, undefined, 'a project not read yet is not guessed')
  release()
  await until('the row says what the project does', () => d.last()?.permission_mode === 'bypassPermissions')
})

test('only the projects of listed conversations are asked for', async t => {
  const old = new Date(Date.now() - 90 * 864e5).toISOString()
  const d = await desktop(t, { project: {}, others: { [CHILD]: { trajectoryId: 'o', status: 'CASCADE_RUN_STATUS_IDLE', stepCount: 1,
    lastModifiedTime: old, annotations: {}, trajectoryMetadata: { projectId: OTHER_PROJECT } } } })
  assert.equal(await d.row(`desktop-agy-${CHILD}`), undefined)
  assert.deepEqual(d.asked, [PROJECT])
})

test('a project Desktop says nothing about does not count as the global preset', async t => {
  const d = await desktop(t, { global: P('TURBO'), project: {}, projects: { projects: [] } }), row = await d.row()
  assert.equal(row.permission_mode, undefined)
  assert.deepEqual(row.capabilities.permission_modes, ['default', 'bypassPermissions'])
})
