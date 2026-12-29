// Full-stack integration suite for the headless Pi RPC companion.
//
// The real driver, session store, bridge IPC server, LLM proxy, worker pool and
// RPC client run as shipped modules. The only process boundary double is a
// loopback fake runtime node speaking the Persona wire protocol (the role of
// personad's hub), plus the loopback OpenAI Responses SSE gateway.
//
// Scenarios that launch the real Pi CLI skip when no usable CLI is discovered
// (resolveDefaultPiCli); set PERSONA_PI_CLI to enable them. The enforced
// read-only scenario additionally requires a working bubblewrap binary
// (PERSONA_PI_BWRAP_BIN).

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { createConnection, createServer } from 'node:net'
import http from 'node:http'
import {
  existsSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  realpathSync,
  rmSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { spawn, spawnSync } from 'node:child_process'

import { Peer, RpcError } from '../../runtime-sdk/lib/wire.js'
import { createPiRpcClient, createPiRpcCompanion } from '../lib/rpc/index.js'
import { buildLauncherModels, normalizeProviderConfig } from '../lib/rpc/models.js'
import {
  probeBwrap,
  resolveDefaultBwrapBin,
  resolveDefaultPiCli,
} from '../lib/rpc/sandbox.js'
import { createLlmProxy } from '../lib/rpc/llm-proxy.js'

const PI_CLI = resolveDefaultPiCli()
const BWRAP_BIN = resolveDefaultBwrapBin()
const UPSTREAM_KEY = 'integration-dummy-upstream-key'
const PROVIDER_ID = 'alpha-provider'
const MODEL_ID = 'alpha-provider/alpha-model'
const CLI_PATH = join(import.meta.dirname, '..', 'rpc-companion.mjs')

const FIRST_TURN_MARKER = 'INTEGRATION_FIRST_TURN_MARKER_ALPHA_7Q2'
const SECOND_TURN_MARKER = 'INTEGRATION_SECOND_TURN_MARKER_BETA_4X9'
const THINKING_SECRET = 'INTEGRATION_SECRET_THINKING_DO_NOT_STREAM'
const PLAIN_MEMORY_MARKER = 'INTEGRATION_PLAIN_MEMORY_MARKER_2c81'
const ASSIST_MEMORY_MARKER = 'INTEGRATION_ASSIST_MEMORY_MARKER_9d32'
const CONTEXT_MARKER = 'INTEGRATION_CONTEXT_MARKER_6f4d'

// Catalog served by the fake hub's mcp.tools. fs_echo is an ordinary writable
// tool; fs_read is explicitly annotated read-only for the gate.
const FS_TOOLS = [
  {
    name: 'fs_echo',
    description: 'Echo the supplied arguments back (ordinary tool).',
    inputSchema: {
      type: 'object',
      properties: { hello: { type: 'string' } },
    },
  },
  {
    name: 'fs_read',
    description: 'Read a file and return its contents.',
    annotations: { readOnlyHint: true },
    inputSchema: {
      type: 'object',
      properties: { path: { type: 'string' } },
      required: ['path'],
    },
  },
]

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

function integrationDir(prefix = 'pi-rpc-integration-') {
  return realpathSync(mkdtempSync(join(tmpdir(), prefix)))
}

async function until(what, predicate, timeoutMs = 30_000, intervalMs = 25) {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    let value
    try {
      value = await predicate()
    } catch {
      value = null
    }
    if (value) return value
    if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`)
    await new Promise((resolve) => setTimeout(resolve, intervalMs))
  }
}

function ipcRequest(socketPath, payload) {
  return new Promise((resolve, reject) => {
    const socket = createConnection(socketPath)
    let buffer = ''
    const timer = setTimeout(() => {
      socket.destroy()
      reject(new Error('bridge IPC response timed out'))
    }, 20_000)
    socket.on('connect', () => socket.write(`${JSON.stringify(payload)}\n`))
    socket.on('data', (chunk) => {
      buffer += chunk.toString()
      const line = buffer.split('\n')[0]
      if (line) {
        clearTimeout(timer)
        try {
          resolve(JSON.parse(line))
        } catch (err) {
          reject(err)
        }
        socket.end()
      }
    })
    socket.on('error', reject)
  })
}

function readCmdline(pid) {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, 'utf8').replace(/\0/g, ' ')
  } catch {
    return ''
  }
}

function scanProc(marker) {
  const hits = []
  let entries = []
  try {
    entries = readdirSync('/proc')
  } catch {
    return hits
  }
  for (const name of entries) {
    if (!/^\d+$/.test(name)) continue
    try {
      const cmd = readCmdline(Number(name))
      if (cmd.includes(marker)) hits.push({ pid: Number(name), cmd: cmd.trim().slice(0, 240) })
    } catch {
      // The process exited between readdir and read.
    }
  }
  return hits
}

async function waitForNoProcess(marker, timeoutMs = 12_000) {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const hits = scanProc(marker)
    if (hits.length === 0) return
    if (Date.now() > deadline) {
      throw new Error(`processes still reference ${marker}: ${JSON.stringify(hits)}`)
    }
    await new Promise((resolve) => setTimeout(resolve, 100))
  }
}

// A loopback personad hub: records runtime events and answers the small wire
// surface the companion uses. The companion dials socketPath immediately.
function startFakeHub(t, { socketPath, tools = FS_TOOLS, features = ['assistant_pids'] } = {}) {
  const ownedDir = socketPath ? null : integrationDir('pi-rpc-hub-')
  const path = socketPath || join(ownedDir, 'runtime.sock')
  const hub = {
    path,
    events: [],
    toolRequests: [],
    toolCalls: [],
    hello: undefined,
    peer: undefined,
  }

  let server
  const listening = new Promise((resolve, reject) => {
    server = createServer((socket) => {
      const peer = new Peer(socket, {
        prefix: 'b',
        onRequest: async (method, params) => {
          if (method === 'runtime.hello') {
            hub.hello = params
            return {
              protocol: 1,
              node_version: 'integration-test',
              hub: true,
              features,
            }
          }
          if (method === 'mcp.tools') {
            hub.toolRequests.push(params)
            return { tools }
          }
          if (method === 'mcp.call') {
            hub.toolCalls.push(params)
            return {
              content: [{ type: 'text', text: `${params.name} ran` }],
              is_error: false,
            }
          }
          if (method === 'interaction.create') {
            return { dismiss: true }
          }
          throw new RpcError(`unexpected ${method}`, 'unsupported')
        },
        onEvent: (event, params) => hub.events.push({ event, params }),
      })
      hub.peer = peer
    })
    server.on('error', reject)
    server.listen(path, resolve)
  })

  hub.ready = listening.then(() => new Promise((resolve) => {
    const timer = setInterval(() => {
      if (hub.peer) {
        clearInterval(timer)
        resolve()
      }
    }, 5)
    timer.unref?.()
  }))
  hub.all = (event) => hub.events.filter((e) => e.event === event).map((e) => e.params)
  hub.last = (event) => hub.events.filter((e) => e.event === event).at(-1)?.params
  hub.close = () => {
    try { server.close() } catch {}
    if (ownedDir) rmSync(ownedDir, { recursive: true, force: true })
  }
  t?.after?.(() => hub.close())
  return hub
}

async function waitForTurnIdle(hub, companion, sid, timeoutMs = 120_000) {
  await until(`session ${sid} settled`, () => {
    const live = companion.getLive(sid)
    return Boolean(live) && !live.running && !live.client?.running
  }, timeoutMs)
  // RESYNC_DELAY_MS plus the append batch window.
  await new Promise((resolve) => setTimeout(resolve, 700))
  return hub.peer.call('runtime.check_idle', {}, { timeoutMs: 20_000 })
}

function nonEmptyDeltas(events) {
  return events
    .filter((e) => e.event === 'session.delta')
    .map((e) => e.params?.text)
    .filter((text) => typeof text === 'string' && text.length > 0)
}

function assertCumulativeDeltas(texts) {
  assert.ok(texts.length >= 1, 'expected at least one non-empty session.delta frame')
  for (let i = 1; i < texts.length; i += 1) {
    const prev = texts[i - 1]
    const cur = texts[i]
    assert.ok(
      cur === prev || cur.startsWith(prev),
      `delta text must grow cumulatively: ${JSON.stringify(prev)} -> ${JSON.stringify(cur)}`,
    )
  }
  return texts
}

function buildAlphaProviderConfig(gatewayBaseUrl) {
  return normalizeProviderConfig({
    $schema: 'https://pi.dev/schemas/models.schema.json',
    providers: {
      [PROVIDER_ID]: {
        name: 'Alpha Provider',
        baseUrl: gatewayBaseUrl,
        api: 'openai-responses',
        apiKey: '$ALPHA_API_KEY',
        authHeader: true,
        compat: { sessionAffinityFormat: 'openai' },
        models: [
          {
            id: 'alpha-model',
            name: 'Alpha Model',
            reasoning: true,
            contextWindow: 128_000,
            maxTokens: 8192,
            input: ['text'],
            thinkingLevelMap: {
              off: null,
              minimal: null,
              low: 'low',
              medium: 'medium',
              high: null,
              xhigh: null,
              max: null,
            },
          },
        ],
      },
    },
  })
}

// Loopback OpenAI Responses SSE gateway. It scripts distinct answers based on
// a marker in the request body and always reports token usage, which exercises
// Pi 1.6 calculateCost's requirement that every model carry cost rates.
function startMockResponsesGateway(intercept) {
  const requests = []
  const server = http.createServer((req, res) => {
    if (req.method !== 'POST' || !req.url.includes('/responses')) {
      res.writeHead(404)
      res.end('not found')
      return
    }
    let raw = ''
    req.on('data', (chunk) => { raw += chunk })
    req.on('end', async () => {
      requests.push({
        url: req.url,
        body: raw,
        authorization: req.headers.authorization || '',
        contentLength: req.headers['content-length'],
        transferEncoding: req.headers['transfer-encoding'],
      })
      if (intercept?.(raw, res)) return
      const secondTurn = raw.includes(SECOND_TURN_MARKER)
      const resId = secondTurn ? 'resp_turn_2' : 'resp_turn_1'
      const msgId = secondTurn ? 'msg_turn_2' : 'msg_turn_1'
      const outputIndex = secondTurn ? 0 : 1
      const fullText = secondTurn ? 'Second turn ok' : 'Alpha Beta'

      res.writeHead(200, {
        'content-type': 'text/event-stream; charset=utf-8',
        'cache-control': 'no-cache',
        connection: 'keep-alive',
      })
      const send = (event, data) => {
        res.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`)
      }
      const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

      try {
        send('response.created', {
          type: 'response.created',
          response: { id: resId, object: 'response', status: 'in_progress', output: [] },
        })
        await wait(20)

        if (!secondTurn) {
          send('response.output_item.added', {
            type: 'response.output_item.added',
            output_index: 0,
            item: { type: 'reasoning', id: 'rs_turn_1', status: 'in_progress', summary: [] },
          })
          send('response.reasoning_summary_text.delta', {
            type: 'response.reasoning_summary_text.delta',
            output_index: 0,
            delta: THINKING_SECRET,
          })
          await wait(40)
          send('response.output_item.done', {
            type: 'response.output_item.done',
            output_index: 0,
            item: {
              type: 'reasoning',
              id: 'rs_turn_1',
              status: 'completed',
              summary: [{ type: 'summary_text', text: THINKING_SECRET }],
            },
          })
        }

        send('response.output_item.added', {
          type: 'response.output_item.added',
          output_index: outputIndex,
          item: {
            type: 'message',
            id: msgId,
            role: 'assistant',
            status: 'in_progress',
            content: [{ type: 'output_text', text: '' }],
          },
        })

        if (secondTurn) {
          send('response.output_text.delta', {
            type: 'response.output_text.delta',
            output_index: outputIndex,
            delta: 'Second turn ok',
          })
          await wait(170)
        } else {
          send('response.output_text.delta', {
            type: 'response.output_text.delta',
            output_index: outputIndex,
            delta: 'Alpha ',
          })
          await wait(170)
          send('response.output_text.delta', {
            type: 'response.output_text.delta',
            output_index: outputIndex,
            delta: 'Beta',
          })
          await wait(170)
        }

        send('response.output_text.done', {
          type: 'response.output_text.done',
          output_index: outputIndex,
          item_id: msgId,
          content_index: 0,
          text: fullText,
        })
        send('response.output_item.done', {
          type: 'response.output_item.done',
          output_index: outputIndex,
          item: {
            type: 'message',
            id: msgId,
            role: 'assistant',
            status: 'completed',
            content: [{ type: 'output_text', text: fullText, annotations: [] }],
          },
        })
        send('response.completed', {
          type: 'response.completed',
          response: {
            id: resId,
            object: 'response',
            status: 'completed',
            output: [],
            usage: {
              input_tokens: 120,
              output_tokens: 24,
              total_tokens: 144,
              input_tokens_details: { cached_tokens: 0 },
              output_tokens_details: { reasoning_tokens: 0 },
            },
          },
        })
        res.write('data: [DONE]\n\n')
        res.end()
      } catch {
        try { res.destroy() } catch {}
      }
    })
  })

  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      const port = server.address().port
      resolve({
        port,
        baseUrl: `http://127.0.0.1:${port}/v1`,
        requests,
        close: () => new Promise((r) => server.close(() => r())),
      })
    })
  })
}

