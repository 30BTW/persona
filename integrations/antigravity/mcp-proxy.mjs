#!/usr/bin/env node
// Persona MCP proxy for Antigravity (Agy). It sits between the Agy runtime and `personad mcp`.
//
// Two modes:
//  - Folded upstream (ST2, #23568): the Persona server already advertises the fixed core plus
//    persona_tools_search / persona_tool_call. Small lists pass through with only agyInputSchema cleaning; when the
//    advertised core exceeds Agy's safe declaration budget, the proxy withholds overflow/small core tools to protect
//    both meta-tools (#10756), merges withheld tools into persona_tools_search results, and rewrites persona_tool_call
//    (or persona_call) for withheld tools into direct upstream tools/call (#25770).
//  - Legacy upstream (older manager, tool folding off): the original byte-budget trimming keeps the largest useful
//    tools advertised and routes every other tool through the local `persona_call` dispatcher, which rewrites the
//    call to the original tool name.
//
// Keep this entry self-contained: the shipped runtime may move and its generation be pruned before a later relative
// import loads. Only Node built-ins are imported.
import { spawn } from "node:child_process";
import { createInterface } from "node:readline";

// --- Schema cleaning for the Gemini/Agy function-declaration validator (mirrors toolschema.Portable). ---
const SCHEMA_MAPS = ["properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies"];
const SINGLE_SCHEMAS = ["additionalProperties", "additionalItems", "contains", "propertyNames", "not", "if", "then", "else", "unevaluatedProperties", "unevaluatedItems", "contentSchema"];
const SCHEMA_ARRAYS = ["allOf", "anyOf", "oneOf", "prefixItems", "items"];
const isObject = (v) => v !== null && typeof v === "object" && !Array.isArray(v);

function agyInputSchema(s) {
  if (!isObject(s)) return s;
  const p = { ...s };
  // An enum survives only when it is a non-empty array of non-empty strings (Gemini 400s otherwise).
  if (Object.hasOwn(s, "enum") && !(Array.isArray(s.enum) && s.enum.length > 0 && s.enum.every((v) => typeof v === "string" && v.length > 0))) {
    delete p.enum;
  }
  for (const k of SCHEMA_MAPS) {
    if (isObject(s[k])) p[k] = Object.fromEntries(Object.entries(s[k]).map(([n, c]) => [n, agyInputSchema(c)]));
  }
  for (const k of SINGLE_SCHEMAS) {
    if (Object.hasOwn(s, k)) p[k] = agyInputSchema(s[k]);
  }
  for (const k of SCHEMA_ARRAYS) {
    if (Object.hasOwn(s, k)) p[k] = Array.isArray(s[k]) ? s[k].map(agyInputSchema) : agyInputSchema(s[k]);
  }
  return p;
}

// --- Legacy budget and dispatch. ---
const DISPATCH = "persona_call";
const FOLD_CALL = "persona_tool_call";
const FOLD_SEARCH = "persona_tools_search";
const WORK_SEARCH = "work_tools_search";
const SEARCH_MAX_BYTES = 24 * 1024;
const COMPACT_SEARCH_MAX_BYTES = 8 * 1024;
const INDEX_MAX_BYTES = 6 * 1024;
const COMPACT_DESC_MAX = 160;
const COMPACT_PROP_DESC_MAX = 80;
const DEFAULT_TOOL_RESULT_MAX_BYTES = 9600;
const RESULT_GUARD_SKIP = new Set([FOLD_SEARCH, WORK_SEARCH]);

function configuredResultMaxBytes() {
  const raw = Number.parseInt(process.env.PERSONA_MCP_RESULT_MAX_BYTES || "", 10);
  if (Number.isFinite(raw) && raw >= 512) return Math.min(raw, 256 * 1024);
  return DEFAULT_TOOL_RESULT_MAX_BYTES;
}

function countTextLines(text) {
  if (!text) return 0;
  let n = 1;
  for (let i = 0; i < text.length; i++) if (text.charCodeAt(i) === 10) n++;
  if (text.endsWith("\n")) n--;
  return Math.max(n, 1);
}

