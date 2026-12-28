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

const { placementMovePatch } =
  await import('../entry/src/main/ets/core/UIPlacementProjection.ts');

const OWNER = { kind: 'hub_public', hub_scope: 'move-hub', manager_id: 'carrier' };
const region = { id: 'core/tasks.detail-toolbar', entries: ['a', 'b'], variants: [] };
const scope = 'harmony:compact';
const bound = (id, visibility = 'hidden') => ({
  id, visibility, binding: { hosts: ['harmony'] },
});

function readWithRecommendation(entries, accepted = []) {
  return {
    layout: { owner: OWNER, revision: 'r1', baseline: accepted, overrides: [] },
    recommendation: { digest: 'd1', baseline: [{ scope, region_id: region.id, entries }] },
  };
}

const row = (id, visibility, extra = {}) => ({
  id, region, visibility, canEdit: true, moveDown: 'b', ...extra,
});

test('moving a visible unadopted peer restores both current visibilities after binding', () => {
  const read = readWithRecommendation([bound('a'), bound('b')]);
  const moved = row('a', 'pinned');
  const neighbor = { id: 'b', region, visibility: 'pinned' };
  const patch = placementMovePatch(read, 'compact', moved, 1, neighbor);
  const visibilityWrites = patch.operations
    .filter((op) => op.op === 'set_visibility')
    .map((op) => [op.target.id, op.visibility]);
  assert.deepEqual(visibilityWrites.sort(), [['a', 'pinned'], ['b', 'pinned']]);
  assert.equal(patch.operations.at(-1).op, 'move_before');
  const adopted = patch.operations.filter((op) => op.op === 'adopt_recommendation');
  assert.equal(adopted.length, 2);
});

test('an adopted move emits only move_before without visibility writes', () => {
  const accepted = [{ scope, region_id: region.id, entries: [bound('a', 'pinned'), bound('b', 'pinned')] }];
  const read = readWithRecommendation([bound('a'), bound('b')], accepted);
  const patch = placementMovePatch(read, 'compact', row('a', 'pinned'), 1,
    { id: 'b', region, visibility: 'pinned' });
  assert.deepEqual(patch.operations.map((op) => op.op), ['move_before']);
});

test('moving hidden rows does not write a visibility restore', () => {
  const read = readWithRecommendation([bound('a'), bound('b')]);
  const patch = placementMovePatch(read, 'compact', row('a', 'hidden'), 1,
    { id: 'b', region, visibility: 'hidden' });
  assert.deepEqual(patch.operations.filter((op) => op.op === 'set_visibility'), []);
  assert.equal(patch.operations.at(-1).op, 'move_before');
});
