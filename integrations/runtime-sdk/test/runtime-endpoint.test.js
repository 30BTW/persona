import { test } from 'node:test'
import { EventEmitter, once } from 'node:events'
import { spawn } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync, rmSync, mkdirSync, symlinkSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRuntime, defaultSocketPath } from '../index.js'
import { until } from '../testing/fake-node.js'

const pipe = String.raw`\\.\pipe\persona-runtime-0123456789abcdef`
const nextPipe = String.raw`\\.\pipe\persona-runtime-fedcba9876543210`

function setup(t, platform = 'win32') {
  const dir = mkdtempSync(join(tmpdir(), 'runtime-endpoint-'))
  const oldHome = process.env.PERSONA_HOME
  const oldSocket = process.env.PERSONA_RUNTIME_SOCKET
  const descriptor = Object.getOwnPropertyDescriptor(process, 'platform')
  process.env.PERSONA_HOME = dir
  process.env.PERSONA_RUNTIME_SOCKET = ''
  Object.defineProperty(process, 'platform', { value: platform })
  t.after(() => {
    Object.defineProperty(process, 'platform', descriptor)
    if (oldHome === undefined) delete process.env.PERSONA_HOME
    else process.env.PERSONA_HOME = oldHome
    if (oldSocket === undefined) delete process.env.PERSONA_RUNTIME_SOCKET
    else process.env.PERSONA_RUNTIME_SOCKET = oldSocket
    rmSync(dir, { recursive: true, force: true })
  })
  return { dir, endpoint: join(dir, 'runtime.pipe'), fallback: join(dir, 'runtime.sock') }
}

const driver = { listSessions: async () => [] }

test('Windows discovers only a complete, valid Persona runtime pipe', t => {
  const { endpoint, fallback } = setup(t)
  assert.equal(defaultSocketPath(), fallback)
  for (const value of ['', ' ', pipe + '\n', pipe + '\r\n', pipe + '\n' + nextPipe,
    pipe + '/other', pipe + '\0', String.raw`\\server\pipe\persona-runtime-0123456789abcdef`,
    String.raw`\\.\pipe\other-0123456789abcdef`, '/tmp/arbitrary.sock',
    String.raw`\\.\pipe\persona-runtime-0123456789abcde`, pipe + 'g', pipe.toUpperCase(),
    String.raw`\\.\pipe\persona-runtime-` + 'a'.repeat(65)]) {
    writeFileSync(endpoint, value)
    assert.equal(defaultSocketPath(), fallback, JSON.stringify(value))
  }
  for (const value of [pipe, nextPipe, String.raw`\\.\pipe\persona-runtime-` + 'a'.repeat(64)]) {
    writeFileSync(endpoint, value)
    assert.equal(defaultSocketPath(), value)
  }
  rmSync(endpoint)
  mkdirSync(endpoint)
  assert.equal(defaultSocketPath(), fallback)
})

test('non-Windows platforms keep the Unix socket default', t => {
  const { endpoint, fallback } = setup(t, 'darwin')
  writeFileSync(endpoint, pipe)
  assert.equal(defaultSocketPath(), fallback)
})

test('explicit socket options (including --socket) beat the environment and discovery', async t => {
  const { endpoint } = setup(t)
  writeFileSync(endpoint, pipe)
  process.env.PERSONA_RUNTIME_SOCKET = nextPipe
  assert.equal(defaultSocketPath(), nextPipe)
  const dialed = []
  const explicit = String.raw`\\.\pipe\explicit-runtime`
  const rt = createRuntime(driver, {
    runtime: 'endpoint-test', socketPath: explicit, retryMs: 1, refreshMs: 0,
    connect(path) { dialed.push(path); throw Object.assign(new Error('no listener'), { code: 'ENOENT' }) },
  })
  t.after(() => rt.stop())
  rt.start()
  await until('endpoint dial', () => dialed.length > 0)
  assert.equal(dialed[0], explicit)
})

test('Windows retries refresh discovery and report the file and both overrides', async t => {
  const { endpoint, fallback } = setup(t)
  writeFileSync(endpoint, pipe)
  const dialed = [], logs = []
  const rt = createRuntime(driver, {
    runtime: 'endpoint-retry', retryMs: 1, refreshMs: 0, log: line => logs.push(line),
    connect(path) { dialed.push(path); throw Object.assign(new Error('stale pipe'), { code: 'ENOENT' }) },
  })
  t.after(() => rt.stop())
  rt.start()
  await until('endpoint dial', () => dialed.includes(pipe))
  assert.ok(logs.some(line => line.includes(pipe) && line.includes('ENOENT') &&
    line.includes(endpoint) && line.includes('--socket') && line.includes('PERSONA_RUNTIME_SOCKET')))
  writeFileSync(endpoint, nextPipe)
  await until('endpoint dial', () => dialed.includes(nextPipe))
  rmSync(endpoint)
  await until('endpoint dial', () => dialed.includes(fallback))
  assert.equal(logs.filter(line => line.includes('persona: dial')).length, 1)
})


