import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { registerSidebarGroupHost } from './support/sidebar-group-host.mjs';

registerSidebarGroupHost();
const base = new URL('../entry/src/main/ets/', import.meta.url);
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
const { ScheduledChatOrigins, assistantSidebarChats } = await import('../entry/src/main/ets/models/AssistantRecentChats.ets');
const { orthogonalSidebarChats } = await import('../entry/src/main/ets/models/OrthogonalSidebarChats.ets');
const { SidebarGroupList } = await import('../entry/src/main/ets/components/SidebarConversationGroups.ets');
const { filterSidebarConversationRows } = await import('../entry/src/main/ets/core/SidebarNavigation.ts');
const { isDeletedConversation } = await import('../entry/src/main/ets/core/RemovalRules.ts');
const { decodePlacementRead } = await import('../entry/src/main/ets/core/UIPlacementsLegacyCompat.ts');
const secondary = await import('../entry/src/main/ets/core/SecondaryPlacements.ts');

// Execute the production page projection and controls, omitting ArkUI builder syntax.
function page(path, names, deps) {
  const lines = readFileSync(new URL(path, base), 'utf8').split('\n');
  const methods = names.map(name => {
    const i = lines.findIndex(line => line.startsWith('  ') &&
      line.trim().replace(/^(?:@Computed |private |get )+/, '').startsWith(name + '('));
    assert.ok(i >= 0, name);
    const end = lines[i].endsWith('}') ? i : lines.indexOf('  }', i);
    assert.ok(end >= i, name);
    return lines.slice(i, end + 1).join('\n').replace('@Computed ', '');
  });
  const code = stripTypeScriptTypes('class Host {\n' + methods.join('\n') + '\n}');
  return new Function(...Object.keys(deps), 'return ' + code)(...Object.values(deps));
}
const Index = page('pages/Index.ets',
  ['syncConversationRows', 'syncDerivedSidebarState', 'sidebarLayoutVariantChanged', 'placementFormFactor'],
  {...secondary, Wire, reconcileBoundRows, filterSidebarConversationRows, isDeletedConversation});
const Inbox = page('components/InboxWorkspacePage.ets',
  ['inboxListPlacement', 'inboxDetailPlacement', 'inboxListControlShown', 'foldersAvailable',
    'moreInboxListControls', 'inboxDetailActions', 'leadingInboxDetailActions', 'trailingInboxDetailActions'],
  {...secondary, tr: key => key});

const owner = {kind: 'hub_public', hub_scope: 'hub', manager_id: 'work'};
const sidebarRegion = 'core/navigation.sidebar-conversations';
const detailRegion = 'core/inbox.detail-toolbar';
const listRegion = 'core/inbox.list-toolbar';
const badge = 'core/navigation.conversation-row-direction-badge';
const entry = (id, visibility = 'pinned') => ({id, visibility, source: 'override'});
const bucket = (region_id, count_rule, limit, entries, form = 'compact') => ({
  region_id, scope: 'harmony:' + form, count_rule, limit, entries
});
function snapshot(resolved, effective = []) {
  const value = decodePlacementRead({
    layout: {owner, revision: 'r1', baseline: effective, overrides: []},
    recommendation: {digest: 'catalog', baseline: effective}, resolved, effective
  }, owner);
  assert.ok(value);
  value.entryPresentation = true;
  return value;
}
const chats = ['a', 'b', 'c', 'd', 'e', 'f', 'g'];
const rows = ['main', 'pin', ...chats].map(session_id =>
  ResourceRow.from({session_id, machine_id: 'computer', title: session_id, manager: 'work'}, 'conversation'));
