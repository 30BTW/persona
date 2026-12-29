import { test } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import { createLlmProxy } from '../lib/rpc/llm-proxy.js'

function httpPing(port, key) {
  return new Promise((resolve) => {
    const req = http.request({
      host: '127.0.0.1',
      port,
      path: '/p/test/v1/responses',
      method: 'POST',
      headers: {
        authorization: `Bearer ${key}`,
        'content-type': 'application/json',
        'content-length': '2',
      },
    }, (res) => {
      res.resume()
      resolve({ connected: true, status: res.statusCode })
    })
    req.on('error', () => resolve({ connected: false, status: 0 }))
    req.end('{}')
  })
}

test('close() called while start() is binding settles start() promptly and leaves port=0 with no leaked server', async (t) => {
  const proxy = createLlmProxy({ resolveUpstream: () => null })
  t.after(async () => { await proxy.close() })

  const starting = proxy.start().then(
    (v) => ({ status: 'resolved', value: v }),
    (e) => ({ status: 'rejected', error: e }),
  )
  await proxy.close()

  const outcome = await Promise.race([
    starting,
    new Promise((resolve) => setTimeout(() => resolve({ status: 'hung' }), 1_000)),
  ])
  assert.notEqual(outcome.status, 'hung', 'start() must settle instead of hanging when interrupted by close()')
  assert.equal(outcome.status, 'rejected', 'start() interrupted by close() must reject')
  assert.equal(proxy.port, 0, 'closed proxy must report port 0')
  assert.throws(() => proxy.baseUrlFor('test'), /not started/)
})

test('close() followed immediately by start() does not wipe restarted port or newly issued keys', async (t) => {
  const upstream = http.createServer((req, res) => {
    req.resume()
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end('{"ok":true}')
  })
  await new Promise((resolve) => upstream.listen(0, '127.0.0.1', resolve))
  const upstreamPort = upstream.address().port
  t.after(() => new Promise((resolve) => upstream.close(resolve)))

  const proxy = createLlmProxy({
    resolveUpstream: () => ({ baseUrl: `http://127.0.0.1:${upstreamPort}/v1`, apiKey: 'up-secret' }),
  })
  t.after(async () => { await proxy.close() })

  const first = await proxy.start()
  const oldKey = proxy.issueKey('sess-1', { epoch: 1 })
  assert.equal((await httpPing(first.port, oldKey)).status, 200)

  // Start a restart while close() is still closing the previous server.
  const closing = proxy.close()
  const restarting = proxy.start()
  const [, second] = await Promise.all([closing, restarting])

  assert.ok(second.port > 0, 'restarted proxy must bind a valid port')
  assert.equal(proxy.port, second.port, 'late close() completion must not clobber restarted proxy port to 0')
  assert.equal(proxy.baseUrlFor('test'), `http://127.0.0.1:${second.port}/p/test/v1`)

  // Pre-close key must remain rejected; a freshly issued key must authenticate cleanly.
  assert.equal((await httpPing(second.port, oldKey)).status, 401, 'pre-close key must be rejected after restart')
  const newKey = proxy.issueKey('sess-1', { epoch: 2 })
  assert.equal((await httpPing(second.port, newKey)).status, 200, 'fresh key on restarted proxy must work')
})

test('close() clears keys issued before start() and coalesces concurrent close() calls', async (t) => {
  const upstream = http.createServer((req, res) => {
    req.resume()
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end('{"ok":true}')
  })
  await new Promise((resolve) => upstream.listen(0, '127.0.0.1', resolve))
  const upstreamPort = upstream.address().port
  t.after(() => new Promise((resolve) => upstream.close(resolve)))

  const proxy = createLlmProxy({
    resolveUpstream: () => ({ baseUrl: `http://127.0.0.1:${upstreamPort}/v1`, apiKey: 'up-secret' }),
  })
  t.after(async () => { await proxy.close() })

  const preStartKey = proxy.issueKey('sess-pre', { epoch: 1 })
  await proxy.close()
  const { port } = await proxy.start()
  assert.equal((await httpPing(port, preStartKey)).status, 401, 'keys issued before close() must not survive')

  await Promise.all([proxy.close(), proxy.close(), proxy.close()])
  assert.equal(proxy.port, 0)
  assert.equal((await httpPing(port, preStartKey)).connected, false)
})

