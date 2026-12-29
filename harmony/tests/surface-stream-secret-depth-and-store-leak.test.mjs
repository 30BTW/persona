import test from 'node:test';
import assert from 'node:assert/strict';
import { SurfaceStreamReducer, SurfaceStreamStore } from '../entry/src/main/ets/core/SurfaceStream.ts';

function beginFrame(surfaceId) {
  return {
    protocol: 2,
    surface_id: surfaceId,
    seq: 1,
    op: 'surface_begin',
    ui_version: 14,
    fallback: 'Summary fallback'
  };
}

test('SurfaceStreamReducer fails closed on deeply nested secret fields and non-items/children container secret fields', () => {
  const reducer = new SurfaceStreamReducer('surf-sec');
  assert.equal(reducer.applyFrame(beginFrame('surf-sec')).ok, true);

  // Build a container nested 18 levels deep hiding a secret field beyond the old depth > 16 fail-open cutoff.
  let deep = { type: 'field', key: 'pw', kind: 'secret', label: 'Secret' };
  for (let i = 0; i < 18; i++) {
    deep = { type: 'group', key: `g${i}`, items: [deep] };
  }
  const deepRes = reducer.applyFrame({
    protocol: 2,
    surface_id: 'surf-sec',
    seq: 2,
    op: 'patch_item',
    section_key: 's1',
    item_key: 'deep-item',
    item: { type: 'group', key: 'deep-item', items: [deep] }
  });
  assert.equal(deepRes.ok, false, 'secret field nested beyond depth 16 must be rejected fail-closed');

  // Secret field nested inside an alternate container property (e.g. tabs/content/rows) must also be rejected.
  const altContainerRes = reducer.applyFrame({
    protocol: 2,
    surface_id: 'surf-sec',
    seq: 2,
    op: 'patch_item',
    section_key: 's1',
    item_key: 'tab-item',
    item: {
      type: 'tabs',
      key: 'tab-item',
      tabs: [{ label: 'Auth', content: { type: 'field', key: 'tok', kind: 'secret' } }]
    }
  });
  assert.equal(altContainerRes.ok, false, 'secret field inside alternate nested container must be rejected');
  assert.deepEqual(reducer.buildView().sections, []);
});

test('SurfaceStreamStore.applyEnvelope does not retain zombie idle reducers on rejected initial frames', () => {
  const store = new SurfaceStreamStore();

  // Rejected initial frames (bad protocol, bad ui_version, stray patch_item before begin, empty fallback)
  const badEnvelopes = [
    { type: 'assistant_surface_stream', conversation: 'c1', surface_id: 'bad-proto', frame: { protocol: 99, surface_id: 'bad-proto', seq: 1, op: 'surface_begin', ui_version: 14, fallback: 'x' } },
    { type: 'assistant_surface_stream', conversation: 'c1', surface_id: 'bad-ver', frame: { protocol: 2, surface_id: 'bad-ver', seq: 1, op: 'surface_begin', ui_version: 99, fallback: 'x' } },
    { type: 'assistant_surface_stream', conversation: 'c1', surface_id: 'stray-patch', frame: { protocol: 2, surface_id: 'stray-patch', seq: 1, op: 'patch_item', section_key: 's', item_key: 'i', item: { type: 'text', text: 'hi' } } },
    { type: 'assistant_surface_stream', conversation: 'c1', surface_id: 'bad-fallback', frame: { protocol: 2, surface_id: 'bad-fallback', seq: 1, op: 'surface_begin', ui_version: 14, fallback: '   ' } }
  ];

  for (const env of badEnvelopes) {
    const res = store.applyEnvelope(env);
    assert.equal(res.ok, false);
    assert.equal(store.get(env.surface_id), undefined, `rejected initial envelope ${env.surface_id} must not stay in store`);
  }
  assert.deepEqual(store.allSurfaceIds(), []);

  // Valid surface_begin still registers and accepts subsequent patches normally
  const okRes = store.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: 'c1',
    surface_id: 'good-1',
    frame: beginFrame('good-1')
  });
  assert.equal(okRes.ok, true);
  assert.deepEqual(store.allSurfaceIds(), ['good-1']);
});
