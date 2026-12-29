import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.ArkUI', 'export class FrameCallback {} export const UIContext={}, LengthMetrics={vp:n=>n};'],
  ['../design/Motion', 'export const Motion = {};'],
  ['../design/Tokens', 'export const Tokens = { page: 16 };'],
  ['../platform/NativeEnvironment', 'export class NativeEnvironment {}'],
  ['./ClientModel', 'export class ClientModel {}'],
  ['./AssistantFeed', 'export class AssistantFeedModel {}'],
  ['../design/Strings', 'export const tr = (key) => key;'],
  ['../platform/Haptics', 'export const Haptics = { tap() {} };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (/\/(TimelineHighlightsStore|ConversationTranscriptReading)\.ets$/.test(context.parentURL || '') && stubs.has(specifier)) {
      return { url: 'tlh-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('tlh-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('tlh-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { TimelineHighlightsStore } = await import('../entry/src/main/ets/models/TimelineHighlightsStore.ets');
globalThis.Scroller = class {};
globalThis.ScrollAlign = { START: 'start' };
const { ConversationTranscriptReading } = await import('../entry/src/main/ets/models/ConversationTranscriptReading.ets');

function makeHarness(initialLines = []) {
  let target = 'chat-1';
  let generation = 1;
  const scope = 'hub-1/mgr-1';
  const scrolled = [];
  let syncCalls = 0;
  let loadOlderImpl = async () => false;
  let repoCalls = [];

  const model = {
    connected: true,
    timelineHighlights: true,
    hasMoreMessages: true,
    oldestTranscriptSeq: 100,
    selected: { machine: 'm1', session: 'chat-1', id: 'chat-1' },
    messages: [],
    pendingDecisions: [],
    isChat: () => true,
    scope: () => scope,
    connectionGeneration: () => generation,
    target: () => target,
    owns: (g, s) => g === generation && s === scope,
    transcriptItems: () => [],
    markQuestionAnswersRead: async () => {},
    loadOlder: () => loadOlderImpl(),
    repo: () => ({
      call: async (path) => {
        repoCalls.push(path);
        return { history: 'h1', inputs: [] };
      }
    })
  };

  const host = {
    model,
    lines: initialLines.slice(),
    isActive: () => true,
    isMounted: () => true,
    scrollToLine(index, id) {
      scrolled.push({ index, id });
    },
    syncTimeline() {
      syncCalls += 1;
    }
  };

  return {
    model,
    host,
    scrolled,
    repoCalls,
    getSyncCalls: () => syncCalls,
    setTarget(next) {
      target = next;
      model.selected = { machine: 'm1', session: next, id: next };
    },
    setLoadOlder(fn) {
      loadOlderImpl = fn;
    }
  };
}

test('fast-path jumpToTurn cancels an in-flight older-turn jump so it cannot yank scroll back', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([{ id: 'line-b', message: { itemId: 'turn-b', id: 'turn-b' } }]);

  let loadStarted;
  let releaseLoad;
  const started = new Promise((resolve) => { loadStarted = resolve; });
  const gate = new Promise((resolve) => { releaseLoad = resolve; });

  h.setLoadOlder(async () => {
    loadStarted();
    await gate;
    h.host.lines.unshift({ id: 'line-a', message: { itemId: 'turn-a', id: 'turn-a' } });
    return true;
  });

  const jumpA = store.jumpToTurn(h.host, 'turn-a', -1, 10);
  await started;
  assert.equal(store.jumpingTurnId, 'turn-a');

  // User taps already-loaded turn-b while turn-a is still loading older pages.
  await store.jumpToTurn(h.host, 'turn-b', 0, 20);
  assert.equal(store.jumpingTurnId, '', 'fast-path jump must clear jumpingTurnId from superseded jump');

  releaseLoad();
  await jumpA;

  assert.deepEqual(h.scrolled, [{ index: 0, id: 'line-b' }], 'superseded turn-a must not yank scroll away from turn-b');
  assert.equal(h.getSyncCalls(), 0, 'superseded turn-a must not trigger syncTimeline after cancellation');
  store.dispose();
});

test('overlapping slow jumpToTurn calls fence out the superseded jump', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([]);

  const gates = [];
  let loadCalls = 0;
  h.setLoadOlder(async () => {
    loadCalls += 1;
    const callNo = loadCalls;
    let release;
    const p = new Promise((resolve) => { release = resolve; });
    gates.push({ callNo, release });
    await p;
    if (callNo === 1) {
      h.host.lines.push({ id: 'line-a', message: { itemId: 'turn-a', id: 'turn-a' } });
    } else if (callNo === 2) {
      h.host.lines.push({ id: 'line-b', message: { itemId: 'turn-b', id: 'turn-b' } });
    }
    return true;
  });

  const jumpA = store.jumpToTurn(h.host, 'turn-a', -1, 10);
  while (gates.length < 1) await Promise.resolve();

  const jumpB = store.jumpToTurn(h.host, 'turn-b', -1, 20);
  while (gates.length < 2) await Promise.resolve();
  assert.equal(store.jumpingTurnId, 'turn-b');

  // Release superseded jump A first — it must not scroll or clear jump B's jumpingTurnId.
  gates[0].release();
  await jumpA;
  assert.equal(h.scrolled.length, 0, 'superseded jump A must not scroll');
  assert.equal(store.jumpingTurnId, 'turn-b', 'superseded jump A must not clear jump B indicator');

  // Release jump B — it completes normally.
  gates[1].release();
  await jumpB;
  assert.deepEqual(h.scrolled, [{ index: 1, id: 'line-b' }], 'latest jump B must scroll to turn-b');
  assert.equal(store.jumpingTurnId, '');
  store.dispose();
});

test('reset and conversation switch during loadOlder cancel jumpToTurn and skip stale syncTimeline', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([]);

  let releaseLoad;
  const gate = new Promise((resolve) => { releaseLoad = resolve; });
  h.setLoadOlder(async () => {
    await gate;
    h.host.lines.push({ id: 'line-old', message: { itemId: 'turn-old', id: 'turn-old' } });
    return true;
  });

  const jump = store.jumpToTurn(h.host, 'turn-old', -1, 5);
  await Promise.resolve();
  assert.equal(store.jumpingTurnId, 'turn-old');

  // User switches conversation (same hub/generation) and store resets.
  h.setTarget('chat-2');
  store.reset();
  assert.equal(store.jumpingTurnId, '', 'reset() must clear jumpingTurnId');

  releaseLoad();
  await jump;

  assert.equal(h.getSyncCalls(), 0, 'stale jump after target switch/reset must not call syncTimeline');
  assert.equal(h.scrolled.length, 0, 'stale jump after target switch/reset must not scroll');
  store.dispose();
});

