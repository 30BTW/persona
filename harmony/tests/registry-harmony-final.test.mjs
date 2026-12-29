import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { registerHooks } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
});

const { HARMONY_UI_PLACEMENTS_RELEASED } =
  await import('../entry/src/main/ets/core/UIPlacementsReleasedGen.ts');
const { regionActionVisibility } =
  await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const { secondaryPlacementLayout: inboxSecondaryLayout } =
  await import('../entry/src/main/ets/core/SecondaryPlacements.ts');

const REPO_ROOT = new URL('../../', import.meta.url);
const readSrc = (path) => readFileSync(new URL(path, REPO_ROOT), 'utf8');

// region -> [id, native pre-adoption visibility, native selector/mount]
const ITEMS = [
  ['core/navigation.drawer-actions', 'core/navigation.drawer-spaces', 'pinned', 'spaces.domain_spaces'],
  ['core/navigation.drawer-actions', 'core/navigation.drawer-directions', 'pinned', 'spaces.directions_sheet'],
  ['core/navigation.drawer-actions', 'core/navigation.drawer-full-search', 'pinned', 'spaces.full_search'],
  ['core/navigation.drawer-actions', 'core/navigation.drawer-standing-auth', 'pinned', 'spaces.standing_auth'],
  ['core/navigation.drawer-actions', 'core/navigation.drawer-published-pages', 'pinned', 'spaces.published_pages'],
  ['core/navigation.drawer-actions', 'core/navigation.drawer-starred', 'pinned', 'spaces.starred'],
  ['core/shell.peer-menu', 'core/shell.peer-notifications', 'more', 'shell.menu.notifications'],
  ['core/shell.peer-menu', 'core/shell.new-chat-machine', 'more', 'shell.menu.new_chat_machine'],
  ['core/shell.peer-menu', 'core/shell.search-sessions', 'more', 'shell.menu.search_sessions'],
  ['core/spaces.assistant-menu', 'core/spaces.new-assistant', 'more', 'spaces.new_assistant'],
  ['core/spaces.assistant-menu', 'core/spaces.manage-assistants', 'more', 'spaces.manage_assistants'],
  ['core/knowledge.toolbar', 'core/knowledge.map', 'more', 'knowledge.map'],
  ['core/inbox.list-toolbar', 'core/inbox.sources', 'more', 'inbox.more.sources'],
  ['core/inbox.list-toolbar', 'core/inbox.compose', 'more', 'inbox.more.compose'],
  ['core/devices.actions', 'core/devices.remove-machine', 'pinned', 'machine.remove.button'],
];
const FORMS = ['compact', 'regular'];
const OWNER = { kind: 'hub_public', hub_scope: 'round2-hub', manager_id: 'carrier' };

function releasedEntry(form, region, id) {
  const bucket = HARMONY_UI_PLACEMENTS_RELEASED.find(
    (row) => row.regionId === region && row.scope === `harmony:${form}`,
  );
  assert.ok(bucket, `generated ${region} harmony:${form} region`);
  const entry = bucket.entries.find((item) => item.id === id);
  assert.ok(entry, `${id} missing from generated harmony:${form}`);
  return entry;
}

function readWith(form, region, id, { source = 'released', visibility = 'more', sibling = false, oldHub = false, otherHost = false } = {}) {
  const scope = `harmony:${form}`;
  const resolvedEntries = [];
  if (sibling) {
    resolvedEntries.push({ id: `${id}.sibling`, visibility: 'pinned', source: 'adopted' });
  }
  resolvedEntries.push({ id, visibility, source });
  if (oldHub) {
    // An older Hub knows other regions but not this placement region.
    return {
      layout: { owner: OWNER, revision: 'old', baseline: [], overrides: [] },
      recommendation: { digest: 'old', baseline: [] },
      resolved: [{ scope, region_id: 'core/conversation.header', count_rule: 'overflow', entries: [] }],
    };
  }
  const resolved = [{ scope, region_id: region, count_rule: 'none', entries: resolvedEntries }];
  if (otherHost) {
    // Another host (iOS compact) adopted a hidden override for the same ID.
    resolved.push({
      scope: 'ios:compact', region_id: region, count_rule: 'none',
      entries: [{ id, visibility: 'hidden', source: 'override' }],
    });
  }
  return {
    layout: { owner: OWNER, revision: 'r-1', baseline: [], overrides: [] },
    recommendation: { digest: 'd-1', baseline: [] },
    resolved,
  };
}