function sliceHeadBytes(text, maxBytes) {
  if (maxBytes <= 0 || !text) return "";
  if (Buffer.byteLength(text) <= maxBytes) return text;
  let lo = 0;
  let hi = text.length;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (Buffer.byteLength(text.slice(0, mid)) <= maxBytes) lo = mid;
    else hi = mid - 1;
  }
  let end = lo;
  // Never split a UTF-16 surrogate pair.
  if (end > 0 && end < text.length) {
    const code = text.charCodeAt(end - 1);
    if (code >= 0xd800 && code <= 0xdbff) end--;
  }
  const head = text.slice(0, end);
  const nl = head.lastIndexOf("\n");
  if (nl >= 0 && Buffer.byteLength(head.slice(nl + 1)) <= Math.min(Math.floor(maxBytes / 3), 512)) {
    return head.slice(0, nl + 1);
  }
  return head;
}

function sliceTailBytes(text, maxBytes) {
  if (maxBytes <= 0 || !text) return "";
  if (Buffer.byteLength(text) <= maxBytes) return text;
  let lo = 0;
  let hi = text.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (Buffer.byteLength(text.slice(mid)) <= maxBytes) hi = mid;
    else lo = mid + 1;
  }
  let start = lo;
  // Never split a UTF-16 surrogate pair.
  if (start > 0 && start < text.length) {
    const code = text.charCodeAt(start);
    if (code >= 0xdc00 && code <= 0xdfff) start++;
  }
  const tail = text.slice(start);
  const nl = tail.indexOf("\n");
  if (nl >= 0 && Buffer.byteLength(tail.slice(0, nl)) <= Math.min(Math.floor(maxBytes / 3), 512)) {
    return tail.slice(nl + 1);
  }
  return tail;
}

const ERROR_LINE_RE = /(?:✗|\berror:|\berror\s|\bfatal:|\bpanic:|\bexception:|\btraceback\b|\bexit\s+(?:code|status)\b|\bexited\s+with\b|\bfailed:|^---\s*fail:|permission\s+denied|\brefused\b|\btimed\s+out\b|\btimeout\b)/i;

function extractMiddleErrors(middle, budget) {
  if (budget < 64 || !middle) return "";
  const header = "[omitted middle errors/exits]\n";
  const seen = new Set();
  const lines = [];
  let used = Buffer.byteLength(header);
  for (const raw of middle.split("\n")) {
    const clean = raw.trim().replace(/\s+/g, " ");
    if (!clean || !ERROR_LINE_RE.test(clean)) continue;
    const clipped = trimSummary(clean, 180);
    if (seen.has(clipped)) continue;
    seen.add(clipped);
    const entry = `  ${clipped}\n`;
    const w = Buffer.byteLength(entry);
    if (used + w > budget) break;
    lines.push(entry);
    used += w;
    if (lines.length >= 6) break;
  }
  return lines.length ? header + lines.join("") : "";
}

