import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';
import { TimelinePositionIndex } from '../entry/src/main/ets/core/ConversationTimeline.ts';
import { findAdjacentUserTurnIndex } from '../entry/src/main/ets/core/ChatDiagnostics.ts';
import { sharedDirectionReadingMemory } from '../entry/src/main/ets/core/ConversationReading.ts';

// Use the complete reader, transcript reducer, model selection and scoped storage leases.
// Replace only the UI framework and native service boundaries in this host.
registerHooks({
  resolve(specifier, context, next) {
    const parent = context.parentURL || '';
    if (parent.endsWith('/TimelineHighlightsStore.ets')) {
      if (specifier === '../design/Strings' || specifier === '../platform/Haptics')
        return { url: 'reading:native', shortCircuit: true };
      return resolveArkTSImport(specifier, parent);
    }
    if (parent.endsWith('/ConversationTranscriptReading.ets') &&
        ['@kit.ArkUI', '../design/Motion', '../platform/NativeEnvironment', './AssistantFeed'].includes(specifier))
      return { url: 'reading:native', shortCircuit: true };
    if (parent.endsWith('/TranscriptModel.ets') && specifier === '../platform/LocalStore')
      return { url: 'client-boundary:../platform/LocalStore', shortCircuit: true };
    if (specifier.startsWith('.') && /\/(ConversationTranscriptReading|TranscriptModel|InteractionHistory)\.ets$/.test(parent))
      return resolveArkTSImport(specifier, parent);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'reading:native') return { format: 'module', shortCircuit: true, source:
      'export class FrameCallback {} export const UIContext={}, LengthMetrics={vp: n=>n}, Motion={}, NativeEnvironment={}, AssistantFeedModel={}, tr=k=>k, Haptics={tap(){}};' };
    return next(url, context);
  }
});
Object.assign(globalThis, {
  Edge: { Bottom: 'bottom', Top: 'top' }, ScrollAlign: { START: 'start', CENTER: 'center' },
  ScrollSource: { DRAG: 'drag' }, Scroller: class {}
});
const { ConversationTranscriptReading, ConversationLine, ConversationFrame } = await import('../entry/src/main/ets/models/ConversationTranscriptReading.ets');
const { TimelineHighlightsStore } = await import('../entry/src/main/ets/models/TimelineHighlightsStore.ets');
const source = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
const messagesSource = readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets', import.meta.url), 'utf8');
const jumps = [
  source.slice(source.indexOf('private jumpHost()'), source.indexOf('private jumpToEdgeMark(')),
  source.slice(source.indexOf('private jumpToCardLine('), source.indexOf('private openReplyCost(')),
  messagesSource.slice(messagesSource.indexOf('private diagnosticLines()'), messagesSource.indexOf('@Computed get firstUnreadLineId')),
  messagesSource.slice(messagesSource.indexOf('jumpToUserTurn('), messagesSource.indexOf('isCodexWaiting():'))
];
const JumpHost = new Function('ConversationFrame', 'ScrollAlign', 'Haptics', 'findAdjacentUserTurnIndex',
  'return ' + stripTypeScriptTypes('class JumpHost {' + jumps.join('\n') + '}')
)(ConversationFrame, ScrollAlign, { tap() {} }, findAdjacentUserTurnIndex);
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function page(first, last, history) {
  const items = Array.from({ length: last - first + 1 }, (_, index) => {
    const seq = first + index;
    return { id: 'item-' + seq, seq, role: seq % 2 ? 'user' : 'assistant', kind: 'text', text: 'Message ' + seq };
  });
  return { items, history, has_more: first > 1, to_seq: last };
}