test('all fifteen final-gap entries ship at their current native position in both forms', () => {
  for (const [region, id, native] of ITEMS) {
    for (const form of FORMS) {
      assert.equal(releasedEntry(form, region, id).visibility, native, `${id} harmony:${form}`);
    }
  }
});

for (const [region, id] of ITEMS) {
  for (const form of FORMS) {
    test(`${id} (${form}) default: no layout data keeps the native control`, () => {
      assert.equal(regionActionVisibility(undefined, form, region, id), undefined);
    });

    test(`${id} (${form}) old Hub without the region keeps it visible`, () => {
      assert.equal(regionActionVisibility(readWith(form, region, id, { oldHub: true }), form, region, id), undefined);
    });

    test(`${id} (${form}) explicit hide removes it`, () => {
      const hidden = readWith(form, region, id, { source: 'override', visibility: 'hidden' });
      assert.equal(regionActionVisibility(hidden, form, region, id), 'hidden');
    });

    test(`${id} (${form}) restore returns to native visibility`, () => {
      const restored = readWith(form, region, id, { source: 'released' });
      assert.equal(regionActionVisibility(restored, form, region, id), undefined);
    });

    test(`${id} (${form}) stays native when a sibling entry is adopted`, () => {
      assert.equal(regionActionVisibility(readWith(form, region, id, { sibling: true }), form, region, id), undefined);
    });

    test(`${id} (${form}) stays visible when another host hides the same ID`, () => {
      assert.equal(regionActionVisibility(readWith(form, region, id, { otherHost: true }), form, region, id), undefined);
    });
  }
}

const REGION_MEMBERS = new Map();
for (const [region, id] of ITEMS) {
  if (!REGION_MEMBERS.has(region)) REGION_MEMBERS.set(region, []);
  REGION_MEMBERS.get(region).push(id);
}

for (const [region, ids] of REGION_MEMBERS) {
  for (const form of FORMS) {
    test(`hiding one item leaves siblings visible in ${region} (${form})`, () => {
      const hiddenId = ids[0];
      const siblingId = ids[1] ?? null;
      const entries = [{ id: hiddenId, visibility: 'hidden', source: 'override' }];
      if (siblingId) entries.push({ id: siblingId, visibility: 'pinned', source: 'adopted' });
      const read = {
        layout: { owner: OWNER, revision: 'r', baseline: [], overrides: [] },
        recommendation: { digest: 'd', baseline: [] },
        resolved: [{ scope: `harmony:${form}`, region_id: region, count_rule: 'none', entries }],
      };
      assert.equal(regionActionVisibility(read, form, region, hiddenId), 'hidden');
      if (siblingId) {
        assert.notEqual(regionActionVisibility(read, form, region, siblingId), 'hidden');
      }
    });
  }
}

test('display code reads the placement result at every final-gap mount', () => {
  const index = readSrc('harmony/entry/src/main/ets/pages/Index.ets');
  for (const [region, id, , selector] of ITEMS) {
    if (region === 'core/devices.actions') continue;
    const pattern = new RegExp(
      `shellEntryVisible\\('${region.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}',\\s*'${id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}'\\)`,
    );
    assert.match(index, pattern, `${selector} gated in Index.ets`);
  }
  // The per-computer group is one governed leaf covering the header and every item.
  assert.match(index, /eligibleLaunchComputers\(\)\.length > 1 &&[\s\S]{0,120}?shellEntryVisible\('core\/shell\.peer-menu', 'core\/shell\.new-chat-machine'\)/);
  // The machine remove entry lives in its own component and gates the danger-zone card.
  const removal = readSrc('harmony/entry/src/main/ets/components/RemovalActions.ets');
  assert.match(removal, /placementRegionActionVisible\(this\.placementFormFactor, 'core\/devices\.actions', 'core\/devices\.remove-machine'\)/);
  // Assistant commands self-hide and the separator only remains while a command is visible.
  assert.match(index, /assistantCommandsVisible\(\)/);
  assert.match(index, /if \(this\.assistantCommandsVisible\(\)\) Divider/);
});

