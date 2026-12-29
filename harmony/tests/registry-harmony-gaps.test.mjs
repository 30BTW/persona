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

const REPO_ROOT = new URL('../../', import.meta.url);
const readSrc = (path) => readFileSync(new URL(path, REPO_ROOT), 'utf8');

// id -> [region, pre-adoption visibility]
const ITEMS = [
  ['core/conversation.review-session', 'core/conversation.header-overflow', 'more'],
  ['core/conversation.review-session-with', 'core/conversation.header-overflow', 'more'],
  ['core/conversation.pin', 'core/conversation.header', 'more'],
  ['core/conversation.delete', 'core/conversation.header', 'more'],
  ['core/conversation.background-activity', 'core/conversation.header', 'more'],
  ['core/conversation.screen', 'core/conversation.header-actions', 'pinned'],
  ['core/tasks.board-refresh', 'core/tasks.board-toolbar', 'pinned'],
  ['core/tasks.external-run', 'core/tasks.detail-toolbar', 'more'],
  // Section-three judgments: no exemption clause, so Harmony registers them too.
  ['core/tasks.add-gate', 'core/tasks.detail-toolbar', 'more'],
  ['core/tasks.mark-seen', 'core/tasks.detail-toolbar', 'pinned'],
  ['core/tasks.create', 'core/tasks.board-toolbar', 'pinned'],
  ['core/message.react', 'core/message.footer', 'more'],
  ['core/navigation.quick-palette', 'core/navigation.sidebar-header', 'pinned'],
  ['core/conversation.developer-share', 'core/conversation.header', 'more'],
];
const FORMS = ['compact', 'regular'];
const OWNER = { kind: 'hub_public', hub_scope: 'round2-hub', manager_id: 'carrier' };

function releasedEntry(form, region, id) {
  const bucket = HARMONY_UI_PLACEMENTS_RELEASED.find(
    (row) => row.regionId === region && row.scope === `harmony:${form}`);
  assert.ok(bucket, `generated ${region} harmony:${form} region`);
  const entry = bucket.entries.find((item) => item.id === id);
  assert.ok(entry, `${id} missing from generated harmony:${form}`);
  return entry;
}

function readWith(form, region, id, { source = 'released', visibility = 'more', sibling = false, webOverride = false } = {}) {
  const scope = `harmony:${form}`;
  const resolvedEntries = [];
  if (sibling) {
    resolvedEntries.push({ id: 'core/conversation.new-chat', visibility: 'pinned', source: 'adopted' });
  }
  resolvedEntries.push({ id, visibility, source });
  const layoutOverrides = webOverride ? [{
    scope: `web:${form}`, region_id: region,
    entries: [{ id, visibility: 'hidden', binding: { hosts: ['web'] } }],
  }] : [];
  return {
    layout: { owner: OWNER, revision: 'r-1', baseline: [], overrides: layoutOverrides },
    recommendation: { digest: 'd-1', baseline: [] },
    resolved: [{ scope, region_id: region, count_rule: 'none', entries: resolvedEntries }],
  };
}

test('all eight actions ship in Harmony released constants at their current position', () => {
  for (const [id, region, vis] of ITEMS) {
    for (const form of FORMS) {
      const entry = releasedEntry(form, region, id);
      assert.equal(entry.visibility, vis, `${id} harmony:${form} pre-adoption visibility`);
    }
  }
});

for (const [id, region] of ITEMS) {
  for (const form of FORMS) {
    test(`${id} (${form}) keeps current display without layout data`, () => {
      assert.equal(regionActionVisibility(undefined, form, region, id), undefined);
    });

    test(`${id} (${form}) stays visible on an old Hub that lacks the Harmony scope`, () => {
      const oldHub = {
        layout: { owner: OWNER, revision: 'old', baseline: [], overrides: [] },
        recommendation: { digest: 'old', baseline: [] },
        resolved: [],
      };
      assert.equal(regionActionVisibility(oldHub, form, region, id), undefined);
    });

    test(`${id} (${form}) is not adopted by adopting a sibling entry`, () => {
      const read = readWith(form, region, id, { sibling: true });
      assert.equal(regionActionVisibility(read, form, region, id), undefined);
    });

    test(`${id} (${form}) ignores a Web-only adoption/hide`, () => {
      const read = readWith(form, region, id, { webOverride: true });
      assert.equal(regionActionVisibility(read, form, region, id), undefined);
    });

    test(`${id} (${form}) hides after explicit Harmony adoption and returns on restore`, () => {
      const hidden = readWith(form, region, id, { source: 'override', visibility: 'hidden' });
      assert.equal(regionActionVisibility(hidden, form, region, id), 'hidden');
      const restored = readWith(form, region, id, { source: 'released' });
      assert.equal(regionActionVisibility(restored, form, region, id), undefined);
    });
  }
}