async function setupCompanion(t, { gatewayBaseUrl = 'http://127.0.0.1:1/v1', tools, workerLimit, workerIdleMs, workerReapIntervalMs, deps } = {}) {
  const dir = integrationDir('pi-rpc-stack-')
  const hub = startFakeHub(t, {
    socketPath: join(dir, 'runtime.sock'),
    tools,
  })

  const providerConfig = buildAlphaProviderConfig(gatewayBaseUrl)
  const launcherModels = buildLauncherModels(providerConfig, { defaultModel: MODEL_ID })

  const companion = createPiRpcCompanion({
    dataDir: dir,
    socketPath: hub.path,
    launcherModels,
    defaultModel: MODEL_ID,
    providerConfig,
    extraEnv: { ALPHA_API_KEY: UPSTREAM_KEY },
    bwrapBin: BWRAP_BIN || 'bwrap',
    nodeBin: process.execPath,
    piCli: PI_CLI,
    workerLimit: workerLimit ?? 8,
    workerIdleMs: workerIdleMs ?? 120_000,
    ...(Number.isFinite(workerReapIntervalMs)
      ? { workerReapIntervalMs }
      : {}),
    log: () => {},
  }, deps)

  // The runtime dials immediately; wait for its hello before driving sessions.
  await hub.ready

  t.after(async () => {
    await companion.stop().catch(() => {})
    rmSync(dir, { recursive: true, force: true })
  })

  return { dir, hub, companion, providerConfig, launcherModels }
}