const origins = new ScheduledChatOrigins([], []);
function sidebar(read) {
  const model = {publicPlacementRead: read, profile: {id: 'hub', manager: 'work'}, conversations: rows,
    scope: () => 'scope', connectionGeneration: () => 1, sidebarThreeColumnEnabled: () => false,
    conversationOrder: chats, mainId: 'main', mainMachineId: 'computer',
    sidebarConfig: JSON.stringify({conversation_pins_supported: true, pinned_conversations: [{conversation_id: 'pin', machine_id: 'computer'}]})};
  return Object.assign(new Index(), {model, wide: () => false, spacesShown: true, sidebarMounted: true,
    derivedSidebar: false, sidebarGroups: new SidebarGroupList(),
    reconcileWidePairingState() {},
    sidebarDirectionTree: {runningConversationIds: () => new Set()},
    sidebarTaskHistory: {refresh() {}, known: () => origins},
    conversationGroupActions: {groups: [], bind() {}, actionSnapshot() {}},
    recentConversationRowBindings: [], directionRowBindings: [], pinnedConversationRowBindings: []});
}
const boundIds = bindings => bindings.map(b => b.value.id);
const sidebarLimit = (limit, form) => bucket(sidebarRegion, 'content', limit, [entry(badge, 'hidden')], form);

for (const [limit, count] of [[3, 3], [0, chats.length]]) {
  test('B43 sidebar content limit ' + limit + ' reaches actual Index bindings without clipping pinned or reorder rows', () => {
    const shell = sidebar(snapshot([sidebarLimit(1, 'regular'), sidebarLimit(limit)]));
    shell.syncConversationRows();
    assert.deepEqual(boundIds(shell.pinnedConversationRowBindings), ['pin']);
    assert.deepEqual(boundIds(shell.conversationRowBindings), chats);
    assert.deepEqual(boundIds(shell.recentConversationRowBindings), chats.slice(0, count));
  });
}
test('B43 sidebar refreshed placements change Recent while the layout variant and roster stay identical', () => {
  const shell = sidebar(undefined);
  shell.syncConversationRows();
  assert.deepEqual(boundIds(shell.recentConversationRowBindings), chats.slice(0, 5));
  shell.model.publicPlacementRead = snapshot([sidebarLimit(3)]);
  shell.sidebarLayoutVariantChanged();
  assert.deepEqual(boundIds(shell.recentConversationRowBindings), chats.slice(0, 3));
});

test('B43 sidebar honors an older Hub effective limit in the absence of resolved', () => {
  const effective = [{region_id: sidebarRegion, scope: 'harmony:compact', limit: 2,
    entries: [{id: badge, visibility: 'hidden', binding: {hosts: ['harmony']}}]}];
  const shell = sidebar(snapshot(undefined, effective));
  shell.syncConversationRows();
  assert.deepEqual(boundIds(shell.recentConversationRowBindings), chats.slice(0, 2));
});

test('B43 assistantSidebarChats applies the ordinary chat budget without dropping a running chat', () => {
  const result = assistantSidebarChats(rows.slice(2), 'main', 'computer', {}, origins, 'hub', 'work', chats, new Set(['g']), 3);
  assert.deepEqual(result.recent.map(row => row.id), ['a', 'b', 'c', 'g']);
});

test('B43 orthogonalSidebarChats applies the ordinary chat budget without dropping a running chat', () => {
  const result = orthogonalSidebarChats(rows.slice(2), 'main', 'computer', {}, origins, 'hub', 'work', chats, new Set(['g']), undefined, 3);
  assert.deepEqual(result.recent.map(row => row.id), ['a', 'b', 'c', 'g']);
});

function inbox(read) {
  return Object.assign(new Inbox(), {model: {publicPlacementRead: read, scope: () => 'hub', connectionGeneration: () => 1},
    workspace: {isReference: () => false, selected: {kind: 'inbox', key: () => 'item'}, canWrite: () => true,
      isHandled: () => false, foldersSupported: false, knownFolderPaths: () => []},
    placementFormFactor: 'compact', activeTab: 'inbox', revealedListControls: []});
}
const controls = ['filters', 'search', 'folders', 'source-scopes'];
const inboxId = name => 'core/inbox.' + name;
const controlIds = items => items.map(item => item.id);
const inboxEntry = (name, visibility) => entry(inboxId(name), visibility);

