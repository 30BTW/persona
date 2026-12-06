import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdtempSync, writeFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

// ST2 (#23568): the Antigravity proxy must go pure passthrough once the upstream `personad mcp` already advertises
// persona_tool_call (server-side folding), while keeping the legacy byte-budget + persona_call dispatch for an
// unfolder upstream (older manager / folding off).

const PROXY = fileURLToPath(new URL('../mcp-proxy.mjs', import.meta.url));
const FAKE = fileURLToPath(new URL('./fake-mcp-server.mjs', import.meta.url));

/** Spawn the proxy in front of the fake MCP server serving `tools`; returns a JSON-RPC call helper. */
function proxied(t, tools, { proxyArgs = [] } = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'persona-mcp-proxy-fold-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const toolsPath = join(dir, 'tools.json');
  writeFileSync(toolsPath, JSON.stringify(tools));
  const proc = spawn(process.execPath, [PROXY, ...proxyArgs, process.execPath, FAKE, toolsPath], {
    stdio: ['pipe', 'pipe', 'inherit'],
  });
  t.after(() => proc.kill());
  const waiting = new Map();
  createInterface({ input: proc.stdout }).on('line', (line) => {
    const msg = JSON.parse(line);
    const resolve = waiting.get(msg.id);
    waiting.delete(msg.id);
    resolve?.(msg);
  });
  let id = 0;
  const call = (method, params, requestID = ++id) =>
    new Promise((resolve) => {
      waiting.set(requestID, resolve);
      proc.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: requestID, method, params }) + '\n');
    });
  return { proc, call };
}

const bigTool = (name, extra = {}) => ({
  name,
  description: `A large tool definition. ${'description body. '.repeat(40)}`,
  inputSchema: {
    type: 'object',
    properties: {
      query: { type: 'string', description: 'A query parameter. '.repeat(10) },
      filter: { type: 'object', properties: { kind: { type: 'string' } } },
    },
  },
  ...extra,
});