test('session.items only claims a session after Pi records it, even before its first turn', async (t) => {
  const { hub, companion } = await setupCompanion(t)
  const id = randomUUID()
  const probe = () => hub.peer.call('session.items', { session_id: id, limit: 1 })

  await assert.rejects(probe(), { code: 'not_found' })
  assert.equal(companion.store.has(id), false)

  companion.store.create({ id })
  const page = await probe()
  assert.deepEqual(page.items, [])
  assert.equal(page.to_seq, 0)
  assert.equal(page.history, `pi-companion:${id}:root`)
})

// ---------------------------------------------------------------------------
// Always-on proxy stack (no Pi CLI required)
// ---------------------------------------------------------------------------

test('llm proxy: exact Content-Length, no chunked encoding, SSE usage and upstream auth injection', async () => {
  const upstreamRequests = []
  const upstream = http.createServer((req, res) => {
    if (req.method !== 'POST' || !req.url.includes('/responses')) {
      res.writeHead(404)
      res.end()
      return
    }
    let raw = ''
    req.on('data', (chunk) => { raw += chunk })
    req.on('end', () => {
      upstreamRequests.push({
        url: req.url,
        authorization: req.headers.authorization || '',
        contentLength: req.headers['content-length'],
        transferEncoding: req.headers['transfer-encoding'],
        body: raw,
      })
      res.writeHead(200, { 'content-type': 'text/event-stream' })
      res.write('event: response.completed\n')
      res.write(`data: ${JSON.stringify({
        type: 'response.completed',
        response: {
          status: 'completed',
          usage: {
            input_tokens: 11,
            output_tokens: 7,
            total_tokens: 18,
            input_tokens_details: { cached_tokens: 0 },
            output_tokens_details: { reasoning_tokens: 0 },
          },
        },
      })}\n\n`)
      res.end()
    })
  })
  await new Promise((resolve) => upstream.listen(0, '127.0.0.1', resolve))
  const upstreamPort = upstream.address().port

  const proxy = createLlmProxy({
    maxBodyBytes: 64 * 1024,
    resolveUpstream: async (providerId) => ({
      baseUrl: `http://127.0.0.1:${upstreamPort}/v1`,
      apiKey: UPSTREAM_KEY,
    }),
  })
  await proxy.start()
  const key = proxy.issueKey('proxy-session', { epoch: 1 })
  const url = `${proxy.baseUrlFor(PROVIDER_ID)}/responses`
  const body = JSON.stringify({ model: 'alpha-model', input: 'hello' })

  try {
    const res = await fetch(url, {
      method: 'POST',
      headers: {
        'content-type': 'application/json',
        authorization: `Bearer ${key}`,
      },
      body,
    })
    assert.equal(res.status, 200)
    const text = await res.text()
    assert.ok(text.includes('response.completed'))
    const usageMatch = /"usage":\{[^}]*"input_tokens":11[^}]*"output_tokens":7/.test(text)
    assert.ok(usageMatch, `upstream usage frame must pass through: ${text}`)

    assert.equal(upstreamRequests.length, 1)
    const seen = upstreamRequests[0]
    assert.equal(seen.authorization, `Bearer ${UPSTREAM_KEY}`)
    assert.equal(seen.contentLength, String(Buffer.byteLength(body)))
    assert.equal(seen.transferEncoding, undefined, 'the proxy must not forward chunked encoding')
    assert.equal(seen.body, body)

    // Missing proxy credential is rejected before upstream contact.
    const unauthorized = await fetch(url, { method: 'POST', body: '{}' })
    assert.equal(unauthorized.status, 401)

    // Empty body is a 400.
    const empty = await fetch(url, {
      method: 'POST',
      headers: { authorization: `Bearer ${key}` },
      body: '',
    })
    assert.equal(empty.status, 400)

    // Oversize bodies are rejected with 413 without touching upstream.
    const oversized = await fetch(url, {
      method: 'POST',
      headers: {
        'content-type': 'application/json',
        authorization: `Bearer ${key}`,
      },
      body: JSON.stringify({ input: 'x'.repeat(80 * 1024) }),
    })
    assert.equal(oversized.status, 413)
    assert.equal(upstreamRequests.length, 1)
  } finally {
    await proxy.close()
    await new Promise((resolve) => upstream.close(resolve))
  }
})