function shapeOversizedToolResult(text, maxBytes, toolName) {
  const totalBytes = Buffer.byteLength(text);
  if (maxBytes <= 0 || totalBytes <= maxBytes) return text;
  const totalLines = countTextLines(text);
  const label = toolName || "tool";
  const probeMarker = `\n… [${label} truncated by persona mcp-proxy: kept head+tail of ${totalBytes} bytes (${totalLines} lines); omitted ${totalBytes} bytes (${totalLines} lines)] …\n`;
  const probeBytes = Buffer.byteLength(probeMarker);
  if (maxBytes <= probeBytes + 32) return sliceHeadBytes(text, maxBytes);

  const avail = maxBytes - probeBytes;
  let headBudget = Math.floor((avail * 45) / 100);
  const errBudget = Math.min(Math.floor((avail * 15) / 100), 1024);
  let tailBudget = avail - headBudget - errBudget;
  if (tailBudget < Math.floor((avail * 35) / 100)) {
    tailBudget = Math.floor((avail * 35) / 100);
    headBudget = avail - tailBudget - errBudget;
  }

  let head = sliceHeadBytes(text, headBudget);
  let tail = sliceTailBytes(text, tailBudget);
  if (head.length + tail.length >= text.length) return text;

  let middle = text.slice(head.length, text.length - tail.length);
  const errBlock = extractMiddleErrors(middle, errBudget);
  if (!errBlock) {
    const extraTail = Math.floor((errBudget * 60) / 100);
    const extraHead = errBudget - extraTail;
    head = sliceHeadBytes(text, headBudget + extraHead);
    tail = sliceTailBytes(text, tailBudget + extraTail);
    if (head.length + tail.length >= text.length) return text;
    middle = text.slice(head.length, text.length - tail.length);
  }

  const omittedBytes = Buffer.byteLength(middle);
  const omittedLines = countTextLines(middle);
  let marker = `… [${label} truncated by persona mcp-proxy: kept head+tail of ${totalBytes} bytes (${totalLines} lines); omitted ${omittedBytes} bytes (${omittedLines} lines)] …\n`;
  if (head && !head.endsWith("\n")) marker = "\n" + marker;

  let out = head + marker + errBlock + tail;
  if (Buffer.byteLength(out) <= maxBytes) return out;
  const prefixBytes = Buffer.byteLength(head + marker + errBlock);
  const remain = maxBytes - prefixBytes;
  if (remain > 0) {
    out = head + marker + errBlock + sliceTailBytes(tail, remain);
  }
  return Buffer.byteLength(out) <= maxBytes ? out : sliceHeadBytes(out, maxBytes);
}
const DISPATCH_TOOL = {
  name: DISPATCH,
  description: "Call a Persona tool by name. Omit name to list tools or use query to look up a deferred tool and its arguments.",
  inputSchema: {
    type: "object",
    properties: {
      name: { type: "string", description: "e.g. todo_create" },
      arguments: { type: "object", description: "That tool's own arguments", additionalProperties: true },
      query: { type: "string" },
    },
  },
};
const size = (tool) => Buffer.byteLength(JSON.stringify({ name: tool.name, description: tool.description, inputSchema: tool.inputSchema }));
const DISPATCH_SIZE = size(DISPATCH_TOOL);
const AGENT_CORE = /^(?:task_|report_to_supervisor$|todo_|dispatch_|resource_|file_transfer$|a2a_)/;
const AGENT_BUDGET = 26e3;
const ASST_GATE = /_api$/;
const ASST_CORE = /^(?:ask_user|notify_user|agents_list)$/;
const ASST_HOT = /^(?:agent_read|todo_list|todo_get|kb_search|kb_get|conversations_list|conversation_read|interaction_answer)$/;
const ASST_BUDGET = 16e3;
const LEADER_MARKER = /^(?:task_plan|task_review|leader_progress)$/;
const LEADER_PRIORITY = [
  "supervision_finish", "agent_read", "todo_create", "agent_send",
  "task_plan", "task_review", "leader_progress", "todo_update",
];

const AGENT_MODE = process.argv[2] === "--agent";
const [command, ...args] = process.argv.slice(AGENT_MODE ? 3 : 2);
const child = spawn(command, args, { stdio: ["pipe", "pipe", "inherit"], windowsHide: true });

let closing = false;
let exitCode = 0;
let killTimer;
function shutdown(signal = "SIGTERM", code = 0) {
  if (closing) return;
  closing = true;
  exitCode = code;
  process.stdin.pause();
  child.stdin.end();
  child.kill(signal);
  killTimer = setTimeout(() => child.kill("SIGKILL"), 3e3);
  killTimer.unref();
}
child.on("error", (err) => {
  process.stderr.write(`persona mcp proxy: ${err.message}\n`);
  if (!child.pid) process.exit(1);
  shutdown("SIGTERM", 1);
});
child.on("exit", (code, signal) => {
  clearTimeout(killTimer);
  process.exit(closing ? exitCode : (code ?? (signal ? 1 : 0)));
});
for (const signal of ["SIGTERM", "SIGINT"]) process.on(signal, () => shutdown(signal));
for (const e of ["end", "close"]) process.stdin.on(e, () => shutdown());
for (const s of [process.stdin, child.stdin, process.stdout]) s.on("error", () => shutdown("SIGTERM", 1));

const send = (msg) => process.stdout.write(JSON.stringify(msg) + "\n");

const CATALOG_MAX_BYTES = 8000;
let names = null;
let hidden = new Map();
// Set once an upstream tools/list proves the server already folds (ST2).
let upstreamFolded = false;
const pendingLists = new Set();
const pendingDispatch = new Map();
const pendingSearch = new Map();
const pendingCallNames = new Map();

