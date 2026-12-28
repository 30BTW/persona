import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/harmony/entry/src/main/ets/core/') && specifier.startsWith('./') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.includes('/harmony/entry/src/main/ets/models/') && specifier.startsWith('../core/') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.includes('/harmony/entry/src/main/ets/models/') && specifier.startsWith('./') && !specifier.endsWith('.ets') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { ArrayDataSource } = await import('../entry/src/main/ets/models/ArrayDataSource.ets');
const {
  BoundedDetailMemoCache,
  DEFAULT_DETAIL_MEMO_CAPACITY,
  KnowledgeDetailRenderCache,
  TodoCalendarAgendaIndex,
  TodoCalendarEventsIndex,
  buildTodoCalendarAgendaIndex,
  buildTodoCalendarEventsIndex,
  computeHistoryVirtualEntryKey,
  computeMinutesDebatesSignature,
  computeMinutesSignature,
  computeTranscriptSignature,
  findHistoryVirtualEntryIndex,
  flattenHistoryDayGroups,
  hashNumberFingerprint
} = await import('../entry/src/main/ets/core/WorkspaceRenderCache.ts');
const {
  buildTranscriptView,
  filterTranscriptBookmarks,
  findTranscriptMatches
} = await import('../entry/src/main/ets/core/TranscriptSearch.ts');
const { parseRecordingMinutesCitations } = await import('../entry/src/main/ets/core/RecordingArtifacts.ts');
const { parseMinutesDebates } = await import('../entry/src/main/ets/core/MinutesDebates.ts');
const { calendarEventsForDay, dayStartMs } = await import('../entry/src/main/ets/core/TodoCalendarDayCard.ts');
const { localCalendarDayKey } = await import('../entry/src/main/ets/core/TimeRule.ts');

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');