test('hiding governed entries never leaves an empty module menu', () => {
  const index = readSrc('harmony/entry/src/main/ets/pages/Index.ets');
  // Knowledge keeps its unconditional "All" filter; inbox keeps Refresh (both outside the gated rows).
  assert.match(index, /id\('knowledge\.filter\.all'\)/);
  assert.match(index, /id\('inbox\.more\.refresh'\)/);
});

test('the assistant create/manage path remains reachable from Settings after hiding the popup commands', () => {
  const registry = readSrc('harmony/entry/src/main/ets/core/SettingsV2Registry.ts');
  assert.match(registry, /id: 'managers', category: 'assistant'/);
  const admin = readSrc('harmony/entry/src/main/ets/components/AdminWorkspacePage.ets');
  assert.match(admin, /\.id\('admin\.manager\.create'\)/);
  assert.match(admin, /this\.createManagerForm\(\)/);
});

test('Settings exposes the new shell and device groups with all fifteen rows', () => {
  const settings = readSrc('harmony/entry/src/main/ets/components/ConversationLayoutSettings.ets');
  assert.match(settings, /'shell', 'devices'/);
  assert.match(settings, /group === 'shell'[\s\S]*conversation_layout_shell/);
  // The devices group owns other computers' remove action; reuse the Machines title, not This device.
  assert.match(settings, /group === 'devices'\) return 'phone_machines'/);
  const secondary = readSrc('harmony/entry/src/main/ets/core/SecondaryPlacements.ts');
  for (const [region, id] of ITEMS) {
    assert.match(secondary, new RegExp(`option\\('${id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}'`), id);
    assert.match(secondary, new RegExp(`region\\('[a-zA-Z]+', '(?:shell|devices|inbox)', '${region.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}'`), region);
  }
});

const INBOX_COMPOSE_REGION = 'core/inbox.list-toolbar';
const INBOX_COMPOSE_ID = 'core/inbox.compose';

// Mirrors the mountFor closure of InboxWorkspacePage.inboxListPlacement.
function inboxComposeMountFor(activeTab) {
  return (id) => {
    if (id === 'core/inbox.history') return 'toolbar';
    if (activeTab !== 'inbox' || id === 'core/inbox.history-refresh') return '';
    return id === 'core/inbox.folders' ? '' : 'toolbar';
  };
}

// Builds the read from the shipped released rows, so the no-layout-data case
// uses the directory's real projection data rather than a hand-written value.
function releasedInboxRead(form, mutate) {
  const read = {
    layout: { owner: OWNER, revision: 'r-1', baseline: [], overrides: [] },
    recommendation: { digest: 'd-1', baseline: [] },
    resolved: HARMONY_UI_PLACEMENTS_RELEASED
      .filter((row) => row.scope === `harmony:${form}`)
      .map((row) => ({
        scope: row.scope,
        region_id: row.regionId,
        count_rule: row.countRule,
        entries: row.entries.map((entry) => ({ id: entry.id, visibility: entry.visibility, source: 'released' })),
      })),
  };
  if (mutate) mutate(read);
  return read;
}