function parameterHint(schema) {
  const required = Array.isArray(schema?.required) ? schema.required.filter((name) => typeof name === "string") : [];
  const requiredNames = new Set(required);
  const optional = Object.keys(schema?.properties ?? {}).sort().filter((name) => !requiredNames.has(name));
  const params = [...Array.from(requiredNames, (name) => name + "*"), ...optional];
  if (!params.length) return "";
  let hint = "params: ";
  for (const [i, param] of params.entries()) {
    const next = (i ? ", " : "") + param;
    if (Buffer.byteLength(hint + next) > 240) return hint + (i ? ", ..." : "...");
    hint += next;
  }
  return hint;
}

function dispatchCatalog(query) {
  const filter = typeof query === "string" ? query.trim().toLowerCase() : "";
  const exact = hidden.get(filter);
  const matches = exact ? [exact] : [...hidden.values()].filter((tool) =>
    tool.name.toLowerCase().includes(filter) || (tool.description || "").toLowerCase().includes(filter));
  if (filter && !matches.length) return "No deferred tools match that query.";
  const intro = filter ? "Matching deferred Persona tools:" : `The Persona tools: ${(names || []).join(", ")}.`;
  const details = matches.map((t) => `- ${t.name}: ${t.description || ""} Arguments: ${JSON.stringify(t.inputSchema ?? {})}`);
  const full = details.length ? `${intro}\n\nNot in your tool list (call them through ${DISPATCH}):\n${details.join("\n")}` : intro;
  if (Buffer.byteLength(JSON.stringify(full)) <= CATALOG_MAX_BYTES) return full;

  let text = 'Deferred Persona tools. Use query with a tool name or keyword to narrow the list and see arguments. * marks required parameters.';
  const groups = Map.groupBy(matches, (tool) => tool.name.split("_", 1)[0]);
  const more = "\nMore tools match. Narrow the query to see them.";
  for (const [group, tools] of groups) {
    let separator = `\n${group}: `;
    for (const tool of tools) {
      const name = tool.name + (exact ? ` (${parameterHint(tool.inputSchema) || "no named parameters"})` : "");
      if (Buffer.byteLength(JSON.stringify(text + separator + name + more)) > CATALOG_MAX_BYTES) return text + more;
      text += separator + name;
      separator = ", ";
    }
  }
  return text;
}

const FOLD_GROUPS = [
  [/^task_/, "tasks"],
  [/^(?:todo_|personal_todo_)/, "todo"],
  [/^agent/, "agents"],
  [/^kb_/, "knowledge"],
  [/^conversation/, "conversations"],
  [/^(?:schedule_|list_followups$|cancel_followup$)|_followup$/, "schedule"],
  [/^space_/, "spaces"],
  [/^a2a_/, "a2a"],
  [/^resource_/, "resources"],
  [/^dispatch_/, "dispatch"],
  [/^file_transfer$/, "files"],
  [/^(?:report_to_supervisor|supervision_finish|interaction_answer|ask_user|ask_user_withdraw|notify_user|ask_escalate)$/, "assistant"],
];
const foldGroup = (name) => FOLD_GROUPS.find(([re]) => re.test(name))?.[1] ?? "other";

function pickIndices(all, minSize, eligible, cap, budget, kept, agentBackfill, leaderPriority = false) {
  let order;
  if (AGENT_MODE) {
    const core = [];
    const overflow = [];
    all.forEach((t, i) => {
      if (!kept.has(i) && size(t) > minSize && eligible(t)) (AGENT_CORE.test(t.name) ? core : overflow).push(i);
    });
    order = agentBackfill ? [...core, ...overflow] : (core.length ? core : overflow);
  } else {
    const gate = [];
    const leader = [];
    const core = [];
    const hot = [];
    const rest = [];
    all.forEach((t, i) => {
      if (!kept.has(i) && size(t) > minSize && eligible(t)) {
        if (ASST_GATE.test(t.name)) gate.push(i);
        else if (leaderPriority && LEADER_PRIORITY.includes(t.name)) leader.push(i);
        else if (ASST_CORE.test(t.name)) core.push(i);
        else if (ASST_HOT.test(t.name)) hot.push(i);
        else rest.push(i);
      }
    });
    leader.sort((x, y) => LEADER_PRIORITY.indexOf(all[x].name) - LEADER_PRIORITY.indexOf(all[y].name));
    hot.sort((x, y) => size(all[x]) - size(all[y]));
    order = [...gate, ...leader, ...core, ...hot, ...rest];
  }
  for (const i of order) {
    const w = size(all[i]) + 256;
    if (budget + w <= cap) {
      kept.add(i);
      budget += w;
    }
  }
}

