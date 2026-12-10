#!/usr/bin/env node
import { parseArgs } from 'node:util'
import { createKiroRuntime } from './lib/runtime.js'

const { values } = parseArgs({ options: {
  socket: { type: 'string' }, 'kiro-bin': { type: 'string' },
} })
const runtime = createKiroRuntime({
  bin: values['kiro-bin'] ?? process.env.KIRO_BIN, socketPath: values.socket,
  log: (message) => process.stderr.write(`persona-kiro: ${message}\n`),
})
const alive = setInterval(() => {}, 60_000)
for (const signal of ['SIGTERM', 'SIGINT']) process.once(signal, () => {
  clearInterval(alive)
  void runtime.stop().finally(() => process.exit(0))
})
try {
  await runtime.start()
} catch (error) {
  console.error(`persona-kiro: ${error.message}`)
  clearInterval(alive)
  await runtime.stop()
  process.exitCode = 1
}