// Run the actual Conversation entry points against an explicitly stepped ArkUI frame.
// Only the platform, loaded transcript and read transport are substitutes.
const { ChatMessage } = await import('../entry/src/main/ets/models/Wire.ets');
const { buildEdgeScrubMarks } = await import('../entry/src/main/ets/core/EdgeScrub.ts');
const { reconcileTimelineRows, TimelinePositionIndex } = await import('../entry/src/main/ets/core/ConversationTimeline.ts');
const conversationSource = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
const jumpMethods = conversationSource.slice(conversationSource.indexOf('@Computed get highlightTurns()'),
  conversationSource.indexOf('@LocalBuilder inlineEditBubble()')).replaceAll('@Computed ', '');
const JumpSurface = new Function('buildEdgeScrubMarks', 'ConversationFrame', 'ScrollAlign', 'setTimeout',
  'return ' + stripTypeScriptTypes('class JumpSurface {\n' + jumpMethods + '\n}', { mode: 'transform' }))(
  buildEdgeScrubMarks, class { constructor(action) { this.onFrame = action; } }, { START: 'start' }, () => -1);

function prompt(key, role = 'user', historical = false) {
  const id = (historical ? 'stretch:0:previous:' : '') + key;
  const message = new ChatMessage(id, role, id);
  message.itemId = key;
  message.historical = historical;
  return { id: 'message:' + id, readingId: 'message:' + key, message };
}