function rankQuery(tool, q, words) {
  const name = tool.name.toLowerCase();
  if (name === q) return 0;
  if (name.startsWith(q)) return 1;
  if (words.length && words.every((w) => name.includes(w))) return 2;
  const desc = (tool.description || "").toLowerCase();
  if (words.some((w) => desc.includes(w))) return 3;
  return -1;
}

function trimSummary(s, max) {
  const clean = String(s || "").trim().replace(/\s+/g, " ");
  if (Buffer.byteLength(clean) <= max) return clean;
  const head = clean.slice(0, max);
  const dot = head.indexOf(". ");
  if (dot >= 40 && Buffer.byteLength(head.slice(0, dot + 1)) <= max) return head.slice(0, dot + 1);
  let cut = clean.slice(0, Math.max(1, max - 3));
  while (cut.length > 1 && Buffer.byteLength(cut) > max - 3) cut = cut.slice(0, -1);
  const sp = cut.lastIndexOf(" ");
  if (sp >= cut.length / 2) cut = cut.slice(0, sp);
  return cut.replace(/[ ,;:]+$/, "") + "...";
}

function compactSchema(s) {
  if (!isObject(s)) return s ?? {};
  const out = {};
  if (typeof s.type === "string" && s.type) out.type = s.type;
  const req = Array.isArray(s.required) ? s.required.filter((x) => typeof x === "string" && x) : [];
  if (req.length) out.required = req;
  if (s.additionalProperties === false) out.additionalProperties = false;
  if (isObject(s.properties)) {
    const props = {};
    for (const [k, v] of Object.entries(s.properties)) {
      if (!isObject(v)) {
        props[k] = {};
        continue;
      }
      const p = {};
      if (typeof v.type === "string" && v.type) p.type = v.type;
      if (Array.isArray(v.enum) && v.enum.length && v.enum.length <= 8 &&
          v.enum.every((x) => typeof x === "string" && x) && Buffer.byteLength(JSON.stringify(v.enum)) <= 120) {
        p.enum = v.enum;
      }
      const nreq = Array.isArray(v.required) ? v.required.filter((x) => typeof x === "string" && x) : [];
      if (nreq.length) p.required = nreq;
      if (isObject(v.items)) {
        const ci = {};
        if (typeof v.items.type === "string" && v.items.type) ci.type = v.items.type;
        const ireq = Array.isArray(v.items.required) ? v.items.required.filter((x) => typeof x === "string" && x) : [];
        if (ireq.length) ci.required = ireq;
        if (Object.keys(ci).length) p.items = ci;
      }
      if (typeof v.description === "string" && v.description.trim()) p.description = trimSummary(v.description, COMPACT_PROP_DESC_MAX);
      props[k] = p;
    }
    if (Object.keys(props).length) out.properties = props;
  }
  return Buffer.byteLength(JSON.stringify(out)) < Buffer.byteLength(JSON.stringify(s)) ? out : s;
}

const searchEntry = (t) => ({ name: t.name, description: t.description || "", inputSchema: t.inputSchema ?? {} });
const compactSearchEntry = (t) => ({ name: t.name, description: trimSummary(t.description, COMPACT_DESC_MAX), inputSchema: compactSchema(t.inputSchema) });
const unexpectedEnvelopeKeys = (raw, allowQuery) =>
  Object.keys(raw).filter((k) => k !== "name" && k !== "arguments" && !(allowQuery && k === "query")).sort();

