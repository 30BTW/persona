import { HindsightClient } from '@vectorize-io/hindsight-client'
import { execFile } from 'node:child_process'
import { mkdir, readFile, readdir, rename, writeFile, rm } from 'node:fs/promises'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { text } from 'node:stream/consumers'

const { endpoint, bank, root, rows, ids, query, worker, ...access } = JSON.parse(await text(process.stdin))
const scope = access.leader ? [access.leader] : worker
const excluded = id => access.forget?.includes(id) || (ids?.length && !ids.includes(id))
const hook = fileURLToPath(import.meta.resolve('@vectorize-io/hindsight-coding-agents/dist/claude-stop-hook.js'))
const valid = id => typeof id === 'string' && /^[a-zA-Z0-9_-]{1,110}$/.test(id)
const tag = project => project ? 'project:' + project : 'owner:main'
async function remove(id) {
  const url = endpoint + '/v1/default/banks/' + bank + '/documents/' + encodeURIComponent('conversation:' + id)
  const response = await fetch(url, { method: 'DELETE', redirect: 'error', signal: AbortSignal.timeout(5000) })
  if (!response.ok && response.status !== 404) throw Error('Conversation deletion failed')
  await rm(join(root, id), { recursive: true, force: true })
}

async function retain({ id, project, messages }) {
  if (!messages?.some(m => m.role === 'user')) return remove(id)
  const turns = messages.map(m => m.via === 'voice' && !m.spoken?.length ? {...m, role: 'assistant'} : m)
  const cwd = join(root, id)
  const transcript_path = join(cwd, 'turns.jsonl')
  const config = join(cwd, 'config.json'), diag = join(cwd, 'stop.jsonl')
  await mkdir(cwd, { recursive: true, mode: 0o700 })
  await writeFile(config + '.tmp', JSON.stringify({
    serverMode: 'self-hosted', apiUrl: endpoint, bankId: bank,
    retainMetadata: { project, conversation: id }, retainTags: [tag(project)],
    manageBankConfig: false, sessionsApi: false, gitIngest: 'none', autoSeed: false,
    autoUpdate: false, codebaseSurvey: false, writeTools: false,
  }), { mode: 0o600 })
  await rename(config + '.tmp', config)
  await writeFile(transcript_path, turns.map(({role, text, at, spoken}) =>
    JSON.stringify({type: role, timestamp: at, message: {role, content: spoken?.length ? spoken.join('\n') : text}})).join('\n') + '\n', {mode: 0o600})
  await writeFile(diag, '', { mode: 0o600 })
  const env = { ...process.env, HOME: cwd, TMPDIR: cwd, HINDSIGHT_CONFIG: config, HINDSIGHT_DIAG_FILE: diag }
  await new Promise((resolve, reject) => {
    const child = execFile(process.execPath, [hook], { cwd, env, timeout: 30000 }, err => err ? reject(err) : resolve())
    child.stdin.on('error', reject)
    child.stdin.end(JSON.stringify({hook_event_name: 'Stop', cwd, session_id: id, transcript_path}))
  })
  const events = (await readFile(diag,'utf8')).trim().split('\n').filter(Boolean).map(JSON.parse)
  if (!events.some(e => e.event === 'retain_ok' && e.session === id)) throw Error('Conversation submission failed')
}

async function sync() {
  await mkdir(root, {recursive: true, mode: 0o700})
  for (const id of await readdir(root)) {
    if (!valid(id)) continue
    let project
    try { project = JSON.parse(await readFile(join(root,id,'config.json'))).retainMetadata.project }
    catch (err) {
      if (err.code !== 'ENOENT' && !(err instanceof SyntaxError)) throw err
      if (!excluded(id)) continue
    }
    const current = rows.find(r => r.id === id)
    if (excluded(id) || (project && !access.projects?.includes(project)) || (current && current.project !== project)) await remove(id)
  }
  for (const row of rows) if (valid(row.id)) await retain(row)
}
async function recall() {
  const result = await new HindsightClient({ baseUrl: endpoint, maxAttempts: 1 }).recall(bank, query, {
    minScores: access.recall_min_score == null ? undefined : {final: access.recall_min_score},
    types: ['world','experience','observation'], budget: 'mid', maxTokens: 4096,
    queryTimestamp: new Date().toISOString(), includeChunks: true, maxChunkTokens: 32768, includeSourceFacts: true,
    ...(scope && {tags: scope.map(tag), tagsMatch: 'any_strict'}),
  })
  const entries = []
  for (const hit of result.results.slice(0,10)) {
    const observation = hit.type === 'observation'
    const sources = observation ? hit.source_fact_ids?.map(id => result.source_facts?.[id]) : [hit]
    if (!sources?.length || (observation && result.source_facts_truncated)) continue
    const project = sources[0]?.metadata?.project
    if (project === undefined || (project && !access.projects?.includes(project)) || (scope && (!project || !scope.includes(project)))) continue
    const refs = []
    let at
    for (const source of sources) {
      const id = source?.metadata?.conversation
      if (!id || !valid(id) || excluded(id) || source.document_id !== 'conversation:' + id ||
          source.metadata.project !== project) break
      const chunk = result.chunks?.[source.chunk_id]
      const time = chunk?.text.split('\n').find(l => l.startsWith('{"role":"') && !l.startsWith('{"role":"system"') && l.endsWith('}'))
      if (!time) break
      at ??= JSON.parse(time).timestamp
      refs.push(source.document_id)
    }
    if (!at || refs.length !== sources.length || new Set(refs).size > 32) continue
    entries.push({id: 'conversation-' + hit.id, text: hit.text, project, updated_at: at,
      space: 'main', visibility: worker ? 'shared' : 'private',
      ...(project && {where: {mode: 'limited', places: [{kind: 'project', id: project}]}}),
      observation, source_ref: sources[0].document_id, source_refs: [...new Set(refs)], layer: 'fact', status: 'active', domain: 'work'})
  }
  console.log(JSON.stringify(entries))
}
await (query ? recall() : sync())