// ---------------------------------------------------------------------------
// Real Pi full-stack scenarios (skipped without a discoverable Pi CLI)
// ---------------------------------------------------------------------------

test('full stack: real bridge IPC auth, readonly catalog, memory boundary and crash recovery', { timeout: 240_000 }, async (t) => {
  if (!PI_CLI) {
    t.skip('no Pi CLI discovered; set PERSONA_PI_CLI to run the real process suite')
    return
  }

  const { dir, hub, companion } = await setupCompanion(t)

  const plain = await hub.peer.call('session.start', {
    session_id: 'fs-plain',
    cwd: dir,
    model: MODEL_ID,
    assistant: false,
    memory_instructions: `Remember ${PLAIN_MEMORY_MARKER}.`,
    context: CONTEXT_MARKER,
  }, { timeoutMs: 120_000 })
  assert.equal(plain.session.session_id, 'fs-plain')
  assert.equal(plain.session.assistant, false)
  assert.equal('compaction' in plain.session, false)

  const assist = await hub.peer.call('session.start', {
    session_id: 'fs-assist',
    cwd: dir,
    model: MODEL_ID,
    assistant: true,
    memory_instructions: `Remember ${ASSIST_MEMORY_MARKER}.`,
  }, { timeoutMs: 120_000 })
  assert.equal(assist.session.assistant, true)

  await until('both Pi extensions called bridge.tools', () => hub.toolRequests.length >= 2, 60_000)

  const plainLive = companion.getLive('fs-plain')
  const assistLive = companion.getLive('fs-assist')
  assert.ok(plainLive?.pid > 1)
  assert.ok(assistLive?.pid > 1)
  assert.notEqual(plainLive.pid, assistLive.pid)

  await until('all sessions settled', () => {
    const a = companion.getLive('fs-plain')
    const b = companion.getLive('fs-assist')
    return Boolean(a && b && !a.running && !a.client?.running && !b.running && !b.client?.running)
  }, 20_000)
  await new Promise((resolve) => setTimeout(resolve, 500))
  const idle = await hub.peer.call('runtime.check_idle', {}, { timeoutMs: 15_000 })
  assert.equal(idle.idle, true, `expected idle:true, got ${JSON.stringify(idle)}`)

  // Real bridge IPC: token-bound identity and state contract.
  const bridge = await companion.startBridge()
  const tokenPlain = bridge.issueToken('fs-plain')
  const tokenAssist = bridge.issueToken('fs-assist')

  const stateRes = await ipcRequest(bridge.socketPath, {
    id: 1, token: tokenPlain, session_id: 'fs-plain', method: 'bridge.state', params: {},
  })
  assert.equal(stateRes.ok, true, JSON.stringify(stateRes.error))
  assert.equal(stateRes.result.session_id, 'fs-plain')
  assert.equal(stateRes.result.memoryPrompt, stateRes.result.memory_prompt)
  assert.equal(stateRes.result.memoryPrompt, '')
  assert.equal(stateRes.result.memory_prompt, '')
  assert.equal(stateRes.result.memory_dir, '')
  assert.equal(stateRes.result.hiddenContext, CONTEXT_MARKER)
  assert.deepEqual(stateRes.result.readonlyTools, ['fs_read'])

  const assistStateRes = await ipcRequest(bridge.socketPath, {
    id: 2, token: tokenAssist, session_id: 'fs-assist', method: 'bridge.state', params: {},
  })
  assert.equal(assistStateRes.ok, true, JSON.stringify(assistStateRes.error))
  assert.match(assistStateRes.result.memoryPrompt, new RegExp(ASSIST_MEMORY_MARKER))

  // Spoofing params.session_id cannot move a token to another session.
  const spoofRes = await ipcRequest(bridge.socketPath, {
    id: 3, token: tokenPlain, session_id: 'fs-plain', method: 'bridge.state',
    params: { session_id: 'fs-assist' },
  })
  assert.equal(spoofRes.result.session_id, 'fs-plain')

  const crossRes = await ipcRequest(bridge.socketPath, {
    id: 4, token: tokenPlain, session_id: 'fs-assist', method: 'bridge.state', params: {},
  })
  assert.equal(crossRes.ok, false)
  assert.equal(crossRes.error.code, 'unauthorized')

  const callPlain = await ipcRequest(bridge.socketPath, {
    id: 5, token: tokenPlain, session_id: 'fs-plain', method: 'bridge.call_tool',
    params: { name: 'fs_echo', arguments: { hello: 'plain' } },
  })
  assert.equal(callPlain.ok, true, JSON.stringify(callPlain.error))
  const plainCall = hub.toolCalls.at(-1)
  assert.equal(plainCall.name, 'fs_echo')
  assert.deepEqual(plainCall.args, { hello: 'plain' })
  assert.equal(plainCall.session_id, 'fs-plain')
  assert.equal('assistant' in plainCall, false)

  const callPlainRead = await ipcRequest(bridge.socketPath, {
    id: 6, token: tokenPlain, session_id: 'fs-plain', method: 'bridge.call_tool',
    params: { name: 'fs_read', arguments: { path: `${dir}/notes.txt` } },
  })
  assert.equal(callPlainRead.ok, true, JSON.stringify(callPlainRead.error))
  assert.equal(hub.toolCalls.at(-1).name, 'fs_read')

  const callAssist = await ipcRequest(bridge.socketPath, {
    id: 7, token: tokenAssist, session_id: 'fs-assist', method: 'bridge.call_tool',
    params: { name: 'fs_echo', args: { hello: 'assist' } },
  })
  assert.equal(callAssist.ok, true, JSON.stringify(callAssist.error))
  const assistCall = hub.toolCalls.at(-1)
  assert.equal(assistCall.session_id, 'fs-assist')
  assert.equal(assistCall.assistant, true)
  assert.deepEqual(assistCall.args, { hello: 'assist' })

  // Crash the process group; the dead worker must be retired and a later
  // modes call cold-recovers a fresh Pi process.
  const oldPid = plainLive.pid
  try {
    process.kill(-oldPid, 'SIGKILL')
  } catch {
    plainLive.client?.child?.kill?.('SIGKILL')
  }
  await until('crashed worker retired', () => !companion.getLive('fs-plain'), 20_000)

  const toolsBeforeRecovery = hub.toolRequests.length
  const modesRes = await hub.peer.call('session.modes', {
    session_id: 'fs-plain', effort: 'medium',
  }, { timeoutMs: 120_000 })
  assert.equal(modesRes.permission_mode, 'default')

  await until('recovered extension re-handshakes', () => hub.toolRequests.length > toolsBeforeRecovery, 60_000)
  const recovered = companion.getLive('fs-plain')
  assert.ok(recovered, 'fs-plain should be live after recovery')
  assert.ok(recovered.pid > 1)
  assert.notEqual(recovered.pid, oldPid)
  assert.equal(companion.store.get('fs-plain').effort, 'medium')
  assert.equal(companion.getLive('fs-assist')?.pid, assistLive.pid)

  await hub.peer.call('session.close', { session_id: 'fs-assist' }, { timeoutMs: 60_000 }).catch(() => {})
  await hub.peer.call('session.close', { session_id: 'fs-plain' }, { timeoutMs: 60_000 }).catch(() => {})
  await waitForNoProcess(dir, 20_000)
})

