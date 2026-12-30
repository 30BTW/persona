import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { toAgyId } from '../lib/map.js'
import { AGY_RULE_MAX_BYTES, isPolicyDir, POLICY_DIR_NAME, policyDirOf, policyDirsOf, readPolicy, syncPolicy, TASK_RULES_DIR_NAME } from '../lib/policy.js'
import { createAgyRuntime } from '../lib/runtime.js'

const FAKE = fileURLToPath(new URL('./fake-acp-policy.mjs', import.meta.url))
const SLOW = 15_000

function received(record) {
  return readFileSync(record, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line))
}

function setupAgy(t, opts = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-task-rules-'))
  const record = join(dir, 'record.jsonl')
  writeFileSync(record, '')
  t.after(() => {
    for (const m of received(record)) {
      if (m.started) {
        try { process.kill(m.started, 'SIGKILL') } catch {}
      }
    }
    rmSync(dir, { recursive: true, force: true })
  })

  const extraFlags = (opts.acpFlags || []).map((f) => `'${f}'`).join(' ')
  const agyBin = join(dir, 'agy')
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' --record '${record}' ${extraFlags} "$@"\n`)
  chmodSync(agyBin, 0o755)

  const agyDir = join(dir, 'agy-config')
  mkdirSync(join(agyDir, 'brain'), { recursive: true })
  const workspaceDir = join(dir, 'workspace')
  mkdirSync(workspaceDir, { recursive: true })
  const workspaceAgentsPath = join(workspaceDir, 'AGENTS.md')
  const workspaceAgentsContent = '# Workspace AGENTS\nKeep intact.\n'
  writeFileSync(workspaceAgentsPath, workspaceAgentsContent)

  const policyRoot = opts.policyRoot || join(agyDir, POLICY_DIR_NAME)
  const taskRulesRoot = opts.taskRulesRoot || join(agyDir, TASK_RULES_DIR_NAME)
  return { dir, record, agyBin, agyDir, workspaceDir, workspaceAgentsPath, workspaceAgentsContent, policyRoot, taskRulesRoot }
}

async function startRuntime(t, env, runtimeOpts = {}, fakeNodeOpts = {}) {
  const n = await startFakeNode(t, fakeNodeOpts)
  const logs = []
  const rt = createAgyRuntime({
    agyBin: env.agyBin,
    agyDir: env.agyDir,
    home: env.dir,
    personadBin: env.agyBin,
    policyRoot: env.policyRoot,
    taskRulesRoot: env.taskRulesRoot,
    socketPath: n.path,
    log: (line) => logs.push(line),
    ...runtimeOpts,
  })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  return { n, rt, logs }
}

test('hello advertises task_instructions capability', { timeout: SLOW }, async (t) => {
  const env = setupAgy(t)
  const { n } = await startRuntime(t, env)
  assert.equal(n.hello.caps.task_instructions, true)
})

test('immediate start mounts task_instructions as session rule directory without appending to user prompt', { timeout: SLOW }, async (t) => {
  const env = setupAgy(t)
  const { n } = await startRuntime(t, env)

  const rules = 'TASK_RULES_MARKER\nReport completion via report_to_supervisor.'
  const userPrompt = 'Fix the flaky test in server/internal/node.'
  const started = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    prompt: userPrompt,
    task_instructions: rules,
    client_msg_id: 'task-imm-1',
  })
  assert.equal(started.task_instructions_fallback, undefined)
  const pid = started.session.session_id
  const raw = toAgyId(pid)
  await until('first prompt completes', () => received(env.record).some((m) => m.ended === raw), SLOW)

  const ruleDir = policyDirOf(env.taskRulesRoot, raw)
  assert.equal(readFileSync(join(ruleDir, 'AGENTS.md'), 'utf8'), rules)
  assert.equal(readFileSync(env.workspaceAgentsPath, 'utf8'), env.workspaceAgentsContent, 'workspace AGENTS.md must stay untouched')
  assert.equal(existsSync(policyDirOf(env.policyRoot, raw)), false, 'worker task_instructions must not touch supervision policy dir')
  assert.equal(isPolicyDir(env.taskRulesRoot, ruleDir), true)

  const resumes = received(env.record).filter((m) => m.method === 'session/resume' && m.params?.sessionId === raw)
  assert.ok(resumes.length >= 1)
  assert.deepEqual(resumes[0].params.additionalDirectories, [ruleDir])

  const prompts = received(env.record).filter((m) => m.method === 'session/prompt' && m.params?.sessionId === raw)
  assert.equal(prompts.length, 1)
  const promptText = prompts[0].params.prompt.find((b) => b.type === 'text')?.text || ''
  assert.equal(promptText, userPrompt)
  assert.equal(promptText.includes('TASK_RULES_MARKER'), false)

  // Closing removes the task-rules directory cleanly.
  await n.peer.call('session.close', { session_id: pid })
  assert.equal(existsSync(ruleDir), false)
})

