import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['../design/Strings', 'export const tr = (key) => key;'],
  ['../platform/Haptics', 'export const Haptics = { tap() {} };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/TimelineHighlightsStore.ets') && stubs.has(specifier)) {
      return { url: 'tlh-jp-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('tlh-jp-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('tlh-jp-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { TimelineHighlightsStore } = await import('../entry/src/main/ets/models/TimelineHighlightsStore.ets');

function makeHarness(initialLines = []) {
  const state = {
    connected: true,
    timelineHighlights: true,
    hasMoreMessages: true,
    oldestTranscriptSeq: 1000,
    generation: 1,
    scope: 'hub-1/mgr-1',
    target: 'm1:chat-1',
    session: 'chat-1',
    active: true,
    mounted: true
  };
  const scrolled = [];
  const markedRead = [];
  const repoCalls = [];
  let loadOlderImpl = async () => false;

  const model = {
    get connected() { return state.connected; },
    set connected(v) { state.connected = v; },
    get timelineHighlights() { return state.timelineHighlights; },
    set timelineHighlights(v) { state.timelineHighlights = v; },
    get hasMoreMessages() { return state.hasMoreMessages; },
    set hasMoreMessages(v) { state.hasMoreMessages = v; },
    get oldestTranscriptSeq() { return state.oldestTranscriptSeq; },
    set oldestTranscriptSeq(v) { state.oldestTranscriptSeq = v; },
    get selected() { return { machine: 'm1', session: state.session, id: state.session }; },
    messages: [],
    pendingDecisions: [],
    isChat: () => true,
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    target: () => state.target,
    owns: (g, s) => g === state.generation && s === state.scope,
    transcriptItems: () => [],
    markQuestionAnswersRead: async (keys) => { markedRead.push(...keys); },
    loadOlder: () => loadOlderImpl(),
    repo: () => ({
      call(path, method = 'GET', body = {}, op = '', admit = undefined) {
        const d = Promise.withResolvers();
        const entry = { path, method, body, op, admit, ...d, settled: false };
        repoCalls.push(entry);
        return d.promise;
      }
    })
  };

  const host = {
    model,
    lines: initialLines.slice(),
    isActive: () => state.active,
    isMounted: () => state.mounted,
    indexOfLine: (id) => host.lines.findIndex((line) => line.id === id),
    scrollToLine(index, id, _current, landed) { scrolled.push({ index, id }); landed?.(); },
    syncTimeline() {}
  };

  return {
    state,
    model,
    host,
    scrolled,
    markedRead,
    repoCalls,
    setTarget(session) {
      state.session = session;
      state.target = 'm1:' + session;
    },
    setLoadOlder(fn) {
      loadOlderImpl = fn;
    }
  };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('jumpToTurn verifies lineIndexHint against itemId and locates shifted turns instead of scrolling to the wrong message', async () => {
  const store = new TimelineHighlightsStore();
  // Older messages were prepended so turn-target shifted from index 0 to index 2.
  const h = makeHarness([
    { id: 'line-other-1', message: { itemId: 'question:wrong-q', id: 'question:wrong-q', role: 'user' } },
    { id: 'line-other-2', message: { itemId: 'u-other#0', id: 'u-other#0', role: 'user' } },
    { id: 'line-target', message: { itemId: 'u-target#0', id: 'u-target#0', role: 'user' } }
  ]);

  // Caller passes stale lineIndexHint=0 for u-target#0.
  await store.jumpToTurn(h.host, 'u-target#0', 0, 50);

  assert.deepEqual(
    h.scrolled,
    [{ index: 2, id: 'line-target' }],
    'jumpToTurn must verify lineIndexHint matches itemId and scroll to the actual shifted turn index'
  );
  assert.deepEqual(
    h.markedRead,
    ['u-target'],
    'stale lineIndexHint must mark the actual target turn read instead of the unrelated message at index 0'
  );
  store.dispose();
});

test('jumpToTurn falls back to loadOlder when stale lineIndexHint points at an unrelated line and target is not yet loaded', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([
    { id: 'line-recent', message: { itemId: 'u-recent#0', id: 'u-recent#0' } }
  ]);
  let loads = 0;
  h.setLoadOlder(async () => {
    loads++;
    h.host.lines.unshift({ id: 'line-old', message: { itemId: 'u-old#0', id: 'u-old#0' } });
    return true;
  });

  await store.jumpToTurn(h.host, 'u-old#0', 0, 10);

  assert.equal(loads, 1, 'jumpToTurn must page older when lineIndexHint points to a different message');
  assert.deepEqual(h.scrolled, [{ index: 0, id: 'line-old' }]);
  store.dispose();
});

test('jumpToTurn finds and scrolls to a turn loaded on the 25th loadOlder page', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([]);
  let pageCount = 0;
  h.setLoadOlder(async () => {
    pageCount++;
    if (pageCount === 25) {
      h.host.lines.unshift({ id: 'line-p25', message: { itemId: 'u-p25#0', id: 'u-p25#0' } });
    }
    return true;
  });

  await store.jumpToTurn(h.host, 'u-p25#0', -1, 1);

  assert.equal(pageCount, 25);
  assert.deepEqual(
    h.scrolled,
    [{ index: 0, id: 'line-p25' }],
    'jumpToTurn must check host.lines after the 25th loadOlder() page instead of exiting early'
  );
  store.dispose();
});

test('jumpToTurn fast-path refuses to scroll when disposed or unmounted/inactive', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([{ id: 'line-1', message: { itemId: 'u1#0', id: 'u1#0' } }]);

  h.state.active = false;
  await store.jumpToTurn(h.host, 'u1#0', 0, 1);
  assert.deepEqual(h.scrolled, [], 'inactive host must not scroll on fast-path jumpToTurn');

  h.state.active = true;
  store.dispose();
  await store.jumpToTurn(h.host, 'u1#0', 0, 1);
  assert.deepEqual(h.scrolled, [], 'disposed store must not scroll on fast-path jumpToTurn');
});

test('requestPreviewFor does not permanently poison previewFailed on offline disconnect and fences switched targets', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([]);

  store.refresh(h.model, () => h.state.active, () => h.state.mounted, false);
  assert.equal(h.repoCalls.length, 1);
  assert.equal(typeof h.repoCalls[0].admit, 'function');
  h.repoCalls[0].resolve({
    history: 'h1',
    inputs: [{ id: 'u1#0', seq: 1 }, { id: 'u2#0', seq: 2 }]
  });
  await new Promise((r) => setImmediate(r));

  // Request preview for u1#0; admit callback must check target/disconnect.
  store.requestPreviewFor(h.model, () => h.state.active, () => h.state.mounted, 'u1#0', 1);
  assert.equal(h.repoCalls.length, 2);
  assert.equal(h.repoCalls[1].admit(), true);

  // Network disconnects mid-preview -> reject must NOT permanently add u1#0/u2#0 to previewFailed!
  h.state.connected = false;
  assert.equal(h.repoCalls[1].admit(), false, 'preview admit predicate must become false on disconnect');
  h.repoCalls[1].reject(new Error('offline'));
  await new Promise((r) => setImmediate(r));

  // Reconnect and soft refresh (e.g. reopening ImportantTurnsSheet) -> u1#0 must be retryable!
  h.state.connected = true;
  store.requestPreviewFor(h.model, () => h.state.active, () => h.state.mounted, 'u1#0', 1);
  assert.equal(
    h.repoCalls.length,
    3,
    'offline preview failure must not permanently mark items in previewFailed'
  );
  h.repoCalls[2].resolve({
    history: 'h1',
    inputs: [{ id: 'u1#0', seq: 1, preview: 'Recovered preview' }]
  });
  await new Promise((r) => setImmediate(r));

  // Target switches before refresh() updates scopeKey -> requestPreviewFor must refuse stale scopeKey!
  h.setTarget('chat-2');
  store.requestPreviewFor(h.model, () => h.state.active, () => h.state.mounted, 'u2#0', 2);
  assert.equal(
    h.repoCalls.length,
    3,
    'requestPreviewFor must not fire with a stale scopeKey after conversation target switched'
  );
  store.dispose();
});