test('enforce_readonly: sandbox argv hygiene and readonly tool gate', { timeout: 240_000 }, async (t) => {
  if (!PI_CLI) {
    t.skip('no Pi CLI discovered; set PERSONA_PI_CLI to run the real process suite')
    return
  }
  const probe = probeBwrap(BWRAP_BIN)
  if (!probe.ok) {
    t.skip(`usable bubblewrap unavailable at ${BWRAP_BIN}: ${probe.error}`)
    return
  }
  assert.match(probe.version || '', /^\d+\.\d+\.\d+$/)

  const { dir, hub, companion } = await setupCompanion(t)
  const sid = 'ro-bwrap-1'

  const started = await hub.peer.call('session.start', {
    session_id: sid,
    cwd: dir,
    model: MODEL_ID,
    enforce_readonly: true,
  }, { timeoutMs: 120_000 })
  assert.equal(started.session.session_id, sid)
  assert.equal(started.session.enforce_readonly, true)

  await until('sandboxed Pi bridge.tools handshake', () => hub.toolRequests.length >= 1, 90_000)

  const live = await until('sandboxed live pid', () => {
    const s = companion.getLive(sid)
    return s && s.pid > 1 ? s : null
  }, 30_000)

  const cmdline = readCmdline(live.pid)
  assert.ok(cmdline.includes(BWRAP_BIN), `expected the sandbox launcher, got: ${cmdline}`)
  assert.ok(cmdline.includes('--unshare-all'), `missing sandbox isolation: ${cmdline}`)
  assert.ok(cmdline.includes('--ro-bind') && cmdline.includes('bridge.sock'), `missing read-only socket bind: ${cmdline}`)
  assert.ok(cmdline.includes('--tools'), 'readonly tool profile expected')

  const tokenFile = live.tokenFile
  assert.ok(tokenFile && tokenFile.includes('.bridge-token.'), `expected per-epoch token file, got: ${tokenFile}`)
  const secretToken = String(live.bridgeToken || '')
  const secretProxyKey = String(live.proxyKey || '')
  assert.ok(secretToken.length >= 8, 'live bridge token should be a non-trivial secret')
  assert.match(secretProxyKey, /^[0-9a-f]{64}$/, 'live proxy key should be 64 hex chars')

  for (const secret of [UPSTREAM_KEY, secretToken, secretProxyKey]) {
    assert.ok(!cmdline.includes(secret), `credential leaked into sandbox argv: ${secret.slice(0, 8)}...`)
  }
  assert.ok(!cmdline.includes('--setenv'), `legacy --setenv must not be used: ${cmdline}`)

  for (const hit of scanProc(dir)) {
    const full = readCmdline(hit.pid)
    for (const secret of [UPSTREAM_KEY, secretToken, secretProxyKey]) {
      assert.ok(!full.includes(secret), `credential in /proc/${hit.pid}/cmdline`)
    }
  }

  await until('assistant_pids reported for sandbox session', () =>
    hub.all('runtime.assistant_pids').some((e) => Number(e.pids?.[sid]) > 0), 20_000)

  const bridge = await companion.startBridge()
  await until('sandboxed extension called bridge.state', () =>
    (bridge.stats?.methodCalls?.['bridge.state'] || 0) >= 1, 30_000)
  assert.ok((bridge.stats.methodCalls['bridge.state'] || 0) >= 1)

  assert.equal(existsSync(tokenFile), false, 'one-shot token file must be burned after handshake')
  const lingering = readdirSync(join(dir, 'agents', sid)).filter((n) => n.startsWith('.bridge-token'))
  assert.deepEqual(lingering, [], 'no bootstrap files may linger after sandbox handshake')

  const tokenIpc = bridge.issueToken(sid)
  const stateRes = await ipcRequest(bridge.socketPath, {
    id: 1, token: tokenIpc, session_id: sid, method: 'bridge.state', params: {},
  })
  assert.equal(stateRes.ok, true, JSON.stringify(stateRes.error))
  assert.equal(stateRes.result.enforce_readonly, true)
  assert.equal(stateRes.result.readonly, true)
  assert.equal(stateRes.result.permission_mode, 'plan')
  assert.deepEqual(stateRes.result.readonlyTools, ['fs_read'])

  const denied = await ipcRequest(bridge.socketPath, {
    id: 2, token: tokenIpc, session_id: sid, method: 'bridge.call_tool',
    params: { name: 'fs_echo', arguments: { hello: 'ro' } },
  })
  assert.equal(denied.ok, false)
  assert.equal(denied.error.code, 'forbidden')
  assert.equal(
    hub.toolCalls.filter((c) => c.name === 'fs_echo' && c.session_id === sid).length,
    0,
    'forbidden tool must not reach mcp.call',
  )

  const allowed = await ipcRequest(bridge.socketPath, {
    id: 3, token: tokenIpc, session_id: sid, method: 'bridge.call_tool',
    params: { name: 'fs_read', arguments: { path: `${dir}/notes.txt` } },
  })
  assert.equal(allowed.ok, true, JSON.stringify(allowed.error))
  assert.equal(hub.toolCalls.at(-1).name, 'fs_read')
  assert.equal(hub.toolCalls.at(-1).session_id, sid)

  await assert.rejects(
    () => hub.peer.call('session.modes', { session_id: sid, permission_mode: 'default' }, { timeoutMs: 15_000 }),
    (err) => err?.code === 'unsupported',
  )
  await assert.rejects(
    () => hub.peer.call('session.modes', { session_id: sid, permission_mode: 'bypassPermissions' }, { timeoutMs: 15_000 }),
    (err) => err?.code === 'unsupported',
  )
  assert.equal(companion.store.get(sid).permissionMode, 'plan')

  const closed = await hub.peer.call('session.close', { session_id: sid }, { timeoutMs: 60_000 })
  assert.equal(closed.ok, true)
  await until('live entry removed after close', () => !companion.getLive(sid), 20_000)
  await until('assistant pid reported zero', () => {
    const events = hub.all('runtime.assistant_pids')
    const last = events.at(-1)
    return Boolean(last) && !(Number(last.pids?.[sid]) > 0)
  }, 20_000)
  await waitForNoProcess(dir, 20_000)
  assert.deepEqual(scanProc(dir), [])
})