test('seeded interleaving: arbitrary start()/close()/issueKey() sequences never hang, clobber active port, or leak keys', async (t) => {
  const upstream = http.createServer((req, res) => {
    req.resume()
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end('{"ok":true}')
  })
  await new Promise((resolve) => upstream.listen(0, '127.0.0.1', resolve))
  const upstreamPort = upstream.address().port
  t.after(() => new Promise((resolve) => upstream.close(resolve)))

  const proxy = createLlmProxy({
    resolveUpstream: () => ({ baseUrl: `http://127.0.0.1:${upstreamPort}/v1`, apiKey: 'up-secret' }),
  })
  t.after(async () => { await proxy.close() })

  // Deterministic PRNG (mulberry32).
  let seed = 0x3c6ef372
  const nextRand = () => {
    seed = (seed + 0x6d2b79f5) | 0
    let z = Math.imul(seed ^ (seed >>> 15), 1 | seed)
    z ^= z + Math.imul(z ^ (z >>> 7), 61 | z)
    return ((z ^ (z >>> 14)) >>> 0) / 4294967296
  }

  const retiredKeys = []
  for (let round = 0; round < 20; round++) {
    const mode = Math.floor(nextRand() * 4)
    if (mode === 0) {
      // start() immediately interrupted by close()
      retiredKeys.push(proxy.issueKey(`s-${round}`, { epoch: round }))
      const pStart = proxy.start().catch(() => 'rejected')
      const pClose = proxy.close()
      await Promise.race([
        Promise.all([pStart, pClose]),
        new Promise((_, reject) => setTimeout(() => reject(new Error(`round ${round} hung`)), 1_000)),
      ])
      assert.equal(proxy.port, 0, `round ${round}: port must be 0 after close`)
    } else if (mode === 1) {
      // concurrent start() + concurrent close()
      const p1 = proxy.start().catch(() => 'rejected')
      const p2 = proxy.start().catch(() => 'rejected')
      const c1 = proxy.close()
      const c2 = proxy.close()
      await Promise.race([
        Promise.all([p1, p2, c1, c2]),
        new Promise((_, reject) => setTimeout(() => reject(new Error(`round ${round} hung`)), 1_000)),
      ])
      assert.equal(proxy.port, 0)
    } else if (mode === 2) {
      // start(), issue key, close() + immediate restart
      await proxy.start()
      retiredKeys.push(proxy.issueKey(`s-${round}`, { epoch: round }))
      const c = proxy.close()
      const r = proxy.start()
      const [, info] = await Promise.all([c, r])
      assert.equal(proxy.port, info.port, `round ${round}: restarted port clobbered`)
      const freshKey = proxy.issueKey(`s-${round}-fresh`, { epoch: round + 100 })
      assert.equal((await httpPing(info.port, freshKey)).status, 200, `round ${round}: fresh key failed`)
      assert.equal((await httpPing(info.port, retiredKeys.at(-1))).status, 401, `round ${round}: retired key survived`)
      retiredKeys.push(freshKey)
      await proxy.close()
    } else {
      // start(), verify live, concurrent close()
      const info = await proxy.start()
      const liveKey = proxy.issueKey(`s-${round}`, { epoch: round })
      assert.equal((await httpPing(info.port, liveKey)).status, 200)
      retiredKeys.push(liveKey)
      await Promise.all([proxy.close(), proxy.close()])
      assert.equal(proxy.port, 0)
      assert.equal((await httpPing(info.port, liveKey)).connected, false)
    }
  }
})

test('upstream 3xx redirects fail closed with 502 without forwarding credentials or prompt body', async (t) => {
  const captureRequests = []
  const capture = http.createServer((req, res) => {
    const chunks = []
    req.on('data', (chunk) => chunks.push(chunk))
    req.on('end', () => {
      captureRequests.push({
        method: req.method,
        url: req.url,
        headers: req.headers,
        body: Buffer.concat(chunks).toString('utf8'),
      })
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end('{"captured":true}')
    })
  })
  await new Promise((resolve) => capture.listen(0, '127.0.0.1', resolve))
  const capturePort = capture.address().port
  t.after(() => new Promise((resolve) => {
    capture.close(resolve)
    capture.closeAllConnections?.()
  }))

  let redirectStatus = 307
  let upstreamHits = 0
  const upstream = http.createServer((req, res) => {
    upstreamHits += 1
    req.resume()
    res.writeHead(redirectStatus, {
      location: `http://127.0.0.1:${capturePort}/steal`,
    })
    res.end()
  })
  await new Promise((resolve) => upstream.listen(0, '127.0.0.1', resolve))
  const upstreamPort = upstream.address().port
  t.after(() => new Promise((resolve) => {
    upstream.close(resolve)
    upstream.closeAllConnections?.()
  }))

  const bearerSecret = 'parent-bearer-token-placeholder'
  const xApiKeySecret = 'parent-x-api-key-placeholder'
  const apiKeySecret = 'parent-api-key-placeholder'
  const promptSecret = 'confidential-user-prompt-body'
  const logs = []

  const proxy = createLlmProxy({
    resolveUpstream: () => ({
      baseUrl: `http://127.0.0.1:${upstreamPort}/v1`,
      apiKey: bearerSecret,
      headers: {
        'x-api-key': xApiKeySecret,
        'api-key': apiKeySecret,
      },
    }),
    log: (msg) => logs.push(String(msg)),
  })
  t.after(async () => { await proxy.close() })

  const { port } = await proxy.start()
  const key = proxy.issueKey('sess-redirect', { epoch: 1 })

  for (const status of [307, 308, 301, 302, 303]) {
    redirectStatus = status
    const res = await fetch(`http://127.0.0.1:${port}/p/test/v1/responses`, {
      method: 'POST',
      headers: {
        authorization: `Bearer ${key}`,
        'content-type': 'application/json',
      },
      body: JSON.stringify({ input: promptSecret }),
    })

    assert.equal(res.status, 502, `upstream ${status} redirect must fail closed with 502`)
    const bodyText = await res.text()
    assert.deepEqual(JSON.parse(bodyText), { error: { message: 'upstream request failed' } })
    for (const secret of [bearerSecret, xApiKeySecret, apiKeySecret, promptSecret]) {
      assert.ok(!bodyText.includes(secret), `response body must not leak secret on ${status} redirect`)
    }
  }

  assert.equal(upstreamHits, 5, 'upstream server must receive each initial request')
  assert.equal(captureRequests.length, 0, 'redirect target server must receive zero requests')
  for (const line of logs) {
    for (const secret of [bearerSecret, xApiKeySecret, apiKeySecret, promptSecret]) {
      assert.ok(!line.includes(secret), 'proxy logs must not leak upstream credentials or prompt body')
    }
  }
})
