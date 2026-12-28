import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { TimelinePositionIndex } from '../entry/src/main/ets/core/ConversationTimeline.ts';
import { sharedDirectionReadingMemory } from '../entry/src/main/ets/core/ConversationReading.ts';

registerHooks({
  resolve(specifier, context, next) {
    const parent = context.parentURL || '';
    if (/\/(ConversationTranscriptReading|TimelineHighlightsStore)\.ets$/.test(parent)) {
      if (['@kit.ArkUI', '../design/Motion', '../platform/NativeEnvironment', './AssistantFeed',
        '../design/Strings', '../platform/Haptics', './ClientModel'].includes(specifier)) {
        return { url: 'landing:native', shortCircuit: true };
      }
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, parent);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'landing:native') return { format: 'module', shortCircuit: true, source:
      'export class FrameCallback {} export const UIContext={}, LengthMetrics={vp:n=>n}, Motion={}, NativeEnvironment={}, ClientModel={}, AssistantFeedModel={}, tr=k=>k, Haptics={tap(){}};' };
    return next(url, context);
  }
});
Object.assign(globalThis, {
  Scroller: class {}, Edge: { Bottom: 'bottom', Top: 'top' }, ScrollAlign: { START: 'start', CENTER: 'center' },
  ScrollSource: { DRAG: 'drag', FLING: 'fling', SCROLLER: 'scroller' }
});
const { ConversationTranscriptReading, ConversationLine, ConversationFrame } = await import('../entry/src/main/ets/models/ConversationTranscriptReading.ets');
const { TimelineHighlightsStore } = await import('../entry/src/main/ets/models/TimelineHighlightsStore.ets');
const read = name => readFileSync(new URL('../entry/src/main/ets/' + name + '.ets', import.meta.url), 'utf8');
const host = read('components/Conversation');
const list = read('components/ConversationTranscriptList');
const messages = read('models/ConversationMessages');
const jump = host.slice(host.indexOf('private jumpHost()'), host.indexOf('private jumpToEdgeMark('));
const welcome = messages.slice(messages.indexOf('  showWelcome():'), messages.indexOf('  private cloneMessageWithText('));
const Surface = new Function('ConversationFrame', 'return ' + stripTypeScriptTypes(
  'class Surface {\n' + jump + welcome + '\n}', { mode: 'transform' }))(ConversationFrame);

// Execute the List's real conditional mounts. Counting text occurrences would also count false branches.
const header = list.slice(list.indexOf('List({ scroller: this.reading.scroller }) {') +
  'List({ scroller: this.reading.scroller }) {'.length, list.indexOf('Repeat(this.lines)'));
const renderedPrefix = new Function('let count = 0;\n' +
  header.replace(/ListItem\(\) \{(?:[^\n}]*\}|\n[\s\S]*?\n      \})/g, 'count++;') + '\nreturn count;');
const line = (id, role = 'user', historical = false) => new ConversationLine(
  'message:' + (historical ? 'stretch:0:older:' : '') + id, { id, itemId: id, role, historical, at: 10 });