test('same session starts writable then rebinds to a fresh sandbox worker', { timeout: 240_000 }, async (t) => {
  if (!PI_CLI) {
    t.skip('no Pi CLI discovered; set PERSONA_PI_CLI to run the real process suite')
    return
  }
  const probe = probeBwrap(BWRAP_BIN)
  if (!probe.ok) {
    t.skip(`usable bubblewrap unavailable at ${BWRAP_BIN}: ${probe.error}`)
    return
  }

  const { dir, hub, companion } = await setupCompanion(t)
  const sid = 'sandbox-rebind-fresh-worker'

  await hub.peer.call('session.start', {
    session_id: sid, cwd: dir, model: MODEL_ID,
  }, { timeoutMs: 120_000 })

  const writable = await until('writable first pid', () => {
    const s = companion.getLive(sid)
    return s && s.pid > 1 ? s : null
  }, 30_000)
  const firstPid = writable.pid
  const firstCmd = readCmdline(firstPid)
  assert.ok(!firstCmd.includes(BWRAP_BIN), `first binding should be a bare Node Pi process: ${firstCmd}`)
  await until('writable extension handshake', () => hub.toolRequests.length >= 1, 60_000)

  await hub.peer.call('session.start', {
    session_id: sid, cwd: dir, model: MODEL_ID, enforce_readonly: true,
  }, { timeoutMs: 120_000 })

  const rebound = await until('new sandboxed pid after rebind', () => {
    const s = companion.getLive(sid)
    return s && s.pid > 1 && s.pid !== firstPid ? s : null
  }, 40_000)
  assert.notEqual(rebound.pid, firstPid)
  const reboundCmd = readCmdline(rebound.pid)
  assert.ok(reboundCmd.includes(BWRAP_BIN), `rebound pid should be the sandbox launcher: ${reboundCmd}`)
  assert.ok(reboundCmd.includes('--unshare-all'))
  assert.equal(rebound.binding.sandboxed, true)

  await hub.peer.call('session.close', { session_id: sid }, { timeoutMs: 60_000 })
  await until('live entry removed after close', () => !companion.getLive(sid), 20_000)
  await waitForNoProcess(dir, 20_000)
})

test('launchers.check requires a real Pi answer and cleans up on rejection, timeout and cancellation', { timeout: 90_000 }, async (t) => {
  if (!PI_CLI) return t.skip('no Pi CLI discovered')
  let hanging = 0
  const gateway = await startMockResponsesGateway((raw, res) => {
    if (raw.includes('reject-probe')) {
      res.writeHead(401, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ error: { message: 'private upstream detail' } }))
      return true
    }
    if (!raw.includes('hang-probe')) return false
    hanging++
    res.once('close', () => { hanging-- })
    return true
  })
  t.after(() => gateway.close())
  const workers = []
  const { dir, hub, companion } = await setupCompanion(t, {
    gatewayBaseUrl: gateway.baseUrl,
    deps: {
      createPiRpcClient(opts) {
        const client = createPiRpcClient(opts)
        workers.push(client)
        return client
      },
    },
  })
  assert.equal(hub.hello.caps.check, true)
  const probe = (prompt, extra = {}, options = {}) => hub.peer.call('launchers.check',
    { launcher: hub.hello.launcher, cwd: dir, prompt, ...extra }, { timeoutMs: 25_000, ...options })
  const success = await probe('health-probe', { model: MODEL_ID })
  assert.deepEqual(success, { ok: true, model: MODEL_ID, answer: 'Alpha Beta' })
  assert.equal(gateway.requests.length, 1)
  assert.equal(gateway.requests[0].authorization, `Bearer ${UPSTREAM_KEY}`)
  assert.equal(JSON.parse(gateway.requests[0].body).model, 'alpha-model')
  assert.equal(JSON.parse(gateway.requests[0].body).tools?.length ?? 0, 0)
  const rejected = await probe('reject-probe')
  assert.equal(rejected.ok, false)
  assert.doesNotMatch(rejected.error, /private upstream detail/)
  assert.equal(gateway.requests.length, 2)
  const timed = await probe('hang-probe-timeout', { timeout_ms: 4000 })
  assert.equal(timed.ok, false)
  assert.match(timed.error, /timed out/)
  await until('timed out provider request closed', () => hanging === 0)
  const ac = new AbortController()
  const cancelled = probe('hang-probe-cancel', {}, { signal: ac.signal, cancel: true })
  await until('provider running', () => hanging === 1)
  assert.equal((await hub.peer.call('runtime.check_idle')).idle, false)
  ac.abort()
  await assert.rejects(cancelled)
  await until('cancelled check cleaned up', () => hanging === 0 && workers.every((c) => c.exitHandled && !existsSync(c.spawnSpec.cwd)))
  assert.equal(workers.length, 4)
  assert.deepEqual(companion.store.list(), [])
  assert.equal(hub.toolRequests.length, 0)
  for (const event of hub.all('runtime.assistant_pids')) assert.deepEqual(event.pids, {})
  assert.equal((await hub.peer.call('runtime.check_idle')).idle, true)
})