for (const activeTab of ['inbox', 'history']) {
  for (const form of FORMS) {
    test(`inbox compose stays visible with no layout data, old Hub or shipped release (${form}, ${activeTab} tab)`, () => {
      const noLayout = inboxSecondaryLayout(undefined, form, 'inboxList', inboxComposeMountFor(activeTab));
      assert.notEqual(noLayout.visibility.get(INBOX_COMPOSE_ID), 'hidden');

      const oldHub = readWith(form, INBOX_COMPOSE_REGION, INBOX_COMPOSE_ID, { oldHub: true });
      const oldHubLayout = inboxSecondaryLayout(oldHub, form, 'inboxList', inboxComposeMountFor(activeTab));
      assert.notEqual(oldHubLayout.visibility.get(INBOX_COMPOSE_ID), 'hidden');

      const released = inboxSecondaryLayout(
        releasedInboxRead(form), form, 'inboxList', inboxComposeMountFor(activeTab),
      );
      assert.notEqual(released.visibility.get(INBOX_COMPOSE_ID), 'hidden');
    });

    test(`inbox compose hides on an explicit override and returns after restore (${form}, ${activeTab} tab)`, () => {
      const hiddenRead = releasedInboxRead(form, (read) => {
        const bucket = read.resolved.find((row) => row.region_id === INBOX_COMPOSE_REGION);
        const entry = bucket.entries.find((item) => item.id === INBOX_COMPOSE_ID);
        entry.visibility = 'hidden';
        entry.source = 'override';
      });
      const hidden = inboxSecondaryLayout(hiddenRead, form, 'inboxList', inboxComposeMountFor(activeTab));
      assert.equal(hidden.visibility.get(INBOX_COMPOSE_ID), 'hidden');

      const restored = inboxSecondaryLayout(
        releasedInboxRead(form), form, 'inboxList', inboxComposeMountFor(activeTab),
      );
      assert.notEqual(restored.visibility.get(INBOX_COMPOSE_ID), 'hidden');
    });
  }
}

test('the wide inbox filter menu reads core/inbox.compose at the compose builder call site', () => {
  const page = readSrc('harmony/entry/src/main/ets/components/InboxWorkspacePage.ets');
  const filtersStart = page.indexOf('@Builder inboxFilters()');
  const filtersEnd = page.indexOf('@Builder', filtersStart + '@Builder'.length);
  assert.notEqual(filtersStart, -1);
  assert.notEqual(filtersEnd, -1);
  const filters = page.slice(filtersStart, filtersEnd);
  assert.match(
    filters,
    /if \(this\.inboxListPlacement\.visibility\.get\('core\/inbox\.compose'\) !== 'hidden'\) this\.mailComposeMenuItem\(\)/,
  );
  // The compose item keeps the original two-layer condition chain inside its own builder.
  assert.doesNotMatch(filters, /tr\('compose'\)/);
  const builderStart = page.indexOf('@Builder', filtersEnd);
  const builderEnd = page.indexOf('@Builder', builderStart + '@Builder'.length);
  assert.notEqual(builderStart, -1);
  const builder = page.slice(builderStart, builderEnd === -1 ? page.length : builderEnd);
  assert.match(
    builder,
    /private mailComposeMenuItem\(\) \{\s*if \(!this\.toolbarActions\) \{\s*if \(this\.model\.mailModuleAllowed\(\)\) MenuItem\(\{content:tr\('compose'\)\}\)/,
  );
  // Refresh stays untouched and only exists for the wide (toolbarActions=false) menu.
  assert.match(
    filters,
    /if \(!this\.toolbarActions\) \{\s*MenuItem\(\{content:tr\('refresh'\)\}\)\.enabled\(!this\.workspace\.loading\)/,
  );
});

test('the compact inbox filter menu keeps both refresh and compose behind the wide-menu flag', () => {
  const page = readSrc('harmony/entry/src/main/ets/components/InboxWorkspacePage.ets');
  // The compose item only exists inside mailComposeMenuItem, whose first guard is !toolbarActions.
  const builderStart = page.indexOf('private mailComposeMenuItem()');
  assert.notEqual(builderStart, -1);
  const builderEnd = page.indexOf('private visibleInboxRows', builderStart);
  const builder = page.slice(builderStart, builderEnd);
  assert.match(builder, /^[\s\S]*?if \(!this\.toolbarActions\) \{\s*if \(this\.model\.mailModuleAllowed\(\)\) MenuItem/);
  // Refresh is directly inside the same wide-only branch of inboxFilters.
  const filtersStart = page.indexOf('@Builder inboxFilters()');
  const filtersEnd = page.indexOf('@Builder', filtersStart + '@Builder'.length);
  const filters = page.slice(filtersStart, filtersEnd);
  assert.match(filters, /if \(!this\.toolbarActions\) \{\s*MenuItem\(\{content:tr\('refresh'\)\}\)\.enabled/);
});