function scrubHost(lines, highlights = false) {
  const ui = new JumpSurface();
  const frames = [], actions = [];
  const h = makeHarness();
  const model = Object.assign(h.model, {
    timelineHighlights: highlights,
    hasMoreMessages: false,
    history: 'first',
    transcriptHistory: () => model.history,
    transcriptItems: () => lines.filter(row => row.message && !row.message.historical)
      .map((row, i) => ({ id: row.message.itemId, seq: i + 1 })),
    markQuestionAnswersRead: async ids => { actions.push('read ' + ids.join(',')); }
  });
  let nativeId;
  const reading = new ConversationTranscriptReading({
    model: () => model, lines: () => ui.lines, active: () => ui.active, mounted: () => ui.mounted,
    environment: () => ui.environment, getUIContext: () => ui.getUIContext(), searchHitId: () => '', decisionTool: () => undefined,
    lineIndexCache: () => ui.messages.lineIndexCache, linesPosVersion: () => ui.messages.linesPosVersion
  });
  Object.assign(reading.scroller, {
    getItemRect: () => ({ y: 0, height: 44 }),
    scrollToIndex(i) {
      const row = lines[i - 2];
      actions.push('scroll ' + row.id);
      reading.firstVisibleIndex = reading.lastVisibleIndex = i;
      nativeId = 'chat.line.' + row.id;
    }
  });
  Object.assign(ui, {
    lines, model, reading, active: true, mounted: true, revisions: { selectedBranchId: '' }, environment: { reduceMotion: true },
    messages: { linesPosVersion: 0, lineIndexCache: new TimelinePositionIndex(), revisionVisibilityRevision: 1 },
    starred: { sessionStarOverlayEntries: () => [] }, highlightsStore: new TimelineHighlightsStore(),
    getUIContext: () => ({
      postFrameCallback: frame => frames.push(frame),
      getFrameNodeById: id => id === nativeId ? { isAttached: () => true } : undefined
    }),
    syncTimeline() {}
  });
  reading.attachViewport();
  Object.assign(reading, { readingEpoch: 1, readingRestoring: false, transcriptHeight: 600 });
  return {
    ui, model, actions, h,
    setRows(rows) { if (reconcileTimelineRows(lines, rows)) ui.messages.linesPosVersion++; },
    frame() {
      for (let i = 0; i < 2; i++) for (const callback of frames.splice(0)) callback.onFrame(0);
      reading.clearSearchHighlight();
    }
  };
}

for (const highlights of [false, true]) {
  test('B25 edge jump keeps display coordinates across cards and folded work, highlights=' + highlights, () => {
    const s = scrubHost([prompt('u1'), { id: 'feed:F', card: { id: 'F' } }, { id: 'process:P', processReply: {} },
      prompt('a1', 'assistant'), prompt('u2'), prompt('a2', 'assistant'), prompt('u3')], highlights);
    const mark = s.ui.edgeScrubMarks.at(-1);
    s.ui.jumpToEdgeMark(mark);
    s.frame();
    assert.deepEqual({ row: mark.lineIndex, id: mark.itemId || mark.id, actions: s.actions },
      { row: 6, id: highlights ? 'u3' : 'message:u3', actions: ['scroll message:u3', 'read u3'] });
  });
}

test('B25 a tick selected before a prepend follows the chosen prompt, not its old index', () => {
  const s = scrubHost([prompt('a'), prompt('b')]);
  const mark = s.ui.edgeScrubMarks[1];
  s.setRows([prompt('older'), prompt('a'), prompt('b')]);
  s.ui.jumpToEdgeMark(mark);
  s.frame();
  assert.deepEqual(s.actions, ['scroll message:b', 'read b']);
});