async function fixture(t) {
  const model = new ClientModel(), frames = [], moves = [], before = [];
  model.profile = Object.assign(new HubProfile('workspace'), { manager: 'personal' });
  model.connected = true;
  const index = new TimelinePositionIndex(), hidden = new Map();
  let lines = [], version = 0, reader, hit, nativeId;
  const syncTimeline = () => {
    lines = model.messages.map(message => new ConversationLine(message.id, message));
    version++;
    reader.pinLatest();
    reader.followReading();
  };
  const host = {
    model: () => model, lines: () => lines, linesPosVersion: () => version, lineIndexCache: () => index,
    hiddenProcessAnchors: () => hidden, active: () => true, mounted: () => true, admission: () => true,
    getUIContext: () => ({
      postFrameCallback: callback => frames.push(callback),
      getFrameNodeById: id => id === nativeId ? { isAttached: () => true } : undefined
    }),
    environment: () => ({ fontScale: 1, keyboardHeightPx: 0, reduceMotion: true }), feed: () => ({ nextCursor: '', error: '' }),
    searchHitId: () => hit, decisionTool: () => undefined, takeReturnAnchor: () => undefined,
    photoOpen: () => false, showWelcome: () => false, fieldFocused: () => false, readingHeader: () => undefined,
    availableWidth: () => 390, resetReadingUI() {}, syncTimeline
  };
  function mount() {
    reader = new ConversationTranscriptReading(host);
    nativeId = undefined;
    reader.transcriptHeight = 600;
    Object.assign(reader.scroller, {
      getItemRect: () => ({ y: -17, height: 58 }), isAtEnd: () => false,
      scrollEdge: edge => moves.push(edge),
      scrollToIndex: (position, smooth, align, options) => {
        const row = lines[position - 2]; // Notice and history precede loaded rows.
        moves.push([row?.readingId, align, options?.extraOffset]);
        reader.firstVisibleIndex = reader.lastVisibleIndex = position;
        nativeId = 'chat.line.' + row?.id;
      }
    });
    reader.attachViewport();
  }
  mount();
  t.after(async () => {
    reader.clearSearchHighlight();
    reader.saveReading();
    reader.detachViewport();
    await model.closeTranscript();
    stopClientTimers(model);
    sharedDirectionReadingMemory.clear();
  });
  async function settle() {
    for (let n = 0; n < 18; n++) {
      await new Promise(setImmediate);
      if (!frames.length) return;
      for (const frame of frames.splice(0)) frame.onFrame(0);
    }
    assert.fail('Restoring a checkpoint must not loop over history pages');
  }
  async function open(id, first = 1, options = {}) {
    const { history = 'log-A', older, machine = 'desktop', floor, offline } = options;
    hit = options.hit || '';
    const row = Object.assign(new ResourceRow(id, id, 'session'), {
      machine, session: id, state: 'idle', raw: JSON.stringify({ clear_floor_seq: floor })
    });
    await model.select(row, false);
    model.connected = !offline;
    if (offline) {
      const cached = page(first, first + 79, history);
      await model.local.put('transcript:' + model.target(), JSON.stringify({
        items: cached.items, history: history || undefined, covered: cached.to_seq, loadedOnce: true, hasMore: cached.has_more
      }));
      moves.length = 0;
      reader.syncReading();
      await model.loadChat(row);
      syncTimeline();
      reader.timelinePositionChanged();
      return settle();
    }
    const repo = model.repository = {
      transport: { send() {} },
      async call(path) {
        const cursor = Number(new URLSearchParams(path.split('?')[1]).get('before_seq'));
        if (!cursor) return page(first, first + 79, history);
        before.push(cursor);
        if (older) return older(cursor);
        return page(Math.max(1, cursor - 40), cursor - 1, history);
      }
    };
    model.transcript = new TranscriptModel(row, repo, model.local, model.target(), (items, more, ready) => {
      model.hasMoreMessages = more;
      model.transcriptHistoryReady = ready;
      model.publishTranscript(items, false, !more, true);
      syncTimeline();
      reader.timelinePositionChanged();
    }, error => { throw error; }, undefined, undefined, false, { autoRetry: false });
    moves.length = 0;
    reader.syncReading();
    await model.transcript.latest();
    await settle();
  }
  function browse(seq, settleGesture = true) {
    const i = lines.findIndex(line => line.readingId === 'message:item-' + seq);
    assert.ok(i >= 0, 'The requested message must be visible in this page');
    reader.userScroll(-240, ScrollSource.DRAG);
    reader.visibleRangeChanged(i + reader.readingPrefix(), i + reader.readingPrefix() + 5);
    if (settleGesture) reader.finishScroll();
    else reader.sampleDragAnchor();
    assert.equal(reader.lastManualAnchor?.id, 'message:item-' + seq);
  }
  async function reopen(first, options) {
    reader.clearSearchHighlight();
    reader.saveReading();
    reader.detachViewport();
    await settle();
    sharedDirectionReadingMemory.clear();
    mount();
    await open('A', first, options);
  }
  async function jump(seq, via = 'scrub') {
    const store = new TimelineHighlightsStore();
    const ui = Object.assign(new JumpHost(), {
      model, lines, reading: reader, mounted: true, active: true, syncTimeline, getUIContext: host.getUIContext,
      environment: { reduceMotion: true }, revisions: { selectedBranchId: '' },
      messages: { lineIndexCache: index, linesPosVersion: version, revisionVisibilityRevision: 1 }
    });
    const at = lines.findIndex(line => line.readingId === 'message:item-' + seq);
    assert.ok(at >= 0);
    try {
      if (via === 'context') ui.jumpToCardLine(lines[at].id);
      else if (via === 'turn') ui.jumpToUserTurn(1);
      else await store.jumpToTurn(ui.jumpHost(), lines[at].message.itemId, at, seq, lines[at].id);
      await settle();
    } finally {
      store.dispose();
    }
  }
  await open('A', 11);
  assert.equal(moves.at(-1), 'bottom', 'A first visit follows the newest row');
  browse(37);
  return { model, get reader() { return reader; }, moves, before, open, reopen, settle, browse, jump };
}

