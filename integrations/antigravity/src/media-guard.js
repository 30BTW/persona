import { createHash, randomBytes } from 'node:crypto'
import {
  accessSync,
  closeSync,
  constants,
  existsSync,
  fstatSync,
  lstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs'
import { delimiter, dirname, join, resolve } from 'node:path'

const GUARD_PLUGIN = 'persona-media-guard'
const PASS = { decision: 'ask' }
const PNG = '\x89PNG\r\n\x1a\n'
const MAX_READ_BYTES = 64 << 20
const MEDIA_BUDGET_DEFAULTS = { maxImages: 8, maxBytes: 6 << 20 }
const CONV_ID_RE = /^[a-z0-9_-]{8,80}$/i
const BRAIN_UUID_RE = /[/\\]brain[/\\]([\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12})[/\\]/i
const LOCK_STALE_MS = 5_000
const LOCK_WAIT_MS = 150
const SLEEP_BUF = new Int32Array(new SharedArrayBuffer(4))

export function stableNodePath(node, path = process.env.PATH || '', executable = (candidate) => {
  try { accessSync(candidate, constants.X_OK); return statSync(candidate).isFile() } catch { return false }
}) {
  if (!node.includes('/Cellar/')) return node
  // Keep the symlink path: resolving it would pin the hook to a Homebrew version again.
  const candidates = ['/opt/homebrew/bin/node', '/usr/local/bin/node',
    ...path.split(delimiter).filter(Boolean).map((dir) => resolve(dir, 'node'))]
  const stable = candidates.find((candidate) => !candidate.includes('/Cellar/') && executable(candidate))
  if (!stable) throw new Error('no stable Node.js binary found outside Homebrew Cellar')
  return stable
}

const bad = (mime, scan) => ({ ok: false, mime, reason: 'truncated', ...(scan ? { scan } : {}) })
const hasCopy = (p, n) => { try { const s = lstatSync(p); return s.isFile() && s.size === n } catch { return false } }
const at = (b, i, s) => b.subarray(i, i + s.length).toString('latin1') === s
const isImage = (b) => (b[0] === 255 && b[1] === 216 && b[2] === 255) || at(b, 0, PNG) || at(b, 0, 'GIF87a') || at(b, 0, 'GIF89a') || (at(b, 0, 'RIFF') && at(b, 8, 'WEBP'))
const QT_ATOMS = ['moov', 'mdat', 'wide', 'free', 'skip', 'pnot']
const isInlineMedia = (b, path) =>
  (b.length >= 8 && at(b, 4, 'ftyp')) ||
  (b.length >= 8 && /\.(?:mov|qt)$/i.test(path) && QT_ATOMS.some((t) => at(b, 4, t))) ||
  (b.length >= 4 && b[0] === 0x1a && b[1] === 0x45 && b[2] === 0xdf && b[3] === 0xa3) ||
  (b.length >= 12 && at(b, 0, 'RIFF') && (at(b, 8, 'AVI ') || at(b, 8, 'WAVE'))) ||
  (b.length >= 4 && at(b, 0, 'FLV\x01')) ||
  (b.length >= 8 && b[0] === 0x30 && b[1] === 0x26 && b[2] === 0xb2 && b[3] === 0x75 && b[4] === 0x8e && b[5] === 0x66 && b[6] === 0xcf && b[7] === 0x11) ||
  (b.length >= 4 && at(b, 0, 'OggS')) ||
  (b.length >= 4 && at(b, 0, 'fLaC')) ||
  (b.length >= 12 && at(b, 0, 'FORM') && (at(b, 8, 'AIFF') || at(b, 8, 'AIFC'))) ||
  (b.length >= 4 && ((at(b, 0, 'ID3') && b[3] >= 2 && b[3] <= 4) || (b[0] === 0xff && (b[1] & 0xe0) === 0xe0 && /\.(?:mp3|aac)$/i.test(path)))) ||
  (b.length >= 4 && b[0] === 0 && b[1] === 0 && b[2] === 1 && (b[3] === 0xba || b[3] === 0xb3)) ||
  (b.length >= 5 && at(b, 0, '%PDF-')) ||
  (b.length >= 4 && (at(b, 0, 'II*\x00') || at(b, 0, 'MM\x00*'))) ||
  (b.length >= 10 && at(b, 0, 'BM') && b[6] === 0 && b[7] === 0 && b[8] === 0 && b[9] === 0 && /\.bmp$/i.test(path))

function readRange(fd, buf, off, end, read) {
  while (off < end) {
    const n = read(fd, buf, off, end - off, off)
    if (n <= 0) break
    off += n
  }
  return off
}

function inspectImage(buf) {
  if (buf[0] === 255 && buf[1] === 216 && buf[2] === 255) {
    for (let i = 2; i + 4 <= buf.length;) {
      const m = buf[i + 1]
      if (buf[i] !== 255) return { ok: false, mime: 'image/jpeg', reason: 'corrupt' }
      if (m === 255 || m === 1 || (m >= 208 && m <= 215)) { i += m === 255 ? 1 : 2; continue }
      if (m === 217) break
      const end = i + 2 + buf.readUInt16BE(i + 2)
      if (end > buf.length) return bad('image/jpeg')
      if (m === 218) return buf.indexOf(Buffer.from([255, 217]), end) < 0 ? bad('image/jpeg', end < buf.length) : { ok: true, mime: 'image/jpeg' }
      i = end
    }
    return buf.length >= 4 && buf.readUInt16BE(buf.length - 2) === 65497 ? { ok: true, mime: 'image/jpeg' } : bad('image/jpeg')
  }
  if (at(buf, 0, PNG)) {
    for (let i = 8; i + 12 <= buf.length;) {
      const type = buf.subarray(i + 4, i + 8).toString('latin1')
      i += 12 + buf.readUInt32BE(i)
      if (i <= buf.length && type === 'IEND') return { ok: true, mime: 'image/png' }
    }
    return bad('image/png')
  }
  if (at(buf, 0, 'GIF87a') || at(buf, 0, 'GIF89a')) {
    let end = buf.length
    while (end > 0 && buf[end - 1] === 0) end--
    return buf[end - 1] === 59 ? { ok: true, mime: 'image/gif' } : bad('image/gif')
  }
  return at(buf, 0, 'RIFF') && at(buf, 8, 'WEBP')
    ? (8 + buf.readUInt32LE(4) <= buf.length ? { ok: true, mime: 'image/webp' } : bad('image/webp'))
    : { ok: true }
}

function readMediaFile(path, read = readSync) {
  const fd = openSync(path, 'r')
  try {
    const st = fstatSync(fd)
    if (!st.isFile() || !st.size) return
    const headLen = Math.min(st.size, 12)
    const head = Buffer.alloc(headLen)
    const headOff = readRange(fd, head, 0, headLen, read)
    const h = head.subarray(0, headOff)
    if (isImage(h)) {
      if (st.size > MAX_READ_BYTES) return { kind: 'image', size: st.size, oversized: true }
      if (headOff < headLen || st.size === headLen) return { kind: 'image', buf: h, size: st.size }
      const buf = Buffer.alloc(st.size)
      head.copy(buf, 0, 0, headOff)
      return { kind: 'image', buf: buf.subarray(0, readRange(fd, buf, headOff, st.size, read)), size: st.size }
    }
    if (isInlineMedia(h, path)) return { kind: 'media', size: st.size }
    return
  } finally {
    closeSync(fd)
  }
}

function posInt(value, fallback) {
  const n = Number(value)
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : fallback
}

function fmtBytes(n) {
  return n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MiB` : `${Math.max(1, Math.round(n / 1024))} KiB`
}

function conversationKey(payload, env = process.env) {
  const direct = [payload?.conversationId, payload?.conversation_id, payload?.cascadeId, payload?.sessionId, payload?.session_id]
    .find((v) => typeof v === 'string' && CONV_ID_RE.test(v.trim()))
  if (direct) return direct.trim().toLowerCase()
  const transcript = payload?.transcriptPath || payload?.transcript_path
  const fromPath = typeof transcript === 'string' && BRAIN_UUID_RE.exec(transcript)?.[1]
  if (fromPath) return fromPath.toLowerCase()
  const envId = typeof env?.ANTIGRAVITY_CONVERSATION_ID === 'string' ? env.ANTIGRAVITY_CONVERSATION_ID.trim() : ''
  return CONV_ID_RE.test(envId) ? envId.toLowerCase() : ''
}

function budgetFile(state, convKey) {
  return join(state, `${convKey}.budget`)
}

function withBudgetLock(lockPath, fn) {
  const deadline = Date.now() + LOCK_WAIT_MS
  let fd = -1
  while (fd < 0) {
    try {
      fd = openSync(lockPath, 'wx', 0o600)
    } catch (err) {
      if (err?.code !== 'EEXIST') return fn()
      try {
        if (Date.now() - statSync(lockPath).mtimeMs > LOCK_STALE_MS) { rmSync(lockPath, { force: true }); continue }
      } catch { continue }
      if (Date.now() >= deadline) return fn()
      Atomics.wait(SLEEP_BUF, 0, 0, 5)
    }
  }
  try {
    closeSync(fd)
    return fn()
  } finally {
    rmSync(lockPath, { force: true })
  }
}

function readBudget(file) {
  try {
    const [c, b] = readFileSync(file, 'utf8').trim().split(' ').map(Number)
    if (Number.isFinite(c) && c >= 0 && Number.isFinite(b) && b >= 0) return { count: c, bytes: b }
  } catch {}
  return { count: 0, bytes: 0 }
}

function writeBudget(file, count, bytes) {
  const tmp = `${file}.${process.pid}.${randomBytes(4).toString('hex')}.tmp`
  try {
    writeFileSync(tmp, `${count} ${bytes}\n`, { mode: 0o600 })
    renameSync(tmp, file)
  } finally {
    rmSync(tmp, { force: true })
  }
}

function budgetDeny(path, size, kind, count, bytes, maxImages, maxBytes) {
  if (kind === 'image') {
    return {
      decision: 'deny',
      reason: `${path} (${fmtBytes(size)}) would exceed this conversation's image payload budget (${count}/${maxImages} images, ${fmtBytes(bytes)}/${fmtBytes(maxBytes)}). Loading too many large images or mixed inline media into one Antigravity conversation causes 24 MiB inline media budget errors or 10-minute model stream idle timeouts. Do not read more full-resolution images here: inspect them in a short-lived subagent, downscale or combine them into a smaller contact sheet, or start a fresh context.`,
    }
  }
  return {
    decision: 'deny',
    reason: `${path} (${fmtBytes(size)}) would exceed this conversation's inline media payload budget (${count}/${maxImages} media files, ${fmtBytes(bytes)}/${fmtBytes(maxBytes)}). Loading large videos, audio, PDFs, or mixed media into one Antigravity conversation exceeds the 24 MiB inline media limit and blocks later prompts and /compact. Do not read this file directly here: extract metadata, text, or smaller frames with shell tools, use a short-lived subagent, or start a fresh context.`,
  }
}