test('two real turns against the Responses SSE gateway stream cumulative deltas without cost errors', { timeout: 300_000 }, async (t) => {
  if (!PI_CLI) {
    t.skip('no Pi CLI discovered; set PERSONA_PI_CLI to run the real process suite')
    return
  }

  const gateway = await startMockResponsesGateway()
  t.after(() => gateway.close())

  const { dir, hub, companion } = await setupCompanion(t, { gatewayBaseUrl: gateway.baseUrl })
  const sid = 'stream-two-turn'

  await hub.peer.call('session.start', {
    session_id: sid,
    cwd: dir,
    model: MODEL_ID,
    assistant: true,
  }, { timeoutMs: 120_000 })
  await until('stream session extension handshake', () => hub.toolRequests.length >= 1, 60_000)
  assert.equal(
    existsSync(join(dir, 'agents', sid, '.bridge-token')),
    false,
    'one-shot token file must be burned after handshake',
  )

  await hub.peer.call('session.watch', { session_id: sid, since_seq: 0 }, { timeoutMs: 20_000 })
  await until('stream session idle before send', () => {
    const live = companion.getLive(sid)
    return Boolean(live) && !live.running && !live.client?.running
  }, 20_000)

  // Turn 1 ------------------------------------------------------------------
  const eventsBeforeTurn1 = hub.events.length
  const send1 = await hub.peer.call('session.send', {
    session_id: sid,
    text: `Reply with the two words Alpha Beta. ${FIRST_TURN_MARKER}`,
  }, { timeoutMs: 90_000 })
  assert.equal(send1.ok, true)

  const idle1 = await waitForTurnIdle(hub, companion, sid)
  assert.equal(idle1.idle, true, `turn 1 should end idle: ${JSON.stringify(idle1)}`)

  const turn1Events = hub.events.slice(eventsBeforeTurn1)
  const deltas1 = assertCumulativeDeltas(nonEmptyDeltas(turn1Events))
  assert.ok(
    deltas1.at(-1).includes('Alpha Beta'),
    `final turn-1 delta should contain Alpha Beta, got ${JSON.stringify(deltas1.at(-1))}`,
  )
  const deltaBlob1 = JSON.stringify(deltas1)
  assert.ok(!deltaBlob1.includes(THINKING_SECRET), 'thinking content must never reach session.delta')

  const page1 = await hub.peer.call('session.items', { session_id: sid, after_seq: 0 }, { timeoutMs: 15_000 })
  assert.ok(page1.to_seq > 0, 'turn 1 should produce at least one seq')
  const page1Json = JSON.stringify(page1.items)
  assert.ok(page1Json.includes('Alpha Beta'), 'assistant answer must be in persisted items')
  assert.ok(page1Json.includes(FIRST_TURN_MARKER), 'user question must be persisted in items')
  // Pi swallows a calculateCost TypeError into a system notice while text still
  // streams, so answer assertions alone cannot catch a missing cost schema.
  assert.ok(
    !/Cannot read properties of undefined|reading 'tiers'|calculateCost/i.test(page1Json),
    `turn 1 must not end with a Pi cost error: ${page1Json}`,
  )

  // Turn 2 ------------------------------------------------------------------
  const eventsBeforeTurn2 = hub.events.length
  const send2 = await hub.peer.call('session.send', {
    session_id: sid,
    text: `Now answer with exactly Second turn ok. ${SECOND_TURN_MARKER}`,
  }, { timeoutMs: 90_000 })
  assert.equal(send2.ok, true)

  const idle2 = await waitForTurnIdle(hub, companion, sid)
  assert.equal(idle2.idle, true, `turn 2 should end idle: ${JSON.stringify(idle2)}`)

  const turn2Events = hub.events.slice(eventsBeforeTurn2)
  const deltas2 = assertCumulativeDeltas(nonEmptyDeltas(turn2Events))
  assert.ok(
    deltas2.at(-1).includes('Second turn ok'),
    `final turn-2 delta should contain Second turn ok, got ${JSON.stringify(deltas2.at(-1))}`,
  )
  assert.ok(!JSON.stringify(deltas2).includes('Alpha Beta'), 'turn 2 frames must not resend turn 1 text')
  assert.ok(!JSON.stringify(deltas2).includes(THINKING_SECRET))

  const page2 = await hub.peer.call(
    'session.items',
    { session_id: sid, after_seq: page1.to_seq },
    { timeoutMs: 15_000 },
  )
  assert.equal(page2.from_seq, page1.to_seq, 'incremental page must start at turn 1 to_seq')
  assert.ok(page2.to_seq > page1.to_seq)
  assert.ok(page2.items.length >= 2, 'turn 2 must add user + assistant items')
  for (const item of page2.items) {
    assert.ok(item.seq > page1.to_seq, 'page 2 must only contain newer seq items')
  }
  const page2Json = JSON.stringify(page2.items)
  assert.ok(page2Json.includes('Second turn ok'))
  assert.ok(page2Json.includes(SECOND_TURN_MARKER))
  assert.ok(!page2Json.includes(FIRST_TURN_MARKER), 'incremental page must not resend turn 1 history')
  assert.ok(
    !/Cannot read properties of undefined|reading 'tiers'|calculateCost/i.test(page2Json),
    `turn 2 must not end with a Pi cost error: ${page2Json}`,
  )

  const watchItems = turn2Events
    .filter((e) => e.event === 'session.items')
    .map((e) => e.params)
  const chained = watchItems.find((p) => typeof p.from_seq === 'number' && p.from_seq === page1.to_seq)
  assert.ok(
    chained,
    `expected watch items chained from_seq=${page1.to_seq}; got ${JSON.stringify(
      watchItems.map((p) => ({ from: p.from_seq, to: p.to_seq, n: p.items?.length })),
    )}`,
  )
  const chainedJson = JSON.stringify(chained.items)
  assert.ok(chainedJson.includes('Second turn ok'))
  assert.ok(!chainedJson.includes(FIRST_TURN_MARKER), 'watch push must be incremental only')

  assert.ok(gateway.requests.length >= 2, `expected at least 2 gateway requests, got ${gateway.requests.length}`)
  const proxy = companion.getLlmProxy()
  assert.ok(proxy && proxy.port > 0, 'loopback LLM proxy must be listening')
  for (const req of gateway.requests) {
    assert.ok(req.url.includes('/v1/responses'), `gateway received unexpected url ${req.url}`)
    assert.equal(
      req.authorization,
      `Bearer ${UPSTREAM_KEY}`,
      `proxy must inject the resolved upstream key, got ${req.authorization}`,
    )
  }
  assert.ok(gateway.requests.some((r) => r.body.includes(FIRST_TURN_MARKER)))
  assert.ok(gateway.requests.some((r) => r.body.includes(SECOND_TURN_MARKER)))

  const modelsPath = join(dir, 'agents', sid, 'models.json')
  const modelsJson = JSON.parse(readFileSync(modelsPath, 'utf8'))
  for (const [pid, provider] of Object.entries(modelsJson.providers || {})) {
    assert.match(
      provider.baseUrl,
      new RegExp(`^http://127\\.0\\.0\\.1:${proxy.port}/p/${pid}/v1$`),
      `provider ${pid} must route through the loopback proxy`,
    )
    assert.equal(provider.apiKey, '$PERSONA_PI_PROXY_KEY')
  }
  const modelsText = JSON.stringify(modelsJson)
  assert.ok(!modelsText.includes(UPSTREAM_KEY), 'upstream key must not be written to models.json')
  const liveCred = companion.getLive(sid)
  assert.ok(liveCred?.proxyKey, 'live proxy key should exist')
  assert.ok(!modelsText.includes(liveCred.proxyKey), 'per-epoch proxy key must not be written to models.json')
  assert.ok(liveCred?.tokenFile && liveCred.tokenFile.includes('.bridge-token.'), 'per-epoch token file expected')
  assert.equal(existsSync(liveCred.tokenFile), false, 'two-turn session token file must be burned')
  assert.deepEqual(
    readdirSync(join(dir, 'agents', sid)).filter((n) => n.startsWith('.bridge-token')),
    [],
    'no token files may linger in the agent directory',
  )

  await hub.peer.call('session.close', { session_id: sid }, { timeoutMs: 60_000 })
  await until('stream session closed', () => !companion.getLive(sid), 20_000)
  await waitForNoProcess(dir, 20_000)
})