function fixture(t, kind = 'conversation', initial = '') {
  const frames = [], moves = [], reads = [], writes = [];
  const row = { kind, id: 'chat', machine: 'm', session: 'chat', data: () => ({}), readData: () => ({}) };
  const model = {
    selected: row, connected: true, profile: { manager: 'owner', id: 'test' }, timelineHighlights: false,
    scope: () => 'scope', target: () => row.id, connectionGeneration: () => 1, owns: () => true, isChat: () => true,
    captureView: () => ({ storageOwner: model, epoch: 1, valid: () => true,
      read: async () => writes.at(-1) ?? initial, write: async value => { writes.push(value); } }),
    transcriptHistory: () => 'live', transcriptHistoryReady: true, itemsAnchored: true, hasMoreMessages: false,
    questionReadsFor: () => ({ ids: [], since: 0 }), markQuestionAnswersRead: async ids => { reads.push(...ids); }
  };
  const feed = { hasLoaded: true, feedUnavailable: false, error: '', nextCursor: '' };
  const ui = Object.assign(new Surface(), {
    model, feed, mounted: true, active: true, viewingHistory: false, tailDisclosure: null, isCodexWaiting: () => false,
    environment: { reduceMotion: true, fontScale: 1 }, revisions: { selectedBranchId: '' },
    messages: { lineIndexCache: new TimelinePositionIndex(), linesPosVersion: 0, revisionVisibilityRevision: 1 },
    lines: [line('u1'), line('a1', 'assistant'), line('u2'), line('a2', 'assistant')]
  });
  const native = {
    y: 0, height: 44, attached: true, visibleId: '', prefix: () => renderedPrefix.call(ui),
    at: index => ui.lines[index - native.prefix()],
    layout(index) {
      native.visibleId = native.at(index)?.id;
      reader.firstVisibleIndex = index;
      reader.lastVisibleIndex = index;
    }
  };
  const context = {
    postFrameCallback: frame => frames.push(frame),
    getFrameNodeById(id) {
      return id === 'chat.line.' + native.visibleId ? { isAttached: () => native.attached } : undefined;
    }
  };
  const source = {
    model: () => model, feed: () => feed, feedKey: () => kind === 'conversation' ? 'feed' : '',
    active: () => ui.active, mounted: () => ui.mounted, environment: () => ui.environment, photoOpen: () => false,
    lines: () => ui.lines, linesPosVersion: () => ui.messages.linesPosVersion, lineIndexCache: () => ui.messages.lineIndexCache,
    admission: () => true, viewingHistory: () => ui.viewingHistory, showWelcome: () => ui.showWelcome(),
    searchHitId: () => '', decisionTool: () => undefined, hiddenProcessAnchors: () => new Map(),
    readingHeader: () => undefined, fieldFocused: () => false, takeReturnAnchor: () => undefined, resetReadingUI() {},
    getUIContext: () => context, availableWidth: () => 390, syncTimeline() {}
  };
  const reader = new ConversationTranscriptReading(source);
  reader.transcriptHeight = 420;
  ui.getUIContext = source.getUIContext;
  ui.reading = reader;
  const store = new TimelineHighlightsStore();
  Object.assign(reader.scroller, {
    scrollToIndex(index) { moves.push(native.at(index)?.id ?? 'outside'); },
    getItemRect() { return { y: native.y, height: native.height }; },
    isAtEnd: () => false, scrollEdge(edge) { moves.push(edge); }
  });
  reader.attachViewport();
  const frame = async () => {
    await new Promise(setImmediate);
    for (const callback of frames.splice(0)) callback.onFrame(0);
  };
  const settle = async () => {
    for (let i = 0; i < 80; i++) {
      await frame();
      if (!frames.length) return;
    }
    assert.fail('A missing or detached row cannot create an endless layout loop');
  };
  const open = async () => { reader.syncReading(); await settle(); };
  const choose = i => store.jumpToTurn(ui.jumpHost(), ui.lines[i].message.itemId, i, 0, ui.lines[i].id);
  t.after(() => {
    store.dispose();
    reader.clearSearchHighlight();
    reader.saveReading();
    reader.detachViewport();
    sharedDirectionReadingMemory.clear();
  });
  return { ui, feed, native, reader, moves, reads, writes, frame, settle, open, choose };
}

test('R20 loaded chat positions count only mounted ListItems before Repeat, including the first welcome-to-message transition', async t => {
  for (const kind of ['session', 'conversation']) {
    const s = fixture(t, kind);
    const rows = s.ui.lines;
    s.ui.lines = [];
    if (kind === 'conversation') assert.equal(s.native.prefix(), 3, 'empty chat actually mounts the welcome');
    s.ui.lines = rows;
    await s.open();
    assert.equal(s.native.prefix(), 2);
    assert.equal(s.reader.readingPrefix(), s.native.prefix());
    s.moves.length = 0;
    await s.choose(0);
    s.native.layout(s.native.prefix());
    await s.settle();
    assert.deepEqual(s.moves, ['message:u1']);
    assert.deepEqual(s.reads, ['u1']);
  }
});

test('R20 a saved Assistant anchor and a viewport read both use the actual mixed-list index', async t => {
  const s = fixture(t, 'conversation', JSON.stringify({ id: 'message:u1', atEnd: false, offset: -9 }));
  await s.open();
  const answer = s.native.prefix() + 1;
  s.native.layout(answer);
  s.reader.visibleRangeChanged(answer, answer);
  assert.deepEqual([s.moves, s.reads], [['message:u1'], ['u1']]);
});

test('R20 accepting a scroll command is not a read receipt until the chosen row is laid out', async t => {
  const s = fixture(t, 'session');
  await s.open();
  await s.choose(2);
  await s.frame();
  assert.equal(s.moves.at(-1), 'message:u2');
  assert.deepEqual(s.reads, []);
  s.native.layout(s.native.prefix() + 2);
  await s.settle();
  assert.deepEqual(s.reads, ['u2']);
  assert.equal(s.reader.lastManualAnchor.id, 'message:u2');
});

for (const [scenario, change] of [
  ['the target never enters the range', s => s.native.layout(s.native.prefix())],
  ['a recycled row has no height', s => { s.native.height = 0; }],
  ['the target is outside the viewport', s => { s.native.y = 422; }],
  ['the native row was detached', s => { s.native.attached = false; }],
  ['a different native row is attached', s => { s.native.visibleId = 'message:a1'; }],
  ['the original row was replaced', s => { s.ui.lines[2] = line('other'); }],
  ['a manual scroll supersedes the command', s => { s.reader.readingMotion++; }],
  ['the view selects a different history branch', s => { s.ui.revisions.selectedBranchId = 'other'; }],
  ['the list is replaced', s => { s.reader.detachViewport(); s.reader.attachViewport(); }]
]) {
  test('R20 no fabricated read or checkpoint when ' + scenario + ' during layout', async t => {
    const s = fixture(t, 'session');
    await s.open();
    await s.choose(2);
    await s.frame();
    s.native.layout(s.native.prefix() + 2);
    change(s);
    await s.settle();
    assert.deepEqual(s.reads, []);
    assert.equal(s.reader.lastManualAnchor, undefined);
  });
}