function checkMediaBudget(path, size, kind, state, convKey, limits) {
  const { maxImages, maxBytes } = limits
  if (!convKey || typeof state !== 'string' || !state) {
    return size > maxBytes ? budgetDeny(path, size, kind, 0, 0, maxImages, maxBytes) : PASS
  }
  try {
    mkdirSync(state, { recursive: true, mode: 0o700 })
    const file = budgetFile(state, convKey)
    return withBudgetLock(`${file}.lock`, () => {
      const { count, bytes } = readBudget(file)
      if (count + 1 > maxImages || bytes + size > maxBytes) {
        return budgetDeny(path, size, kind, count, bytes, maxImages, maxBytes)
      }
      writeBudget(file, count + 1, bytes + size)
      return PASS
    })
  } catch {
    return PASS
  }
}

function clearMediaBudget(state, conversationId) {
  try {
    if (typeof state !== 'string' || !state || typeof conversationId !== 'string') return
    const key = conversationId.trim().toLowerCase()
    if (!CONV_ID_RE.test(key)) return
    const file = budgetFile(state, key)
    rmSync(file, { force: true })
    rmSync(`${file}.lock`, { force: true })
  } catch {}
}

function decide(payload, state, read = readSync, opts) {
  try {
    const args = payload?.toolCall?.args || {}
    const path = ['Path', 'AbsolutePath', 'path', 'file_path'].map((k) => args[k]).find((v) => typeof v === 'string' && v)
    const media = path && readMediaFile(path, read)
    if (!media) return PASS
    const env = opts?.env ?? process.env
    const limits = {
      maxImages: posInt(opts?.maxImages ?? env?.PERSONA_AGY_MEDIA_MAX_IMAGES, MEDIA_BUDGET_DEFAULTS.maxImages),
      maxBytes: posInt(opts?.maxBytes ?? env?.PERSONA_AGY_MEDIA_MAX_BYTES, MEDIA_BUDGET_DEFAULTS.maxBytes),
    }
    const convKey = conversationKey(payload, env)
    if (media.kind !== 'image' || media.oversized) return checkMediaBudget(path, media.size, media.kind, state, convKey, limits)
    const buf = media.buf
    const found = inspectImage(buf)
    if (found.ok) return found.mime ? checkMediaBudget(path, buf.length, 'image', state, convKey, limits) : PASS
    let reason = `${path} is a ${found.mime} picture that is ${found.reason === 'truncated' ? 'cut short (truncated)' : 'damaged'}. The model service rejects it, and in this conversation it would fail every later request, so it was not opened. The file is kept unchanged. Tell the user the picture is incomplete and go on without it.`
    if (found.scan && typeof state === 'string' && state) {
      try {
        const copy = join(state, `${createHash('sha256').update(buf).digest('hex').slice(0, 32)}.partial.jpg`)
        const want = buf.length + 2
        if (!hasCopy(copy, want)) {
          try {
            mkdirSync(state, { recursive: true, mode: 0o700 })
            const tmp = `${copy}.${process.pid}.${randomBytes(4).toString('hex')}.tmp`
            try {
              writeFileSync(tmp, Buffer.concat([buf, Buffer.from([255, 217])]), { mode: 0o600 })
              renameSync(tmp, copy)
            } finally {
              rmSync(tmp, { force: true })
            }
          } catch {}
        }
        if (hasCopy(copy, want)) reason += ` The part that arrived is readable as a separate copy: ${copy}`
      } catch {}
    }
    return { decision: 'deny', reason }
  } catch {
    return PASS
  }
}