function mergeFoldSearch(text, req) {
  const parsed = parse(text);
  if (!isObject(parsed)) return null;
  const reqNames = Array.isArray(req.names) ? req.names.filter((n) => typeof n === "string") : [];
  const q = typeof req.query === "string" ? req.query.trim().toLowerCase() : "";
  const lim = Number.isInteger(req.limit) && req.limit > 0 ? Math.min(req.limit, 10) : 5;
  const compact = Boolean(req.compact);
  const maxBytes = compact ? COMPACT_SEARCH_MAX_BYTES : SEARCH_MAX_BYTES;
  const toEntry = (t) => (compact ? compactSearchEntry(t) : searchEntry(t));
  const encodeReply = (tools, more) => JSON.stringify(compact ? { tools, more, compact: true } : { tools, more });
  if (!reqNames.length && !q) {
    if (!Object.values(parsed).every((v) => Array.isArray(v) && v.every((x) => typeof x === "string"))) return null;
    const groups = new Map(Object.entries(parsed).map(([g, list]) => [g, new Set(list)]));
    const hiddenGroups = new Set();
    for (const t of hidden.values()) {
      const g = foldGroup(t.name);
      hiddenGroups.add(g);
      if (!groups.has(g)) groups.set(g, new Set());
      groups.get(g).add(t.name);
    }
    const keys = [...groups.keys()].sort();
    const out = {};
    for (const g of keys) out[g] = [...groups.get(g)].sort();
    let raw = JSON.stringify(out);
    while (Buffer.byteLength(raw) > INDEX_MAX_BYTES && keys.length) {
      const drop = keys.findLastIndex((g) => !hiddenGroups.has(g));
      delete out[keys.splice(drop >= 0 ? drop : keys.length - 1, 1)[0]];
      raw = JSON.stringify(out);
    }
    return raw;
  }
  if (!Array.isArray(parsed.tools)) return null;
  const upTools = parsed.tools.filter((t) => isObject(t) && typeof t.name === "string");
  if (reqNames.length) {
    const upByName = new Map(upTools.map((t) => [t.name, compact ? compactSearchEntry(t) : t]));
    const seen = new Set();
    const tools = [];
    for (const name of reqNames) {
      if (tools.length >= lim || seen.has(name)) continue;
      const h = hidden.get(name);
      const item = h ? toEntry(h) : upByName.get(name);
      if (item) {
        seen.add(name);
        tools.push(item);
      }
    }
    const more = Number.isInteger(parsed.more) ? parsed.more : 0;
    let dropped = 0;
    let raw = encodeReply(tools, more);
    while (tools.length > 0 && Buffer.byteLength(raw) > maxBytes) {
      tools.pop();
      dropped++;
      raw = encodeReply(tools, more + dropped);
    }
    return raw;
  }
  const words = q.split(/\s+/).filter(Boolean);
  const upNames = new Set(upTools.map((t) => t.name));
  const hits = [];
  for (const t of hidden.values()) {
    if (upNames.has(t.name)) continue;
    const r = rankQuery(t, q, words);
    if (r >= 0) hits.push({ r, tool: toEntry(t) });
  }
  if (!hits.length && (!compact || Buffer.byteLength(text) <= maxBytes)) return null;
  const total = upTools.length + (Number.isInteger(parsed.more) && parsed.more > 0 ? parsed.more : 0) + hits.length;
  for (const t of upTools) {
    const r = rankQuery(t, q, words);
    hits.push({ r: r >= 0 ? r : 4, tool: compact ? compactSearchEntry(t) : t });
  }
  hits.sort((a, b) => a.r - b.r || (a.tool.name < b.tool.name ? -1 : a.tool.name > b.tool.name ? 1 : 0));
  const tools = hits.slice(0, lim).map((x) => x.tool);
  let raw = encodeReply(tools, Math.max(0, total - tools.length));
  while (tools.length > 0 && Buffer.byteLength(raw) > maxBytes) {
    tools.pop();
    raw = encodeReply(tools, Math.max(0, total - tools.length));
  }
  return raw;
}

function parse(line) {
  try {
    return JSON.parse(line);
  } catch {
    return null;
  }
}

