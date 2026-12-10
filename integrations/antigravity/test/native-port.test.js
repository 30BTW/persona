import assert from 'node:assert/strict'
import { createServer } from 'node:http'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { it } from 'node:test'
import { AgyAcpClient } from '../lib/acp.js'

it('caches the native port for one process and discovers a replacement port', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-port-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const client = new AgyAcpClient()
  client.ensureStarted = async () => {}
  for (const generation of [1, 2]) {
    const server = createServer((req, res) => {
      req.resume()
      res.end(JSON.stringify({ generation }))
    })
    t.after(() => server.close())
    await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
    const file = join(dir, `native-${generation}.log`)
    writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)
    client.proc = {}
    client.nativeLogs.set(client.proc, { file })
    assert.deepEqual(await client.nativeRequest('Read', {}), { generation })
    rmSync(file)
    assert.deepEqual(await client.nativeRequest('Read', {}), { generation })
  }
})

it('rejects JSON null and non-object nativeRequest payloads cleanly without uncaught exceptions', async (t) => {
  const unhandled = []
  const onUnhandled = (err) => unhandled.push(err)
  process.on('uncaughtException', onUnhandled)
  process.on('unhandledRejection', onUnhandled)
  t.after(() => {
    process.off('uncaughtException', onUnhandled)
    process.off('unhandledRejection', onUnhandled)
  })

  const dir = mkdtempSync(join(tmpdir(), 'agy-native-null-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  let status = 500
  let payload = 'null'
  const server = createServer((req, res) => {
    req.resume()
    res.writeHead(status, { 'Content-Type': 'application/json' })
    res.end(payload)
  })
  t.after(() => server.close())
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

  const file = join(dir, 'native.log')
  writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)
  const client = new AgyAcpClient()
  client.ensureStarted = async () => {}
  client.proc = {}
  client.nativeLogs.set(client.proc, { file })

  await assert.rejects(client.nativeRequest('Read', {}), /returned 500/)
  status = 200
  for (const body of ['null', '123', '"ok"', '[]']) {
    payload = body
    await assert.rejects(client.nativeRequest('Read', {}), /non-object JSON payload/)
  }
  assert.deepEqual(unhandled, [])
})

it('returns undefined from nativePort and fails nativeRequest cleanly when native log is missing', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-missing-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'missing-native.log')

  const client = new AgyAcpClient()
  client.ensureStarted = async () => {}
  client.call = async () => ({ sessions: [] })
  client.proc = {}
  client.nativeLogs.set(client.proc, { file })

  assert.equal(client.nativePort(), undefined)
  await assert.rejects(
    client.nativeRequest('Read', {}),
    /Antigravity did not expose its native conversation service/,
  )

  // If the log appears while startNative initializes the language server, discovery still succeeds.
  const file2 = join(dir, 'delayed-native.log')
  client.proc = {}
  client.nativeLogs.set(client.proc, { file: file2 })
  client.call = async () => {
    writeFileSync(file2, 'random port at 43210 for HTTP\n')
    return { sessions: [] }
  }
  await client.startNative()
  assert.equal(client.nativePort(), 43210)
})
