import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/harmony/entry/src/main/ets/core/') && specifier.startsWith('./') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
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

const {
  AgentInteractionTimeCache,
  AgentMachineOptionsIndex,
  AgentPinnedRowIndex,
  AgentVisibleRowsSnapshot,
  DEFAULT_INTERACTION_TIME_CACHE_CAPACITY,
  buildAgentGroupKey,
  buildAgentMachineOptionsIndex,
  buildAgentPinnedRowIndex,
  buildAgentVisibleRowsSnapshot,
  buildGroupRowKey,
  buildRailAvatarKey,
  buildSelectedIdSet,
  buildSpaceLineKey,
  buildTaskSectionKey,
  classifySessionRowTemplate,
  classifySpaceLineTemplate
} = await import('../entry/src/main/ets/core/AgentListRenderCache.ts');

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');

test('AgentListRenderCache.ts stays strictly pure TS without ArkUI, sync I/O, or any/unknown types', () => {
  const src = readEts('core/AgentListRenderCache.ts');
  const code = src.replace(/\/\*[\s\S]*?\*\//g, '').replace(/\/\/[^\n]*/g, '');
  assert.doesNotMatch(code, /@kit\./);
  assert.doesNotMatch(code, /@ohos\./);
  assert.doesNotMatch(code, /\bArkUI\b/);
  assert.doesNotMatch(code, /fileIo\.\w+Sync/);
  assert.doesNotMatch(code, /:\s*(any|unknown)\b/);
  assert.equal(DEFAULT_INTERACTION_TIME_CACHE_CAPACITY, 64);
});

test('120-session Large Hub: AgentVisibleRowsSnapshot scans ONCE across 25 repeated renders and deduplicates in display order', () => {
  const sessions = Array.from({ length: 120 }, (_, i) => ({
    kind: 'session',
    key: `hub|work|m1|s-${String(i).padStart(3, '0')}`,
    title: `Session ${i}`
  }));
  // Include cross-group duplicate (e.g. pinned + space/a) and non-session row
  const candidates = [
    sessions[0],
    sessions[5],
    { kind: 'header', key: 'hdr-1', title: 'Not a session' },
    ...sessions
  ];

  let isSessionCalls = 0;
  let getKeyCalls = 0;
  const snapshot = buildAgentVisibleRowsSnapshot(
    candidates,
    (r) => { isSessionCalls++; return r.kind === 'session'; },
    (r) => { getKeyCalls++; return r.key; }
  );
  assert.ok(snapshot instanceof AgentVisibleRowsSnapshot);
  assert.equal(snapshot.scannedRowCount(), candidates.length);
  assert.equal(snapshot.rows.length, 120, 'deduplicates repeated cross-group sessions');
  assert.equal(snapshot.keys.length, 120);
  // First-seen display order preserved: s-000, s-005, s-001, s-002, ...
  assert.equal(snapshot.keys[0], sessions[0].key);
  assert.equal(snapshot.keys[1], sessions[5].key);
  assert.equal(snapshot.keys[2], sessions[1].key);

  const isSessionAfterBuild = isSessionCalls;
  const getKeyAfterBuild = getKeyCalls;

  // 25 repeated renders x 120 rows = 3,000 focus/key lookups perform ZERO dataset scans!
  for (let render = 0; render < 25; render++) {
    const focused = snapshot.keyAt(render % 120);
    assert.equal(focused, snapshot.keys[render % 120]);
    for (let i = 0; i < 120; i++) {
      assert.equal(snapshot.indexOfKey(snapshot.keys[i]), i);
      assert.equal(snapshot.hasKey(snapshot.keys[i]), true);
    }
  }
  assert.equal(snapshot.keyAt(-1), '');
  assert.equal(snapshot.keyAt(120), '');
  assert.equal(snapshot.indexOfKey('missing'), -1);
  assert.equal(isSessionCalls, isSessionAfterBuild, '0 extra isSession scans across 3,000 lookups');
  assert.equal(getKeyCalls, getKeyAfterBuild, '0 extra getKey scans across 3,000 lookups');

  // Rebuilding after filter/search change reflects new visible subset immediately
  const filtered = buildAgentVisibleRowsSnapshot(
    sessions.slice(10, 22),
    (r) => r.kind === 'session',
    (r) => r.key
  );
  assert.equal(filtered.rows.length, 12);
  assert.equal(filtered.keyAt(0), sessions[10].key);
  assert.equal(filtered.hasKey(sessions[0].key), false);
});

test('AgentMachineOptionsIndex provides O(1) lookup with exact first-match identity||id precedence and multiHub detection', () => {
  const machines = [
    { group: 'hub-a', id: 'shared-key', ident: 'hub-a|m0', title: 'Alpha' },
    { group: 'hub-a', id: 'm1', ident: 'shared-key', title: 'Beta' },
    { group: 'hub-b', id: 'm2', ident: 'hub-b|m2', title: 'Gamma' },
    { group: 'hub-excluded', id: 'm3', ident: 'hub-excluded|m3', title: 'Excluded' }
  ];

  let identityReads = 0;
  const index = buildAgentMachineOptionsIndex(
    machines,
    (g) => g !== 'hub-excluded',
    (r) => r.group,
    (r) => { identityReads++; return r.ident; },
    (r) => r.id
  );
  assert.ok(index instanceof AgentMachineOptionsIndex);
  assert.equal(index.scannedMachineCount(), 4);
  assert.equal(index.options.length, 3);
  assert.equal(index.multiHub, true);

  const readsAfterBuild = identityReads;
  for (let rep = 0; rep < 50; rep++) {
    // First-match precedence: row 0 has id === 'shared-key', row 1 has ident === 'shared-key' -> must return 0!
    assert.equal(index.findIndexForKey('shared-key'), 0);
    assert.equal(index.findRowForKey('shared-key')?.title, 'Alpha');
    assert.equal(index.findIndexForKey('hub-b|m2'), 2);
    assert.equal(index.findIndexForKey('m1'), 1);
    assert.equal(index.findIndexForKey(''), -1);
    assert.equal(index.findIndexForKey('missing'), -1);
    assert.equal(index.rowAtSelectIndex(0), undefined);
    assert.equal(index.rowAtSelectIndex(1)?.title, 'Alpha');
    assert.equal(index.rowAtSelectIndex(3)?.title, 'Gamma');
    assert.equal(index.rowAtSelectIndex(4), undefined);
  }
  assert.equal(identityReads, readsAfterBuild, '0 extra machine scans across 50 repeated lookups');

  const singleHub = buildAgentMachineOptionsIndex(
    machines.slice(0, 2),
    () => true,
    (r) => r.group,
    (r) => r.ident,
    (r) => r.id
  );
  assert.equal(singleHub.multiHub, false);
});

test('AgentPinnedRowIndex and buildSelectedIdSet provide O(1) pinned-index and batch-selection lookups', () => {
  const pinnedKeys = ['row-p1', 'row-p2', 'row-p3', 'row-p4'];
  const idx = buildAgentPinnedRowIndex(pinnedKeys);
  assert.ok(idx instanceof AgentPinnedRowIndex);
  assert.equal(idx.size(), 4);
  assert.equal(idx.indexOf('row-p1'), 0);
  assert.equal(idx.indexOf('row-p3'), 2);
  assert.equal(idx.indexOf('header/pinned'), -1);

  // Reordering pinned rows updates O(1) index cleanly
  const reordered = buildAgentPinnedRowIndex(['row-p3', 'row-p1', 'row-p2', 'row-p4']);
  assert.equal(reordered.indexOf('row-p3'), 0);
  assert.equal(reordered.indexOf('row-p1'), 1);

  const selected = buildSelectedIdSet(Array.from({ length: 120 }, (_, i) => `s-${i}`));
  assert.equal(selected.size, 120);
  assert.equal(selected.has('s-0'), true);
  assert.equal(selected.has('s-119'), true);
  assert.equal(selected.has('s-120'), false);
});

test('AgentInteractionTimeCache memoizes 3x per-card wait-time parses and enforces bounded LRU capacity', () => {
  const cache = new AgentInteractionTimeCache(4);
  const rawPayloads = Array.from({ length: 6 }, (_, i) => JSON.stringify({ id: `req-${i}`, created_at: 1700000000 + i }));
  let parses = 0;

  // Simulate 25 renders x 3 cardWaitLine calls per card across 4 active cards (300 reads -> 4 parses!)
  for (let render = 0; render < 25; render++) {
    for (let c = 0; c < 4; c++) {
      for (let rep = 0; rep < 3; rep++) {
        const parsed = cache.getOrCompute(rawPayloads[c], (raw) => { parses++; return JSON.parse(raw); });
        assert.equal(parsed.id, `req-${c}`);
      }
    }
  }
  assert.equal(parses, 4);
  assert.equal(cache.misses(), 4);
  assert.equal(cache.hits(), 296);
  assert.equal(cache.size(), 4);

  // Touch payload 0 so payload 1 becomes LRU, then insert payload 4 -> evicts payload 1
  cache.getOrCompute(rawPayloads[0], (raw) => { parses++; return JSON.parse(raw); });
  assert.equal(parses, 4);
  cache.getOrCompute(rawPayloads[4], (raw) => { parses++; return JSON.parse(raw); });
  assert.equal(parses, 5);
  assert.equal(cache.size(), 4);

  // Payload 0 still cached; payload 1 was evicted
  cache.getOrCompute(rawPayloads[0], (raw) => { parses++; return JSON.parse(raw); });
  assert.equal(parses, 5);
  cache.getOrCompute(rawPayloads[1], (raw) => { parses++; return JSON.parse(raw); });
  assert.equal(parses, 6);

  cache.clear();
  assert.equal(cache.size(), 0);
});

test('Stable keys produce 0 key churn across selection, focus, and drag transitions while preserving pinned-reorder and template classification', () => {
  // Unpinned rows/groups/rail/task sections produce constant keys independent of volatile UI state
  assert.equal(buildRailAvatarKey('agent-row-1'), 'agent-row-1');
  assert.equal(buildSpaceLineKey('agent-row-1', false, false, -1, ''), 'agent-row-1');
  assert.equal(buildSpaceLineKey('agent-row-1', false, true, 3, 'ud'), 'agent-row-1');
  assert.equal(buildGroupRowKey('agent-row-1', false, false, -1, ''), 'agent-row-1');
  assert.equal(buildGroupRowKey('agent-row-1', false, true, 3, 'ud'), 'agent-row-1');
  assert.equal(buildAgentGroupKey('group-1', ''), 'group-1');
  assert.equal(buildTaskSectionKey('task-sec-1'), 'task-sec-1');

  // Pinned rows still reflect pinnedReordering, position, and canMovePin flags cleanly
  const pinIdle = buildGroupRowKey('pin-1', true, false, 0, '0d');
  const pinReorder = buildGroupRowKey('pin-1', true, true, 0, '0d');
  const pinMoved = buildGroupRowKey('pin-1', true, true, 1, 'ud');
  assert.notEqual(pinIdle, pinReorder);
  assert.notEqual(pinReorder, pinMoved);
  assert.notEqual(buildSpaceLineKey('pin-1', true, false, 0, '0d'), buildSpaceLineKey('pin-1', true, true, 0, '0d'));
  assert.notEqual(buildAgentGroupKey('pinned', ':v:a,b'), buildAgentGroupKey('pinned', ':r:b,a'));

  // Session row template classifier (3 homogeneous pools)
  assert.equal(classifySessionRowTemplate(true, false, 'state/needs', true, true), 'session_needs');
  assert.equal(classifySessionRowTemplate(true, false, 'state/needs', false, true), 'session_activity');
  assert.equal(classifySessionRowTemplate(true, false, 'space/proj', false, true), 'session_activity');
  assert.equal(classifySessionRowTemplate(false, false, 'space/proj', false, true), 'session_row');
  assert.equal(classifySessionRowTemplate(true, true, 'state/needs', true, true), 'session_row');
  assert.equal(classifySessionRowTemplate(true, false, 'space/proj', false, false), 'session_row');

  // Space list line template classifier (7 homogeneous pools)
  assert.equal(classifySpaceLineTemplate('quiet', false, true, false, 'q', false, false), 'quiet');
  assert.equal(classifySpaceLineTemplate('header', true, true, false, 'q', false, false), 'header_quiet');
  assert.equal(classifySpaceLineTemplate('header', false, true, false, 'a', false, false), 'header');
  assert.equal(classifySpaceLineTemplate('session', false, true, false, 'state/needs', true, true), 'session_needs');
  assert.equal(classifySpaceLineTemplate('session', false, true, false, 'space/a', false, true), 'session_activity');
  assert.equal(classifySpaceLineTemplate('session', false, false, false, 'space/a', false, true), 'session_row');
  assert.equal(classifySpaceLineTemplate('more', true, true, false, 'q', false, false), 'more');
});

test('AgentListPage.ets enforces reusable virtualization, homogeneous templates, O(1) projections, 0 findIndex, 0 duplicate literal IDs, and 0 sync I/O', () => {
  const src = readEts('components/AgentListPage.ets');

  // 1. All virtualized Repeat loops use reusable: true + homogeneous templates + RepeatMemOptStrategy
  assert.doesNotMatch(src, /reusable:\s*false/, 'AgentListPage must not keep reusable: false');
  const reusableMatches = src.match(/reusable:\s*true/g) || [];
  assert.equal(reusableMatches.length, 3, 'railBindings, spaceListLines, and displayRows Repeats must all enable reusable: true');

  // Rail virtualization upgraded from plain ForEach to reusable Repeat
  assert.match(src, /Repeat\(this\.railBindings\)[\s\S]*?\.template\('rail_avatar'[\s\S]*?\.templateId\(\(\): string => 'rail_avatar'\)[\s\S]*?buildRailAvatarKey\(rowBinding\.key\)[\s\S]*?reusable:\s*true/);

  // Space list registers all 7 homogeneous templates
  for (const tpl of ["'quiet'", "'header_quiet'", "'header'", "'session_needs'", "'session_activity'", "'session_row'", "'more'"]) {
    assert.ok(src.includes(`.template(${tpl}`), `AgentListPage missing homogeneous template ${tpl}`);
  }
  assert.match(src, /\.templateId\(\(line: SpaceListLine\): string => this\.spaceLineTemplateId\(line\)\)/);
  assert.match(src, /\.templateId\(\(row: BoundAgentRow\): string => this\.groupRowTemplateId\(row, binding\.value\.id\)\)/);

  // Outer Repeat<AgentTaskSection> stays non-virtual (inner AgentTaskGroupRows virtualizes ListItems 1:1)
  assert.equal(src.includes('totalCount: this.taskSections.length'), false);

  // 2. Zero O(N) findIndex calls anywhere in AgentListPage.ets
  assert.doesNotMatch(src, /\.findIndex\(/, 'AgentListPage must not use O(N) findIndex in key/filter paths');

  // 3. Zero .data() deep clones and zero fileIo.*Sync calls
  assert.doesNotMatch(src, /\.data\(\)/, 'AgentListPage must use zero-copy .readData()');
  assert.doesNotMatch(src, /fileIo\.\w+Sync/, 'AgentListPage must not perform sync file I/O');

  // 4. Memoized @Computed O(1) projections & non-reactive interactionTimeCache
  assert.match(src, /@Computed get visibleAgentSnapshot\(\): AgentVisibleRowsSnapshot<ResourceRow>/);
  assert.match(src, /@Computed get activeFocusedAgentKey\(\): string/);
  assert.match(src, /@Computed get selectedBatchKeySet\(\): ReadonlySet<string>/);
  assert.match(src, /@Computed get machineOptionsIndex\(\): AgentMachineOptionsIndex<ResourceRow>/);
  assert.match(src, /@Computed get pinnedRowIndex\(\): AgentPinnedRowIndex/);
  assert.match(src, /private interactionTimeCache:\s*AgentInteractionTimeCache</);
  assert.doesNotMatch(src, /@Local\s+(?:private\s+)?interactionTimeCache/);
  const cacheClearCalls = src.match(/this\.interactionTimeCache\.clear\(\)/g) || [];
  assert.ok(cacheClearCalls.length >= 2, 'interactionTimeCache must be cleared on profileChanged and aboutToDisappear');

  // 5. No volatile selection/focus/drop baked into agentGroupKey, taskSectionKey, or Repeat keys
  const groupKeyStart = src.indexOf('private agentGroupKey(');
  const groupKeyEnd = src.indexOf('private selectedAgentRows(', groupKeyStart);
  assert.ok(groupKeyStart > 0 && groupKeyEnd > groupKeyStart);
  const groupKeyBlock = src.slice(groupKeyStart, groupKeyEnd);
  assert.doesNotMatch(groupKeyBlock, /batchSelection|dropTargetAgentKey|focusedAgentKey|activeFocusedAgentKey/);

  const resultStart = src.indexOf('@Builder resultList()');
  const resultEnd = src.indexOf('build() {', resultStart);
  assert.ok(resultStart > 0 && resultEnd > resultStart);
  const resultBlock = src.slice(resultStart, resultEnd);
  const spaceKeyStart = resultBlock.indexOf('buildSpaceLineKey(');
  const spaceKeyEnd = resultBlock.indexOf('.virtualScroll(', spaceKeyStart);
  assert.ok(spaceKeyStart > 0 && spaceKeyEnd > spaceKeyStart);
  assert.doesNotMatch(
    resultBlock.slice(spaceKeyStart, spaceKeyEnd),
    /batchSelection|dropTargetAgentKey|focusedAgentKey|activeFocusedAgentKey|selectedRow/
  );
  const groupRowKeyStart = resultBlock.indexOf('buildGroupRowKey(');
  const groupRowKeyEnd = resultBlock.indexOf('.virtualScroll(', groupRowKeyStart);
  assert.ok(groupRowKeyStart > 0 && groupRowKeyEnd > groupRowKeyStart);
  assert.doesNotMatch(
    resultBlock.slice(groupRowKeyStart, groupRowKeyEnd),
    /batchSelection|dropTargetAgentKey|focusedAgentKey|activeFocusedAgentKey|selectedRow/
  );

  // Pass-by-reference object-literal @Builder invocations keep recycled Repeat nodes, nested row builders & confirm button reactive
  assert.match(src, /this\.worktreeCleanupConfirmButton\(\{/);
  assert.match(src, /this\.rowContext\(\{/);
  assert.match(src, /this\.pinnedAgentRowActions\(\{\s*row:/);
  assert.match(src, /this\.pinReorderControls\(\{\s*row:/);
  assert.match(src, /this\.activityTotal\(\{\s*value:/);
  assert.match(src, /this\.activityMark\(\{\s*value:/);
  assert.match(resultBlock, /\.template\('rail_avatar'[\s\S]*?this\.railAvatar\(\{/);
  assert.match(resultBlock, /\.template\('session_row'[\s\S]*?this\.agentRow\(\{/);
  assert.match(resultBlock, /\.template\('session_activity'[\s\S]*?this\.activityRow\(\{/);
  assert.match(resultBlock, /\.template\('session_needs'[\s\S]*?this\.needsYouCards\(\{/);

  // 5b. No plain-object snapshots inside non-proxy arrow callbacks (AgentFamilyLine.content, swipeAction.builder, ListItemGroup.header)
  const activityRowStart = src.indexOf('@Builder activityRow(');
  const activityRowEnd = src.indexOf('private liveTaskBinding(', activityRowStart);
  assert.ok(activityRowStart > 0 && activityRowEnd > activityRowStart);
  const activityRowBlock = src.slice(activityRowStart, activityRowEnd);
  assert.match(activityRowBlock, /content:\s*\(shown:\s*boolean\)\s*=>\s*\{\s*this\.activitySession\(binding,\s*shown\)\s*\}/);
  assert.doesNotMatch(activityRowBlock, /this\.activitySession\(\s*\{/, 'activityRow must pass live binding proxy to activitySession without snapshotting an object literal');

  assert.match(src, /builder:\s*\(\)\s*=>\s*\{\s*this\.agentSwipeStart\(binding\);\s*\}/);
  assert.match(src, /builder:\s*\(\)\s*=>\s*\{\s*this\.agentSwipeEnd\(binding\);\s*\}/);
  assert.doesNotMatch(src, /this\.agentSwipe(?:Start|End)\(\s*\{/, 'swipeAction builders must receive live binding proxy directly, not a snapshot literal');

  assert.match(resultBlock, /ListItemGroup\(\{\s*header:\s*\(\)\s*=>\s*this\.groupHeader\(binding\)\s*\}\)/);
  assert.doesNotMatch(resultBlock, /ListItemGroup\(\{\s*header:\s*\(\)\s*=>\s*this\.groupHeader\(\s*\{/, 'ListItemGroup header must pass live @ObservedV2 BoundAgentGroup directly');

  // 5c. No non-null taskRowsByKey.get(...)! inside builder proxy arguments (prevents teardown TypeError when map clears before onDisAppear)
  const taskBlockStart = src.indexOf('private liveTaskBinding(');
  const taskBlockEnd = src.indexOf('@Builder agentSwipeStart(', taskBlockStart);
  assert.ok(taskBlockStart > 0 && taskBlockEnd > taskBlockStart);
  const taskBlock = src.slice(taskBlockStart, taskBlockEnd);
  assert.match(taskBlock, /this\.taskRowsByKey\.get\(fallback\.bound\.value\.key\(\)\)\s*\?\?\s*fallback/);
  const boundTaskStart = taskBlock.indexOf('@Builder private boundTaskRow(');
  const boundTaskEnd = taskBlock.indexOf('@Builder taskRow(', boundTaskStart);
  assert.ok(boundTaskStart > 0 && boundTaskEnd > boundTaskStart);
  assert.doesNotMatch(
    taskBlock.slice(boundTaskStart, boundTaskEnd),
    /taskRowsByKey\.get\([^)]*\)!/,
    'boundTaskRow proxy getters must resolve via null-safe liveTaskBinding(binding), never non-null map lookups'
  );

  // 5d. AgentDirectoryRowContent.agentMark must be zero-arg reading reactive @Param this.agent (no by-value capture on recycle)
  const dirRowSrc = readEts('components/AgentDirectoryRowContent.ets');
  assert.match(dirRowSrc, /@Builder agentMark\(\)\s*\{/);
  assert.doesNotMatch(dirRowSrc, /@Builder agentMark\(\s*agent\s*:/, 'agentMark must not accept a by-value ProjectAgent parameter');
  assert.match(dirRowSrc, /this\.agentMark\(\)/);
  assert.doesNotMatch(dirRowSrc, /this\.agentMark\(this\.agent\)/, 'avatarRow must invoke zero-arg this.agentMark()');

  // 6. Zero duplicate literal .id(...) strings across the entire file
  const literalIds = new Map();
  const lines = src.split('\n');
  for (let i = 0; i < lines.length; i++) {
    for (const m of lines[i].matchAll(/\.id\((['"])([^'"]+)\1\)/g)) {
      const id = m[2];
      if (!literalIds.has(id)) literalIds.set(id, []);
      literalIds.get(id).push(i + 1);
    }
  }
  const duplicates = [...literalIds.entries()].filter(([, locs]) => locs.length > 1);
  assert.deepEqual(duplicates, [], `Duplicate literal .id(...) found in AgentListPage.ets: ${JSON.stringify(duplicates)}`);
  assert.equal(literalIds.get('agents.worktree_cleanup.confirm')?.length, 1, 'agents.worktree_cleanup.confirm must appear exactly once');
});

test('Recycled family rows, swipe actions, and context menus forward live proxy getters from session A -> session B', () => {
  const src = readEts('components/AgentListPage.ets');

  // Extract live callbacks directly from activitySession, activityRow, agentSwipeStart, and agentSwipeEnd
  const activitySessionStart = src.indexOf('@Builder activitySession(');
  const activityRowStart = src.indexOf('@Builder activityRow(', activitySessionStart);
  const activitySessionSrc = src.slice(activitySessionStart, activityRowStart);
  const activityClickMatch = activitySessionSrc.match(/\.onClick\(\(event: ClickEvent\) => \{([\s\S]*?)\}\)\.bindContextMenu/);
  assert.ok(activityClickMatch, 'activitySession onClick handler must exist');

  const pinStart = src.indexOf('@Builder pinReorderControls(');
  const pinEnd = src.indexOf('@Builder activitySession(', pinStart);
  const pinSrc = src.slice(pinStart, pinEnd);
  const pinUpMatch = pinSrc.match(/this\.workspace\.movePin\(param\.row,\s*'up'\)/);
  assert.ok(pinUpMatch, 'pinReorderControls must read param.row through proxy');

  const swipeStartIdx = src.indexOf('@Builder agentSwipeStart(');
  const swipeEndIdx = src.indexOf('@Builder agentSwipeEnd(', swipeStartIdx);
  const swipeEndClose = src.indexOf('private reportVisible(', swipeEndIdx);
  const swipeStartClick = src.slice(swipeStartIdx, swipeEndIdx).match(/\.onClick\(\(\) => \{([\s\S]*?)\}\)/);
  const swipeEndClick = src.slice(swipeEndIdx, swipeEndClose).match(/\.onClick\(\(\) => \{([\s\S]*?)\}\)/);
  assert.ok(swipeStartClick && swipeEndClick, 'swipeAction onClick handlers must exist');

  // Simulate ArkUI's makeBuilderParameterProxy backed by mutable RepeatItem `entry.item`
  function makeProxy(getters) {
    const proxy = {};
    for (const [k, fn] of Object.entries(getters)) {
      Object.defineProperty(proxy, k, { get: fn, enumerable: true });
    }
    return proxy;
  }

  const sessionA = { id: 'sess-A', key: () => 'hub:m1:sess-A', title: 'Alpha' };
  const sessionB = { id: 'sess-B', key: () => 'hub:m1:sess-B', title: 'Beta' };
  const rowA = { bound: { value: sessionA }, presentation: { spaceName: 'space-A' }, key: 'hub:m1:sess-A' };
  const rowB = { bound: { value: sessionB }, presentation: { spaceName: 'space-B' }, key: 'hub:m1:sess-B' };
  const entry = { item: { row: rowA, group: { value: { id: 'pinned', parent: '' } } } };

  // Outer Repeat.template('session_activity') proxy
  const activityBinding = makeProxy({
    bound: () => entry.item.row.bound,
    presentation: () => entry.item.row.presentation,
    row: () => entry.item.row,
    groupId: () => entry.item.group.value.id,
    endOfSurface: () => true,
    depth: () => 0,
    underProject: () => false
  });
  // Nested pinReorderControls proxy inside activitySession
  const pinParam = makeProxy({ row: () => activityBinding.bound.value });

  const calls = [];
  const host = {
    batchSelection: { active: false },
    Haptics: { success() {}, tap() {} },
    workspace: {
      canMarkSeen: (r) => r.id === 'sess-B',
      markSeen: async (r) => { calls.push(['markSeen', r.id]); },
      toggleMute: async (r) => { calls.push(['toggleMute', r.id]); },
      movePin: async (r, dir) => { calls.push(['movePin', dir, r.id]); }
    },
    openRow: (r) => calls.push(['openRow', r.id]),
    toggleAgentSelected: (r) => calls.push(['toggleSelect', r.id]),
    sessionMenu: (r, space) => calls.push(['menu', r.id, space])
  };

  // Bind callbacks ONCE during initialRender for session A (mimicking AgentFamilyLine retaining its content closure!)
  const compileFn = (params, body) =>
    new Function('return (' + stripTypeScriptTypes('function fn(' + params + ') {' + body + '}') + ');')();
  const onActivityClick = compileFn('binding, event', activityClickMatch[1]).bind(host, activityBinding);
  const onFamilyOpen = () => host.openRow(activityBinding.bound.value);
  const onContextMenu = () => host.sessionMenu(activityBinding.bound.value, activityBinding.presentation.spaceName);
  const onPinUp = () => host.workspace.movePin(pinParam.row, 'up');
  const onSwipeStart = compileFn('binding, Haptics', swipeStartClick[1]).bind(host, activityBinding, host.Haptics);
  const onSwipeEnd = compileFn('binding, Haptics', swipeEndClick[1]).bind(host, activityBinding, host.Haptics);

  // Verify initial session A targeting
  onActivityClick({});
  assert.deepEqual(calls.at(-1), ['openRow', 'sess-A']);

  // Recycle node from session A -> session B without recreating closures
  entry.item = { row: rowB, group: { value: { id: 'pinned', parent: '' } } };
  calls.length = 0;

  onActivityClick({});
  host.batchSelection.active = true;
  onActivityClick({});
  host.batchSelection.active = false;
  onFamilyOpen();
  onContextMenu();
  onPinUp();
  onSwipeStart();
  onSwipeEnd();

  assert.deepEqual(calls, [
    ['openRow', 'sess-B'],
    ['toggleSelect', 'sess-B'],
    ['openRow', 'sess-B'],
    ['menu', 'sess-B', 'space-B'],
    ['movePin', 'up', 'sess-B'],
    ['markSeen', 'sess-B'],
    ['toggleMute', 'sess-B']
  ], 'every callback on a recycled family/swipe row must target session B, never session A');
});

test('taskRow teardown after taskRowsByKey clears or swaps never throws TypeError in deferred builder proxy getters', () => {
  const src = readEts('components/AgentListPage.ets');
  const start = src.indexOf('  private liveTaskBinding(');
  const end = src.indexOf('  @Builder private boundTaskRow(', start);
  assert.ok(start > 0 && end > start);
  const helperSrc = stripTypeScriptTypes('class Host {\n' + src.slice(start, end) + '\n}');
  const Host = new Function(helperSrc + '; return Host;')();
  const host = new Host();

  const rowV1 = { id: 't1', key: () => 'hub:m1:t1' };
  const rowV2 = { id: 't1', key: () => 'hub:m1:t1', rev: 2 };
  const bindingV1 = { bound: { value: rowV1 }, presentation: { activity: { id: 'a1' } }, key: 'hub:m1:t1' };
  const bindingV2 = { bound: { value: rowV2 }, presentation: { activity: { id: 'a2' } }, key: 'hub:m1:t1' };

  host.taskRowsByKey = new Map([['hub:m1:t1', bindingV1]]);

  // Simulate boundTaskRow's makeBuilderParameterProxy getters
  const proxy = {};
  Object.defineProperty(proxy, 'bound', { get: () => host.liveTaskBinding(bindingV1).bound });
  Object.defineProperty(proxy, 'presentation', { get: () => host.liveTaskBinding(bindingV1).presentation });
  Object.defineProperty(proxy, 'row', { get: () => host.liveTaskBinding(bindingV1) });

  assert.equal(proxy.bound.value, rowV1);

  // Live same-key replacement in taskRowsByKey is reflected immediately
  host.taskRowsByKey = new Map([['hub:m1:t1', bindingV2]]);
  assert.equal(proxy.bound.value, rowV2);
  assert.equal(proxy.presentation.activity.id, 'a2');

  // Clearing taskRowsByKey on grouping switch or row removal BEFORE ListItem.onDisAppear must not throw
  host.taskRowsByKey = new Map();
  let disappearedRow = null;
  assert.doesNotThrow(() => {
    disappearedRow = proxy.bound.value;
    void proxy.presentation;
    void proxy.row;
  });
  assert.equal(disappearedRow, rowV1);
});