const landing = ['message:item-37', 'start', 17];

test('B24 a session switch restores the chosen message and offset despite prepends to A', async t => {
  const f = await fixture(t);
  await f.open('B');
  assert.equal(f.moves.at(-1), 'bottom');
  await f.open('A');
  assert.deepEqual(f.moves.at(-1), landing);
  assert.equal(f.moves.includes('bottom'), false, 'The native list must not flash its tail while restoring');
  assert.equal(f.reader.atEnd, false);
});

test('B24 a rebuilt session seeks its saved line across earlier pages without jumping to the tail', async t => {
  const f = await fixture(t);
  await f.reopen(104);
  assert.deepEqual(f.before, [104, 64]);
  assert.deepEqual(f.moves.at(-1), landing);
  assert.equal(f.moves.includes('bottom'), false);
});

test('B24 failed history recovery keeps the saved line for an explicit retry', async t => {
  const f = await fixture(t);
  await f.reopen(64, { older(cursor) {
    if (f.before.length === 1) throw new Error('interrupted history page');
    return page(24, cursor - 1, 'log-A');
  } });
  assert.equal(f.reader.readingFailed, true);
  assert.equal(f.moves.includes('bottom'), false);
  f.reader.retryReading();
  await f.settle();
  assert.deepEqual(f.before, [64, 64]);
  assert.deepEqual(f.moves.at(-1), landing);
});

test('B24 an explicit latest action retires the checkpoint before reopening a session', async t => {
  const f = await fixture(t);
  f.reader.jumpToLatest();
  await f.reopen(104);
  assert.deepEqual(f.before, []);
  assert.equal(f.moves.at(-1), 'bottom');
});

test('B24 a checkpoint cannot cross machines or history replacements with reused message IDs', async t => {
  const f = await fixture(t);
  await f.reopen(11, { machine: 'other' });
  assert.equal(f.moves.at(-1), 'bottom');
  await f.reopen(11, { history: 'log-B' });
  assert.equal(f.moves.at(-1), 'bottom');
  assert.deepEqual(f.before, []);
});

test('B24 loading an earlier page while parked preserves the visible message and offset', async t => {
  const f = await fixture(t);
  f.moves.length = 0;
  await f.reader.loadEarlier(false);
  await f.settle();
  assert.deepEqual(f.before, [11]);
  assert.deepEqual(f.moves.at(-1), landing);
  assert.equal(f.moves.includes('bottom'), false);
});

test('B24 a new gesture owns the checkpoint even when an earlier page arrives late', async t => {
  const f = await fixture(t);
  const pending = Promise.withResolvers();
  await f.reopen(104, { older: () => pending.promise });
  try {
    f.browse(123);
  } finally {
    pending.resolve(page(24, 103, 'log-A'));
    await f.settle();
  }
  assert.deepEqual(f.before, [104]);
  assert.equal(f.moves.includes('bottom'), false);
  assert.equal(f.moves.some(move => move[0] === landing[0]), false);
  await f.reopen(104);
  assert.deepEqual(f.moves.at(-1), ['message:item-123', 'start', 17]);
});

test('B24 a temporary checkpoint read error cannot erase an unread session position on exit', async t => {
  const f = await fixture(t), get = f.model.local.get.bind(f.model.local);
  f.model.local.get = async key => {
    if (key.includes(':reading:')) {
      f.model.local.get = get;
      throw new Error('view data unavailable');
    }
    return get(key);
  };
  await f.reopen(11);
  assert.equal(f.reader.readingFailed, true);
  await f.reopen(11);
  assert.deepEqual(f.moves.at(-1), landing);
});