// ---------------------------------------------------------------------------
// CLI process entry (no Pi required)
// ---------------------------------------------------------------------------

test('CLI: --help exits 0 and documents the supported flags', () => {
  const result = spawnSync(process.execPath, [CLI_PATH, '--help'], {
    encoding: 'utf8',
    timeout: 20_000,
  })
  assert.equal(result.status, 0, result.stderr || `exit ${result.status}`)
  for (const flag of [
    '--socket',
    '--data-dir',
    '--config',
    '--config-optional',
    '--models-file',
    '--default-model',
    '--runtime',
    '--launcher',
    '--pi-cli',
    '--bwrap-bin',
  ]) {
    assert.ok(result.stdout.includes(flag), `help must document ${flag}`)
  }
})

test('CLI: standalone process stays alive without a hub socket and exits 0 on SIGTERM', async () => {
  const dir = integrationDir('pi-rpc-cli-')
  const socketPath = join(dir, 'runtime.sock')

  const child = spawn(process.execPath, [
    CLI_PATH,
    '--socket', socketPath,
    '--data-dir', dir,
    '--config-optional', join(dir, 'absent-config.json'),
  ], {
    cwd: join(CLI_PATH, '..', '..'),
    env: {
      ...process.env,
      // Avoid inheriting an explicit model catalog path from the developer shell.
      PI_COMPANION_MODELS_FILE: '',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  })

  let stderr = ''
  child.stderr?.on('data', (chunk) => { stderr += chunk.toString() })
  let exitInfo = null
  const exitPromise = new Promise((resolve) => {
    child.on('exit', (code, signal) => {
      exitInfo = { code, signal }
      resolve(exitInfo)
    })
  })

  try {
    await new Promise((resolve) => setTimeout(resolve, 800))
    assert.equal(child.exitCode, null, `CLI must stay alive; exited ${JSON.stringify(exitInfo)} stderr=${stderr}`)
    child.kill('SIGTERM')
    let exitTimer
    const timeoutPromise = new Promise((resolve) => {
      exitTimer = setTimeout(() => resolve({ timeout: true }), 20_000)
      exitTimer.unref?.()
    })
    const result = await Promise.race([exitPromise, timeoutPromise])
    clearTimeout(exitTimer)
    assert.ok(!result.timeout, `SIGTERM did not stop the CLI; stderr=${stderr}`)
    assert.equal(result.code, 0, `expected clean exit 0, got ${JSON.stringify(result)} stderr=${stderr}`)
    assert.equal(result.signal, null)
  } finally {
    if (!exitInfo) {
      try { child.kill('SIGKILL') } catch {}
      await exitPromise.catch(() => {})
    }
    rmSync(dir, { recursive: true, force: true })
  }
})
