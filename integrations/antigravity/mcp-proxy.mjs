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
const INDEX_MAX_BYTES = 6 * 1024;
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

function pickIndices(all, minSize, eligible, cap, budget, kept, agentBackfill) {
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
    const core = [];
    const hot = [];
    const rest = [];
    all.forEach((t, i) => {
      if (!kept.has(i) && size(t) > minSize && eligible(t)) {
        (ASST_GATE.test(t.name) ? gate : ASST_CORE.test(t.name) ? core : ASST_HOT.test(t.name) ? hot : rest).push(i);
      }
    });
    hot.sort((x, y) => size(all[x]) - size(all[y]));
    order = [...gate, ...core, ...hot, ...rest];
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

const searchEntry = (t) => ({ name: t.name, description: t.description || "", inputSchema: t.inputSchema ?? {} });

function mergeFoldSearch(text, req) {
  const parsed = parse(text);
  if (!isObject(parsed)) return null;
  const reqNames = Array.isArray(req.names) ? req.names.filter((n) => typeof n === "string") : [];
  const q = typeof req.query === "string" ? req.query.trim().toLowerCase() : "";
  const lim = Number.isInteger(req.limit) && req.limit > 0 ? Math.min(req.limit, 10) : 5;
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
    const upByName = new Map(upTools.map((t) => [t.name, t]));
    const seen = new Set();
    const tools = [];
    for (const name of reqNames) {
      if (tools.length >= lim || seen.has(name)) continue;
      const h = hidden.get(name);
      const item = h ? searchEntry(h) : upByName.get(name);
      if (item) {
        seen.add(name);
        tools.push(item);
      }
    }
    const more = Number.isInteger(parsed.more) ? parsed.more : 0;
    let raw = JSON.stringify({ tools, more });
    while (tools.length > 0 && Buffer.byteLength(raw) > SEARCH_MAX_BYTES) {
      tools.pop();
      raw = JSON.stringify({ tools, more });
    }
    return raw;
  }
  const words = q.split(/\s+/).filter(Boolean);
  const upNames = new Set(upTools.map((t) => t.name));
  const hits = [];
  for (const t of hidden.values()) {
    if (upNames.has(t.name)) continue;
    const r = rankQuery(t, q, words);
    if (r >= 0) hits.push({ r, tool: searchEntry(t) });
  }
  if (!hits.length) return null;
  const total = upTools.length + (Number.isInteger(parsed.more) && parsed.more > 0 ? parsed.more : 0) + hits.length;
  for (const t of upTools) {
    const r = rankQuery(t, q, words);
    hits.push({ r: r >= 0 ? r : 4, tool: t });
  }
  hits.sort((a, b) => a.r - b.r || (a.tool.name < b.tool.name ? -1 : a.tool.name > b.tool.name ? 1 : 0));
  const tools = hits.slice(0, lim).map((x) => x.tool);
  let raw = JSON.stringify({ tools, more: Math.max(0, total - tools.length) });
  while (tools.length > 0 && Buffer.byteLength(raw) > SEARCH_MAX_BYTES) {
    tools.pop();
    raw = JSON.stringify({ tools, more: Math.max(0, total - tools.length) });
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
  }
  if (msg?.method === "tools/call") {
    const callName = msg.params?.name;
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
        if (inner && hidden.has(inner)) {
          if (Object.hasOwn(msg, "id")) pendingDispatch.set(msg.id, hidden.get(inner).inputSchema);
          line = JSON.stringify({ ...msg, params: { ...msg.params, name: inner, arguments: raw.arguments ?? {} } });
        } else if (callName === DISPATCH && !inner && hidden.size && Object.hasOwn(msg, "id")) {
          pendingSearch.set(msg.id, { query: "", names: null, limit: 0 });
        }
      } else if ((callName === FOLD_SEARCH || callName === WORK_SEARCH) && hidden.size && Object.hasOwn(msg, "id")) {
        const raw = isObject(msg.params?.arguments) ? msg.params.arguments : {};
        pendingSearch.set(msg.id, { query: raw.query, names: raw.names, limit: raw.limit });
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
          pickIndices(all, metaMax, () => true, AGENT_BUDGET, budget, kept, true);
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
