import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  chmodSync,
  existsSync,
  linkSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { MODELS_SCHEMA_URL, writeRuntimeAgentDir } from '../lib/rpc/models.js'

const VALID_CONFIG = {
  $schema: MODELS_SCHEMA_URL,
  providers: {
    alpha: {
      name: 'Alpha',
      baseUrl: 'http://127.0.0.1:18080/v1',
      api: 'openai-responses',
      apiKey: '$ALPHA_API_KEY',
      models: [{ id: 'alpha-1', name: 'Alpha 1', reasoning: false }],
    },
  },
}

function makeTemp(t) {
  const dir = mkdtempSync(join(tmpdir(), 'persona-pi-models-sec-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  return dir
}

test('writeRuntimeAgentDir rejects symlinked agentDir without chmodding or writing into the target', (t) => {
  const base = makeTemp(t)
  const targetDir = join(base, 'external-target')
  mkdirSync(targetDir, { mode: 0o755 })
  chmodSync(targetDir, 0o755)
  const linkDir = join(base, 'agent-link')
  symlinkSync(targetDir, linkDir)

  assert.throws(
    () => writeRuntimeAgentDir({ agentDir: linkDir, providerConfig: VALID_CONFIG }),
    (err) => err?.code === 'unsafe_agent_dir',
  )
  assert.equal(existsSync(join(targetDir, 'models.json')), false, 'must not write models.json into symlink target')
  assert.equal(statSync(targetDir).mode & 0o777, 0o755, 'must not chmod symlink target directory')
})

test('writeRuntimeAgentDir rejects missing agentDir under a symlinked parent directory', (t) => {
  const base = makeTemp(t)
  const targetDir = join(base, 'external-parent')
  mkdirSync(targetDir, { mode: 0o755 })
  const linkParent = join(base, 'agents-link')
  symlinkSync(targetDir, linkParent)

  assert.throws(
    () => writeRuntimeAgentDir({ agentDir: join(linkParent, 'session-1'), providerConfig: VALID_CONFIG }),
    (err) => err?.code === 'unsafe_agent_dir',
  )
  assert.equal(existsSync(join(targetDir, 'session-1')), false, 'must not create subdir inside symlinked parent')
})

test('writeRuntimeAgentDir rejects pre-existing symlink, hardlink, or directory at models.json', (t) => {
  const base = makeTemp(t)

  // 1. Dangling symlink at models.json
  const dirDangling = join(base, 'dangling')
  mkdirSync(dirDangling, { mode: 0o700 })
  const externalNew = join(base, 'outside-new.json')
  symlinkSync(externalNew, join(dirDangling, 'models.json'))
  assert.throws(
    () => writeRuntimeAgentDir({ agentDir: dirDangling, providerConfig: VALID_CONFIG }),
    (err) => err?.code === 'unsafe_agent_dir',
  )
  assert.equal(existsSync(externalNew), false)
  assert.equal(lstatSync(join(dirDangling, 'models.json')).isSymbolicLink(), true)

  // 2. Hardlinked models.json
  const dirHard = join(base, 'hardlink')
  mkdirSync(dirHard, { mode: 0o700 })
  const externalExisting = join(base, 'outside-existing.json')
  writeFileSync(externalExisting, '{"untouched":true}\n', { mode: 0o644 })
  linkSync(externalExisting, join(dirHard, 'models.json'))
  assert.throws(
    () => writeRuntimeAgentDir({ agentDir: dirHard, providerConfig: VALID_CONFIG }),
    (err) => err?.code === 'unsafe_agent_dir',
  )
  assert.equal(readFileSync(externalExisting, 'utf8'), '{"untouched":true}\n')
  assert.equal(statSync(externalExisting).mode & 0o777, 0o644)

  // 3. Directory at models.json
  const dirSubdir = join(base, 'subdir')
  mkdirSync(join(dirSubdir, 'models.json'), { recursive: true, mode: 0o700 })
  assert.throws(
    () => writeRuntimeAgentDir({ agentDir: dirSubdir, providerConfig: VALID_CONFIG }),
    (err) => err?.code === 'unsafe_agent_dir',
  )
})

test('writeRuntimeAgentDir writes 0600 models.json inside a newly created 0700 directory cleanly', (t) => {
  const base = makeTemp(t)
  const dir = join(base, 'nested', 'agent')
  const target = writeRuntimeAgentDir({ agentDir: dir, providerConfig: VALID_CONFIG })
  assert.equal(target, join(dir, 'models.json'))
  assert.equal(lstatSync(dir).mode & 0o777, 0o700)
  assert.equal(lstatSync(target).mode & 0o777, 0o600)
  assert.equal(JSON.parse(readFileSync(target, 'utf8')).providers.alpha.apiKey, '$ALPHA_API_KEY')
})