function dayKeyOf(ms) {
  const d = new Date(ms);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

function makeDetail(seed, segCount = 5) {
  const segments = [];
  for (let i = 0; i < segCount; i++) {
    segments.push({ start: i * 15, speaker: i % 2 === 0 ? 'Alice' : 'Bob', text: `${seed} line ${i}` });
  }
  return {
    meta: {
      started_at: '2026-12-28T10:00:00Z',
      trimmed_at: '',
      bookmarks: [{ at: 30, label: `${seed} key point` }]
    },
    segments,
    minutes: {
      markdown: `# ${seed} minutes\n\nSummary body`,
      version: 1,
      materials_truncated: false,
      points: [{ text: `${seed} point 1` }],
      decisions: [{ text: `${seed} decision 1` }],
      actions: [{ id: 'a1', what: `${seed} action 1` }],
      open: [{ text: `${seed} open 1` }],
      debates: [
        {
          question: `Should ${seed} ship?`,
          status: 'open',
          at: 45,
          positions: [
            { stance: 'Ship now', at: 46, who: 'Alice' },
            { stance: 'Wait a day', at: 50, who: 'Bob' }
          ]
        }
      ]
    }
  };
}

test('WorkspaceRenderCache.ts stays strictly pure TS without ArkUI or any/unknown types', () => {
  const src = readEts('core/WorkspaceRenderCache.ts');
  const code = src.replace(/\/\*[\s\S]*?\*\//g, '').replace(/\/\/[^\n]*/g, '');
  assert.doesNotMatch(code, /@kit\./);
  assert.doesNotMatch(code, /@ohos\./);
  assert.doesNotMatch(code, /\bArkUI\b/);
  assert.doesNotMatch(code, /:\s*(any|unknown)\b/);
  assert.equal(DEFAULT_DETAIL_MEMO_CAPACITY, 4);
});

test('DualHashState.feedNumber preserves full IEEE-754 precision without 2^32 aliasing or fractional rounding', () => {
  const baseMs = 1700000000000;
  assert.notEqual(
    hashNumberFingerprint(baseMs),
    hashNumberFingerprint(baseMs + 4294967296),
    'epoch-ms timestamps differing by 2^32 must not alias'
  );
  assert.notEqual(
    hashNumberFingerprint(0.0000001),
    hashNumberFingerprint(0.0000002),
    'sub-1e-6 fractions must not round to the same hash'
  );
  assert.equal(hashNumberFingerprint(-0), hashNumberFingerprint(0), '-0 normalizes to +0');
  assert.notEqual(hashNumberFingerprint(Number.POSITIVE_INFINITY), hashNumberFingerprint(Number.NEGATIVE_INFINITY));
  assert.notEqual(hashNumberFingerprint(Number.NaN), hashNumberFingerprint(0));
});

test('KnowledgeDetailRenderCache memoizes transcriptView, shownRows, minutesParsed, minutesDebates, and transcriptMatches across repeated calls and invalidates on mutation or ref change', () => {
  const cache = new KnowledgeDetailRenderCache(4);
  const detail = makeDetail('alpha', 20);

  let tvCalls = 0;
  let bmFilterCalls = 0;
  let mpCalls = 0;
  let mdCalls = 0;
  let tmCalls = 0;

  // Simulate 11x transcriptView, 10x minutesParsed, 4x minutesDebates in one build()
  let firstTv = null;
  for (let i = 0; i < 11; i++) {
    const tv = cache.getTranscriptView(detail, (d) => { tvCalls++; return buildTranscriptView(d); });
    if (i === 0) firstTv = tv;
    else assert.strictEqual(tv, firstTv, 'repeated transcriptView returns cached object');
  }
  assert.equal(tvCalls, 1);
  assert.equal(cache.transcriptStats().hits, 10);
  assert.equal(cache.transcriptStats().misses, 1);

  // Bookmarks-only shownRows caches filtered array across 3x build reads
  let firstBm = null;
  for (let i = 0; i < 3; i++) {
    const bm = cache.getTranscriptShownRows(
      detail,
      true,
      (d) => { tvCalls++; return buildTranscriptView(d); },
      (v) => v.rows,
      (rows) => { bmFilterCalls++; return filterTranscriptBookmarks(rows); }
    );
    if (i === 0) firstBm = bm;
    else assert.strictEqual(bm, firstBm, 'bookmarks-only array is memoized across repeated reads');
  }
  assert.equal(bmFilterCalls, 1);
  assert.equal(tvCalls, 1, 'getTranscriptShownRows reuses already-cached transcriptView');
  assert.equal(firstBm.length, 1);

  let firstMp = null;
  for (let i = 0; i < 10; i++) {
    const mp = cache.getMinutesParsed(detail, (d) => { mpCalls++; return parseRecordingMinutesCitations(d.minutes); });
    if (i === 0) firstMp = mp;
    else assert.strictEqual(mp, firstMp, 'repeated minutesParsed returns cached object');
  }
  assert.equal(mpCalls, 1);
  assert.equal(cache.minutesStats().hits, 9);

  let firstMd = null;
  for (let i = 0; i < 4; i++) {
    const md = cache.getMinutesDebates(detail, (d) => { mdCalls++; return parseMinutesDebates(d.minutes.debates, d.minutes.decisions.length); });
    if (i === 0) firstMd = md;
    else assert.strictEqual(md, firstMd, 'repeated minutesDebates returns cached array');
  }
  assert.equal(mdCalls, 1);
  assert.equal(cache.debatesStats().hits, 3);

  // Memoized transcript matches + O(1) matchIds set
  for (let i = 0; i < 20; i++) {
    const res = cache.getTranscriptMatches(
      detail,
      'line 3',
      false,
      'Bookmark',
      (d) => { tvCalls++; return buildTranscriptView(d); },
      (view) => { tmCalls++; return findTranscriptMatches(view.rows, 'line 3', 'Bookmark', false); },
      (r) => r.id
    );
    assert.equal(res.matches.length, 1);
    assert.equal(res.matchIds.has(res.matches[0].id), true);
  }
  assert.equal(tmCalls, 1);

  // Length-prefixed bookmarkLabel prevents delimiter collision between ('a|b', 'c') and ('a', 'b|c')
  let delimCalls = 0;
  cache.getTranscriptMatches(detail, 'c', false, 'a|b', (d) => buildTranscriptView(d), () => { delimCalls++; return []; }, (r) => r.id);
  cache.getTranscriptMatches(detail, 'b|c', false, 'a', (d) => buildTranscriptView(d), () => { delimCalls++; return []; }, (r) => r.id);
  assert.equal(delimCalls, 2, 'length-prefixed bookmarkLabel prevents query/label collision');

  // In-place mutation of transcript segment text MUST invalidate transcriptView & transcriptMatches!
  detail.segments[3].text = 'alpha updated line three';
  const tvAfterMut = cache.getTranscriptView(detail, (d) => { tvCalls++; return buildTranscriptView(d); });
  assert.equal(tvCalls, 2);
  assert.notStrictEqual(tvAfterMut, firstTv);
  assert.ok(tvAfterMut.rows.some((r) => r.text === 'alpha updated line three'));

  const tmAfterMut = cache.getTranscriptMatches(
    detail,
    'line 3',
    false,
    'Bookmark',
    (d) => { tvCalls++; return buildTranscriptView(d); },
    (view) => { tmCalls++; return findTranscriptMatches(view.rows, 'line 3', 'Bookmark', false); },
    (r) => r.id
  );
  assert.equal(tmCalls, 2);
  assert.equal(tmAfterMut.matches.length, 0);

  // In-place mutation of meta.trimmed_at MUST invalidate transcriptView!
  detail.meta.trimmed_at = '2026-12-28T12:00:00Z';
  const tvTrimmed = cache.getTranscriptView(detail, (d) => { tvCalls++; return buildTranscriptView(d); });
  assert.equal(tvCalls, 3);
  assert.equal(tvTrimmed.segmentCount, 0);
  assert.equal(tvTrimmed.rows.length, 1, 'retained bookmark stays visible');

  // In-place mutation of minutes markdown/flags MUST invalidate minutesParsed!
  detail.minutes.markdown = '# alpha minutes v2';
  detail.minutes.materials_truncated = true;
  const mpAfterMut = cache.getMinutesParsed(detail, (d) => { mpCalls++; return parseRecordingMinutesCitations(d.minutes); });
  assert.equal(mpCalls, 2);
  assert.equal(mpAfterMut.materialsTruncated, true);
  assert.equal(mpAfterMut.markdown, '# alpha minutes v2');

  // In-place mutation of debates or decisions count MUST invalidate minutesDebates!
  detail.minutes.debates[0].status = 'settled';
  detail.minutes.debates[0].outcome = { text: 'Shipped', at: 60, decision: 0 };
  const mdAfterMut = cache.getMinutesDebates(detail, (d) => { mdCalls++; return parseMinutesDebates(d.minutes.debates, d.minutes.decisions.length); });
  assert.equal(mdCalls, 2);
  assert.equal(mdAfterMut[0].status, 'settled');
  assert.equal(mdAfterMut[0].outcome?.decision, 0);

  // New detail reference always recomputes cleanly and never collides
  const detail2 = makeDetail('beta', 4);
  const tv2 = cache.getTranscriptView(detail2, (d) => { tvCalls++; return buildTranscriptView(d); });
  assert.equal(tvCalls, 4);
  assert.equal(tv2.segmentCount, 4);
  assert.notEqual(computeTranscriptSignature(detail), computeTranscriptSignature(detail2));
  assert.notEqual(computeMinutesSignature(detail), computeMinutesSignature(detail2));
  assert.notEqual(computeMinutesDebatesSignature(detail), computeMinutesDebatesSignature(detail2));
});

test('P1 #1: rendering 1,000 transcript rows during search computes transcript signature O(1) times and match jumps disable smooth animation', () => {
  const cache = new KnowledgeDetailRenderCache(4);
  const detail = makeDetail('mega', 1000);

  // Container computes shownRows + matchIds ONCE via @Computed / cache, then renders all 1,000 rows using matchIds.has(id)
  const shownRows = cache.getTranscriptShownRows(
    detail,
    false,
    (d) => buildTranscriptView(d),
    (v) => v.rows,
    (rows) => filterTranscriptBookmarks(rows)
  );
  const { matches, matchIds } = cache.getTranscriptMatches(
    detail,
    'line 50',
    false,
    'Bookmark',
    (d) => buildTranscriptView(d),
    (view) => findTranscriptMatches(view.rows, 'line 50', 'Bookmark', false),
    (r) => r.id
  );
  assert.equal(shownRows.length, 1001);
  assert.ok(matches.length >= 11);

  const sigCountBeforeRows = cache.transcriptSignatureCount();
  let highlighted = 0;
  for (let i = 0; i < shownRows.length; i++) {
    if (matchIds.has(shownRows[i].id)) highlighted++;
  }
  assert.equal(highlighted, matches.length);
  assert.equal(cache.transcriptSignatureCount(), sigCountBeforeRows, 'row rendering performs 0 transcript signature hashes across 1,000+ rows');
  assert.ok(sigCountBeforeRows <= 2, `expected O(1) signature computations per render, got ${sigCountBeforeRows}`);

  // Match jumps unconditionally pass smooth = false so manual scrolling can never trigger animated layout across intervening rows
  const kbSrc = readEts('components/KnowledgeWorkspacePage.ets');
  assert.match(kbSrc, /this\.transcriptScroller\.scrollToIndex\(idx, false, ScrollAlign\.CENTER\)/);
  assert.doesNotMatch(kbSrc, /transcriptLastJumpIndex/);
});

test('BoundedDetailMemoCache enforces strict LRU capacity of 4 and clears completely', () => {
  const cache = new BoundedDetailMemoCache(4);
  const objs = [0, 1, 2, 3, 4, 5].map((i) => ({ id: i }));
  let computes = 0;

  for (let i = 0; i < 4; i++) {
    assert.equal(cache.getOrCompute(objs[i], `s${i}`, () => ++computes), i + 1);
  }
  assert.equal(cache.size(), 4);

  // Touch obj[0] so obj[1] becomes LRU
  assert.equal(cache.getOrCompute(objs[0], 's0', () => ++computes), 1);
  assert.equal(computes, 4);

  // Insert obj[4]: evicts obj[1]
  assert.equal(cache.getOrCompute(objs[4], 's4', () => ++computes), 5);
  assert.equal(cache.size(), 4);

  // obj[0] still cached; obj[1] evicted
  assert.equal(cache.getOrCompute(objs[0], 's0', () => ++computes), 1);
  assert.equal(computes, 5);
  assert.equal(cache.getOrCompute(objs[1], 's1', () => ++computes), 6);
  assert.equal(computes, 6);
  assert.equal(cache.size(), 4);

  cache.clear();
  assert.equal(cache.size(), 0);
});

test('TodoCalendarAgendaIndex & TodoCalendarEventsIndex scan todos and events ONCE total across 42 month cells + 175 weekly timeline cells and preserve [multi, single] tie order', () => {
  const baseDay = new Date(2026, 11, 15, 0, 0, 0, 0).getTime();
  const day15_09 = new Date(2026, 11, 15, 9, 30, 0, 0).getTime();
  const day15_14 = new Date(2026, 11, 15, 14, 0, 0, 0).getTime();
  const day16_allDay = new Date(2026, 11, 16, 0, 0, 0, 0).getTime();

  const items = [
    { id: 't1', title: 'Morning sync', due: day15_09, dueAt: '2026-12-15T09:30:00', done: false },
    { id: 't2', title: 'All day task', due: baseDay, dueAt: '', done: false },
    { id: 't3', title: 'Afternoon review', due: day15_14, dueAt: '2026-12-15T14:00:00', done: true },
    { id: 't4', title: 'Tomorrow chore', due: day16_allDay, dueAt: '', done: false }
  ];
  // Pad to 100 todos so any per-cell rescanning would be unmistakably visible
  for (let i = 4; i < 100; i++) {
    const d = new Date(2026, 11, 1 + (i % 28), 8 + (i % 10), 0, 0, 0).getTime();
    items.push({ id: `pad-${i}`, title: `Task ${i}`, due: d, dueAt: `2026-12-${String(1 + (i % 28)).padStart(2, '0')}T08:00:00`, done: false });
  }

  let todoDueReads = 0;
  let todoTitleReads = 0;
  const agendaIndex = buildTodoCalendarAgendaIndex(
    items,
    'Asia/Shanghai',
    dayKeyOf,
    (t) => { todoDueReads++; return t.due; },
    (t) => t.dueAt,
    (t) => t.done,
    (t) => { todoTitleReads++; return t.title; }
  );
  assert.ok(agendaIndex instanceof TodoCalendarAgendaIndex);
  assert.equal(agendaIndex.scannedTodoCount(), 100);
  const dueReadsAfterBuild = todoDueReads;
  const titleReadsAfterBuild = todoTitleReads;

  // Query all 42 month cells (x 4 reads = 168) + all 7x25 = 175 weekly timeline cells -> ZERO additional todo scans!
  for (let d = 0; d < 42; d++) {
    const dayMs = new Date(2026, 11, 1 + d).getTime();
    for (let rep = 0; rep < 4; rep++) agendaIndex.forDay(dayMs);
  }
  for (let d = 0; d < 7; d++) {
    const dayMs = new Date(2026, 11, 14 + d).getTime();
    for (let h = -1; h < 24; h++) agendaIndex.forDayHour(dayMs, h);
  }
  assert.equal(todoDueReads, dueReadsAfterBuild, '175 weekly + 168 month lookups trigger 0 extra todo due reads (1 scan total, not 175)');
  assert.equal(todoTitleReads, titleReadsAfterBuild, '175 weekly + 168 month lookups trigger 0 extra todo title reads');

  // Verify exact day and hour ordering (all-day first, then timed ascending)
  const day15Ids = agendaIndex.forDay(baseDay).map((t) => t.id);
  assert.equal(day15Ids[0], 't2');
  assert.ok(day15Ids.indexOf('t1') > 0 && day15Ids.indexOf('t1') < day15Ids.indexOf('t3'));
  assert.deepEqual(agendaIndex.forDayHour(baseDay, -1).map((t) => t.id), ['t2']);
  assert.ok(agendaIndex.forDayHour(baseDay, 9).some((t) => t.id === 't1'));
  assert.ok(agendaIndex.forDayHour(baseDay, 14).some((t) => t.id === 't3'));
  assert.deepEqual(agendaIndex.forDayHour(baseDay, 23), []);

  // Events index: 80 events INCLUDING multi-day events and exact [multi, single] tie pair!
  const events = [
    { id: 'multi-tie', title: 'Same Title', calendarName: 'Ops', startMs: day15_09, endMs: day16_allDay + 3600 * 1000, allDay: false },
    { id: 'single-tie', title: 'Same Title', calendarName: 'Work', startMs: day15_09, endMs: day15_09 + 30 * 60 * 1000, allDay: false },
    { id: 'multi-5day', title: 'Five Day Sprint', calendarName: 'Ops', startMs: baseDay, endMs: new Date(2026, 11, 20, 0, 0, 0, 0).getTime(), allDay: true },
    { id: 'e-allday', title: 'All day conf', calendarName: 'Work', startMs: baseDay, endMs: day16_allDay, allDay: true }
  ];
  for (let i = 4; i < 80; i++) {
    const s = new Date(2026, 11, 1 + (i % 28), 11, 0, 0, 0).getTime();
    events.push({ id: `ev-${i}`, title: `Meeting ${i}`, calendarName: 'Work', startMs: s, endMs: s + 30 * 60 * 1000, allDay: false });
  }

  let eventStartReads = 0;
  let eventEndReads = 0;
  let eventTitleReads = 0;
  const eventsIndex = buildTodoCalendarEventsIndex(
    true,
    events,
    dayKeyOf,
    dayStartMs,
    (e) => { eventStartReads++; return e.startMs; },
    (e) => { eventEndReads++; return e.endMs; },
    (e) => e.allDay,
    (e) => { eventTitleReads++; return e.title; }
  );
  assert.ok(eventsIndex instanceof TodoCalendarEventsIndex);
  assert.equal(eventsIndex.scannedEventCount(), 80);
  const startReadsAfterBuild = eventStartReads;
  const endReadsAfterBuild = eventEndReads;
  const evTitleReadsAfterBuild = eventTitleReads;

  // Query ALL 42 month cells (x 4 = 168) + ALL 7x25 = 175 weekly timeline cells = 343 lookups WITH multi-day events present!
  // Every single lookup is pure O(1) Map.get() with ZERO scans and ZERO sorts after construction!
  for (let d = 0; d < 42; d++) {
    const dayMs = new Date(2026, 11, 1 + d).getTime();
    for (let rep = 0; rep < 4; rep++) eventsIndex.forDay(dayMs);
  }
  for (let d = 0; d < 7; d++) {
    const dayMs = new Date(2026, 11, 14 + d).getTime();
    for (let h = -1; h < 24; h++) eventsIndex.forDayHour(dayMs, h);
  }
  assert.equal(eventStartReads, startReadsAfterBuild, '343 calendar event lookups (with multi-day events) trigger 0 startMs reads after build');
  assert.equal(eventEndReads, endReadsAfterBuild, '343 calendar event lookups (with multi-day events) trigger 0 endMs reads after build');
  assert.equal(eventTitleReads, evTitleReadsAfterBuild, '343 calendar event lookups (with multi-day events) trigger 0 title reads/sorts after build');

  // Exact [multi, single] tie parity matching calendarEventsForDay bit-for-bit across all spanned days
  for (const dayMs of [baseDay, day16_allDay, new Date(2026, 11, 17).getTime(), new Date(2026, 11, 19).getTime(), new Date(2026, 11, 20).getTime()]) {
    assert.deepEqual(
      eventsIndex.forDay(dayMs).map((e) => e.id),
      calendarEventsForDay(events, dayMs).map((e) => e.id),
      `dayEvents matches calendarEventsForDay bit-for-bit (including [multi, single] tie) on ${dayKeyOf(dayMs)}`
    );
  }
  const day15EventIds = eventsIndex.forDay(baseDay).map((e) => e.id);
  assert.equal(day15EventIds[0], 'e-allday');
  assert.equal(day15EventIds[1], 'multi-5day');
  assert.ok(day15EventIds.indexOf('multi-tie') < day15EventIds.indexOf('single-tie'), '[multi, single] tie preserves original input order');
  assert.deepEqual(eventsIndex.forDayHour(baseDay, -1).map((e) => e.id), ['e-allday', 'multi-5day']);
  assert.deepEqual(eventsIndex.forDayHour(baseDay, 9).map((e) => e.id), ['multi-tie', 'single-tie']);

  // Pathological >400-day event falls back cleanly without OOM, matches calendarEventsForDay bit-for-bit,
  // AND leaves unrelated days outside [minOverflowStart, maxOverflowEnd] at 0 overflow scans!
  const unrelatedDay = new Date(2026, 11, 10, 0, 0, 0, 0).getTime();
  const overflowEvents = [
    { id: 'unrelated-ev', title: 'Early Dec', calendarName: 'Work', startMs: unrelatedDay + 10 * 3600 * 1000, endMs: unrelatedDay + 11 * 3600 * 1000, allDay: false },
    { id: 'multi-500d', title: 'Same Title', calendarName: 'Long', startMs: baseDay, endMs: new Date(2028, 5, 1, 0, 0, 0, 0).getTime(), allDay: true },
    { id: 'single-on-day', title: 'Same Title', calendarName: 'Work', startMs: baseDay, endMs: day16_allDay, allDay: true }
  ];
  let overflowStartReads = 0;
  const overflowIndex = buildTodoCalendarEventsIndex(
    true,
    overflowEvents,
    dayKeyOf,
    dayStartMs,
    (e) => { overflowStartReads++; return e.startMs; },
    (e) => e.endMs,
    (e) => e.allDay,
    (e) => e.title
  );
  const overflowReadsAfterBuild = overflowStartReads;
  assert.deepEqual(overflowIndex.forDay(unrelatedDay).map((e) => e.id), ['unrelated-ev']);
  assert.deepEqual(overflowIndex.forDayHour(unrelatedDay, 10).map((e) => e.id), ['unrelated-ev']);
  assert.equal(overflowStartReads, overflowReadsAfterBuild, 'unrelated days outside overflow range use precomputed O(1) maps with 0 overflow scans');
  assert.deepEqual(overflowIndex.forDay(baseDay).map((e) => e.id), ['multi-500d', 'single-on-day']);
  assert.deepEqual(overflowIndex.forDay(new Date(2027, 6, 1).getTime()).map((e) => e.id), ['multi-500d']);
  assert.deepEqual(overflowIndex.forDayHour(baseDay, -1).map((e) => e.id), ['multi-500d', 'single-on-day']);

  // Disabling showSystemEvents skips scanning completely
  let disabledReads = 0;
  const disabledIndex = buildTodoCalendarEventsIndex(
    false,
    events,
    dayKeyOf,
    dayStartMs,
    (e) => { disabledReads++; return e.startMs; },
    (e) => e.endMs,
    (e) => e.allDay,
    (e) => e.title
  );
  assert.equal(disabledIndex.scannedEventCount(), 0);
  assert.equal(disabledReads, 0);
  assert.deepEqual(disabledIndex.forDay(baseDay), []);
  assert.deepEqual(disabledIndex.forDayHour(baseDay, 9), []);
});

test('P1 #2: computeHistoryVirtualEntryKey updates on badge/taskTitle/first/metadata changes while staying stable across volatile UI state', () => {
  const makeItem = (overrides = {}) => ({
    id: 'n1',
    kind: 'notification',
    interactionKind: '',
    stateKind: '',
    title: 'Deploy complete',
    untitledFallbackKey: 'history_untitled',
    summary: 'Prod rollout done',
    at: '2026-12-28T10:00:00Z',
    timestampMs: 1798452000000,
    outcomeKind: '',
    outcomeInline: '',
    answersText: '',
    answeredVia: '',
    held: false,
    heldReasonKey: '',
    runStatus: '',
    sourceLabel: 'Studio',
    sourceIsMainChat: false,
    recordingId: '',
    deliveryBadgeTone: 'warning',
    deliveryBadgeLabelKey: 'notif_delivery_pending',
    fallbackBadgeTone: '',
    fallbackBadgeLabelKey: '',
    fallbackBadgeChannel: '',
    ...overrides
  });

  const keyFor = (entry) => computeHistoryVirtualEntryKey(
    entry,
    (g) => ({ at: g.at, timestampMs: g.timestampMs }),
    (r) => ({ taskTitle: r.taskTitle, itemCount: r.items.length, at: r.at, timestampMs: r.timestampMs }),
    (it) => it
  );

  // 1. Single row: deliveryBadge pending -> refused produces updated key
  const pendingEntry = { kind: 'single', key: 's:n1', isToday: true, indented: false, first: false, item: makeItem() };
  const refusedEntry = {
    ...pendingEntry,
    item: makeItem({ deliveryBadgeTone: 'danger', deliveryBadgeLabelKey: 'notif_delivery_refused' })
  };
  assert.notEqual(keyFor(pendingEntry), keyFor(refusedEntry), 'deliveryBadge pending -> refused must update key');

  // Other non-volatile fields also update key
  assert.notEqual(keyFor(pendingEntry), keyFor({ ...pendingEntry, item: makeItem({ fallbackBadgeChannel: 'lark', fallbackBadgeTone: 'positive', fallbackBadgeLabelKey: 'notif_fallback_sent' }) }));
  assert.notEqual(keyFor(pendingEntry), keyFor({ ...pendingEntry, item: makeItem({ recordingId: 'rec-9' }) }));
  assert.notEqual(keyFor(pendingEntry), keyFor({ ...pendingEntry, item: makeItem({ sourceLabel: 'MBP' }) }));
  assert.notEqual(keyFor(pendingEntry), keyFor({ ...pendingEntry, item: makeItem({ sourceIsMainChat: true }) }));
  assert.notEqual(keyFor(pendingEntry), keyFor({ ...pendingEntry, item: makeItem({ at: '2026-12-28T10:05:00Z', timestampMs: 1798452300000 }) }));

  // 2. Routine run: taskTitle rename produces updated key
  const runA = { kind: 'run', key: 'r:run-1', isToday: true, indented: false, first: false, run: { id: 'run-1', taskTitle: 'Nightly Check', items: [{}], at: '2026-12-28T01:00:00Z', timestampMs: 1798419600000 } };
  const runB = { ...runA, run: { ...runA.run, taskTitle: 'Hourly Check' } };
  assert.notEqual(keyFor(runA), keyFor(runB), 'run.taskTitle rename must update key');

  // 3. Day header: first=true -> first=false flip produces updated key
  const dayFirst = { kind: 'day_header', key: 'day:2026-12-27', isToday: false, indented: false, first: true, group: { dayKey: '2026-12-27', at: '2026-12-27T09:00:00Z', timestampMs: 1798362000000 } };
  const dayNotFirst = { ...dayFirst, first: false };
  assert.notEqual(keyFor(dayFirst), keyFor(dayNotFirst), 'day_header.first flip must update key');

  // 4. Flat projection + focus landing index
  const days = [
    {
      dayKey: '2026-12-28',
      isToday: true,
      rows: [
        { kind: 'single', item: { id: 'n1', title: 'Alert 1' } },
        { kind: 'run', id: 'run-1', items: [{ id: 'c1', title: 'Step 1' }, { id: 'c2', title: 'Step 2' }] }
      ]
    },
    { dayKey: '2026-12-27', isToday: false, rows: [{ kind: 'single', item: { id: 'n2', title: 'Older' } }] }
  ];
  const flatten = (expanded) => flattenHistoryDayGroups(
    days, expanded,
    (g) => g.dayKey, (g) => g.isToday, (g) => g.rows,
    (r) => r.kind === 'run',
    (r) => (r.kind === 'single' ? r.item : undefined),
    (r) => (r.kind === 'run' ? r : undefined),
    (it) => it.id, (run) => run.id, (run) => run.items
  );
  const collapsed = flatten([]);
  assert.equal(collapsed[0].first, true);
  assert.equal(collapsed[3].first, false);
  assert.equal(findHistoryVirtualEntryIndex(collapsed, 'c2', (it) => it.id, (run) => run.items), 2);
  const expanded = flatten(['run-1']);
  assert.equal(findHistoryVirtualEntryIndex(expanded, 'c2', (it) => it.id, (run) => run.items), 4);
  assert.equal(findHistoryVirtualEntryIndex(expanded, 'n2', (it) => it.id, (run) => run.items), 6);
});

test('P1 #3: AssistantNotificationsPage 15s tickerMs tick within same day triggers 0 ArrayDataSource.notifyDataReloaded() calls and reloads only on day rollover', () => {
  const notifSrc = readEts('components/AssistantNotificationsPage.ets');
  assert.match(notifSrc, /@Monitor\('store\.historyItems', 'kindFilter', 'searchQuery'\)\s+onHistoryProjectionChanged/);
  assert.match(notifSrc, /@Monitor\('tickerMs'\)\s+onTickerChanged/);

  // Extract real onTickerChanged from AssistantNotificationsPage.ets and run against real ArrayDataSource
  const m = /\n  @Monitor\('tickerMs'\)\s+onTickerChanged\(\): void \{/.exec(notifSrc);
  assert.ok(m, 'missing @Monitor(tickerMs) onTickerChanged');
  const open = notifSrc.indexOf('{', m.index);
  let depth = 1;
  let i = open + 1;
  while (i < notifSrc.length && depth > 0) {
    if (notifSrc[i] === '{') depth++;
    else if (notifSrc[i] === '}') depth--;
    i++;
  }
  const methodSrc = notifSrc.slice(notifSrc.indexOf('onTickerChanged(', m.index), i);
  const TickerHarness = new Function('localCalendarDayKey', 'return ' + stripTypeScriptTypes(`class H {\n${methodSrc}\n}`))(localCalendarDayKey);

  const ds = new ArrayDataSource();
  let reloadCount = 0;
  ds.registerDataChangeListener({
    onDataReloaded() { reloadCount++; },
    onDataAdd() {},
    onDataDelete() {},
    onDataChange() {},
    onDataMove() {}
  });

  const morning = new Date(2026, 11, 28, 10, 0, 0, 0).getTime();
  const h = Object.assign(new TickerHarness(), {
    tickerMs: morning,
    lastRenderedDayKey: '',
    recomputeView() {
      this.lastRenderedDayKey = localCalendarDayKey(this.tickerMs);
      ds.replaceAll([{ key: 'day:' + this.lastRenderedDayKey }], (e) => e.key);
    }
  });

  // Initial load: 1 reload
  h.recomputeView();
  assert.equal(reloadCount, 1);

  // 20 consecutive 15-second ticks within the same calendar day -> ZERO reloads!
  for (let tick = 1; tick <= 20; tick++) {
    h.tickerMs = morning + tick * 15000;
    h.onTickerChanged();
  }
  assert.equal(reloadCount, 1, 'normal 15s tickerMs ticks within the same day must trigger 0 notifyDataReloaded calls');

  // Crossing midnight into next calendar day -> exactly 1 reload!
  h.tickerMs = new Date(2026, 11, 29, 0, 0, 5, 0).getTime();
  h.onTickerChanged();
  assert.equal(reloadCount, 2, 'calendar day rollover recomputes and reloads once');
});

test('Virtualization, stable keys, memoization, and zero-copy readData contracts hold across all 4 production components', () => {
  // 1. KnowledgeWorkspacePage.ets
  const kbSrc = readEts('components/KnowledgeWorkspacePage.ets');
  assert.match(kbSrc, /private detailRenderCache:\s*KnowledgeDetailRenderCache</);
  assert.doesNotMatch(kbSrc, /@Local\s+(?:private\s+)?detailRenderCache/);
  assert.match(kbSrc, /this\.detailRenderCache\.getTranscriptView\(/);
  assert.match(kbSrc, /this\.detailRenderCache\.getTranscriptShownRows\(/);
  assert.match(kbSrc, /this\.detailRenderCache\.getMinutesParsed\(/);
  assert.match(kbSrc, /this\.detailRenderCache\.getMinutesDebates\(/);
  assert.match(kbSrc, /this\.detailRenderCache\.getTranscriptMatches\(/);
  assert.match(kbSrc, /this\.detailRenderCache\.clear\(\)/);
  assert.match(kbSrc, /@Computed get activeTranscriptShownRows\(\): TranscriptRow\[\]/);
  assert.match(kbSrc, /@Computed get activeTranscriptMatches\(\): TranscriptRow\[\]/);
  assert.match(kbSrc, /@Computed get activeTranscriptMatchIds\(\): ReadonlySet<string>/);
  assert.match(kbSrc, /Repeat\(this\.entryRowBindings\)[\s\S]*?\.virtualScroll\(\{[\s\S]*?reusable:\s*true/);
  assert.match(kbSrc, /Repeat\(this\.resultRowBindings\)[\s\S]*?\.virtualScroll\(\{[\s\S]*?reusable:\s*true/);
  assert.match(kbSrc, /Repeat\(this\.activeOtherRecordings\)[\s\S]*?\.key\(\(activeItem: ActiveHubRecording\): string => activeRecordingRepeatKey\(activeItem,\s*this\.activeRecordings\.isStopping\(activeItem\.id\)\)\)[\s\S]*?\.virtualScroll\(\{[\s\S]*?reusable:\s*true/);
  assert.match(kbSrc, /Repeat\(this\.visibleLocalEntries\)[\s\S]*?\.key\(\(entry: KnowledgeRecordingEntry\): string => localRecordingRepeatKey\(entry\.id,\s*entry\.title,\s*entry\.duration,[\s\S]*?entry\.revision\)\)[\s\S]*?\.virtualScroll\(\{[\s\S]*?reusable:\s*true/);
  assert.match(kbSrc, /Repeat\(this\.demoRecordings\)[\s\S]*?\.key\(\(entry: ResourceRow\): string => entry\.key\(\)\)[\s\S]*?\.virtualScroll\(\{[\s\S]*?reusable:\s*true/);
  assert.match(kbSrc, /Repeat\(this\.activeTranscriptShownRows\)[\s\S]*?\.key\(\(line: TranscriptRow\): string => transcriptRowRepeatKey\(line\)\)[\s\S]*?\.virtualScroll\(\{[\s\S]*?reusable:\s*true/);
  assert.match(kbSrc, /id\('knowledge\.recording\.transcript\.list'\)/);
  assert.match(kbSrc, /id\('knowledge\.transcript\.' \+ String\(entry\.index\)\)/);
  assert.match(kbSrc, /this\.activeTranscriptMatchIds\.has\(entry\.item\.id\)/);
  assert.match(kbSrc, /this\.transcriptScroller\.scrollToIndex\(idx, false, ScrollAlign\.CENTER\)/);
  assert.doesNotMatch(kbSrc, /transcriptLastJumpIndex|shouldSmoothScrollTranscriptJump/);
  const rowBuilderStart = kbSrc.indexOf('@Builder transcriptRowItem(');
  const rowBuilderEnd = kbSrc.indexOf('private importedMeeting(', rowBuilderStart);
  assert.ok(rowBuilderStart > 0 && rowBuilderEnd > rowBuilderStart);
  assert.doesNotMatch(kbSrc.slice(rowBuilderStart, rowBuilderEnd), /transcriptMatchIdSet|transcriptMatches|transcriptView/, 'transcriptRowItem must not re-hash transcript detail per row');
  assert.doesNotMatch(kbSrc, /\.data\(\)/, 'KnowledgeWorkspacePage must use zero-copy .readData()');
  assert.match(kbSrc, /selected\.readData\(\)/);

  // P2 #7: rowChanged configures activeRecordings before syncRecordingViewReservation & aboutToAppear omits redundant double refresh
  const rowChangedStart = kbSrc.indexOf("@Monitor('row') rowChanged(): void");
  const rowChangedEnd = kbSrc.indexOf("@Monitor('model', 'model.profile') profileChanged()", rowChangedStart);
  assert.ok(rowChangedStart > 0 && rowChangedEnd > rowChangedStart);
  const rowChangedBody = kbSrc.slice(rowChangedStart, rowChangedEnd);
  assert.ok(
    rowChangedBody.indexOf('this.activeRecordings.configure(this.model)') >= 0 &&
    rowChangedBody.indexOf('this.activeRecordings.configure(this.model)') < rowChangedBody.indexOf('this.syncRecordingViewReservation()'),
    'rowChanged must configure activeRecordings before syncRecordingViewReservation'
  );
  const appearStart = kbSrc.indexOf('aboutToAppear(): void');
  const appearEnd = kbSrc.indexOf('aboutToDisappear(): void', appearStart);
  assert.doesNotMatch(kbSrc.slice(appearStart, appearEnd), /this\.activeRecordings\.refresh\(/, 'aboutToAppear must not double-refresh activeRecordings');

  // 2. TodoWorkspacePage.ets
  const todoSrc = readEts('components/TodoWorkspacePage.ets');
  assert.match(todoSrc, /@Computed get calendarAgendaIndex\(\): TodoCalendarAgendaIndex<TodoWorkspaceItem>/);
  assert.match(todoSrc, /@Computed get calendarEventsIndex\(\): TodoCalendarEventsIndex<CalendarSystemEvent>/);
  assert.match(todoSrc, /buildTodoCalendarAgendaIndex<TodoWorkspaceItem>\(/);
  assert.match(todoSrc, /buildTodoCalendarEventsIndex<CalendarSystemEvent>\(/);
  assert.match(todoSrc, /this\.calendarAgendaIndex\.forDay\(day\)/);
  assert.match(todoSrc, /this\.calendarAgendaIndex\.forDayHour\(day, hour\)/);
  assert.match(todoSrc, /this\.calendarEventsIndex\.forDay\(day\)/);
  assert.match(todoSrc, /this\.calendarEventsIndex\.forDayHour\(day, hour\)/);
  assert.doesNotMatch(todoSrc, /TodoCalendarDayCache|calendarDayCache/);
  assert.match(todoSrc, /private todoSectionKey\(section: BoundTodoSection\): string \{\s*return section\.key;\s*\}/);
  assert.match(todoSrc, /readonly rowsDataSource: ArrayDataSource<BoundRow<TodoWorkspaceGroup>> = new ArrayDataSource<BoundRow<TodoWorkspaceGroup>>\(\);/);
  assert.match(todoSrc, /LazyForEach\(section\.rowsDataSource, \(binding: BoundRow<TodoWorkspaceGroup>\) => this\.todoRow\(binding, section\),\s*\(binding: BoundRow<TodoWorkspaceGroup>\) => binding\.key\)/);
  assert.doesNotMatch(todoSrc, /:sel:/, 'Todo row keys must not bake mutable selection or focus state');
  assert.match(todoSrc, /this\.row\.readData\(\)/);
  assert.match(todoSrc, /session\.readData\(\)/);
  assert.match(todoSrc, /lead\.readData\(\)/);
  const todoDataCalls = todoSrc.match(/\.data\(\)/g) || [];
  assert.equal(todoDataCalls.length, 1, 'Only TodoWorkspaceItem.data() (not ResourceRow.data()) remains in TodoWorkspacePage');
  assert.match(todoSrc, /const record=todo\.data\(\);/);

  // 3. AssistantNotificationsPage.ets
  const notifSrc = readEts('components/AssistantNotificationsPage.ets');
  assert.match(notifSrc, /private historyDataSource: ArrayDataSource<NotificationVirtualEntry> = new ArrayDataSource<NotificationVirtualEntry>\(\);/);
  assert.match(notifSrc, /LazyForEach\(this\.historyDataSource,/);
  assert.match(notifSrc, /\.cachedCount\(5\)/);
  const keyFnStart = notifSrc.indexOf('private historyVirtualEntryKey(');
  const keyFnEnd = notifSrc.indexOf('\n  private ', keyFnStart + 1);
  assert.ok(keyFnStart > 0 && keyFnEnd > keyFnStart);
  const keyFn = notifSrc.slice(keyFnStart, keyFnEnd);
  assert.match(keyFn, /computeHistoryVirtualEntryKey</);
  assert.doesNotMatch(keyFn, /tickerMs|focusedEntryId|expandedRunIds|activeRecordings|fontScale|isCompactSlab|pressedId/, 'Notification virtual key must not bake volatile UI state');
  assert.doesNotMatch(notifSrc, /\.data\(\)/);
  assert.doesNotMatch(notifSrc, /JSON\.stringify/);

  // 4. FoldInspectorPanel.ets
  const foldSrc = readEts('components/FoldInspectorPanel.ets');
  const foldDataCalls = foldSrc.match(/\.data\(\)/g) || [];
  assert.equal(foldDataCalls.length, 1, 'Only Core UI Governance fingerprinted activeFleetSessions filter keeps row.data()');
  const foldReadDataCalls = foldSrc.match(/\.readData\(\)/g) || [];
  assert.ok(foldReadDataCalls.length >= 12, `expected >= 12 zero-copy .readData() calls in FoldInspectorPanel, got ${foldReadDataCalls.length}`);
});

test('ResourceRow.readData() returns zero-copy shared object and read-only callers never mutate it', () => {
  const row = ResourceRow.from({
    id: 's1',
    title: 'Demo Session',
    active_worker_session_id: 'w42',
    system: { os: 'darwin', cores: 12 },
    model: 'claude-sonnet-4-6'
  }, 'session');

  const view1 = row.readData();
  const view2 = row.readData();
  assert.strictEqual(view1, view2, 'readData() returns exact memoized reference without deep cloning');
  assert.notStrictEqual(row.data(), view1, 'data() still returns isolated clone');

  assert.equal(Wire.text(view1, 'active_worker_session_id'), 'w42');
  assert.equal(Wire.number(Wire.object(view1, 'system'), 'cores'), 12);
  assert.equal(Wire.text(view1, 'model'), 'claude-sonnet-4-6');
  assert.equal(row.readData().active_worker_session_id, 'w42');
  assert.equal(row.readData().system.cores, 12);
});

test('KnowledgeWorkspacePage wires balanced, idempotent ActiveRecordingsStore.enterRecordingView() / release across tab toggles, row navigation, visibility, owner switches, and disappear', () => {
  const kbSrc = readEts('components/KnowledgeWorkspacePage.ets');
  assert.match(kbSrc, /private recordingViewEntered:\s*boolean\s*=\s*false;/);
  assert.match(kbSrc, /private releaseRecordingView:\s*\(\(\) => void\)\s*\|\s*undefined\s*=\s*undefined;/);
  assert.match(kbSrc, /this\.activeRecordings\.enterRecordingView\(\)/);
  assert.match(kbSrc, /@Monitor\('initialKind', 'workspace\.kind'\)\s+recordingKindChanged/);
  assert.match(kbSrc, /@Monitor\('model', 'model\.profile'\)\s+profileChanged/);

  const extractMethod = (name) => {
    const re = new RegExp(`\\n  (?:private\\s+)?${name}\\(`);
    const m = re.exec(kbSrc);
    assert.ok(m, `missing ${name}`);
    const open = kbSrc.indexOf('{', m.index);
    let depth = 1;
    let i = open + 1;
    while (i < kbSrc.length && depth > 0) {
      if (kbSrc[i] === '{') depth++;
      else if (kbSrc[i] === '}') depth--;
      i++;
    }
    return kbSrc.slice(m.index + 1, i);
  };
  const body = ['isRecordingViewActive', 'releaseRecordingViewReservation', 'syncRecordingViewReservation']
    .map(extractMethod)
    .join('\n');
  const PageHarness = new Function('return ' + stripTypeScriptTypes(`class P {\n${body}\n}`))();

  const store = {
    activeViewCount: 0,
    enterCalls: 0,
    releaseCalls: 0,
    polling: false,
    enterRecordingView() {
      this.enterCalls++;
      this.activeViewCount++;
      this.polling = this.activeViewCount > 0;
      let released = false;
      return () => {
        if (released) return;
        released = true;
        this.releaseCalls++;
        if (this.activeViewCount > 0) this.activeViewCount--;
        this.polling = this.activeViewCount > 0;
      };
    }
  };

  const page = Object.assign(new PageHarness(), {
    pageAvailable: false,
    visible: true,
    row: undefined,
    initialKind: 'recordings',
    workspace: { kind: 'projects' },
    activeRecordings: store,
    recordingViewEntered: false,
    releaseRecordingView: undefined
  });

  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 0);
  assert.equal(store.polling, false);

  page.pageAvailable = true;
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 1);
  assert.equal(store.enterCalls, 1);
  assert.equal(store.polling, true);

  page.syncRecordingViewReservation();
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 1);
  assert.equal(store.enterCalls, 1);

  page.row = { id: 'rec-1', path: 'recordings' };
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 0);
  assert.equal(store.releaseCalls, 1);
  assert.equal(store.polling, false);

  page.row = undefined;
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 1);
  assert.equal(store.enterCalls, 2);

  page.initialKind = '';
  page.workspace.kind = 'recordings';
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 1);
  page.workspace.kind = 'projects';
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 0);

  page.workspace.kind = 'recordings';
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 1);
  page.visible = false;
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 0);

  page.visible = true;
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 1);
  page.releaseRecordingViewReservation();
  assert.equal(store.activeViewCount, 0);
  page.syncRecordingViewReservation();
  assert.equal(store.activeViewCount, 1);

  page.pageAvailable = false;
  page.syncRecordingViewReservation();
  page.releaseRecordingViewReservation();
  assert.equal(store.activeViewCount, 0);
  assert.equal(store.polling, false);
  assert.equal(store.enterCalls, store.releaseCalls);
});