test('B25 reconcile between dispatch and frame keeps the same item, even if list length did not change', () => {
  const s = scrubHost([prompt('a'), prompt('b')]);
  s.ui.jumpToEdgeMark(s.ui.edgeScrubMarks[1]);
  s.setRows([prompt('b'), prompt('a')]);
  s.frame();
  assert.deepEqual(s.actions, ['scroll message:b', 'read b']);
});

for (const [scenario, intervene] of [
  ['the chosen row disappears', s => s.setRows([prompt('a'), prompt('unrelated')])],
  ['the same chat gets a new history', s => { s.model.history = 'replacement'; }],
  ['another session reuses the row ID', s => s.h.setTarget('chat-2')],
  ['the visibility owner changes', s => { s.ui.messages.revisionVisibilityRevision++; }],
  ['a history branch replaces the displayed transcript', s => { s.ui.revisions.selectedBranchId = 'different'; }],
  ['the viewport changes owners', s => { s.ui.reading.readingEpoch++; }],
  ['manual reading takes over', s => { s.ui.reading.readingMotion++; }],
  ['the view detaches', s => { s.ui.mounted = false; }],
  ['the list rejects the scroll', s => { s.ui.reading.scroller.scrollToIndex = () => { throw new Error('detached'); }; }]
]) {
  test('B25 no scrolling or read receipt when ' + scenario + ' before frame delivery', () => {
    const s = scrubHost([prompt('a'), prompt('b')]);
    s.ui.jumpToEdgeMark(s.ui.edgeScrubMarks[1]);
    intervene(s);
    s.frame();
    assert.deepEqual(s.actions, []);
    assert.equal(s.ui.reading.atEnd, true);
  });
}

test('B25 the last queued tick owns the frame and is the only question marked read', () => {
  const s = scrubHost([prompt('a'), prompt('b')]);
  s.ui.jumpToEdgeMark(s.ui.edgeScrubMarks[0]);
  s.ui.jumpToEdgeMark(s.ui.edgeScrubMarks[1]);
  s.frame();
  assert.deepEqual(s.actions, ['scroll message:b', 'read b']);
});

test('B25 a previous engine leg can be visited without marking the live session read', () => {
  const s = scrubHost([prompt('shared#0', 'user', true), prompt('shared#0')]);
  s.ui.jumpToEdgeMark(s.ui.edgeScrubMarks[0]);
  s.frame();
  assert.deepEqual(s.actions, ['scroll message:stretch:0:previous:shared#0']);
});

test('B25 a server tick with a live item ID never binds to a previous engine leg with the same raw ID', () => {
  const s = scrubHost([prompt('shared#0', 'user', true), prompt('unrelated')], true);
  s.ui.highlightsStore.serverInputs = [{ id: 'shared#0', seq: 20, preview: 'live only' }];
  const turn = s.ui.highlightTurns[0];
  s.ui.jumpToImportantTurn(turn);
  s.frame();
  assert.deepEqual([turn.preview, turn.lineIndex, s.actions], ['live only', -1, []]);
});

test('B25 a server tick selects its exact item before a sibling with the same entry stem', () => {
  const s = scrubHost([prompt('same#0'), prompt('same#1', 'assistant')], true);
  s.ui.highlightsStore.serverInputs = [{ id: 'same#0', seq: 1 }];
  const turn = s.ui.highlightTurns[0];
  s.ui.jumpToImportantTurn(turn);
  s.frame();
  assert.deepEqual([turn.preview, s.actions], ['same#0', ['scroll message:same#0', 'read same']]);
});

test('B25 slow jumps cannot land in a replacement history returned by loadOlder', async () => {
  const s = scrubHost([prompt('a')], true);
  s.model.hasMoreMessages = true;
  s.h.setLoadOlder(async () => {
    s.model.history = 'other';
    s.setRows([prompt('b'), prompt('a')]);
    s.model.hasMoreMessages = false;
    return true;
  });
  await s.ui.highlightsStore.jumpToTurn(s.ui.jumpHost(), 'b', -1, 2);
  s.frame();
  assert.deepEqual(s.actions, []);
});