test('B24 four backward fills park a distant anchor until the user retries', async t => {
  const f = await fixture(t);
  await f.reopen(240);
  assert.deepEqual(f.before, [240, 200, 160, 120]);
  assert.equal(f.reader.readingFailed, true);
  assert.equal(f.moves.includes('bottom'), false);
  f.reader.retryReading();
  await f.settle();
  assert.deepEqual(f.before, [240, 200, 160, 120, 80, 40]);
  assert.deepEqual(f.moves.at(-1), landing);
});

test('B24 search opens the requested item and cannot erase a previous reading position', async t => {
  const f = await fixture(t);
  await f.reopen(11, { hit: 'item-58' });
  assert.deepEqual(f.moves.at(-1), ['message:item-58', 'center', undefined]);
  assert.equal(f.moves.includes('bottom'), false);
  await f.reopen(11);
  assert.deepEqual(f.moves.at(-1), landing);
});

test('B24 a clear boundary invalidates even a warm checkpoint with a reused message ID', async t => {
  const f = await fixture(t);
  await f.open('B');
  await f.open('A', 11, { floor: 5 });
  assert.equal(f.moves.at(-1), 'bottom');
  assert.deepEqual(f.before, []);
});

test('B24 offline recovery preserves the cached version and refuses IDs from a new history', async t => {
  const f = await fixture(t);
  await f.reopen(11, { offline: true });
  assert.equal(f.model.transcriptHistory(), 'log-A');
  assert.deepEqual(f.moves.at(-1), landing);
  await f.reopen(11, { offline: true, history: 'log-B' });
  assert.equal(f.model.transcriptHistory(), 'log-B');
  assert.equal(f.moves.at(-1), 'bottom');
});

test('B24 a legacy cache without a history ID remains readable offline', async t => {
  const f = await fixture(t);
  await f.reopen(11, { offline: true, history: '' });
  assert.equal(f.model.transcriptHistory(), '');
  assert.equal(f.model.messages.length, 80);
  assert.deepEqual(f.before, []);
});

test('B24 a replacement native List in the same host reattaches at the manual reading line', async t => {
  const f = await fixture(t);
  f.moves.length = 0;
  f.reader.detachViewport();
  f.reader.attachViewport();
  await f.settle();
  assert.deepEqual(f.moves.at(-1), landing);
  assert.equal(f.moves.includes('bottom'), false);
});

test('B24 a deliberate earlier-page jump becomes the next reading checkpoint', async t => {
  const f = await fixture(t);
  await f.reader.loadEarlier(true);
  await f.settle();
  const chosen = f.moves.at(-1);
  assert.equal(chosen[0], 'message:item-9');
  await f.reopen(1);
  assert.deepEqual(f.moves.at(-1), chosen);
});

test('B24 an interrupted storage write still restores A from scoped memory without leaking to another manager', async t => {
  const f = await fixture(t), write = f.model.local.put.bind(f.model.local);
  f.model.local.put = async (key, ...args) => {
    if (key.includes(':reading:')) throw new Error('full');
    return write(key, ...args);
  };
  f.model.profile.manager = 'work';
  await f.open('A', 11);
  assert.equal(f.moves.at(-1), 'bottom');
  f.model.profile.manager = 'personal';
  await f.open('A', 11);
  assert.deepEqual(f.moves.at(-1), landing);
});

test('B24 a forgotten storage epoch cannot claim the next pairing’s session', async t => {
  const f = await fixture(t);
  await f.open('B');
  const local = f.model.local;
  local.revision = () => 1;
  local.accepts = (_key, epoch) => epoch === 1;
  await local.purgeHub(f.model.profile.id);
  await f.open('A', 11);
  assert.equal(f.moves.at(-1), 'bottom');
  assert.deepEqual(f.before, []);
});

test('B24 a warm return uses its scoped checkpoint while disk reads are unavailable', async t => {
  const f = await fixture(t);
  await f.open('B');
  const get = f.model.local.get.bind(f.model.local);
  f.model.local.get = async key => {
    if (key.includes(':reading:')) throw new Error('view data unavailable');
    return get(key);
  };
  await f.open('A', 11);
  assert.deepEqual(f.moves.at(-1), landing);
  assert.equal(f.reader.readingFailed, false);
});