// Client -> upstream.
createInterface({ input: process.stdin, crlfDelay: 1 / 0 }).on("line", (line) => {
  if (closing) return;
  const msg = parse(line);
  if (msg?.method && Object.hasOwn(msg, "id")) {
    if (msg.method === "tools/list") pendingLists.add(msg.id);
    else pendingLists.delete(msg.id);
    pendingDispatch.delete(msg.id);
    pendingSearch.delete(msg.id);
    pendingCallNames.delete(msg.id);
  }
  if (msg?.method === "tools/call") {
    const callName = msg.params?.name;
    if (Object.hasOwn(msg, "id") && typeof callName === "string") {
      let effectiveName = callName;
      if ((callName === FOLD_CALL || callName === DISPATCH) && typeof msg.params?.arguments?.name === "string" && msg.params.arguments.name.trim()) {
        effectiveName = msg.params.arguments.name.trim();
      }
      pendingCallNames.set(msg.id, effectiveName);
    }
    if (!upstreamFolded && callName === DISPATCH) {
      const { name, arguments: input, query } = msg.params.arguments || {};
      if (!name) {
        const text = dispatchCatalog(query);
        send({ jsonrpc: "2.0", id: msg.id, result: { content: [{ type: "text", text }] } });
        return;
      }
      if (Object.hasOwn(msg, "id") && hidden.has(name)) {
        pendingDispatch.set(msg.id, hidden.get(name).inputSchema);
      }
      line = JSON.stringify({ ...msg, params: { ...msg.params, name, arguments: input ?? {} } });
    } else if (upstreamFolded) {
      if (callName === FOLD_CALL || callName === DISPATCH) {
        const raw = isObject(msg.params?.arguments) ? msg.params.arguments : null;
        const inner = typeof raw?.name === "string" ? raw.name.trim() : "";
        const extra = raw ? unexpectedEnvelopeKeys(raw, callName === DISPATCH) : [];
        if (inner && hidden.has(inner)) {
          if (extra.length) {
            if (Object.hasOwn(msg, "id")) {
              const shown = extra.length > 8 ? JSON.stringify(extra.slice(0, 8)).slice(0, -1) + ", ...]" : JSON.stringify(extra);
              const hint = parameterHint(hidden.get(inner).inputSchema);
              const message = `${callName}: unexpected top-level keys ${shown}; nest tool parameters inside "arguments", expected {"name": ${JSON.stringify(inner)}, "arguments": {...}}.` + (hint ? `\n${hint}` : "");
              send({ jsonrpc: "2.0", id: msg.id, error: { code: -32602, message } });
            }
            return;
          }
          if (Object.hasOwn(msg, "id")) pendingDispatch.set(msg.id, hidden.get(inner).inputSchema);
          line = JSON.stringify({ ...msg, params: { ...msg.params, name: inner, arguments: raw.arguments ?? {} } });
        } else if (callName === DISPATCH && !inner && !extra.length && hidden.size && Object.hasOwn(msg, "id")) {
          const query = typeof raw?.query === "string" ? raw.query : "";
          pendingSearch.set(msg.id, { query, names: null, limit: 0, compact: true });
        }
      } else if ((callName === FOLD_SEARCH || callName === WORK_SEARCH) && hidden.size && Object.hasOwn(msg, "id")) {
        const raw = isObject(msg.params?.arguments) ? msg.params.arguments : {};
        const hasNames = Array.isArray(raw.names) && raw.names.some((n) => typeof n === "string");
        const compact = typeof raw.full === "boolean" ? !raw.full : typeof raw.compact === "boolean" ? raw.compact : !hasNames;
        pendingSearch.set(msg.id, { query: raw.query, names: raw.names, limit: raw.limit, compact });
      }
    }
  }
  child.stdin.write(line + "\n");
});