for (const limit of [1, 0]) {
  test('B43 Inbox list applies truncate ' + limit + ' after availability and keeps explicit More and hidden distinct', () => {
    const region = bucket(listRegion, 'truncate', limit, [
      inboxEntry('folders'), inboxEntry('search'), inboxEntry('filters'), inboxEntry('source-scopes', 'hidden'),
      inboxEntry('history', 'more'), inboxEntry('history-refresh', 'hidden'), inboxEntry('selection-actions', 'hidden')
    ]);
    const view = inbox(snapshot([region]));
    assert.deepEqual(controlIds(view.moreInboxListControls), [inboxId('history')]);
    const available = controls.filter(id => id !== 'folders' || view.foldersAvailable());
    assert.deepEqual(available.filter(name => view.inboxListControlShown(inboxId(name))), limit ? ['search'] : []);
  });
}

for (const limit of [1, 0]) {
  test('B43 Inbox detail applies overflow ' + limit + ' in server order and never revives hidden actions', () => {
    const region = bucket(detailRegion, 'overflow', limit, [
      inboxEntry('create-todo'), inboxEntry('hand-off'), inboxEntry('detail-status', 'more'), inboxEntry('reply-quote', 'hidden')
    ]);
    const view = inbox(snapshot([region]));
    const toolbar = [...view.leadingInboxDetailActions(), ...view.trailingInboxDetailActions()];
    const more = view.inboxDetailActions('more');
    assert.deepEqual([controlIds(toolbar), controlIds(more)], [
      (limit ? ['create-todo'] : []).map(inboxId), (limit ? ['hand-off', 'detail-status'] : ['create-todo', 'hand-off', 'detail-status']).map(inboxId)
    ]);
  });
}

test('B43 Inbox legacy effective limit still constrains pinned results and respects hidden entries', () => {
  const ids = ['detail-status', 'hand-off', 'create-todo', 'reply-quote'];
  const view = inbox(snapshot(undefined, [{
    scope: 'harmony:compact', region_id: detailRegion, limit: 1,
    entries: ids.map(name => ({id: inboxId(name), binding: {hosts: ['harmony']},
      visibility: name === 'detail-status' || name === 'reply-quote' ? 'hidden' : 'pinned'}))
  }]));
  assert.deepEqual([controlIds(view.inboxDetailActions('pinned')), controlIds(view.inboxDetailActions('more'))],
    [[inboxId('hand-off')], [inboxId('create-todo')]]);
});

test('B43 Inbox detail assigns available slots before overflow when an action has no target', () => {
  const region = bucket(detailRegion, 'overflow', 1, [
    inboxEntry('create-todo'), inboxEntry('hand-off'), inboxEntry('detail-status'), inboxEntry('reply-quote', 'hidden')
  ]);
  const view = inbox(snapshot([region]));
  view.workspace.selected.kind = 'conversation';
  assert.deepEqual([controlIds(view.inboxDetailActions('pinned')), controlIds(view.inboxDetailActions('more'))],
    [[inboxId('hand-off')], [inboxId('detail-status')]]);
});

test('B43 Inbox zero limit governs the separately mounted message reply action', () => {
  const view = inbox(snapshot([bucket(detailRegion, 'overflow', 0, [inboxEntry('reply-quote')])]));
  assert.equal(view.inboxDetailPlacement.visibility.get(inboxId('reply-quote')), 'more');
});

test('B43 Inbox zero limit also governs the actual embedded history refresh action', () => {
  const History = page('components/AssistantNotificationsPage.ets', ['historyRefreshPlacement'], secondary);
  const view = new History();
  view.placementFormFactor = 'regular';
  view.model = {publicPlacementRead: snapshot([
    bucket(listRegion, 'truncate', 0, [inboxEntry('history-refresh')], 'regular')
  ])};
  assert.equal(view.historyRefreshPlacement, 'hidden');
});