describe('MCP proxy ST2 folded-upstream passthrough (#23568)', { timeout: 15_000 }, () => {
  it('passes the folded tool list through in order with only schema cleaning, no persona_call append or budget trim', async (t) => {
    const upstream = [
      bigTool('ask_user', { _meta: { 'anthropic/alwaysLoad': true } }),
      bigTool('kb_search'),
      {
        name: 'persona_tools_search',
        description: 'Find tools and get schemas.',
        inputSchema: { type: 'object', properties: { query: { type: 'string' }, names: { type: 'array', items: { type: 'string' } }, limit: { type: 'integer', minimum: 1, maximum: 10 } } },
      },
      {
        name: 'persona_tool_call',
        description: 'Call a folded tool by name.',
        inputSchema: { type: 'object', required: ['name'], properties: { name: { type: 'string' }, arguments: { type: 'object' } } },
      },
      // A schema the Agy cleaner must sanitize (empty-string enum entry).
      { name: 'enum_tool', description: 'Has a bad enum.', inputSchema: { type: 'object', properties: { e: { type: 'string', enum: ['', 'ok'] } } } },
      bigTool('mail_send'),
    ];
    const { call } = proxied(t, upstream);
    const res = await call('tools/list', {});
    assert.ok(res.result?.tools, `list failed: ${JSON.stringify(res.error)}`);
    const names = res.result.tools.map((x) => x.name);
    assert.deepEqual(names, upstream.map((x) => x.name), 'folded list must be forwarded verbatim in upstream order');
    assert.ok(!names.includes('persona_call'), 'the legacy dispatcher must not be appended in folded mode');
    assert.ok(names.includes('persona_tool_call') && names.includes('persona_tools_search'));
    const enumTool = res.result.tools.find((x) => x.name === 'enum_tool');
    // The proxy's agyInputSchema drops an enum that contains an empty-string entry wholesale (Gemini 400 guard).
    assert.equal(enumTool.inputSchema.properties.e.enum, undefined);
    assert.equal(enumTool.inputSchema.properties.e.type, 'string');
    // The large tools survive the byte budget untouched.
    assert.ok(names.includes('mail_send') && names.includes('kb_search'));
  });

  it('forwards persona_tool_call and direct calls unchanged so the server performs the unpacking', async (t) => {
    const upstream = [
      bigTool('kb_search'),
      { name: 'persona_tools_search', description: 'search', inputSchema: { type: 'object', properties: {} } },
      { name: 'persona_tool_call', description: 'call', inputSchema: { type: 'object', properties: { name: { type: 'string' }, arguments: { type: 'object' } } } },
    ];
    const { call } = proxied(t, upstream);
    await call('tools/list', {});

    const folded = await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: 'todo_create', arguments: { title: 'from-agy' } },
    });
    assert.ok(folded.result, `folded call failed: ${JSON.stringify(folded.error)}`);
    // The fake upstream echoes the call name/args it actually received: the proxy must NOT rewrite persona_tool_call.
    const echoed = JSON.parse(folded.result.content[0].text);
    assert.equal(echoed.name, 'persona_tool_call', 'proxy must pass the meta call through to the folded server');
    assert.equal(echoed.args.name, 'todo_create');
    assert.deepEqual(echoed.args.arguments, { title: 'from-agy' });

    const direct = await call('tools/call', { name: 'kb_search', arguments: { query: 'x' } });
    const directEcho = JSON.parse(direct.result.content[0].text);
    assert.equal(directEcho.name, 'kb_search', 'ordinary direct calls remain untouched');
  });

  it('does not enter folded mode when only persona_tools_search is present (detection keys on persona_tool_call)', async (t) => {
    const upstream = [
      bigTool('kb_search'),
      { name: 'persona_tools_search', description: 'search only', inputSchema: { type: 'object', properties: {} } },
    ];
    const { call } = proxied(t, upstream);
    const res = await call('tools/list', {});
    const names = res.result.tools.map((x) => x.name);
    // Legacy path appends its own persona_call dispatcher and applies the budget.
    assert.ok(names.includes('persona_call'), `legacy fallback expected persona_call, got ${names}`);
    assert.ok(!names.includes('persona_tool_call'));
  });

  it('keeps the legacy budget trimming and persona_call rewrite for an unfolder upstream', async (t) => {
    const upstream = [
      bigTool('kb_search'),
      { name: 'agents_list', description: 'List agents', inputSchema: { type: 'object', properties: {} } },
    ];
    const { call } = proxied(t, upstream);
    const list = await call('tools/list', {});
    const names = list.result.tools.map((x) => x.name);
    assert.ok(names.includes('kb_search'), 'the large always-useful tool stays advertised');
    assert.ok(names.includes('persona_call'), 'legacy dispatcher is appended when upstream is not folded');
    assert.ok(!names.includes('persona_tool_call'));

    // The legacy dispatcher rewrites persona_call into the named original tool before it reaches the fake server.
    const viaDispatch = await call('tools/call', { name: 'persona_call', arguments: { name: 'kb_search', arguments: { query: 'legacy' } } });
    assert.ok(viaDispatch.result, `legacy dispatch failed: ${JSON.stringify(viaDispatch.error)}`);
    const echoed = JSON.parse(viaDispatch.result.content[0].text);
    assert.equal(echoed.name, 'kb_search', 'legacy persona_call must be rewritten to the original tool name');
    assert.deepEqual(echoed.args, { query: 'legacy' });
  });

  it('works in --agent mode with a folded upstream (passthrough wins over agent budgeting)', async (t) => {
    const upstream = [
      { name: 'report_to_supervisor', description: 'report', inputSchema: { type: 'object', properties: {} } },
      { name: 'task_plan', description: 'plan', inputSchema: { type: 'object', properties: {} } },
      { name: 'persona_tools_search', description: 'search', inputSchema: { type: 'object', properties: {} } },
      { name: 'persona_tool_call', description: 'call', inputSchema: { type: 'object', properties: {} } },
      bigTool('mail_send'),
    ];
    const { call } = proxied(t, upstream, { proxyArgs: ['--agent'] });
    const res = await call('tools/list', {});
    assert.deepEqual(
      res.result.tools.map((x) => x.name),
      upstream.map((x) => x.name),
      'folded --agent list must also pass through without the agent budget trim',
    );
  });
});