// Upstream -> client.
createInterface({ input: child.stdout, crlfDelay: 1 / 0 }).on("line", (line) => {
  if (closing) return;
  const msg = parse(line);
  const response = msg && !Object.hasOwn(msg, "method") && Object.hasOwn(msg, "id") &&
    (Object.hasOwn(msg, "result") || Object.hasOwn(msg, "error"));
  if (response && pendingDispatch.has(msg.id)) {
    const schema = pendingDispatch.get(msg.id);
    pendingDispatch.delete(msg.id);
    // MCP tool results carry plain text for argument errors on older servers.
    if (msg.error?.code === -32602 || msg.result?.isError) {
      const hint = parameterHint(schema);
      if (hint && msg.error?.code === -32602) {
        msg.error.message += "\n" + hint;
        line = JSON.stringify(msg);
      } else if (hint && Array.isArray(msg.result?.content)) {
        const block = msg.result.content.findLast((item) => item?.type === "text" && typeof item.text === "string");
        if (block) {
          block.text += "\n" + hint;
          line = JSON.stringify(msg);
        }
      }
    }
  }
  if (response && pendingSearch.has(msg.id)) {
    const req = pendingSearch.get(msg.id);
    pendingSearch.delete(msg.id);
    if (!msg.error && !msg.result?.isError && hidden.size && Array.isArray(msg.result?.content)) {
      const block = msg.result.content.find((item) => item?.type === "text" && typeof item.text === "string");
      const merged = block && mergeFoldSearch(block.text, req);
      if (merged) {
        block.text = merged;
        line = JSON.stringify(msg);
      }
    }
  }
  if (response && pendingCallNames.has(msg.id)) {
    const toolName = pendingCallNames.get(msg.id);
    pendingCallNames.delete(msg.id);
    if (!msg.error && !RESULT_GUARD_SKIP.has(toolName) && Array.isArray(msg.result?.content)) {
      const maxBytes = configuredResultMaxBytes();
      let changed = false;
      for (const item of msg.result.content) {
        if (item?.type === "text" && typeof item.text === "string" && Buffer.byteLength(item.text) > maxBytes) {
          item.text = shapeOversizedToolResult(item.text, maxBytes, toolName);
          changed = true;
        }
      }
      if (changed) line = JSON.stringify(msg);
    }
  }
  if (response && pendingLists.delete(msg.id)) {
    const tools = msg.result?.tools;
    if (Array.isArray(tools)) {
      const all = tools.map((tool) => ({ ...tool, inputSchema: agyInputSchema(tool.inputSchema) }));
      if (tools.some((t) => t && t.name === FOLD_CALL)) {
        // ST2 folded server: pass compact lists through untouched; trim oversized cores to Agy's budget (#25770).
        upstreamFolded = true;
        const totalW = all.reduce((sum, t) => sum + size(t) + 256, 0);
        if (totalW <= AGENT_BUDGET) {
          hidden = new Map();
          line = JSON.stringify({ ...msg, result: { ...msg.result, tools: all } });
        } else {
          const kept = new Set();
          let budget = 0;
          let metaMax = 0;
          all.forEach((t, i) => {
            if (t.name === FOLD_CALL || t.name === FOLD_SEARCH) {
              kept.add(i);
              budget += size(t) + 256;
              metaMax = Math.max(metaMax, size(t));
            }
          });
          const leaderPriority = !AGENT_MODE && all.some((t) => LEADER_MARKER.test(t.name));
          pickIndices(all, metaMax, () => true, AGENT_BUDGET, budget, kept, true, leaderPriority);
          const advertised = [];
          hidden = new Map();
          all.forEach((t, i) => {
            if (kept.has(i)) advertised.push(t);
            else hidden.set(t.name, t);
          });
          line = JSON.stringify({ ...msg, result: { ...msg.result, tools: advertised } });
        }
      } else {
        // Legacy upstream: budget-trim the list and append the local persona_call dispatcher.
        upstreamFolded = false;
        names = tools.map((t) => t.name);
        const kept = new Set();
        const alwaysLoaded = (t) => t._meta?.["anthropic/alwaysLoad"] === true;
        const hasAlways = !AGENT_MODE && tools.some(alwaysLoaded);
        const cap = hasAlways && !tools.every(alwaysLoaded) ? ASST_BUDGET : AGENT_BUDGET;
        pickIndices(all, DISPATCH_SIZE, (t) => !hasAlways || alwaysLoaded(t), cap, DISPATCH_SIZE + 256, kept, false);
        const advertised = all.filter((_, i) => kept.has(i));
        hidden = new Map(tools.filter((_, i) => !kept.has(i)).map((tool) => [tool.name, tool]));
        line = JSON.stringify({ ...msg, result: { ...msg.result, tools: [...advertised, DISPATCH_TOOL] } });
      }
    }
  }
  process.stdout.write(line + "\n");
});