test('defer_mcp two-phase start persists task_instructions across worker restart and mounts on activation', { timeout: SLOW }, async (t) => {
  const env = setupAgy(t)
  const { n, logs } = await startRuntime(t, env)

  const rules = 'DEFERRED_TASK_RULES\nFollow the task contract.'
  const userPrompt = 'Implement the feature cleanly.'
  const started = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    prompt: userPrompt,
    task_instructions: rules,
    defer_mcp: true,
    client_msg_id: 'task-defer-1',
  })
  assert.equal(started.session.starting, true)
  assert.equal(started.task_instructions_fallback, undefined)
  const pid = started.session.session_id
  const raw = toAgyId(pid)
  const ruleDir = policyDirOf(env.taskRulesRoot, raw)

  // Phase 1 writes the rule files without loading MCP or prompting yet.
  assert.equal(readFileSync(join(ruleDir, 'AGENTS.md'), 'utf8'), rules)
  assert.equal(received(env.record).some((m) => m.method === 'session/resume' || m.method === 'session/prompt'), false)

  // Kill the ACP worker before Phase 2 activation to verify rules survive cold reload.
  const firstWorker = received(env.record).find((m) => m.method === 'session/new').worker
  process.kill(firstWorker, 'SIGKILL')
  await until('ACP exit observed', () => logs.some((line) => line.includes('agy acp exited')), SLOW)

  // Phase 2 activation sends only the clean user prompt.
  await n.peer.call('session.send', {
    session_id: pid,
    text: userPrompt,
    client_msg_id: 'task-defer-1',
  })
  await until('replacement worker completes first prompt', () =>
    received(env.record).some((m) => m.ended === raw && m.worker !== firstWorker), SLOW)

  const load = received(env.record).find((m) => m.method === 'session/resume' && m.params?.sessionId === raw && m.worker !== firstWorker)
  assert.ok(load, 'replacement worker must reload the deferred session')
  assert.deepEqual(load.params.additionalDirectories, [ruleDir])

  const prompts = received(env.record).filter((m) => m.method === 'session/prompt' && m.params?.sessionId === raw)
  assert.equal(prompts.length, 1)
  const promptText = prompts[0].params.prompt.find((b) => b.type === 'text')?.text || ''
  assert.equal(promptText, userPrompt)
  assert.equal(promptText.includes('DEFERRED_TASK_RULES'), false)
})

test('task_instructions and supervision_instructions stay isolated and do not overwrite each other', { timeout: SLOW }, async (t) => {
  const env = setupAgy(t)
  const { n } = await startRuntime(t, env)

  const supRules = 'SUPERVISION_ONLY_POLICY'
  const taskRules = 'WORKER_ONLY_TASK_RULES'
  const started = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    assistant: true,
    supervision_instructions: supRules,
    task_instructions: taskRules,
    prompt: 'Coordinate the work.',
    client_msg_id: 'both-rules-1',
  })
  const raw = toAgyId(started.session.session_id)
  await until('prompt completes', () => received(env.record).some((m) => m.ended === raw), SLOW)

  const supDir = policyDirOf(env.policyRoot, raw)
  const taskDir = policyDirOf(env.taskRulesRoot, raw)
  assert.notEqual(supDir, taskDir)
  assert.equal(readPolicy(env.policyRoot, raw), supRules)
  assert.equal(readPolicy(env.taskRulesRoot, raw), taskRules)

  const load = received(env.record).find((m) => m.method === 'session/resume' && m.params?.sessionId === raw)
  assert.deepEqual(load.params.additionalDirectories, [supDir, taskDir])
})

