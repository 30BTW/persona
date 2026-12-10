import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import {
  arrangeHarmonyNavigationPages,
  buildNavigationPutPayload,
  harmonySpaceForPageKey,
  isCanonicalPageHidden,
  mergeNavigationRecord,
  readSidebarPages
} from '../entry/src/main/ets/core/SidebarNavigation.ts';

const fixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/navigation/sidebar-page-aliases.json', import.meta.url), 'utf8'));
const spaces = ['overview', 'knowledge', 'schedules', 'settings'];

test('Web hides Knowledge and Schedules in the Harmony drawer using shared page IDs', () => {
  const pages = { order: [], shown: [], hidden: ['kb', 'routines'] };
  assert.deepEqual(arrangeHarmonyNavigationPages(spaces, pages, new Set()).shownSpaces, ['overview', 'settings']);
  assert.deepEqual(arrangeHarmonyNavigationPages(spaces, pages, new Set()).hiddenSpaces, ['knowledge', 'schedules']);
  assert.equal(isCanonicalPageHidden('knowledge', pages, new Set()), true);
  assert.equal(isCanonicalPageHidden('schedules', undefined, new Set(['routines'])), true);
});

test('Web and legacy Harmony records project the same way and save shared IDs with untouched fields', () => {
  for (const record of [fixture.web, { ...fixture.web, ...fixture.harmonyAliases }]) {
    const merged = mergeNavigationRecord({ main: 'example-chat' }, { start: 'knowledge', pages: record });
    const pages = readSidebarPages(merged.pages);

    assert.equal(harmonySpaceForPageKey(merged.start), 'knowledge');
    assert.equal(harmonySpaceForPageKey('routines'), 'schedules');
    assert.deepEqual(arrangeHarmonyNavigationPages(spaces, pages, new Set()), {
      shownSpaces: ['schedules', 'overview', 'settings'],
      hiddenSpaces: ['knowledge'],
      orderedCanonicalKeys: ['routines', 'kb', 'home', 'settings']
    });
    assert.deepEqual(buildNavigationPutPayload({ start: 'knowledge', pages }), {
      start: 'kb', pages: fixture.web
    });
    assert.equal(merged.main, 'example-chat');
  }
});

test('Saving mixed aliases deduplicates pages and keeps the assignment under the shared page ID', () => {
  const web = fixture.web;
  const merged = mergeNavigationRecord({}, {
    pages: { ...web, order: [...web.order, 'schedules', 'knowledge'], assign: { ...web.assign, knowledge: '' } }
  });
  assert.deepEqual(buildNavigationPutPayload({ pages: readSidebarPages(merged.pages) }).pages, web);
});
