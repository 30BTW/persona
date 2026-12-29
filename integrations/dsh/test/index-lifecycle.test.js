import assert from 'node:assert/strict'
import { mkdtempSync, rmSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'

const indexUrl = new URL('../index.js', import.meta.url).href
let stubSeq = 0

async function loadDshIndexWithFakeLoader(t, createLoaderImpl) {
  const key = `__testDshLoader_${++stubSeq}`
  globalThis[key] = createLoaderImpl
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === '../runtime-sdk/lib/loader.js' && context.parentURL?.startsWith(indexUrl)) {
        return {
          shortCircuit: true,
          url: `data:text/javascript,export function createLoader(opts) { return globalThis[${JSON.stringify(key)}](opts); }`,
        }
      }
      return nextResolve(specifier, context)
    },
  })
  t.after(() => {
    hooks.deregister()
    delete globalThis[key]
  })
  return import(`${indexUrl}?case=${stubSeq}`)
}

function makeCordisContext() {
  const logs = []
  const warnings = []
  let disposeFn
  const scope = {
    logger: {
      info: (m) => logs.push(m),
      warn: (m) => warnings.push(m),
    },
    effect(fn) {
      disposeFn = fn()
    },
  }
  const ctx = {
    inject(_deps, callback) {
      callback(scope)
    },
  }
  return { ctx, logs, warnings, getDispose: () => disposeFn }
}

test('scope.effect disposer awaits async loader.stop() and catches stop rejections without unhandledRejection', async (t) => {
  const unhandled = []
  const onUnhandled = (err) => unhandled.push(err)
  process.on('unhandledRejection', onUnhandled)
  t.after(() => process.off('unhandledRejection', onUnhandled))

  const dir = mkdtempSync(join(tmpdir(), 'dsh-index-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  // 1. Disposer must return a Promise that stays pending until loader.stop() finishes.
  let releaseStop
  let stopFinished = false
  const { apply } = await loadDshIndexWithFakeLoader(t, () => ({
    start: () => Promise.resolve(),
    stop: () => new Promise((resolve) => {
      releaseStop = () => {
        stopFinished = true
        resolve()
      }
    }),
  }))

  const c1 = makeCordisContext()
  apply(c1.ctx, { socket: join(dir, 'runtime.sock'), autoUpdate: false })
  const dispose = c1.getDispose()
  assert.equal(typeof dispose, 'function')

  const stopPromise = dispose()
  assert.equal(typeof stopPromise?.then, 'function', 'effect disposer must return loader.stop() promise')
  let resolved = false
  void stopPromise.then(() => { resolved = true })
  await new Promise((r) => setImmediate(r))
  assert.equal(resolved, false, 'disposer promise must not settle before loader.stop() resolves')
  releaseStop()
  await stopPromise
  assert.equal(stopFinished, true)
  assert.equal(resolved, true)

  // 2. A rejecting loader.stop() must be caught and logged without unhandledRejection.
  const { apply: applyReject } = await loadDshIndexWithFakeLoader(t, () => ({
    start: () => Promise.resolve(),
    stop: () => Promise.reject(new Error('stop failed cleanly')),
  }))
  const c2 = makeCordisContext()
  applyReject(c2.ctx, { socket: join(dir, 'runtime.sock'), autoUpdate: false })
  await c2.getDispose()()
  await new Promise((r) => setImmediate(r))
  assert.deepEqual(unhandled, [])
  assert.ok(c2.warnings.some((w) => w.includes('stop failed cleanly')))
})

test('whitespace-only config.socket falls back to defaultSocketPath instead of preparing a blank path', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'dsh-index-ws-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const prevHome = process.env.PERSONA_HOME
  process.env.PERSONA_HOME = dir
  t.after(() => {
    if (prevHome === undefined) delete process.env.PERSONA_HOME
    else process.env.PERSONA_HOME = prevHome
  })

  let capturedOpts
  const { apply } = await loadDshIndexWithFakeLoader(t, (opts) => {
    capturedOpts = opts
    return { start: () => Promise.resolve(), stop: () => Promise.resolve() }
  })
  const c = makeCordisContext()
  apply(c.ctx, { socket: '   ', autoUpdate: true })
  assert.ok(capturedOpts.store?.startsWith(dir), `expected store under PERSONA_HOME, got ${capturedOpts.store}`)
  await c.getDispose()()
})

test('seeded interleaving of start/stop/reload outcomes across 64 seeds leaves zero unhandled rejections', async (t) => {
  const unhandled = []
  const onUnhandled = (err) => unhandled.push(err)
  process.on('unhandledRejection', onUnhandled)
  t.after(() => process.off('unhandledRejection', onUnhandled))

  const dir = mkdtempSync(join(tmpdir(), 'dsh-index-seed-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  let seed = 0x1234abcd
  const rand = () => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
    return seed
  }

  let currentBehavior
  const { apply } = await loadDshIndexWithFakeLoader(t, () => currentBehavior())

  for (let trial = 0; trial < 64; trial++) {
    const startFails = (rand() & 1) === 1
    const stopFails = (rand() & 2) !== 0
    const stopBeforeStart = (rand() & 4) !== 0
    let settleStart
    let settleStop
    let stopped = false

    currentBehavior = () => ({
      start: () => new Promise((resolve, reject) => {
        settleStart = () => (startFails ? reject(new Error(`start-${trial}`)) : resolve())
      }),
      stop: () => new Promise((resolve, reject) => {
        settleStop = () => {
          stopped = true
          if (stopFails) reject(new Error(`stop-${trial}`))
          else resolve()
        }
      }),
    })

    const c = makeCordisContext()
    apply(c.ctx, { socket: join(dir, 'runtime.sock'), autoUpdate: false })
    const dispose = c.getDispose()
    let disposeP
    if (stopBeforeStart) {
      disposeP = dispose()
      settleStart()
      settleStop()
    } else {
      settleStart()
      await new Promise((r) => setImmediate(r))
      disposeP = dispose()
      settleStop()
    }
    await disposeP
    assert.equal(stopped, true, `trial ${trial}: disposer must await loader.stop()`)
    if (stopFails) {
      assert.ok(c.warnings.some((w) => w.includes(`stop-${trial}`)), `trial ${trial}: stop warning expected`)
    }
  }
  await new Promise((r) => setImmediate(r))
  assert.deepEqual(unhandled, [])
})