test('oversized >24KB task_instructions chunk across AGENTS.md, GEMINI.md, and overflow parts', { timeout: SLOW }, async (t) => {
  const env = setupAgy(t)
  const { n } = await startRuntime(t, env)

  const line = 'Rule line for chunked task instructions verifying 24KB boundary handling.\n'
  const largeRules = line.repeat(Math.ceil((AGY_RULE_MAX_BYTES * 2.3) / Buffer.byteLength(line, 'utf8')))
  assert.ok(Buffer.byteLength(largeRules, 'utf8') > AGY_RULE_MAX_BYTES * 2)

  const started = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    prompt: 'Run verification.',
    task_instructions: largeRules,
    client_msg_id: 'chunked-rules-1',
  })
  const raw = toAgyId(started.session.session_id)
  await until('chunked prompt completes', () => received(env.record).some((m) => m.ended === raw), SLOW)

  const dirs = policyDirsOf(env.taskRulesRoot, raw)
  assert.ok(dirs.length >= 2, `expected overflow part dirs, got ${JSON.stringify(dirs)}`)
  assert.equal(readPolicy(env.taskRulesRoot, raw), largeRules)
  const load = received(env.record).find((m) => m.method === 'session/resume' && m.params?.sessionId === raw)
  assert.deepEqual(load.params.additionalDirectories, dirs)
})

test('symlinked taskRulesRoot fails closed and startup orphan sweep cleans stale task-rule dirs', { timeout: SLOW }, async (t) => {
  const outside = mkdtempSync(join(tmpdir(), 'agy-task-outside-'))
  t.after(() => rmSync(outside, { recursive: true, force: true }))

  const envSym = setupAgy(t)
  symlinkSync(outside, envSym.taskRulesRoot)
  const { n: nSym } = await startRuntime(t, envSym)
  await assert.rejects(
    () => nSym.peer.call('session.start', {
      cwd: envSym.workspaceDir,
      prompt: 'Do work.',
      task_instructions: 'SYMLINK_TEST_RULES',
    }),
    /symlink/i,
  )

  // Startup orphan sweep removes stale task-rule dirs while keeping active/known sessions.
  const envSweep = setupAgy(t)
  const orphanId = '11111111-2222-4333-8444-000000000010'
  const liveId = '11111111-2222-4333-8444-000000000011'
  mkdirSync(join(envSweep.agyDir, 'brain', liveId), { recursive: true })
  syncPolicy(envSweep.taskRulesRoot, orphanId, 'ORPHAN_TASK_RULE')
  syncPolicy(envSweep.taskRulesRoot, liveId, 'LIVE_TASK_RULE')
  await startRuntime(t, envSweep, { policyOrphanGraceMs: 0 })
  assert.equal(existsSync(policyDirOf(envSweep.taskRulesRoot, orphanId)), false, 'orphan task-rules dir must be swept')
  assert.equal(existsSync(policyDirOf(envSweep.taskRulesRoot, liveId)), true, 'live session task-rules dir must stay')
})

test('older agy CLI without additionalDirectories degrades gracefully to prompt fallback', { timeout: SLOW }, async (t) => {
  const env = setupAgy(t, { acpFlags: ['--no-additional-dirs'] })
  const { n } = await startRuntime(t, env)

  const rules = 'FALLBACK_CLI_RULES'
  const userPrompt = 'Check logs.\n\n<attached_images>\n/tmp/a.png\n</attached_images>'
  const imm = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    prompt: userPrompt,
    task_instructions: rules,
    client_msg_id: 'fallback-imm-1',
  })
  assert.equal(imm.task_instructions_fallback, true)
  const rawImm = toAgyId(imm.session.session_id)
  await until('fallback immediate prompt completes', () => received(env.record).some((m) => m.ended === rawImm), SLOW)
  assert.equal(existsSync(policyDirOf(env.taskRulesRoot, rawImm)), false)
  const promptText = received(env.record)
    .find((m) => m.method === 'session/prompt' && m.params?.sessionId === rawImm)
    .params.prompt.find((b) => b.type === 'text')?.text
  assert.equal(promptText, 'Check logs.\n\nFALLBACK_CLI_RULES\n\n<attached_images>\n/tmp/a.png\n</attached_images>')

  const def = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    prompt: 'Deferred check.',
    task_instructions: rules,
    defer_mcp: true,
    client_msg_id: 'fallback-def-1',
  })
  assert.equal(def.session.starting, true)
  assert.equal(def.task_instructions_fallback, true)
  assert.equal(existsSync(policyDirOf(env.taskRulesRoot, toAgyId(def.session.session_id))), false)
})