test('B24 a delayed local checkpoint cannot undo fresh input during the first frame', async t => {
  const f = await fixture(t), pending = Promise.withResolvers(), get = f.model.local.get.bind(f.model.local);
  f.model.local.get = async key => {
    if (key.includes(':reading:')) {
      f.model.local.get = get;
      await pending.promise;
    }
    return get(key);
  };
  await f.reopen(11);
  try {
    f.browse(53);
  } finally {
    pending.resolve();
    await f.settle();
  }
  assert.deepEqual(f.moves, []);
  await f.reopen(11);
  assert.deepEqual(f.moves.at(-1), ['message:item-53', 'start', 17]);
});

test('B24 leaving during a drag saves the measured line even before scroll-stop', async t => {
  const f = await fixture(t);
  f.browse(26, false);
  await f.reopen(11);
  assert.deepEqual(f.moves.at(-1), ['message:item-26', 'start', 17]);
});

test('B24 scrub accepted by the native list wins over a late saved-position page', async t => {
  const f = await fixture(t), pending = Promise.withResolvers();
  await f.reopen(104, { older: () => pending.promise });
  try {
    await f.jump(123);
    assert.equal(f.moves.at(-1)?.[0], 'message:item-123');
  } finally {
    pending.resolve(page(24, 103, 'log-A'));
    await f.settle();
  }
  assert.equal(f.moves.at(-1)?.[0], 'message:item-123');
  await f.reopen(104);
  assert.equal(f.moves.at(-1)?.[0], 'message:item-123');
});

test('B24 scrub rejected by a detached list cannot consume the saved-position page', async t => {
  const f = await fixture(t), pending = Promise.withResolvers();
  await f.reopen(104, { older: () => pending.promise });
  const scroll = f.reader.scroller.scrollToIndex;
  f.reader.scroller.scrollToIndex = () => { throw new Error('detached'); };
  try { await f.jump(123); }
  finally {
    f.reader.scroller.scrollToIndex = scroll;
    pending.resolve(page(24, 103, 'log-A'));
    await f.settle();
  }
  assert.deepEqual(f.moves.at(-1), landing);
});

test('B24 scrub updates the checkpoint when accepted after an ordinary scroll', async t => {
  const f = await fixture(t);
  await f.jump(59);
  assert.equal(f.moves.at(-1)?.[0], 'message:item-59');
  await f.reopen(11);
  assert.equal(f.moves.at(-1)?.[0], 'message:item-59');
});

for (const via of ['context', 'turn']) {
  test('B24 explicit ' + via + ' jump supersedes an earlier restore only after the list accepts it', async t => {
    const f = await fixture(t), pending = Promise.withResolvers();
    await f.reopen(104, { older: () => pending.promise });
    try {
      await f.jump(105, via);
      assert.equal(f.moves.at(-1)?.[0], 'message:item-105');
    } finally {
      pending.resolve(page(24, 103, 'log-A'));
      await f.settle();
    }
    assert.equal(f.moves.at(-1)?.[0], 'message:item-105');
    await f.reopen(104);
    assert.equal(f.moves.at(-1)?.[0], 'message:item-105');
    assert.deepEqual(f.moves.at(-1), ['message:item-105', 'start', 17], 'measured offset must survive reopen for ' + via);
  });

  test('review P2-16: explicit ' + via + ' jump never commits checkpoint when target row fails to enter viewport', async t => {
    const f = await fixture(t), pending = Promise.withResolvers();
    await f.reopen(104, { older: () => pending.promise });
    const origScroll = f.reader.scroller.scrollToIndex;
    f.reader.scroller.scrollToIndex = (position, _smooth, align) => {
      // Simulate scroll accepted without laying out target in viewport.
      f.moves.push(['ignored', align, position]);
    };
    try {
      await f.jump(105, via);
      assert.equal(f.reader.lastManualAnchor?.id, 'message:item-37');
      assert.equal(f.moves.at(-1)?.[1], via === 'context' ? 'center' : 'start');
    } finally {
      f.reader.scroller.scrollToIndex = origScroll;
      pending.resolve(page(24, 103, 'log-A'));
      await f.settle();
    }
    assert.deepEqual(f.moves.at(-1), landing, 'unconfirmed ' + via + ' jump must not cancel the pending restore');
  });
}