function installMediaGuard({ agyDir, script, node = process.execPath, platform = process.platform, log = () => {} }) {
  try {
    node = stableNodePath(node)
    const dir = join(dirname(agyDir), 'config', 'plugins', GUARD_PLUGIN)
    const state = join(agyDir, GUARD_PLUGIN)
    const installed = join(dir, 'media-guard.mjs')
    const dependency = join(dir, 'lib', 'media-guard.js')
    const q = (s) => `'${String(s).replace(/'/g, "'\\''")}'`
    const w = (s) => `"${s}"`
    const run = `if [ -r ${q(installed)} ] && [ -r ${q(dependency)} ] && [ -x ${q(node)} ]; then exec ${q(node)} ${q(installed)} --state ${q(state)}; else cat >/dev/null 2>&1; printf '%s\\n' '{"decision":"ask"}'; fi`
    const ask = 'echo {"decision":"ask"}'
    const command = platform === 'win32'
      ? `if exist ${w(node)} (if exist ${w(installed)} (if exist ${w(dependency)} (${w(node)} ${w(installed)} --state ${w(state)}) else (${ask})) else (${ask})) else (${ask})`
      : `/bin/sh -c ${q(run)}`
    const hooks = { PreToolUse: [{ matcher: 'read_file|view_file', hooks: [{ type: 'command', command, timeout: 10 }] }] }
    mkdirSync(dir, { recursive: true, mode: 0o700 })
    mkdirSync(join(dir, 'lib'), { recursive: true, mode: 0o700 })
    const atomic = (file, data) => {
      const tmp = `${file}.${process.pid}.tmp`
      try { writeFileSync(tmp, data, { mode: 0o600 }); renameSync(tmp, file) } finally { rmSync(tmp, { force: true }) }
    }
    const source = readFileSync(script)
    const library = readFileSync(join(dirname(script), 'lib', 'media-guard.js'))
    if (!existsSync(installed) || !readFileSync(installed).equals(source)) atomic(installed, source)
    if (!existsSync(dependency) || !readFileSync(dependency).equals(library)) atomic(dependency, library)
    for (const [name, value] of [['package.json', { type: 'module' }], ['plugin.json', { name: GUARD_PLUGIN }], ['hooks.json', { [GUARD_PLUGIN]: hooks }]]) {
      const file = join(dir, name)
      const text = JSON.stringify(value, null, 2) + '\n'
      if (!existsSync(file) || readFileSync(file, 'utf8') !== text) atomic(file, text)
    }
    return dir
  } catch (err) {
    log(`media guard: ${err.message}`)
    return ''
  }
}

export { clearMediaBudget, decide, GUARD_PLUGIN, inspectImage, installMediaGuard, MEDIA_BUDGET_DEFAULTS }
