#!/usr/bin/env node
// Persona MCP proxy for Antigravity (Agy). It sits between the Agy runtime and `personad mcp`.
//
// Two modes:
//  - Folded upstream (ST2, #23568): the Persona server already advertises the fixed core plus
//    persona_tools_search / persona_tool_call. The proxy passes the tool list and calls through untouched, keeping
//    only the agyInputSchema schema cleaning as defense in depth (Gemini rejects empty enums / broken unions).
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

// --- Legacy budget/dispatch constants (unchanged behavior). ---
const DISPATCH = "persona_call";
const FOLD_CALL = "persona_tool_call";
const DISPATCH_TOOL = {
  name: DISPATCH,
  description: "Call any Persona tool not in your list, by name; for a deferred one, read its schema file for the arguments. With no name it lists the tools, and the arguments of those that have no schema file.",
  inputSchema: {
    type: "object",
    properties: {
      name: { type: "string", description: "e.g. todo_create" },
      arguments: { type: "object", description: "That tool's own arguments", additionalProperties: true },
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

// State for the legacy no-name dispatch summary.
let names = null;
let hidden = [];
// Set once an upstream tools/list proves the server already folds (ST2). The proxy then goes pure passthrough.
let upstreamFolded = false;
const pendingLists = new Set();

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
  }
  // Legacy proxy-side dispatcher: rewrite persona_call into the named original tool. In folded mode the upstream
  // server implements persona_call (and persona_tool_call) itself, so the call passes through untouched.
  if (msg?.method === "tools/call" && msg.params?.name === DISPATCH && !upstreamFolded) {
    const { name, arguments: input } = msg.params.arguments || {};
    if (!name) {
      let text = `The Persona tools: ${(names || []).join(", ")}.`;
      if (hidden.length) {
        text += `\n\nNot in your tool list (call them through ${DISPATCH}):\n` + hidden.join("\n");
      }
      send({ jsonrpc: "2.0", id: msg.id, result: { content: [{ type: "text", text }] } });
      return;
    }
    line = JSON.stringify({ ...msg, params: { ...msg.params, name, arguments: input || {} } });
  }
  child.stdin.write(line + "\n");
});

// Upstream -> client.
createInterface({ input: child.stdout, crlfDelay: 1 / 0 }).on("line", (line) => {
  if (closing) return;
  const msg = parse(line);
  if (
    msg &&
    !Object.hasOwn(msg, "method") &&
    Object.hasOwn(msg, "id") &&
    (Object.hasOwn(msg, "result") || Object.hasOwn(msg, "error")) &&
    pendingLists.delete(msg.id)
  ) {
    const tools = msg.result?.tools;
    if (Array.isArray(tools)) {
      if (tools.some((t) => t && t.name === FOLD_CALL)) {
        // ST2 folded server: advertise exactly what the server sent (core + meta-tools), only cleaning schemas.
        upstreamFolded = true;
        line = JSON.stringify({
          ...msg,
          result: { ...msg.result, tools: tools.map((tool) => ({ ...tool, inputSchema: agyInputSchema(tool.inputSchema) })) },
        });
      } else {
        // Legacy upstream: budget-trim the list and append the local persona_call dispatcher.
        upstreamFolded = false;
        names = tools.map((t) => t.name);
        const all = tools.map((tool) => ({ ...tool, inputSchema: agyInputSchema(tool.inputSchema) }));
        const kept = new Set();
        const advertised = [];
        if (AGENT_MODE) {
          const core = [];
          const overflow = [];
          let budget = DISPATCH_SIZE + 256;
          all.forEach((t, i) => {
            if (size(t) > DISPATCH_SIZE) (AGENT_CORE.test(t.name) ? core : overflow).push(i);
          });
          for (const i of core.length ? core : overflow) {
            const w = size(all[i]) + 256;
            if (budget + w <= AGENT_BUDGET) {
              kept.add(i);
              budget += w;
              advertised.push(all[i]);
            }
          }
        } else {
          const alwaysLoaded = (t) => t._meta?.["anthropic/alwaysLoad"] === true;
          const hasAlways = tools.some(alwaysLoaded);
          const cap = hasAlways && !tools.every(alwaysLoaded) ? ASST_BUDGET : AGENT_BUDGET;
          const gate = [];
          const core = [];
          const hot = [];
          const rest = [];
          let budget = DISPATCH_SIZE + 256;
          all.forEach((t, i) => {
            if (size(t) > DISPATCH_SIZE && (!hasAlways || alwaysLoaded(t))) {
              (ASST_GATE.test(t.name) ? gate : ASST_CORE.test(t.name) ? core : ASST_HOT.test(t.name) ? hot : rest).push(i);
            }
          });
          hot.sort((x, y) => size(all[x]) - size(all[y]));
          for (const i of [...gate, ...core, ...hot, ...rest]) {
            const w = size(all[i]) + 256;
            if (budget + w <= cap) {
              kept.add(i);
              budget += w;
            }
          }
          all.forEach((t, i) => {
            if (kept.has(i)) advertised.push(t);
          });
        }
        hidden = tools
          .filter((_, i) => !kept.has(i))
          .map((t) => `- ${t.name}: ${t.description || ""} Arguments: ${JSON.stringify(t.inputSchema ?? {})}`);
        line = JSON.stringify({ ...msg, result: { ...msg.result, tools: [...advertised, DISPATCH_TOOL] } });
      }
    }
  }
  process.stdout.write(line + "\n");
});
