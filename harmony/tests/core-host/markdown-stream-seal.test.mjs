// Run the same production view transitions with Rust chunks, repair and comrak parsing.
// Resolve each synchronous projection ahead of time through the existing host-replay protocol.
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { after, beforeEach } from 'node:test';
import { startCore } from './host.mjs';
import { bindMarkdownCoreHooks } from '../../entry/src/main/ets/core/Markdown.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/StreamMarkdown.ts') && specifier === './Markdown') {
      return { url: new URL('./Markdown.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});
const { bindStreamMarkdownCoreHooks } = await import('../../entry/src/main/ets/core/StreamMarkdown.ts');
const host = startCore();
const cache = new Map();
async function record(type, request) {
  const response = await host.projection(type, request);
  cache.set(type + JSON.stringify(request), JSON.stringify(response));
  return response;
}

try {
  const inputs = ['42', 'First.\n\nAnswer\n4', 'First.\n\nAnswer\n42', 'previous value', '42\n', '43',
    '| a | b |\n| --- | --- |\n| 1 | 2 |'];
  for (const text of inputs) {
    const { done, tail } = await record('stream_chunks', { text });
    const plain = await record('plain_open_fence', { text: tail, drawn: ['mermaid', 'math'] });
    const { repaired } = await record('stream_repair', { text: plain.text });
    for (const input of new Set([text, ...done, repaired])) {
      if (input) await record('markdown', { text: input, extract_slots: false });
    }
  }
} finally {
  try { await host.end(); } finally { host.kill(); }
}

const misses = [];
const calls = new Set();
let exercised = false;
beforeEach(() => { exercised = true; });
function projection(type) {
  return raw => {
    calls.add(type);
    const result = cache.get(type + raw);
    if (!result) misses.push(type + raw);
    return result;
  };
}
bindMarkdownCoreHooks({ projectMarkdown: projection('markdown') });
bindStreamMarkdownCoreHooks({
  projectStreamChunks: projection('stream_chunks'),
  projectPlainOpenFence: projection('plain_open_fence'),
  projectStreamRepair: projection('stream_repair')
});
after(() => {
  assert.deepEqual(misses, [], 'a missing Rust fixture would silently use the fallback');
  if (exercised) assert.deepEqual(calls, new Set(['stream_chunks', 'plain_open_fence', 'stream_repair', 'markdown']));
});
await import('../markdown-stream-seal.test.mjs');