test('Windows asynchronous dial errors include endpoint discovery instructions', async t => {
  const { endpoint } = setup(t)
  const logs = []
  const rt = createRuntime(driver, {
    runtime: 'async-endpoint', retryMs: 1, refreshMs: 0, log: line => logs.push(line),
    connect() {
      const socket = new EventEmitter()
      socket.destroy = () => {}
      queueMicrotask(() => {
        socket.emit('error', Object.assign(new Error('access denied'), { code: 'EACCES' }))
        socket.emit('close')
      })
      return socket
    },
  })
  t.after(() => rt.stop())
  rt.start()
  await until('asynchronous dial logged', () => logs.some(line => line.includes('EACCES')))
  assert.ok(logs.some(line => line.includes(endpoint) && line.includes('--socket') && line.includes('PERSONA_RUNTIME_SOCKET')))
})

test('the echo companion --socket flag overrides environment and discovery on Windows', async t => {
  const { endpoint, dir } = setup(t)
  writeFileSync(endpoint, pipe)
  const explicit = join(dir, 'explicit-missing.sock')
  const shim = 'data:text/javascript,' + encodeURIComponent("Object.defineProperty(process, 'platform', { value: 'win32' })")
  const child = spawn(process.execPath, ['--import', shim,
    fileURLToPath(new URL('../examples/echo-runtime.mjs', import.meta.url)), '--socket', explicit], {
    env: { ...process.env, PERSONA_RUNTIME_SOCKET: nextPipe },
    stdio: ['ignore', 'ignore', 'pipe'],
  })
  const exited = once(child, 'exit')
  t.after(async () => {
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGTERM')
    await exited
  })
  let log = ''
  child.stderr.setEncoding('utf8')
  child.stderr.on('data', part => { log += part })
  await until('explicit socket failure logged', () => log.includes('persona: dial ' + explicit) || child.exitCode !== null, 5000)
  assert.ok(log.includes('persona: dial ' + explicit), log)
  assert.ok(!log.includes('persona: dial ' + pipe), log)
  assert.ok(!log.includes('persona: dial ' + nextPipe), log)
})

test('Windows runtime.pipe discovery rejects symlinks and oversized files while allowing a linked state root', t => {
  const { dir, endpoint, fallback } = setup(t)
  const target = join(dir, 'real-pipe.txt')
  writeFileSync(target, pipe)
  symlinkSync(target, endpoint)
  assert.equal(defaultSocketPath(), fallback, 'symlinked runtime.pipe must be ignored')
  rmSync(endpoint)

  writeFileSync(endpoint, pipe + ' '.repeat(128))
  assert.equal(defaultSocketPath(), fallback, 'oversized runtime.pipe must be ignored')
  rmSync(endpoint)

  const linkedRoot = join(dir, 'linked-home')
  const realRoot = join(dir, 'real-home')
  mkdirSync(realRoot)
  writeFileSync(join(realRoot, 'runtime.pipe'), nextPipe)
  symlinkSync(realRoot, linkedRoot)
  process.env.PERSONA_HOME = linkedRoot
  assert.equal(defaultSocketPath(), nextPipe, 'regular runtime.pipe inside a linked state root must remain discoverable')
})

test('Windows discovery companion reconnects to rotated runtime.pipe after disconnect and ENOENT', async t => {
  const { endpoint } = setup(t)
  writeFileSync(endpoint, pipe)
  const dialed = []
  const sockets = new Map()
  let rotated = false
  const rt = createRuntime(driver, {
    runtime: 'agy-rotate-test', retryMs: 10, refreshMs: 0,
    connect(path) {
      dialed.push(path)
      const sock = new EventEmitter()
      sock.setEncoding = () => {}
      sock.end = () => {}
      sock.destroy = () => { sock.destroyed = true }
      sock.write = (chunk) => {
        for (const line of String(chunk).split('\n').filter(Boolean)) {
          const msg = JSON.parse(line)
          if (msg.method === 'runtime.hello') {
            queueMicrotask(() => sock.emit('data', JSON.stringify({ id: msg.id, result: { protocol: 1, hub: true } }) + '\n'))
          }
        }
        return true
      }
      if (path === pipe && !rotated) {
        sockets.set(path, sock)
        queueMicrotask(() => sock.emit('connect'))
      } else if (path === nextPipe && rotated) {
        sockets.set(path, sock)
        queueMicrotask(() => sock.emit('connect'))
      } else {
        queueMicrotask(() => {
          sock.emit('error', Object.assign(new Error('pipe gone'), { code: 'ENOENT', errno: -4058 }))
          sock.emit('close')
        })
      }
      return sock
    },
  })
  t.after(() => rt.stop())
  rt.start()
  await until('connected on initial pipe', () => rt.ready)
  assert.equal(dialed.at(-1), pipe)

  // Simulate node exit leaving stale runtime.pipe (ENOENT on old pipe), then new node publishing nextPipe.
  rotated = true
  const firstSock = sockets.get(pipe)
  firstSock.emit('close')
  await until('disconnected from old pipe', () => !rt.ready)
  await until('retried stale pipe with ENOENT', () => dialed.filter(p => p === pipe).length >= 2)
  writeFileSync(endpoint, nextPipe)
  await until('reconnected on rotated pipe', () => rt.ready && dialed.includes(nextPipe))
})
