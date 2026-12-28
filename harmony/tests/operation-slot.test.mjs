import test from 'node:test';
import assert from 'node:assert/strict';
import { OperationSlot } from '../entry/src/main/ets/core/OperationSlot.ts';

test('the task that owns the indicator releases it even when it cannot publish results', () => {
  const transitions = [];
  const slot = new OperationSlot(busy => transitions.push(busy));
  const abandoned = slot.begin(), successor = slot.begin();
  assert.equal(slot.finish(abandoned), false);
  assert.equal(slot.busy, true);
  assert.equal(slot.finish(successor), true);
  assert.equal(slot.finish(successor), false);
  assert.deepEqual(transitions, [true, false]);
});

test('a remount, different slot, or repeated invalidation cannot release the current task', () => {
  const changes = [], slot = new OperationSlot(busy => changes.push(busy));
  const sibling = new OperationSlot();
  const before = slot.begin(), other = sibling.begin();
  slot.invalidate();
  slot.invalidate();
  const after = slot.begin();
  assert.equal(slot.finish(before), false);
  assert.equal(slot.finish(other), false);
  assert.ok(slot.owns(after) && sibling.owns(other));
  slot.finish(after);
  assert.deepEqual(changes, [true, false, true, false]);
});