test('Harmony declarations exist for the new regions and task options', () => {
  const secondary = readSrc('harmony/entry/src/main/ets/core/SecondaryPlacements.ts');
  for (const id of [
    'core/conversation.review-session', 'core/conversation.review-session-with',
    'core/conversation.screen', 'core/tasks.board-refresh', 'core/tasks.external-run',
  ]) {
    assert.match(secondary, new RegExp(`option\\(\\s*'${id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}'`), id);
  }
  assert.match(secondary, /region\('headerOverflow', 'headerMenu', 'core\/conversation\.header-overflow'/);
  assert.match(secondary, /region\('headerActions', 'headerMenu', 'core\/conversation\.header-actions'/);

  const chat = readSrc('harmony/entry/src/main/ets/core/ConversationPlacements.ts');
  for (const id of ['core/conversation.pin', 'core/conversation.delete', 'core/conversation.background-activity']) {
    assert.match(chat, new RegExp(`id: '${id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}'`), id);
  }
  assert.match(chat, /menuIDs:\s*\['chat\.actions\.pin_ordinary', 'chat\.actions\.unpin_ordinary'\]/);
  // Default stays hidden in the declaration; the native fallback is the pre-adoption position.
  assert.match(chat, /id: 'core\/conversation\.delete'[\s\S]*?defaultVisibility: 'hidden', unboundVisibility: 'more'/);
});

test('display code reads the placement result at every bound mount point', () => {
  const reviewState = readSrc('harmony/entry/src/main/ets/models/SessionReviewMenuState.ets');
  assert.doesNotMatch(reviewState, /placementRegionActionVisible/);

  const reviewMenu = readSrc('harmony/entry/src/main/ets/components/SessionReviewMenu.ets');
  const reviewIdPattern = (id, constant) => new RegExp(
    `placementRegionActionVisible\\(this\\.placementFormFactor,\\s*(?:'core/conversation\\.header-overflow'|REVIEW_OVERFLOW_REGION),\\s*(?:'${id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}'|${constant})\\)`, 'g');
  for (const [id, constant] of [
    ['core/conversation.review-session', 'REVIEW_SESSION_ID'],
    ['core/conversation.review-session-with', 'REVIEW_WITH_ID'],
  ]) {
    // Main line renders the two entries once in TitleSessionActionsMenu and
    // once in the keyboard chooser; the fallback menu delegates to Title.
    assert.equal((reviewMenu.match(reviewIdPattern(id, constant)) || []).length, 2, `${id} gated in title menu and chooser`);
  }
  // SessionActionsMenu has no duplicate review entries: it delegates to
  // TitleSessionActionsMenu with grouped:false, so the title gates control it.
  const fallbackStart = reviewMenu.indexOf('export struct SessionActionsMenu');
  const chooserStart = reviewMenu.indexOf('export struct SessionActionsChooserList');
  const fallback = reviewMenu.slice(fallbackStart, chooserStart);
  assert.match(fallback, /TitleSessionActionsMenu\(\{[\s\S]*?grouped:\s*false/);
  assert.doesNotMatch(fallback, /placementRegionActionVisible|session_review/);
  // Menu/list entries are conditionally rendered, not given an unverified visibility attribute.
  assert.doesNotMatch(reviewMenu, /\.visibility\([^\n]*placementRegionActionVisible/);
  assert.doesNotMatch(reviewMenu, /sessionReviewRows|reviewWithRows/);
  assert.match(reviewMenu, /function reviewEntryVisible\(model: ClientModel, formFactor: UIPlacementFormFactor, id: string\)/);
  assert.match(reviewMenu, /REVIEW_SESSION_ID[\s\S]{0,400}REVIEW_WITH_ID/);
  // The reviewer sublist only renders while the "Review with..." entry is visible.
  const chooser = reviewMenu.slice(reviewMenu.indexOf('export struct SessionActionsChooserList'));
  assert.match(chooser, /showPicker\(this\.model\) &&[\s\S]{0,200}?placementRegionActionVisible\([^)]*REVIEW_WITH_ID[\s\S]{0,1500}?if \(this\.pickerOpen\)/);
  // Chooser height accounting excludes hidden review rows.
  const heights = reviewMenu.slice(reviewMenu.indexOf('export function sessionActionsChooserHeights'));
  assert.match(heights, /reviewEntryVisible\(model, formFactor, REVIEW_SESSION_ID\)/);
  assert.match(heights, /reviewEntryVisible\(model, formFactor, REVIEW_WITH_ID\)/);

  const index = readSrc('harmony/entry/src/main/ets/pages/Index.ets');
  assert.match(index, /screenEntryVisible\(\)/);
  assert.match(index, /headerMenuEntryVisible\('background-activity-menu'\)/);

  const tasks = readSrc('harmony/entry/src/main/ets/components/CoreTasksView.ets');
  for (const [placement, id] of [
    ['boardPlacement', 'core/tasks.board-refresh'],
    ['boardPlacement', 'core/tasks.create'],
    ['taskPlacement', 'core/tasks.external-run'],
    ['taskPlacement', 'core/tasks.add-gate'],
    ['taskPlacement', 'core/tasks.mark-seen'],
  ]) {
    const pattern = new RegExp(`${placement}\\.visibility\\.get\\('${id}'\\) !== 'hidden' \\? Visibility\\.Visible : Visibility\\.None`);
    assert.match(tasks, pattern, `${placement} ${id}`);
  }

  const inbox = readSrc('harmony/entry/src/main/ets/components/InboxWorkspacePage.ets');
  assert.match(inbox, /'core\/message\.footer', 'core\/message\.react'\)[\s\S]{0,200}Visibility\.None/);

  assert.match(index, /paletteEntryVisible\(\)/);
  const chat = readSrc('harmony/entry/src/main/ets/core/ConversationPlacements.ts');
  assert.match(chat, /id: 'core\/conversation\.developer-share'/);

  const conversation = readSrc('harmony/entry/src/main/ets/components/Conversation.ets');
  assert.match(conversation, /placementFormFactor: this\.placementFormFactor/);
});

test('review entries hide independently from each other', () => {
  const region = 'core/conversation.header-overflow';
  for (const form of FORMS) {
    const read = {
      layout: { owner: OWNER, revision: 'r-1', baseline: [], overrides: [] },
      recommendation: { digest: 'd-1', baseline: [] },
      resolved: [{
        scope: `harmony:${form}`, region_id: region, count_rule: 'none',
        entries: [
          { id: 'core/conversation.review-session', visibility: 'hidden', source: 'override' },
          { id: 'core/conversation.review-session-with', visibility: 'pinned', source: 'adopted' },
        ],
      }],
    };
    assert.equal(regionActionVisibility(read, form, region, 'core/conversation.review-session'), 'hidden');
    assert.notEqual(regionActionVisibility(read, form, region, 'core/conversation.review-session-with'), 'hidden');

    const inverse = {
      ...read,
      resolved: [{
        scope: `harmony:${form}`, region_id: region, count_rule: 'none',
        entries: [
          { id: 'core/conversation.review-session', visibility: 'more', source: 'adopted' },
          { id: 'core/conversation.review-session-with', visibility: 'hidden', source: 'override' },
        ],
      }],
    };
    assert.notEqual(regionActionVisibility(inverse, form, region, 'core/conversation.review-session'), 'hidden');
    assert.equal(regionActionVisibility(inverse, form, region, 'core/conversation.review-session-with'), 'hidden');
  }
});

test('settings exposes the new header menu group and task rows', () => {
  const settings = readSrc('harmony/entry/src/main/ets/components/ConversationLayoutSettings.ets');
  assert.match(settings, /'headerMenu'/);
  assert.match(settings, /group === 'headerMenu'[\s\S]*conversation_layout_header/);
});

test('fixed-surface rows expose only shown/hidden and no ordering', async () => {
  const { conversationPlacementRows } = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
  const id = 'core/composer.pin-conversation-model';
  const read = {
    layout: { owner: OWNER, revision: 'r', baseline: [], overrides: [] },
    recommendation: {
      digest: 'd',
      baseline: [{
        scope: 'harmony:compact', region_id: 'core/composer.actions',
        entries: [{ id, visibility: 'pinned', binding: { hosts: ['harmony'] } }],
      }],
    },
    resolved: [{
      scope: 'harmony:compact', region_id: 'core/composer.actions', count_rule: 'overflow',
      entries: [{ id, visibility: 'pinned', source: 'adopted' }],
    }],
  };
  const rows = conversationPlacementRows(read, 'compact', 'ready', 'composer');
  const row = rows.find((item) => item.id === id);
  assert.ok(row);
  assert.equal(row.visibilityOnly, true);
  assert.equal(row.moveUp, undefined);
  assert.equal(row.moveDown, undefined);

  const settings = readSrc('harmony/entry/src/main/ets/components/ConversationLayoutSettings.ets');
  assert.match(settings, /if \(row\.visibilityOnly\)[\s\S]*?\['pinned', 'hidden', 'restore'\]/);
});

test('visibility-only rows remember their native position and select shown/hidden', async () => {
  const { visibilityOnlySelectedChoice } = await import('../entry/src/main/ets/core/UIPlacementProjection.ts');
  assert.equal(visibilityOnlySelectedChoice('more'), 'pinned');
  assert.equal(visibilityOnlySelectedChoice('pinned'), 'pinned');
  assert.equal(visibilityOnlySelectedChoice('hidden'), 'hidden');

  const { secondaryPlacementRows } = await import('../entry/src/main/ets/core/SecondaryPlacements.ts');
  const rows = secondaryPlacementRows(undefined, 'compact', 'ready', 'headerOverflow');
  const review = rows.find((row) => row.id === 'core/conversation.review-session');
  assert.ok(review);
  assert.equal(review.visibility, 'more');
  assert.equal(review.nativeVisibility, 'more');
  assert.equal(review.visibilityOnly, true);

  const tasks = secondaryPlacementRows(undefined, 'compact', 'ready', 'taskDetail');
  const external = tasks.find((row) => row.id === 'core/tasks.external-run');
  assert.equal(external.nativeVisibility, 'more');
  const markSeen = tasks.find((row) => row.id === 'core/tasks.mark-seen');
  assert.equal(markSeen.nativeVisibility, 'pinned');

  const settings = readSrc('harmony/entry/src/main/ets/components/ConversationLayoutSettings.ets');
  assert.match(settings, /row\.visibilityOnly && choice === 'pinned'[\s\S]*?row\.nativeVisibility/);
  assert.match(settings, /selectedChoiceIndex\(row\)/);
  assert.match(settings, /\.selected\(this\.selectedChoiceIndex\(row\)\)/);
  assert.match(settings, /\.value\(this\.positionLabel\(this\.selectedChoice\(row\), section, !!row\.visibilityOnly\)\)/);
  assert.match(settings, /\.accessibilityText\(label \+ ' · ' \+ this\.positionLabel\(this\.selectedChoice\(row\), section, !!row\.visibilityOnly\)\)/);
  // The shown choice maps back to the native position, never a blanket pinned.
  assert.match(settings, /choice = row\.nativeVisibility \?\? 'pinned'/);
});

test('header menu rows keep main-line ordering behavior without extra move arrows', async () => {
  const { conversationPlacementRows } = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
  const rows = conversationPlacementRows(undefined, 'compact', 'ready', 'header');
  const share = rows.find((row) => row.id === 'core/conversation.share');
  assert.ok(share);
  assert.equal(share.moveUp, undefined);
  assert.equal(share.moveDown, undefined);
});