test('B25 a highlighted tick on a previous engine leg cannot jump into the live leg after a reordering', () => {
  const prior = prompt('shared#0', 'user', true);
  const live = prompt('shared#0');
  const s = scrubHost([prior, live], true);
  const mark = s.ui.edgeScrubMarks[0];
  s.setRows([live, prior]);
  s.ui.jumpToEdgeMark(mark);
  s.frame();
  assert.deepEqual(s.actions, ['scroll message:stretch:0:previous:shared#0']);
});

test('B25 a late index for another history is ignored even when the item names are reused', () => {
  const s = scrubHost([prompt('current')], true);
  s.ui.highlightsStore.history = 'previous';
  s.ui.highlightsStore.serverInputs = [{ id: 'previous', seq: 10, preview: 'old preview' }];
  assert.deepEqual(s.ui.highlightTurns.map(turn => turn.id), ['current']);
});

const geometry = await import('../entry/src/main/ets/core/EdgeScrub.ts');
const highlights = await import('../entry/src/main/ets/core/TimelineHighlights.ts');
const overlaySource = readFileSync(new URL('../entry/src/main/ets/components/ChatEdgeScrubOverlay.ets', import.meta.url), 'utf8');
const overlayLogic = overlaySource.slice(overlaySource.indexOf('export struct ChatEdgeScrubOverlay'),
  overlaySource.indexOf('  private pillToneForMark')).replace('export struct', 'class')
  .replace(/@(Param|Local|Event|Require)\s+/g, '');
const touchHandler = overlaySource.slice(overlaySource.indexOf('.onTouch(') + '.onTouch('.length,
  overlaySource.indexOf(".id('chat.edgeScrub.band')")).trim().slice(0, -1);

const listSource = readFileSync(new URL('../entry/src/main/ets/components/ConversationTranscriptList.ets', import.meta.url), 'utf8');
const mountAt = listSource.indexOf('ChatEdgeScrubOverlay({');
const mountCall = listSource.slice(mountAt, listSource.indexOf('\n      }', mountAt));
const mountGesture = new Function('ChatEdgeScrubOverlay', 'return ' + stripTypeScriptTypes(mountCall, { mode: 'transform' }));

function gestureFor(s) {
  let timer;
  const platform = {
    ...geometry, ...highlights, nativeEnvironment: { reduceMotion: true },
    Motion: { state() {}, conceal() {}, run(context, motion, apply) { apply(); } },
    Haptics: { tap() {}, tick() {}, selection() {} },
    setTimeout(action) { timer = action; return 1; },
    clearTimeout() { timer = undefined; },
    TouchType: { Down: 'down', Move: 'move', Up: 'up', Cancel: 'cancel' }
  };
  const Overlay = new Function(...Object.keys(platform), 'return ' + stripTypeScriptTypes(
    overlayLogic + '\n  handle = ' + touchHandler + ';\n}', { mode: 'transform' }))(...Object.values(platform));
  s.ui.handPref = { effectiveSide: 'right' };
  s.ui.reading.transcriptHeight = 600;
  s.ui.reading.firstVisibleIndex = 0;
  s.ui.onPreviewMark = () => {};
  const params = () => mountGesture.call(s.ui, values => values);
  const overlay = Object.assign(new Overlay(), params(), { getUIContext: () => ({}) });
  const touch = (type, y, empty = false) => {
    const changedTouches = [{ id: 1, x: 2, y }];
    overlay.handle({ type, touches: empty ? [] : changedTouches, changedTouches });
  };
  touch('down', 120);
  timer();
  touch('move', 480);
  assert.equal(overlay.pickedIndex, 1, 'the real edge gesture picked the second prompt');
  return (type = 'up', empty = false) => {
    Object.assign(overlay, params());
    touch(type, 480, empty);
    s.frame();
    assert.equal(overlay.active, false, 'the preview must close on every terminal event');
  };
}

