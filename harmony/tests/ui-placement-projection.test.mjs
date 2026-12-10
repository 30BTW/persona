import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('/UIPlacementsWire.ets')) {
      return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { projectUIPlacements } = await import('../entry/src/main/ets/core/UIPlacementProjection.ts');
const { showsConversationTopics } = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const { cases } = JSON.parse(readFileSync(new URL('../../spec/fixtures/ui-placements/upgrades.json', import.meta.url), 'utf8'));
const tasks = 'core/conversation.tasks';
const voice = 'module/voice/open';
const header = {
  id: 'core/conversation.header',
  entries: [tasks, voice, 'core/conversation.find'],
  variants: ['standard', 'spacious', 'dense', 'slim'],
};

test('Harmony inherits only its form factor in the shared three-layer upgrade fixture', () => {
  const { input, expected } = cases.find(row => row.name === 'three_layers_resolve_each_sheet_before_applying_the_next');
  const compact = expected.views.find(view => view.host === 'harmony');
  for (const recommendation of [input.before, input.after]) {
    const projected = projectUIPlacements(input.layout, recommendation, header, 'compact');
    const shared = compact.projection[0];
    assert.deepEqual(projected, {
      ...shared,
      entries: shared.entries.map(entry => ({ ...entry, binding: { ...entry.binding, hosts: ['harmony'] } })),
    });
    assert.deepEqual(projected.entries.filter(entry => entry.visibility !== 'hidden'), compact.visible);
    const regular = projectUIPlacements(input.layout, recommendation, header, 'regular');
    assert.equal(regular.entries[0].visibility, 'more');
    assert.equal(regular.limit, 5);
    assert.equal(regular.variant, 'spacious');
  }
});

test('the whole accepted baseline precedes overrides and the Harmony scope applies last in each sheet', () => {
  const { input } = cases.find(row => row.name === 'three_layers_resolve_each_sheet_before_applying_the_next');
  const layout = structuredClone(input.layout);
  layout.baseline.unshift({
    scope: 'harmony:compact', region_id: header.id, entries: [{ id: tasks, visibility: 'pinned' }],
    variant: 'dense', limit: 7,
  });
  const project = () => projectUIPlacements(layout, input.after, header, 'compact');
  assert.equal(project().entries[0].visibility, 'hidden', 'global override supersedes client baseline');
  assert.equal(project().variant, 'dense', 'absent override inherits the client baseline variant');
  layout.overrides.unshift({
    scope: 'harmony:compact', region_id: header.id, entries: [{ id: tasks, visibility: 'more' }], limit: 0,
  });
  assert.equal(project().entries[0].visibility, 'more');
  assert.equal(project().limit, 0, 'an explicit zero survives scope resolution');
});

test('an upgraded recommendation never activates an entry or a new host on its own', () => {
  const { input } = cases.find(row => row.name === 'existing_id_gets_its_first_phone_implementation');
  const region = {
    id: 'core/library.toolbar', entries: ['core/library.open', 'core/library.choose'], variants: ['standard'],
  };
  for (const recommendation of [input.before, input.after]) {
    assert.deepEqual(projectUIPlacements(input.layout, recommendation, region, 'compact').entries, []);
  }
  const threeLayers = cases.find(row => row.name === 'three_layers_resolve_each_sheet_before_applying_the_next').input;
  assert.deepEqual(
    projectUIPlacements(threeLayers.layout, threeLayers.after, header, 'regular'),
    projectUIPlacements(threeLayers.layout, threeLayers.before, header, 'regular'),
  );
});

test('the shared upgrade fixture keeps accepted order, grouping, and variant for a bound native host', () => {
  const { input, expected } = cases.find(row => row.name === 'frozen_visibility_order_group_and_variant');
  const layout = structuredClone(input.layout);
  const recommendations = structuredClone([input.before, input.after]);
  // Give this host the same accepted binding as the fixture's two existing hosts.
  for (const sheet of [layout.baseline, ...recommendations.map(value => value.baseline)]) {
    for (const bucket of sheet) {
      for (const entry of bucket.entries ?? []) {
        if (entry.binding?.hosts.includes('ios')) entry.binding.hosts.push('harmony');
      }
    }
  }
  const expectedView = expected.views.find(view => view.host === 'ios');
  for (const recommendation of recommendations) {
    const projection = projectUIPlacements(layout, recommendation, header, 'compact');
    assert.deepEqual(projection.entries.map(entry => ({
      region_id: projection.region_id, id: entry.id, visibility: entry.visibility,
      group: entry.binding.group, variant: projection.variant,
    })), expectedView.visible);
  }
});

test('unknown IDs, visibility values, variants, and scopes leave the inherited projection intact', () => {
  const { input } = cases.find(row => row.name === 'three_layers_resolve_each_sheet_before_applying_the_next');
  const layout = structuredClone(input.layout);
  layout.overrides.push(
    { scope: 'harmony:future', region_id: header.id, limit: 1, variant: 'dense' },
    { scope: 'harmony:regular', region_id: header.id, variant: 'future', order: ['core/future'],
      entries: [{ id: 'core/future', visibility: 'pinned' }, { id: tasks, visibility: 'future' }] },
  );
  assert.deepEqual(
    projectUIPlacements(layout, input.after, header, 'regular'),
    projectUIPlacements(input.layout, input.after, header, 'regular'),
  );
});

test('the native Topics action keeps its default unless an accepted Harmony placement hides it', () => {
  const { input } = cases.find(row => row.name === 'three_layers_resolve_each_sheet_before_applying_the_next');
  const layout = structuredClone(input.layout);
  const recommendation = structuredClone(input.after);
  const id = 'core/conversation.topics';
  const entry = { id, binding: { hosts: ['harmony'] }, visibility: 'more' };
  recommendation.baseline[0].entries.push(entry);
  assert.equal(showsConversationTopics(undefined, 'compact'), true);
  assert.equal(showsConversationTopics({ layout, recommendation }, 'compact'), true, 'recommendation alone');
  layout.baseline[0].entries.push(entry);
  assert.equal(showsConversationTopics({ layout, recommendation }, 'compact'), true, 'native More slot');
  layout.overrides.push(
    { scope: 'web:compact', region_id: header.id, entries: [{ id, visibility: 'hidden' }] },
  );
  assert.equal(showsConversationTopics({ layout, recommendation }, 'compact'), true, 'another client');
  layout.overrides.push(
    { scope: 'harmony:compact', region_id: header.id, entries: [{ id, visibility: 'hidden' }] },
  );
  assert.equal(showsConversationTopics({ layout, recommendation }, 'compact'), false);
  assert.equal(showsConversationTopics({ layout, recommendation }, 'regular'), true);
});