test('guest-isolated start preserves task_instructions without mounting persona-task-rules across immediate and defer_mcp paths', { timeout: SLOW }, async (t) => {
  const env = setupAgy(t)
  const { n, logs } = await startRuntime(t, env, {}, { features: ['guest_isolation', 'assistant_pids'] })
  const guestPolicy = { kind: 'meeting_room', tools: ['meeting_say'], cwd: env.workspaceDir }

  // 1. Immediate guest start folds task_instructions ahead of trailing attachments and reports fallback.
  const immRules = 'GUEST_IMMEDIATE_TASK_RULES\nFollow framework handoff rules.'
  const immPrompt = 'Respond to the room.\n\n<attached_images>\n/tmp/room.png\n</attached_images>'
  const imm = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    assistant: true,
    permission_mode: 'default',
    guest_token: 'gtok-imm-1',
    guest_policy: guestPolicy,
    prompt: immPrompt,
    task_instructions: immRules,
    client_msg_id: 'guest-imm-1',
  })
  assert.equal(imm.task_instructions_fallback, true)
  const rawImm = toAgyId(imm.session.session_id)
  await until('guest immediate prompt completes', () => received(env.record).some((m) => m.ended === rawImm), SLOW)
  assert.equal(existsSync(policyDirOf(env.taskRulesRoot, rawImm)), false, 'guest start must not mount persona-task-rules')
  const immLoad = received(env.record).find((m) => m.method === 'session/resume' && m.params?.sessionId === rawImm)
  assert.ok(!(immLoad?.params?.additionalDirectories || []).some((d) => isPolicyDir(env.taskRulesRoot, d)))
  const immSent = received(env.record)
    .find((m) => m.method === 'session/prompt' && m.params?.sessionId === rawImm)
    .params.prompt.find((b) => b.type === 'text')?.text
  assert.equal(immSent, `Respond to the room.\n\n${immRules}\n\n<attached_images>\n/tmp/room.png\n</attached_images>`)

  // 2. Deferred guest start persists fallback rules across worker crash and injects once on clean activation.
  const defRules = 'GUEST_DEFERRED_TASK_RULES\nPreserve delivery rules.'
  const def = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    assistant: true,
    permission_mode: 'default',
    guest_token: 'gtok-def-1',
    guest_policy: guestPolicy,
    prompt: 'Handle deferred guest work.',
    task_instructions: defRules,
    defer_mcp: true,
    client_msg_id: 'guest-def-1',
  })
  assert.equal(def.session.starting, true)
  assert.equal(def.task_instructions_fallback, true)
  const pidDef = def.session.session_id
  const rawDef = toAgyId(pidDef)
  assert.equal(existsSync(policyDirOf(env.taskRulesRoot, rawDef)), false)

  const firstWorker = received(env.record).findLast((m) => m.method === 'session/new').worker
  process.kill(firstWorker, 'SIGKILL')
  await until('guest ACP exit observed', () => logs.some((line) => line.includes('agy acp exited')), SLOW)

  await n.peer.call('session.send', {
    session_id: pidDef,
    assistant: true,
    guest_token: 'gtok-def-2',
    guest_policy: guestPolicy,
    text: 'Handle deferred guest work.',
    client_msg_id: 'guest-def-1',
  })
  await until('guest deferred activation completes', () =>
    received(env.record).some((m) => m.ended === rawDef && m.worker !== firstWorker), SLOW)
  assert.equal(existsSync(policyDirOf(env.taskRulesRoot, rawDef)), false)
  const defPrompts = received(env.record).filter((m) => m.method === 'session/prompt' && m.params?.sessionId === rawDef)
  assert.equal(defPrompts.length, 1)
  assert.equal(
    defPrompts[0].params.prompt.find((b) => b.type === 'text')?.text,
    `Handle deferred guest work.\n\n${defRules}`,
  )

  // Turn 2 must not repeat the deferred fallback rules.
  await n.peer.call('session.send', {
    session_id: pidDef,
    assistant: true,
    guest_token: 'gtok-def-3',
    guest_policy: guestPolicy,
    text: 'Second guest turn.',
    client_msg_id: 'guest-def-2',
  })
  await until('guest second turn completes', () =>
    received(env.record).filter((m) => m.ended === rawDef).length >= 2, SLOW)
  const secondPrompt = received(env.record)
    .filter((m) => m.method === 'session/prompt' && m.params?.sessionId === rawDef)[1]
    .params.prompt.find((b) => b.type === 'text')?.text
  assert.equal(secondPrompt, 'Second guest turn.')

  // 3. Deferred guest start where caller already folded rules (honoring task_instructions_fallback) does not duplicate.
  const dedupRules = 'GUEST_DEDUP_TASK_RULES'
  const dedup = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    assistant: true,
    permission_mode: 'default',
    guest_token: 'gtok-dedup-1',
    guest_policy: guestPolicy,
    prompt: 'Guest prompt.',
    task_instructions: dedupRules,
    defer_mcp: true,
    client_msg_id: 'guest-dedup-1',
  })
  assert.equal(dedup.task_instructions_fallback, true)
  const pidDedup = dedup.session.session_id
  const rawDedup = toAgyId(pidDedup)
  const preFolded = `Guest prompt.\n\n${dedupRules}`
  await n.peer.call('session.send', {
    session_id: pidDedup,
    assistant: true,
    guest_token: 'gtok-dedup-2',
    guest_policy: guestPolicy,
    text: preFolded,
    client_msg_id: 'guest-dedup-1',
  })
  await until('guest dedup activation completes', () => received(env.record).some((m) => m.ended === rawDedup), SLOW)
  const dedupPrompt = received(env.record)
    .find((m) => m.method === 'session/prompt' && m.params?.sessionId === rawDedup)
    .params.prompt.find((b) => b.type === 'text')?.text
  assert.equal(dedupPrompt, preFolded)
})