for (const enabled of [false, true]) {
  test('B25 a held tick keeps its previewed target when older turns arrive before release, highlights=' + enabled, () => {
    const s = scrubHost([prompt('a'), prompt('b')], enabled);
    const release = gestureFor(s);
    s.setRows([prompt('older'), prompt('a'), prompt('b')]);
    release();
    assert.deepEqual(s.actions, ['scroll message:b', 'read b']);
  });
}

test('B25 disappearing prompts cannot transfer the held edge gesture to a replacement', () => {
  const s = scrubHost([prompt('a'), prompt('b')]);
  const release = gestureFor(s);
  s.setRows([prompt('a'), prompt('c')]);
  release();
  assert.deepEqual(s.actions, []);
});

test('B25 a terminal cancellation with no active touches dismisses the preview and never marks read', () => {
  const s = scrubHost([prompt('a'), prompt('b')]);
  gestureFor(s)('cancel', true);
  assert.deepEqual(s.actions, []);
});

test('B25 an up event delivered in changedTouches only commits exactly the chosen prompt', () => {
  const s = scrubHost([prompt('a'), prompt('b')]);
  gestureFor(s)('up', true);
  assert.deepEqual(s.actions, ['scroll message:b', 'read b']);
});

for (const [scope, change] of [
  ['branch', s => { s.ui.revisions.selectedBranchId = 'other'; }],
  ['session', s => s.h.setTarget('other')],
  ['history', s => { s.model.history = 'other'; }]
]) {
  test('B25 an in-progress gesture cannot cross a ' + scope + ' change that reuses the same IDs', () => {
    const s = scrubHost([prompt('a'), prompt('b')], true);
    const release = gestureFor(s);
    change(s);
    s.setRows([prompt('a'), prompt('b')]);
    release();
    assert.deepEqual(s.actions, []);
  });
}

test('review P2-18: readingEpoch is @Trace observable and an epoch-only restore invalidates an active scrub without param re-render', () => {
  const readingSource = readFileSync(new URL('../entry/src/main/ets/models/ConversationTranscriptReading.ets', import.meta.url), 'utf8');
  assert.match(readingSource, /@Trace\s+readingEpoch:\s*number\s*=\s*0;/);
  const s = scrubHost([prompt('a'), prompt('b')], true);
  let timer;
  const platform = {
    ...geometry, ...highlights, nativeEnvironment: { reduceMotion: true },
    Motion: { state() {}, conceal() {}, run(_c, _m, apply) { apply(); } },
    Haptics: { tap() {}, tick() {}, selection() {} },
    setTimeout(action) { timer = action; return 1; },
    clearTimeout() { timer = undefined; },
    TouchType: { Down: 'down', Move: 'move', Up: 'up', Cancel: 'cancel' }
  };
  const Overlay = new Function(...Object.keys(platform), 'return ' + stripTypeScriptTypes(
    overlayLogic + '\n  handle = ' + touchHandler + ';\n}', { mode: 'transform' }))(...Object.values(platform));
  s.ui.handPref = { effectiveSide: 'right' };
  s.ui.reading.transcriptHeight = 600;
  s.ui.reading.firstVisibleIndex = 0;
  s.ui.onPreviewMark = () => {};
  const overlay = Object.assign(new Overlay(), mountGesture.call(s.ui, values => values), { getUIContext: () => ({}) });
  const touch = (type, y) => {
    const changedTouches = [{ id: 1, x: 2, y }];
    overlay.handle({ type, touches: changedTouches, changedTouches });
  };
  touch('down', 120);
  timer();
  touch('move', 480);
  assert.equal(overlay.active, true);
  assert.equal(overlay.pickedIndex, 1);
  // Continuation restore bumps ONLY readingEpoch without re-assigning stale gestureScope @Param.
  s.ui.reading.readingEpoch++;
  touch('up', 480);
  s.frame();
  assert.equal(overlay.active, false);
  assert.deepEqual(s.actions, [], 'stale gesture must not commit after readingEpoch advance');
});