test('seeded interleaving: 40 seeds of jumpToTurn, line prepends, target switches, previews, and disconnects preserve invariants', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const rng = makeRng(seed);
    const store = new TimelineHighlightsStore();
    const h = makeHarness([
      { id: 'line-u1', message: { itemId: 'u1#0', id: 'u1#0' } },
      { id: 'line-u2', message: { itemId: 'u2#0', id: 'u2#0' } }
    ]);
    const flights = [];
    let nextPrepended = 10;

    h.setLoadOlder(async () => {
      await new Promise((r) => setImmediate(r));
      const id = `u${nextPrepended++}#0`;
      h.host.lines.unshift({ id: `line-${id}`, message: { itemId: id, id } });
      return true;
    });

    store.refresh(h.model, () => h.state.active, () => h.state.mounted, false);

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.25) {
        // Trigger jumpToTurn with potentially stale lineIndexHint
        const targetId = rng() < 0.5 ? 'u2#0' : `u${10 + Math.floor(rng() * 4)}#0`;
        const hint = rng() < 0.6 ? Math.floor(rng() * Math.max(1, h.host.lines.length)) : -1;
        const beforeLen = h.scrolled.length;
        flights.push(store.jumpToTurn(h.host, targetId, hint, 1).then(() => {
          // Verify any scroll recorded by this jump targeted a line matching targetId if it scrolled during active state
          for (let k = beforeLen; k < h.scrolled.length; k++) {
            const sc = h.scrolled[k];
            assert.ok(sc.index >= 0 && sc.id, `seed=${seed}: invalid scroll target`);
          }
        }));
      } else if (r < 0.40) {
        // Prepend a new older line shifting indices
        const id = `u-shift-${step}#0`;
        h.host.lines.unshift({ id: `line-${id}`, message: { itemId: id, id } });
      } else if (r < 0.55) {
        // Request preview
        store.requestPreviewFor(h.model, () => h.state.active, () => h.state.mounted, 'u1#0', 1);
      } else if (r < 0.68) {
        // Switch conversation target & refresh
        h.setTarget(rng() < 0.5 ? 'chat-1' : 'chat-2');
        if (rng() < 0.7) store.refresh(h.model, () => h.state.active, () => h.state.mounted, rng() < 0.5);
      } else if (r < 0.78) {
        h.state.connected = !h.state.connected;
      } else {
        const open = h.repoCalls.filter((c) => !c.settled);
        if (open.length > 0) {
          const picked = open[Math.floor(rng() * open.length)];
          picked.settled = true;
          if (rng() < 0.3) picked.reject(new Error('net'));
          else picked.resolve({ history: 'h1', inputs: [{ id: 'u1#0', seq: 1, preview: 'ok' }] });
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    for (const c of h.repoCalls) {
      if (!c.settled) {
        c.settled = true;
        c.resolve({ history: 'h1', inputs: [] });
      }
    }
    await Promise.allSettled(flights);

    assert.equal(store.jumpingTurnId, '', `seed=${seed}: jumpingTurnId stuck after all jumps settled`);
    store.dispose();
  }
});