for (const sample of [false, true]) {
  test('R20 dragging on a historical leg preserves the live checkpoint, sampling=' + sample, async t => {
    const s = fixture(t, 'session');
    await s.open();
    s.reader.acceptLineJump(s.ui.lines[2]);
    s.ui.lines = [line('past', 'user', true), line('old-answer', 'assistant', true)];
    s.ui.messages.linesPosVersion++;
    s.native.layout(s.native.prefix());
    s.reader.scrollingByHand = true;
    if (sample) s.reader.sampleDragAnchor();
    s.reader.finishReadingMotion();
    s.reader.saveReading();
    assert.equal(JSON.parse(s.writes.at(-1)).id, 'message:u2');
    assert.equal(s.reader.lastManualAnchor.id, 'message:u2');
  });
}

test('R20 archived questions cannot write live receipts even if their IDs are reused in the new leg', async t => {
  const s = fixture(t, 'session');
  await s.open();
  s.ui.lines = [line('u1', 'user', true), line('a1', 'assistant', true)];
  const first = s.native.prefix();
  s.reader.visibleRangeChanged(first, first + 1);
  assert.deepEqual(s.reads, []);
});

test('R20 restoring a live checkpoint skips an older engine leg with the same raw item ID', async t => {
  const s = fixture(t, 'session', JSON.stringify({ id: 'message:u1', atEnd: false, history: 'live', offset: 0 }));
  s.ui.lines.unshift(line('u1', 'user', true));
  await s.open();
  assert.deepEqual(s.moves, ['message:u1']);
});

test('R20 a failed first feed cannot keep a ready transcript frozen while later updates arrive', async t => {
  const s = fixture(t);
  s.feed.hasLoaded = false;
  await s.open();
  assert.equal(s.reader.readingRestoring, true, 'a request still in flight may resolve the anchor');
  s.feed.error = 'failed';
  s.reader.timelinePositionChanged();
  await s.settle();
  assert.equal(s.reader.readingRestoring, false);
  s.moves.length = 0;
  s.reader.pinLatest();
  s.reader.followReading();
  await s.settle();
  assert.ok(s.moves.includes('bottom'));
});

test('R20 a failed feed still lets the transcript restore a known message', async t => {
  const s = fixture(t, 'conversation', JSON.stringify({ id: 'message:u2', atEnd: false, offset: -3 }));
  Object.assign(s.feed, { hasLoaded: false, error: 'failed' });
  await s.open();
  assert.deepEqual(s.moves, ['message:u2']);
  assert.equal(s.reader.readingRestoring, false);
});

test('R20 a missing feed anchor yields to a deliberate jump before feed retry completes', async t => {
  const s = fixture(t, 'conversation', JSON.stringify({ id: 'feed:old', atEnd: false, offset: -3 }));
  Object.assign(s.feed, { hasLoaded: false, error: 'failed' });
  await s.open();
  assert.equal(s.reader.readingRestoring, false);
  s.reader.acceptLineJump(s.ui.lines[2]);
  s.moves.length = 0;
  s.ui.lines.unshift(new ConversationLine('feed:old'));
  s.ui.messages.linesPosVersion++;
  Object.assign(s.feed, { hasLoaded: true, error: '' });
  s.reader.timelinePositionChanged();
  s.reader.retryReading();
  await s.settle();
  assert.deepEqual(s.moves, []);
  assert.equal(s.reader.lastManualAnchor.id, 'message:u2');
});

test('review P2-16: requestLineJump re-resolves a prepended row during confirm and records measured rect.y offset', async t => {
  const s = fixture(t, 'session');
  await s.open();
  s.native.y = -13;
  await s.choose(2);
  await s.frame(); // Dispatches scrollToIndex(prefix + 2)
  assert.equal(s.moves.at(-1), 'message:u2');
  // Two older rows prepend before the confirmation frame runs, shifting u2 from 2 to 4.
  s.ui.lines.unshift(line('u0a'), line('u0b'));
  s.ui.messages.linesPosVersion++;
  s.native.layout(s.native.prefix() + 4);
  await s.settle();
  assert.deepEqual(s.reads, ['u2']);
  assert.equal(s.reader.lastManualAnchor?.id, 'message:u2');
  assert.equal(s.reader.lastManualAnchor?.offset, -13);
});