test('MA P2-2: handleChatLink at= jumps preserve historical stretch and branch displayId while preferring live rows on raw ID collisions', async () => {
  const handleSrc = conversationSource.slice(
    conversationSource.indexOf('  private handleChatLink('),
    conversationSource.indexOf('  @Event onRelated:')
  );
  const LinkSurface = new Function(
    'buildEdgeScrubMarks', 'ConversationFrame', 'ScrollAlign', 'setTimeout', 'resolveChatEntityNavigation', 'tr',
    'return ' + stripTypeScriptTypes('class LinkSurface {\n' + jumpMethods + '\n' + handleSrc + '\n}', { mode: 'transform' })
  )(
    buildEdgeScrubMarks,
    class { constructor(action) { this.onFrame = action; } },
    { START: 'start' },
    () => -1,
    (address) => {
      const m = /[?&]at=([^&]+)/.exec(address);
      return m ? { action: 'jump_message', itemId: decodeURIComponent(m[1]) } : { action: 'external' };
    },
    (k) => k
  );

  function linkHost(lines, viewingHistory = false) {
    const s = scrubHost(lines, true);
    const ui = Object.assign(new LinkSurface(), s.ui, {
      viewingHistory,
      usesSideSplitPane: false,
      sideSheetOpen: false,
      onOpenResource() {},
      onLink() {}
    });
    let loadOlderCalls = 0;
    s.model.hasMoreMessages = true;
    s.h.setLoadOlder(async () => { loadOlderCalls++; return false; });
    return { ...s, ui, getLoadOlderCalls: () => loadOlderCalls };
  }

  // 1) at= link targeting an already-loaded historical engine stretch row scrolls immediately without paging live history.
  const s1 = linkHost([prompt('old-only', 'user', true), prompt('live-1')]);
  s1.ui.handleChatLink('persona://session/m1/chat-1?at=old-only');
  await new Promise(setImmediate);
  s1.frame();
  assert.equal(s1.getLoadOlderCalls(), 0, 'loaded historical stretch target must not trigger loadOlder paging');
  assert.deepEqual(s1.actions, ['scroll message:stretch:0:previous:old-only']);

  // 2) at= link targeting an already-loaded archived branch row scrolls immediately without paging live history.
  const branchMsg = new ChatMessage('branch-u1', 'user', 'branch-u1');
  branchMsg.itemId = 'branch-u1';
  branchMsg.historical = true;
  const s2 = linkHost([{ id: 'message:branch-u1', readingId: 'message:branch-u1', message: branchMsg }], true);
  s2.ui.handleChatLink('persona://session/m1/chat-1?at=branch-u1');
  await new Promise(setImmediate);
  s2.frame();
  assert.equal(s2.getLoadOlderCalls(), 0, 'loaded archived branch target must not trigger loadOlder paging');
  assert.deepEqual(s2.actions, ['scroll message:branch-u1']);

  // 3) Raw at= link prefers the live row when both stretch and live share raw itemId, while explicit stretch ID hits the stretch.
  const s3 = linkHost([prompt('shared#0', 'user', true), prompt('shared#0')]);
  s3.ui.handleChatLink('persona://session/m1/chat-1?at=shared%230');
  await new Promise(setImmediate);
  s3.frame();
  assert.deepEqual(s3.actions, ['scroll message:shared#0', 'read shared']);
  s3.actions.length = 0;
  s3.ui.handleChatLink('persona://session/m1/chat-1?at=stretch%3A0%3Aprevious%3Ashared%230');
  await new Promise(setImmediate);
  s3.frame();
  assert.deepEqual(s3.actions, ['scroll message:stretch:0:previous:shared#0']);

  // 4) Unloaded older target still passes empty displayId and falls through to loadOlder pagination.
  const s4 = linkHost([prompt('live-1')]);
  s4.ui.handleChatLink('persona://session/m1/chat-1?at=unloaded-old');
  await new Promise(setImmediate);
  assert.equal(s4.getLoadOlderCalls(), 1, 'unloaded target must still page through older history');
});
