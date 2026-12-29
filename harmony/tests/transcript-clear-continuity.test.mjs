import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import './support/client-model-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { startCore } from './core-host/host.mjs';
import { createHostReplayContinuityFactory, createHostReplayTracker } from './core-host/continuity-client.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === './HubRepository') return { url: 'data:text/javascript,export class HubRepository {} export const segment = encodeURIComponent', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'data:text/javascript,export class LocalStore {}', shortCircuit: true };
    if (specifier.startsWith('@kit.')) return { url: 'client-boundary:' + specifier, shortCircuit: true };
    if (specifier.endsWith('.so')) return { url: 'data:text/javascript,export default undefined', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  }
});
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');

const { ConversationFeedWindow } = await import('../entry/src/main/ets/core/ConversationFeedWindow.ts');
const { predatesConversationClear, publishConversationClear } = await import('../entry/src/main/ets/core/ConversationClear.ts');
const { TimelineViewport, timelineFeedCard } = await import('../entry/src/main/ets/core/ConversationTimeline.ts');
const message = (id, seq, role = 'user') => ({ id, seq, role, kind: 'text', text: id });
const old = { history: 'first', items: [message('user', 1), message('answer', 2, 'assistant')],
  from_seq: 0, to_seq: 2, has_more: false };
// A clear push names a complete new segment without the paging fields of a GET.
const clear = { type: 'items', machine_id: 'machine', session_id: 'chat', history: 'second',
  clear_floor_seq: 2, from_seq: 2, to_seq: 2, items: [] };
const notice = { id: 'notice', kind: 'notice', conversation: 'chat', causal_epoch: 2, causal_seq: 1,
  at: '2026-11-01T00:00:01Z' };

async function host(t, rust, initial = old) {
  const reads = [], published = [], errors = [];
  const repository = { transport: { send() {} }, async call(path) { reads.push(path); return initial; } };
  const window = new ConversationFeedWindow(), viewport = new TimelineViewport();
  const unbind = window.bind(repository, 'target', () => {});
  t.after(async () => {
    unbind();
    try {
      await transcript.close();
      await tracker.whenSettled();
      if (core) await core.end();
      assert.equal(tracker.liveHandles.size, 0);
    } finally { core?.kill(); }
  });
  const core = rust ? startCore() : null;
  const tracker = createHostReplayTracker();
  const continuityCoreFactory = rust ? createHostReplayContinuityFactory(core, tracker) : null;
  const transcript = new TranscriptModel({ machine: 'machine', id: 'chat', session: 'chat', kind: 'conversation' },
    repository, { async get() { return ''; }, async put() { return true; } }, 'target',
    (items, hasMore, ready) => published.push({ items, hasMore, ready }), e => errors.push(e), undefined, undefined,
    false, { continuityCoreFactory, autoRetry: false });
  await transcript.open();
  assert.equal(transcript.driver.usesRustCore, rust);
  async function receive(frame) {
    transcript.receive(frame);
    await transcript.receiveChain;
    await tracker.whenSettled();
    assert.deepEqual(errors, []);
  }
  function render() {
    const { items, hasMore, ready } = published.at(-1);
    assert.equal(transcript.history(), 'second');
    assert.equal(transcript.anchored, true);
    assert.equal(reads.length, 1, 'a complete segment never needs a manual latest or a corrective GET');
    assert.ok(window.acceptPage({ clearFloorSeq: 2, clearFloorAt: '2026-11-01T00:00:00Z' },
      repository, 'target', [notice], window.intent));
    window.confirm([notice]);
    const frame = { timeline: window.timeline, history: transcript.history(), authoritative: ready, ready, hasMore };
    const entries = viewport.render(items.map(item => ({ ...item, at: 1 })), items, [timelineFeedCard(notice)],
      frame, published.length);
    return entries.map(entry => entry.id);
  }
  return { receive, render, published };
}

for (const rust of [false, true]) {
  const variant = rust ? 'Rust' : 'TS';
  test('R13 ' + variant + ' a complete empty WS clear bridge releases the new unanchored feed immediately', async t => {
    const f = await host(t, rust);
    await f.receive(clear);
    assert.deepEqual(f.render(), ['feed:notice']);
  });
  test('R13 ' + variant + ' first exchange after a remote clear needs no extra GET to show its notice', async t => {
    const f = await host(t, rust);
    await f.receive(clear);
    await f.receive({ ...clear, items: [message('u2', 3)], to_seq: 3 });
    await f.receive({ ...clear, items: [message('a2', 4, 'assistant')], from_seq: 3, to_seq: 4 });
    assert.deepEqual(f.render(), ['message:u2', 'message:a2', 'feed:notice']);
  });
  test('R13 ' + variant + ' a cold HTTP post-clear segment is complete even if has_more is omitted', async t => {
    const f = await host(t, rust, { ...clear, items: [message('u2', 3)], to_seq: 3 });
    assert.deepEqual(f.render(), ['message:u2', 'feed:notice']);
  });
  test('R13 ' + variant + ' a truncated or fallback frame does not turn an incomplete span into a full history', async t => {
    const f = await host(t, rust);
    await f.receive({ ...clear, type: 'items_replace', more_after: true });
    assert.equal(f.published.at(-1).ready, false);
    await f.receive({ ...clear, type: 'items_replace', fallback: true });
    assert.equal(f.published.at(-1).ready, false);
  });

  test('review P1-5 (' + variant + '): clear_floor_seq 0 does not drop empty/legacy to_seq 0 responses', async t => {
    const repo = {};
    publishConversationClear(repo, 'zero-target', { clear_floor_seq: 0 });
    assert.equal(predatesConversationClear(repo, 'zero-target', { to_seq: 0 }), false);
    assert.equal(predatesConversationClear(repo, 'zero-target', { to_seq: -1 }), true);
    publishConversationClear(repo, 'nonzero-target', { clear_floor_seq: 5 });
    assert.equal(predatesConversationClear(repo, 'nonzero-target', { to_seq: 0 }), true);
    assert.equal(predatesConversationClear(repo, 'nonzero-target', { to_seq: 5 }), true);
    assert.equal(predatesConversationClear(repo, 'nonzero-target', { to_seq: 6 }), false);

    // Full TranscriptModel verification: empty initial segment with clear_floor_seq: 0 followed by legacy to_seq: 0.
    const f = await host(t, rust, { history: 'zero', clear_floor_seq: 0, from_seq: 0, to_seq: 0, has_more: false, items: [] });
    assert.equal(f.published.at(-1).ready, true);
    await f.receive({ type: 'items', machine_id: 'machine', session_id: 'chat', history: 'zero', from_seq: 0, to_seq: 0, items: [] });
    assert.equal(f.published.at(-1).ready, true);
  });
}