test('B43 sidebar regular scope reserves the explicit ordinary-chat limit independently of active rows', () => {
  const shell = sidebar(snapshot([sidebarLimit(1), sidebarLimit(3, 'regular')]));
  shell.wide = () => true;
  shell.sidebarDirectionTree.runningConversationIds = () => new Set(['a', 'g']);
  shell.syncConversationRows();
  assert.deepEqual(boundIds(shell.recentConversationRowBindings), ['a', 'b', 'c', 'd', 'g']);
});

function overrideOnlySnapshot(overrides, baseline = []) {
  const value = decodePlacementRead({
    layout: { owner, revision: 'r1', baseline, overrides },
    recommendation: { digest: 'catalog', baseline: [] },
  }, owner);
  assert.ok(value);
  return value;
}

for (const [limit, count] of [[2, 2], [0, chats.length]]) {
  test('sidebar applies limit-only override (' + limit + ') with empty entries when resolved and effective are absent', () => {
    const read = overrideOnlySnapshot([{ scope: 'harmony:compact', region_id: sidebarRegion, limit }]);
    assert.equal(secondary.sidebarRecentLimit(read, 'compact'), limit);
    const shell = sidebar(read);
    shell.syncConversationRows();
    assert.deepEqual(boundIds(shell.recentConversationRowBindings), chats.slice(0, count));
  });
}

test('sidebar applies global-scope limit-only override and ignores invalid limits without resolved/effective', () => {
  const globalLimit = overrideOnlySnapshot([{ scope: 'global', region_id: sidebarRegion, limit: 3 }]);
  assert.equal(secondary.sidebarRecentLimit(globalLimit, 'compact'), 3);
  const shell = sidebar(globalLimit);
  shell.syncConversationRows();
  assert.deepEqual(boundIds(shell.recentConversationRowBindings), chats.slice(0, 3));

  const invalidLimit = overrideOnlySnapshot([{ scope: 'harmony:compact', region_id: sidebarRegion, limit: -1 }]);
  assert.equal(secondary.sidebarRecentLimit(invalidLimit, 'compact'), undefined);
  const fallbackShell = sidebar(invalidLimit);
  fallbackShell.syncConversationRows();
  assert.deepEqual(boundIds(fallbackShell.recentConversationRowBindings), chats.slice(0, 5));
});

for (const limit of [1, 0]) {
  test('Inbox list applies limit-only override (' + limit + ') with empty entries when resolved and effective are absent', () => {
    const read = overrideOnlySnapshot([{ scope: 'harmony:compact', region_id: listRegion, limit }]);
    const view = inbox(read);
    const shown = ['history', 'filters', 'search', 'source-scopes', 'selection-actions']
      .filter(name => view.inboxListPlacement.visibility.get(inboxId(name)) === 'pinned');
    assert.deepEqual(shown, limit ? ['history'] : []);
  });

  test('Inbox detail applies limit-only override (' + limit + ') with empty entries when resolved and effective are absent', () => {
    const read = overrideOnlySnapshot([{ scope: 'harmony:compact', region_id: detailRegion, limit }]);
    const view = inbox(read);
    const pinned = controlIds(view.inboxDetailActions('pinned'));
    const more = controlIds(view.inboxDetailActions('more'));
    assert.deepEqual([pinned, more], [
      (limit ? ['detail-status'] : []).map(inboxId),
      (limit ? ['hand-off', 'create-todo'] : ['detail-status', 'hand-off', 'create-todo']).map(inboxId),
    ]);
    assert.equal(view.inboxDetailPlacement.visibility.get(inboxId('reply-quote')), limit ? 'pinned' : 'more');
  });
}

test('embedded history refresh applies limit-only override (0) with empty entries when resolved and effective are absent', () => {
  const History = page('components/AssistantNotificationsPage.ets', ['historyRefreshPlacement'], secondary);
  const view = new History();
  view.placementFormFactor = 'regular';
  view.model = {
    publicPlacementRead: overrideOnlySnapshot([{ scope: 'harmony:regular', region_id: listRegion, limit: 0 }]),
  };
  assert.equal(view.historyRefreshPlacement, 'hidden');
});