test('inbox-isolated start preserves task_instructions without mounting persona-task-rules across immediate and defer_mcp paths', { timeout: SLOW }, async (t) => {
  const env = setupAgy(t)
  const { n, logs } = await startRuntime(t, env, {}, { features: ['assistant_pids', 'inbox_policy'] })
  const inboxPolicy = { cwd: env.workspaceDir }

  // 1. Immediate Inbox start folds task_instructions and reports fallback without mounting persona-task-rules.
  const immRules = 'INBOX_IMMEDIATE_TASK_RULES\nDo not drop task rules.'
  const imm = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'otok-imm-1',
    inbox_policy: inboxPolicy,
    prompt: 'Triage incoming item.',
    task_instructions: immRules,
    client_msg_id: 'inbox-imm-1',
  })
  assert.equal(imm.task_instructions_fallback, true)
  const rawImm = toAgyId(imm.session.session_id)
  await until('inbox immediate prompt completes', () => received(env.record).some((m) => m.ended === rawImm), SLOW)
  assert.equal(existsSync(policyDirOf(env.taskRulesRoot, rawImm)), false, 'inbox start must not mount persona-task-rules')
  const immLoad = received(env.record).find((m) => m.method === 'session/resume' && m.params?.sessionId === rawImm)
  assert.ok(!(immLoad?.params?.additionalDirectories || []).some((d) => isPolicyDir(env.taskRulesRoot, d)))
  const immPrompt = received(env.record)
    .find((m) => m.method === 'session/prompt' && m.params?.sessionId === rawImm)
    .params.prompt.find((b) => b.type === 'text')?.text
  assert.equal(immPrompt, `Triage incoming item.\n\n${immRules}`)

  // 2. Deferred Inbox start survives worker crash and preserves rules on Phase-2 activation without mounting task-rules dir.
  const defRules = 'INBOX_DEFERRED_TASK_RULES\nKeep delivery rules.'
  const def = await n.peer.call('session.start', {
    cwd: env.workspaceDir,
    assistant: true,
    origin: 'inbox',
    origin_token: 'otok-def-1',
    inbox_policy: inboxPolicy,
    prompt: 'Handle deferred inbox item.',
    task_instructions: defRules,
    defer_mcp: true,
    client_msg_id: 'inbox-def-1',
  })
  assert.equal(def.session.starting, true)
  assert.equal(def.task_instructions_fallback, true)
  const pidDef = def.session.session_id
  const rawDef = toAgyId(pidDef)
  assert.equal(existsSync(policyDirOf(env.taskRulesRoot, rawDef)), false)

  const firstWorker = received(env.record).findLast((m) => m.method === 'session/new').worker
  process.kill(firstWorker, 'SIGKILL')
  await until('inbox ACP exit observed', () => logs.some((line) => line.includes('agy acp exited')), SLOW)

  await n.peer.call('session.send', {
    session_id: pidDef,
    assistant: true,
    origin: 'inbox',
    origin_token: 'otok-def-2',
    inbox_policy: inboxPolicy,
    text: 'Handle deferred inbox item.',
    client_msg_id: 'inbox-def-1',
  })
  await until('inbox deferred activation completes', () =>
    received(env.record).some((m) => m.ended === rawDef && m.worker !== firstWorker), SLOW)
  assert.equal(existsSync(policyDirOf(env.taskRulesRoot, rawDef)), false)
  const defPrompt = received(env.record)
    .find((m) => m.method === 'session/prompt' && m.params?.sessionId === rawDef)
    .params.prompt.find((b) => b.type === 'text')?.text
  assert.equal(defPrompt, `Handle deferred inbox item.\n\n${defRules}`)
})
