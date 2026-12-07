import test from 'node:test'
import assert from 'node:assert/strict'
import { powerShell, powerShellEnvironment } from '../lib/powershell.js'
test('PowerShell selects and checks explicit PS7 and preserves child environment', () => {
  const path = 'C:\\Program Files\\PowerShell\\7\\pwsh.exe'; let calls = 0
  const got = powerShell({ env: { PERSONA_PWSH: path }, file: () => ({ isFile: () => true, size: 1, mtimeMs: 2 }), probe: (bin, args) => { calls++; assert.equal(bin, path); assert.ok(args.includes('-NoProfile')) } })
  assert.equal(got, path); assert.equal(calls, 1)
  const env = powerShellEnvironment(path, { Path: 'C:\\Other', KEEP: 'yes' })
  assert.equal(env.KEEP, 'yes'); assert.equal(env.PERSONA_PWSH, path); assert.equal(env.PATH, 'C:\\Program Files\\PowerShell\\7;C:\\Other')
  assert.throws(() => powerShell({ env: { PERSONA_PWSH: 'powershell.exe' } }), /pwsh/)
  assert.throws(() => powerShell({ env: {}, configured: '', file: () => { throw new Error('missing') } }), /required/)
})
