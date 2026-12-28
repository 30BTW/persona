import assert from 'node:assert/strict';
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

const {
  conversationHeaderLayout,
  conversationHeaderPatch,
  conversationHeaderRows,
} = await import('../entry/src/main/ets/core/ConversationPlacements.ts');

const HEADER = 'core/conversation.header';
const FORMS = ['compact', 'regular'];
const TARGETS = [
  'core/conversation.pin',
  'core/conversation.delete',
  'core/conversation.background-activity',
  'core/conversation.developer-share',
];
const OWNER = { kind: 'hub_public', hub_scope: 'header-fix', manager_id: 'carrier' };

function headerRead(form, { recommendation = [], layoutBaseline = [], overrides = [], resolved } = {}) {
  return {
    layout: { owner: OWNER, revision: 'r-1', baseline: layoutBaseline, overrides },
    recommendation: { digest: 'd-1', baseline: recommendation },
    ...(resolved ? { resolved } : {}),
  };
}

function recommendedEntry(id, visibility = 'hidden') {
  return { id, visibility, binding: { hosts: ['harmony'] } };
}

function recommendationBaseline(form, ids = TARGETS) {
  return [{ scope: `harmony:${form}`, region_id: HEADER, entries: ids.map((id) => recommendedEntry(id)) }];
}

function override(form, id, visibility) {
  return { scope: `harmony:${form}`, region_id: HEADER, entries: [{ id, visibility }] };
}

function resolvedRegion(form, entries) {
  return [{ scope: `harmony:${form}`, region_id: HEADER, count_rule: 'overflow', entries }];
}

for (const form of FORMS) {
  const scenarios = {
    'empty layout': headerRead(form),
    'another item adopted': headerRead(form, {
      layoutBaseline: [{
        scope: `harmony:${form}`, region_id: HEADER,
        entries: [{ id: 'core/conversation.share', visibility: 'pinned', binding: { hosts: ['harmony'] } }],
      }],
      recommendation: recommendationBaseline(form, [...TARGETS, 'core/conversation.share']),
    }),
  };

  // Resolved data mirrors the released/more defaults, as returned by a Hub that has not adopted the leaves.
  const releasedRows = conversationHeaderRows(undefined, form, 'ready');
  scenarios['resolved data'] = headerRead(form, {
    recommendation: recommendationBaseline(form),
    resolved: resolvedRegion(form, releasedRows.map((row) => ({
      id: row.id, visibility: row.visibility, source: 'released',
    }))),
  });

  for (const [name, read] of Object.entries(scenarios)) {
    test(`header settings rows match the menu layout (${form}, ${name})`, () => {
      const layout = conversationHeaderLayout(read, form);
      const rows = conversationHeaderRows(read, form, 'ready');
      for (const row of rows) {
        assert.equal(row.visibility, layout.visibility.get(row.id), `${form}/${name}/${row.id}`);
      }
      for (const id of TARGETS) {
        const row = rows.find((candidate) => candidate.id === id);
        assert.ok(row, id);
        assert.equal(row.visibility, 'more');
        assert.equal(layout.visibility.get(id), 'more');
        assert.equal(row.moveUp, undefined);
        assert.equal(row.moveDown, undefined);
      }
    });
  }

  test(`unadopted header row can be hidden directly and restored (${form})`, () => {
    const read = headerRead(form, { recommendation: recommendationBaseline(form) });
    const rows = conversationHeaderRows(read, form, 'ready');
    const pin = rows.find((row) => row.id === TARGETS[0]);
    assert.equal(pin.visibility, 'more', 'settings must not show the unadopted native position as hidden');

    const hidePatch = conversationHeaderPatch(read, form, TARGETS[0], 'hidden');
    assert.ok(hidePatch, 'selecting hidden must produce an edit patch');
    assert.ok(hidePatch.operations.some((op) => op.op === 'set_visibility' && op.target.id === TARGETS[0] && op.visibility === 'hidden'));

    // Applying set_visibility records an override over the adopted binding; the menu layout hides the item.
    const adoptedBaseline = [{
      scope: `harmony:${form}`, region_id: HEADER,
      entries: [{ id: TARGETS[0], visibility: 'more', binding: { hosts: ['harmony'] } }],
    }];
    const hiddenRead = headerRead(form, {
      layoutBaseline: adoptedBaseline,
      recommendation: recommendationBaseline(form),
      overrides: [override(form, TARGETS[0], 'hidden')],
    });
    assert.equal(conversationHeaderLayout(hiddenRead, form).visibility.get(TARGETS[0]), 'hidden');
    const hiddenRow = conversationHeaderRows(hiddenRead, form, 'ready')
      .find((row) => row.id === TARGETS[0]);
    assert.equal(hiddenRow.visibility, 'hidden');

    const restorePatch = conversationHeaderPatch(hiddenRead, form, TARGETS[0], 'restore');
    assert.ok(restorePatch);
    assert.ok(restorePatch.operations.some((op) => op.op === 'clear_override' && op.target.id === TARGETS[0]));

    // Clearing the override returns the accepted visible position.
    const restoredRead = headerRead(form, {
      layoutBaseline: adoptedBaseline,
      recommendation: recommendationBaseline(form),
    });
    assert.equal(conversationHeaderLayout(restoredRead, form).visibility.get(TARGETS[0]), 'more');
    assert.equal(conversationHeaderRows(restoredRead, form, 'ready')
      .find((row) => row.id === TARGETS[0]).visibility, 'more');
  });
}
