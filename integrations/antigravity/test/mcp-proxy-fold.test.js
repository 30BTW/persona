import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdtempSync, readFileSync, writeFileSync, rmSync } from 'node:fs';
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

describe('MCP proxy folded-upstream budget enforcement and proxy-hidden routing (#25770)', { timeout: 15_000 }, () => {
  const GOLDEN_DIR = fileURLToPath(new URL('../../../server/internal/hub/testdata/prompts/mcp_tools/assistant', import.meta.url));
  const LEADER_CORE = [
    'ask_user', 'notify_user', 'agents_list', 'agent_read', 'agent_send', 'agent_start',
    'todo_list', 'todo_get', 'todo_update', 'kb_search', 'kb_get', 'conversations_list',
    'conversation_read', 'interaction_answer', 'schedule_followup', 'list_followups', 'supervision_finish',
    'task_plan', 'task_review', 'leader_progress', 'todo_create',
  ].sort();
  const toolBytes = (tool) => Buffer.byteLength(JSON.stringify({ name: tool.name, description: tool.description, inputSchema: tool.inputSchema }));

  const META_SEARCH = {
    name: 'persona_tools_search',
    description: 'Search deferred Persona tools by keyword or exact names and return their input schemas. '.repeat(8).trim(),
    inputSchema: {
      type: 'object',
      properties: {
        query: { type: 'string', description: 'Keyword or tool name prefix to search across deferred Persona tools.' },
        names: { type: 'array', items: { type: 'string' }, description: 'Exact deferred tool names whose schemas you need.' },
        limit: { type: 'integer', minimum: 1, maximum: 10, description: 'Maximum tools to return (default 5, max 10).' },
      },
    },
    _meta: { 'anthropic/alwaysLoad': true },
  };
  const META_CALL = {
    name: 'persona_tool_call',
    description: 'Invoke a deferred Persona tool discovered through persona_tools_search by its exact name and JSON arguments. '.repeat(5).trim(),
    inputSchema: {
      type: 'object',
      required: ['name'],
      properties: {
        name: { type: 'string', description: 'Exact deferred Persona tool name.' },
        arguments: { type: 'object', description: 'Arguments object for the named tool.', additionalProperties: true },
      },
    },
    _meta: { 'anthropic/alwaysLoad': true },
  };

  function realLeaderCatalog() {
    const core = LEADER_CORE.map((name) => {
      const parsed = JSON.parse(readFileSync(join(GOLDEN_DIR, `${name}.golden`), 'utf8'));
      return {
        name: parsed.name,
        description: parsed.description,
        inputSchema: parsed.input_schema,
        _meta: { 'anthropic/alwaysLoad': true },
      };
    });
    return [...core, META_SEARCH, META_CALL];
  }

  /**
   * Spawn the proxy in front of a realistic folded upstream server that enforces fold.go's core-tool refusal
   * and answers persona_tools_search / work_tools_search / persona_call from a separate server-folded set.
   */
  function proxiedFoldedServer(t, lists, foldedTools, { proxyArgs = [] } = {}) {
    const dir = mkdtempSync(join(tmpdir(), 'persona-mcp-proxy-25770-'));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    const cfgPath = join(dir, 'cfg.json');
    const serverPath = join(dir, 'server.mjs');
    writeFileSync(cfgPath, JSON.stringify({ lists, foldedTools }));
    writeFileSync(serverPath, `
      import { readFileSync } from 'node:fs';
      import { createInterface } from 'node:readline';
      const { lists, foldedTools } = JSON.parse(readFileSync(process.argv[2], 'utf8'));
      let listIdx = 0;
      let coreNames = new Set();
      const send = (m) => process.stdout.write(JSON.stringify(m) + '\\n');
      const rank = (tool, q, words) => {
        const n = tool.name.toLowerCase();
        if (n === q) return 0;
        if (n.startsWith(q)) return 1;
        if (words.length && words.every((w) => n.includes(w))) return 2;
        if (words.some((w) => (tool.description || '').toLowerCase().includes(w))) return 3;
        return -1;
      };
      const searchReply = (args = {}) => {
        if (args.fail) return { result: { isError: true, content: [{ type: 'text', text: 'search failed upstream' }] } };
        const names = Array.isArray(args.names) ? args.names : [];
        const q = typeof args.query === 'string' ? args.query.trim().toLowerCase() : '';
        const lim = Number.isInteger(args.limit) && args.limit > 0 ? Math.min(args.limit, 10) : 5;
        if (!names.length && !q) {
          const idx = {};
          for (const ft of foldedTools) {
            const g = ft.group || 'other';
            (idx[g] ||= []).push(ft.name);
          }
          for (const g of Object.keys(idx)) idx[g].sort();
          return { result: { content: [{ type: 'text', text: JSON.stringify(idx) }] } };
        }
        if (names.length) {
          const byName = new Map(foldedTools.map((ft) => [ft.name, ft]));
          const tools = [];
          for (const n of names) {
            if (tools.length >= lim) break;
            const ft = byName.get(n);
            if (ft) tools.push({ name: ft.name, description: ft.description, inputSchema: ft.inputSchema });
          }
          return { result: { content: [{ type: 'text', text: JSON.stringify({ tools, more: 0 }) }] } };
        }
        const words = q.split(/\\s+/).filter(Boolean);
        const hits = foldedTools.map((ft) => ({ r: rank(ft, q, words), ft })).filter((x) => x.r >= 0)
          .sort((a, b) => a.r - b.r || (a.ft.name < b.ft.name ? -1 : 1));
        const tools = hits.slice(0, lim).map((x) => ({ name: x.ft.name, description: x.ft.description, inputSchema: x.ft.inputSchema }));
        return { result: { content: [{ type: 'text', text: JSON.stringify({ tools, more: Math.max(0, hits.length - tools.length) }) }] } };
      };
      createInterface({ input: process.stdin }).on('line', (line) => {
        const msg = JSON.parse(line);
        if (msg.method === 'tools/list') {
          const tools = lists[Math.min(listIdx++, lists.length - 1)];
          coreNames = new Set(tools.map((x) => x.name).filter((n) => n !== 'persona_tool_call' && n !== 'persona_tools_search'));
          send({ jsonrpc: '2.0', id: msg.id, result: { tools } });
        } else if (msg.method === 'tools/call') {
          const { name, arguments: args } = msg.params;
          if (name === 'persona_tools_search' || name === 'work_tools_search') {
            send({ jsonrpc: '2.0', id: msg.id, ...searchReply(args) });
          } else if (name === 'persona_tool_call' || name === 'persona_call') {
            const inner = typeof args?.name === 'string' ? args.name.trim() : '';
            if (!inner && name === 'persona_call') {
              send({ jsonrpc: '2.0', id: msg.id, ...searchReply({}) });
            } else if (coreNames.has(inner)) {
              send({ jsonrpc: '2.0', id: msg.id, result: { isError: true, content: [{ type: 'text', text: inner + ' is a core tool advertised directly in tools/list; call ' + inner + ' directly instead of through persona_tool_call.' }] } });
            } else {
              send({ jsonrpc: '2.0', id: msg.id, result: { content: [{ type: 'text', text: JSON.stringify({ via: name, inner, args: args?.arguments ?? {} }) }] } });
            }
          } else if (Array.isArray(args)) {
            send({ jsonrpc: '2.0', id: msg.id, error: { code: -32602, message: 'tools/call: arguments must be a JSON object' } });
          } else if (name === 'task_review' && !args?.todo_id) {
            send({ jsonrpc: '2.0', id: msg.id, result: { isError: true, content: [{ type: 'text', text: 'todo_id is required' }] } });
          } else {
            send({ jsonrpc: '2.0', id: msg.id, result: { content: [{ type: 'text', text: JSON.stringify({ direct: true, name, args }) }] } });
          }
        }
      });
    `);
    const proc = spawn(process.execPath, [PROXY, ...proxyArgs, process.execPath, serverPath, cfgPath], {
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
    const call = (method, params, requestID = ++id) => new Promise((resolve) => {
      waiting.set(requestID, resolve);
      proc.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: requestID, method, params }) + '\n');
    });
    return { proc, call };
  }

  const UPSTREAM_FOLDED = [
    { name: 'mail_search', group: 'mail', description: 'Search mailbox messages.', inputSchema: { type: 'object', properties: { query: { type: 'string' } } } },
    { name: 'task_retry', group: 'tasks', description: 'Retry a failed supervised task.', inputSchema: { type: 'object', properties: { todo_id: { type: 'string' } } } },
    { name: 'phone_call', group: 'phone', description: 'Check recent phone calls.', inputSchema: { type: 'object', properties: {} } },
  ];

  it('caps oversized SceneLeader (23 tools, >43 KB) to safe budget, protects meta-tools (#10756), and routes hidden core tools directly', async (t) => {
    const catalog = realLeaderCatalog();
    const rawTotal = catalog.reduce((s, x) => s + toolBytes(x), 0);
    assert.ok(rawTotal > 43_000, `fixture must reproduce >43 KB SceneLeader catalog (got ${rawTotal} B)`);
    assert.ok(toolBytes(catalog.find((x) => x.name === 'task_review')) > 7_000);

    const { call } = proxiedFoldedServer(t, [catalog], UPSTREAM_FOLDED);
    const listed = await call('tools/list', {});
    const declared = listed.result.tools;
    const names = declared.map((x) => x.name);

    const weighted = declared.reduce((s, x) => s + toolBytes(x) + 256, 0);
    assert.ok(weighted <= 26_000, `folded leader declarations (${weighted} B) must stay within 26 KB weighted budget`);
    assert.ok(names.includes('persona_tool_call') && names.includes('persona_tools_search'), 'both meta-tools stay declared');
    assert.ok(!names.includes('persona_call'), 'legacy persona_call must not be appended in folded mode');

    // #10756 invariant: every declared non-meta tool is strictly larger than both fold meta-tools.
    const metaMax = Math.max(
      toolBytes(declared.find((x) => x.name === 'persona_tool_call')),
      toolBytes(declared.find((x) => x.name === 'persona_tools_search')),
    );
    for (const tool of declared) {
      if (tool.name === 'persona_tool_call' || tool.name === 'persona_tools_search') continue;
      assert.ok(toolBytes(tool) > metaMax, `${tool.name} (${toolBytes(tool)} B) must exceed metaMax (${metaMax} B)`);
    }

    // Preserves upstream ordering among surviving tools.
    const upstreamOrder = catalog.map((x) => x.name);
    const filteredOrder = upstreamOrder.filter((n) => names.includes(n));
    assert.deepEqual(names, filteredOrder);

    // Oversized task_review and task_plan are withheld by the proxy rather than left for AGY to silently evict.
    assert.ok(!names.includes('task_review'), 'bulky task_review must be withheld into proxyHidden');
    assert.ok(!names.includes('task_plan'), 'bulky task_plan must be withheld into proxyHidden');

    // Calling task_review via persona_tool_call rewrites to direct upstream tools/call (bypassing fold.go's core refusal).
    const reviewArgs = { todo_id: 'todo_1', verdict: 'accepted' };
    const reviewRes = await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: 'task_review', arguments: reviewArgs },
    });
    assert.equal(reviewRes.result?.isError, undefined, `expected direct dispatch, got: ${JSON.stringify(reviewRes)}`);
    assert.deepEqual(JSON.parse(reviewRes.result.content[0].text), { direct: true, name: 'task_review', args: reviewArgs });

    // Legacy persona_call alias also rewrites proxy-hidden core tools to direct upstream tools/call.
    const planRes = await call('tools/call', {
      name: 'persona_call',
      arguments: { name: 'task_plan', arguments: { tasks: [] } },
    });
    assert.deepEqual(JSON.parse(planRes.result.content[0].text), { direct: true, name: 'task_plan', args: { tasks: [] } });

    // Argument validation errors on proxy-hidden tools receive schema parameter hints.
    const missingArg = await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: 'task_review', arguments: {} },
    });
    assert.equal(missingArg.result.isError, true);
    assert.match(missingArg.result.content[0].text, /todo_id is required\nparams: .*todo_id\*/);

    const wrongType = await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: 'task_review', arguments: [] },
    });
    assert.equal(wrongType.error.code, -32602);
    assert.match(wrongType.error.message, /arguments must be a JSON object\nparams: .*todo_id\*/);

    // Server-folded tools (not in proxyHidden) still pass through as persona_tool_call for upstream unpacking.
    const mailRes = await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: 'mail_search', arguments: { query: 'hello' } },
    });
    assert.deepEqual(JSON.parse(mailRes.result.content[0].text), { via: 'persona_tool_call', inner: 'mail_search', args: { query: 'hello' } });

    // Directly advertised core tools are NOT rewritten, so fold.go's per-name guard still applies.
    assert.ok(names.includes('ask_user'));
    const directCoreViaMeta = await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: 'ask_user', arguments: { question: 'hi' } },
    });
    assert.equal(directCoreViaMeta.result.isError, true);
    assert.match(directCoreViaMeta.result.content[0].text, /call ask_user directly/);
  });

  it('merges proxy-hidden core tools into persona_tools_search (index, names, query, aliases) without corrupting errors', async (t) => {
    const { call } = proxiedFoldedServer(t, [realLeaderCatalog()], UPSTREAM_FOLDED);
    await call('tools/list', {});

    // 1. Empty-arg group index merges proxy-hidden tools into matching groups.
    const idxRes = await call('tools/call', { name: 'persona_tools_search', arguments: {} });
    const idx = JSON.parse(idxRes.result.content[0].text);
    assert.ok(Buffer.byteLength(idxRes.result.content[0].text) <= 6 * 1024);
    assert.deepEqual(idx.mail, ['mail_search']);
    assert.deepEqual(idx.tasks, ['task_plan', 'task_retry', 'task_review']);
    assert.ok(idx.assistant.includes('notify_user') && idx.assistant.includes('supervision_finish'));
    assert.ok(idx.agents.includes('agent_read'));

    // persona_call({}) empty-name alias also gets merged proxy-hidden groups.
    const aliasIdxRes = await call('tools/call', { name: 'persona_call', arguments: {} });
    const aliasIdx = JSON.parse(aliasIdxRes.result.content[0].text);
    assert.deepEqual(aliasIdx.tasks, ['task_plan', 'task_retry', 'task_review']);

    // 2. Exact names lookup merges proxy-hidden and upstream-folded tools in requested order with cleaned schemas.
    const byNamesRes = await call('tools/call', {
      name: 'persona_tools_search',
      arguments: { names: ['task_review', 'mail_search', 'task_plan', 'task_review'], limit: 5 },
    });
    const byNames = JSON.parse(byNamesRes.result.content[0].text);
    assert.deepEqual(byNames.tools.map((x) => x.name), ['task_review', 'mail_search', 'task_plan']);
    assert.equal(byNames.more, 0);
    const reviewSchema = byNames.tools[0].inputSchema;
    assert.equal(reviewSchema.properties.evidence.properties.ready.enum, undefined, 'cleaned schema strips boolean enum');
    assert.equal(reviewSchema.properties.evidence.properties.watch.properties.exit_code.enum, undefined, 'cleaned schema strips integer enum');

    // Exact names respects limit.
    const limitedNames = JSON.parse((await call('tools/call', {
      name: 'persona_tools_search',
      arguments: { names: ['task_review', 'task_plan', 'mail_search'], limit: 2 },
    })).result.content[0].text);
    assert.deepEqual(limitedNames.tools.map((x) => x.name), ['task_review', 'task_plan']);

    // 3. Keyword query lookup ranks proxy-hidden exact match first and updates more count accurately.
    const exactQuery = JSON.parse((await call('tools/call', {
      name: 'persona_tools_search',
      arguments: { query: 'task_review' },
    })).result.content[0].text);
    assert.equal(exactQuery.tools[0].name, 'task_review');
    assert.equal(exactQuery.more, 0);

    const prefixQuery = JSON.parse((await call('tools/call', {
      name: 'persona_tools_search',
      arguments: { query: 'task_', limit: 2 },
    })).result.content[0].text);
    const fullPrefixQuery = JSON.parse((await call('tools/call', {
      name: 'persona_tools_search',
      arguments: { query: 'task_', limit: 10 },
    })).result.content[0].text);
    assert.deepEqual(prefixQuery.tools.map((x) => x.name), ['task_plan', 'task_retry']);
    assert.ok(fullPrefixQuery.tools.some((x) => x.name === 'task_review'));
    assert.equal(prefixQuery.more, fullPrefixQuery.tools.length - prefixQuery.tools.length);
    assert.equal(fullPrefixQuery.more, 0);

    // Query with no proxy-hidden matches passes upstream results through untouched.
    const mailQuery = JSON.parse((await call('tools/call', {
      name: 'persona_tools_search',
      arguments: { query: 'mail' },
    })).result.content[0].text);
    assert.deepEqual(mailQuery.tools.map((x) => x.name), ['mail_search']);
    assert.equal(mailQuery.more, 0);

    // 4. work_tools_search alias also surfaces proxy-hidden core tools.
    const workSearch = JSON.parse((await call('tools/call', {
      name: 'work_tools_search',
      arguments: { names: ['task_review'] },
    })).result.content[0].text);
    assert.deepEqual(workSearch.tools.map((x) => x.name), ['task_review']);

    // 5. Upstream search errors pass through untouched.
    const errSearch = await call('tools/call', {
      name: 'persona_tools_search',
      arguments: { fail: true },
    });
    assert.equal(errSearch.result.isError, true);
    assert.equal(errSearch.result.content[0].text, 'search failed upstream');
  });

  it('trims oversized --agent folded catalogs while prioritizing agent core tools and protecting meta-tools', async (t) => {
    const oversizedTool = (name) => ({
      name,
      description: `A realistic large tool definition for ${name}. `.repeat(35),
      inputSchema: { type: 'object', properties: { query: { type: 'string' }, id: { type: 'string' } } },
    });
    const tinyCore = { name: 'todo_get', description: 'Read one to-do.', inputSchema: { type: 'object', properties: {} } };
    const bulkSecondary = Array.from({ length: 20 }, (_, i) => oversizedTool(`mail_extra_${i}`));
    const agentCatalog = [
      ...bulkSecondary,
      tinyCore,
      oversizedTool('report_to_supervisor'),
      oversizedTool('task_review'),
      META_SEARCH,
      META_CALL,
    ];
    const { call } = proxiedFoldedServer(t, [agentCatalog], UPSTREAM_FOLDED, { proxyArgs: ['--agent'] });
    const listed = await call('tools/list', {});
    const declared = listed.result.tools;
    const names = declared.map((x) => x.name);

    const weighted = declared.reduce((s, x) => s + toolBytes(x) + 256, 0);
    assert.ok(weighted <= 26_000, `folded --agent declarations (${weighted} B) must stay <= 26 KB weighted`);
    assert.ok(names.includes('report_to_supervisor') && names.includes('task_review'), 'agent core tools get priority');
    assert.ok(!names.includes('todo_get'), 'core tool smaller than meta-tools stays hidden (#10756)');
    assert.ok(names.includes('persona_tool_call') && names.includes('persona_tools_search'));

    // Withheld tiny core and secondary tools remain searchable and directly dispatched via persona_tool_call.
    const hiddenName = bulkSecondary.map((x) => x.name).find((n) => !names.includes(n));
    assert.ok(hiddenName, 'at least one secondary tool must be withheld');
    const found = JSON.parse((await call('tools/call', {
      name: 'persona_tools_search',
      arguments: { names: ['todo_get', hiddenName] },
    })).result.content[0].text);
    assert.deepEqual(found.tools.map((x) => x.name), ['todo_get', hiddenName]);
    const called = JSON.parse((await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: hiddenName, arguments: { query: 'x' } },
    })).result.content[0].text);
    assert.deepEqual(called, { direct: true, name: hiddenName, args: { query: 'x' } });
  });

  it('clears proxyHidden when a subsequent tools/list shrinks back inside budget', async (t) => {
    const compact = [
      bigTool('task_review'),
      META_SEARCH,
      META_CALL,
    ];
    const { call } = proxiedFoldedServer(t, [realLeaderCatalog(), compact], UPSTREAM_FOLDED);

    // First list is oversized -> task_review is proxy-hidden and rewritten to direct call.
    const first = await call('tools/list', {});
    assert.ok(!first.result.tools.some((x) => x.name === 'task_review'));
    const viaFirst = await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: 'task_review', arguments: { todo_id: 't1', verdict: 'accepted' } },
    });
    assert.deepEqual(JSON.parse(viaFirst.result.content[0].text), {
      direct: true, name: 'task_review', args: { todo_id: 't1', verdict: 'accepted' },
    });

    // Second list fits in budget -> proxyHidden clears, task_review is advertised directly, and persona_tool_call passes through.
    const second = await call('tools/list', {});
    assert.deepEqual(second.result.tools.map((x) => x.name), ['task_review', 'persona_tools_search', 'persona_tool_call']);
    const viaSecond = await call('tools/call', {
      name: 'persona_tool_call',
      arguments: { name: 'task_review', arguments: { todo_id: 't1', verdict: 'accepted' } },
    });
    assert.equal(viaSecond.result.isError, true);
    assert.match(viaSecond.result.content[0].text, /call task_review directly/);
  });
});
