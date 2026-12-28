import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const mockEnv = {
  storeData: new Map(),
  onUpdate: null,
  onGetMany: null,
  onUpdateForm: null,
  updateCalls: [],
  updateFormCalls: []
};

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.AbilityKit') return { url: 'pfa:ability', shortCircuit: true };
    if (specifier === '@kit.FormKit') return { url: 'pfa:formkit', shortCircuit: true };
    if (specifier === '../platform/WidgetSharedStore') return { url: 'pfa:store', shortCircuit: true };
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(base.href + ext);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'pfa:ability') {
      return { format: 'module', shortCircuit: true, source: 'export class Want {}' };
    }
    if (url === 'pfa:formkit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class FormExtensionAbility { context = {}; }
          export const formBindingData = {
            createFormBindingData(obj) { return { data: obj }; }
          };
          export const formInfo = {
            FormDimension: { Dimension_2_2: 2, Dimension_2_4: 3, Dimension_4_4: 4 },
            FormParam: { IDENTITY_KEY: 'ohos.extra.param.key.form_identity', DIMENSION_KEY: 'ohos.extra.param.key.form_dimension', NAME_KEY: 'ohos.extra.param.key.form_name' }
          };
          export const formProvider = {
            updateForm(formId, binding) {
              return globalThis.__pfaMockEnv.callUpdateForm(formId, binding);
            }
          };
        `
      };
    }
    if (url === 'pfa:store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const widgetSharedStore = {
            readSyncMirror(_ctx, key) {
              return globalThis.__pfaMockEnv.storeData.get(key) || '';
            },
            getMany(_ctx, keys) {
              return globalThis.__pfaMockEnv.callGetMany(keys);
            },
            update(_ctx, keys, mutator) {
              return globalThis.__pfaMockEnv.callUpdate(keys, mutator);
            }
          };
        `
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const src = readFileSync(new URL(url), 'utf8');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

globalThis.__pfaMockEnv = {
  get storeData() { return mockEnv.storeData; },
  async callGetMany(keys) {
    if (mockEnv.onGetMany) await mockEnv.onGetMany(keys);
    const out = {};
    for (const k of keys) out[k] = mockEnv.storeData.get(k) || '';
    return out;
  },
  async callUpdate(keys, mutator) {
    mockEnv.updateCalls.push({ keys });
    if (mockEnv.onUpdate) await mockEnv.onUpdate(keys);
    const current = {};
    for (const k of keys) current[k] = mockEnv.storeData.get(k) || '';
    const { writes, result } = mutator(current);
    for (const [k, v] of Object.entries(writes || {})) {
      mockEnv.storeData.set(k, v);
    }
    return result;
  },
  async callUpdateForm(formId, binding) {
    const rec = { formId, binding };
    mockEnv.updateFormCalls.push(rec);
    if (mockEnv.onUpdateForm) return mockEnv.onUpdateForm(rec);
  }
};

const mod = await import('../entry/src/main/ets/formability/PersonaFormAbility.ets');
const PersonaFormAbility = mod.default;
const {
  WIDGET_FORM_IDS_KEY,
  WIDGET_FORM_DIMS_KEY,
  WIDGET_FORM_NAMES_KEY
} = mod;

function resetEnv() {
  mockEnv.storeData = new Map();
  mockEnv.onUpdate = null;
  mockEnv.onGetMany = null;
  mockEnv.onUpdateForm = null;
  mockEnv.updateCalls = [];
  mockEnv.updateFormCalls = [];
}

async function flushMicrotasks(n = 8) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('PersonaFormAbility fences onAddForm/onSizeChanged against onRemoveForm and forgets permanently dead forms', async () => {
  resetEnv();
  const updateGate1 = createDeferred();
  let updateIdx = 0;
  mockEnv.onUpdate = async () => {
    updateIdx++;
    if (updateIdx === 1) await updateGate1.promise;
  };

  const ability = new PersonaFormAbility();
  ability.onAddForm({
    parameters: {
      'ohos.extra.param.key.form_identity': '10001',
      'ohos.extra.param.key.form_dimension': 2,
      'ohos.extra.param.key.form_name': 'PersonaWidgetCard'
    }
  });

  // Delete form immediately while onAddForm's recordForm is still waiting on the store.
  ability.onRemoveForm('10001');
  await flushMicrotasks();

  // Now let onAddForm's delayed recordForm run: it MUST NOT resurrect form 10001 or call updateForm!
  updateGate1.resolve();
  await flushMicrotasks();

  const storedIds = JSON.parse(mockEnv.storeData.get(WIDGET_FORM_IDS_KEY) || '[]');
  assert.deepEqual(storedIds, [], 'delayed recordForm after onRemoveForm must NOT resurrect removed formId');
  assert.equal(mockEnv.updateFormCalls.length, 0, 'removed form must NOT receive pushFormUpdate');

  // Permanent formProvider.updateForm error in onUpdateForm/pushFormUpdate must forget the dead form!
  resetEnv();
  mockEnv.storeData.set(WIDGET_FORM_IDS_KEY, JSON.stringify(['20002']));
  mockEnv.storeData.set(WIDGET_FORM_DIMS_KEY, JSON.stringify({ '20002': '2*4' }));
  mockEnv.storeData.set(WIDGET_FORM_NAMES_KEY, JSON.stringify({ '20002': 'PersonaWidgetCard' }));
  mockEnv.onUpdateForm = async () => {
    const err = new Error('form_not_exist');
    err.code = 16501001;
    throw err;
  };

  const ability2 = new PersonaFormAbility();
  ability2.onUpdateForm('20002');
  await flushMicrotasks();

  const idsAfterErr = JSON.parse(mockEnv.storeData.get(WIDGET_FORM_IDS_KEY) || '[]');
  assert.deepEqual(idsAfterErr, [], 'permanent updateForm error in pushFormUpdate must forget dead form');
});

test('PersonaFormAbility fences rapid onSizeChanged so older dimension cannot overwrite newer dimension', async () => {
  resetEnv();
  const gate1 = createDeferred();
  const gate2 = createDeferred();
  let callNum = 0;
  mockEnv.onUpdate = async () => {
    callNum++;
    if (callNum === 1) await gate1.promise;
    else if (callNum === 2) await gate2.promise;
  };

  const ability = new PersonaFormAbility();
  // Resize 1: 2*2, immediately followed by Resize 2: 4*4.
  ability.onSizeChanged('30003', 2, {});
  ability.onSizeChanged('30003', 4, {});

  // Resize 2 completes first, then Resize 1 completes late!
  gate2.resolve();
  await flushMicrotasks();
  gate1.resolve();
  await flushMicrotasks();

  const dims = JSON.parse(mockEnv.storeData.get(WIDGET_FORM_DIMS_KEY) || '{}');
  assert.equal(dims['30003'], '4*4', 'stale onSizeChanged (2*2) must not overwrite newer 4*4 dimension');
  assert.equal(mockEnv.updateFormCalls.length, 1, 'stale onSizeChanged must not push outdated 2*2 binding');
  assert.equal(mockEnv.updateFormCalls[0].binding.data.dimension, '4*4');
});

test('seeded interleaving property: concurrent add/cast/resize/update/remove never resurrects deleted forms or regresses dimensions', async () => {
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  const dimChoices = [
    { code: 2, label: '2*2' },
    { code: 3, label: '2*4' },
    { code: 4, label: '4*4' }
  ];

  for (let seed = 1; seed <= 40; seed++) {
    resetEnv();
    const rng = mulberry32(seed * 7001);
    const pendingOps = [];
    mockEnv.onUpdate = async () => {
      const d = createDeferred();
      pendingOps.push(d);
      await d.promise;
    };
    mockEnv.onGetMany = async () => {
      const d = createDeferred();
      pendingOps.push(d);
      await d.promise;
    };

    const ability = new PersonaFormAbility();
    const formIds = ['40001', '40002'];
    const expectedState = new Map([
      ['40001', { removed: false, added: false, dim: '' }],
      ['40002', { removed: false, added: false, dim: '' }]
    ]);

    for (let step = 0; step < 30; step++) {
      const r = rng();
      const fid = formIds[Math.floor(rng() * formIds.length)];
      const st = expectedState.get(fid);
      if (r < 0.22 && !st.removed) {
        const pick = dimChoices[Math.floor(rng() * dimChoices.length)];
        st.added = true;
        st.dim = pick.label;
        ability.onAddForm({
          parameters: {
            'ohos.extra.param.key.form_identity': fid,
            'ohos.extra.param.key.form_dimension': pick.code,
            'ohos.extra.param.key.form_name': 'PersonaWidgetCard'
          }
        });
      } else if (r < 0.44 && st.added && !st.removed) {
        const pick = dimChoices[Math.floor(rng() * dimChoices.length)];
        st.dim = pick.label;
        ability.onSizeChanged(fid, pick.code, {});
      } else if (r < 0.56 && st.added && !st.removed) {
        ability.onCastToNormalForm(fid);
      } else if (r < 0.66 && st.added && !st.removed) {
        st.removed = true;
        st.dim = '';
        ability.onRemoveForm(fid);
      } else if (pendingOps.length > 0) {
        const idx = Math.floor(rng() * pendingOps.length);
        pendingOps.splice(idx, 1)[0].resolve();
        await flushMicrotasks(4);
      }
    }

    // Drain all pending store ops cleanly.
    while (pendingOps.length > 0) {
      pendingOps.shift().resolve();
      await flushMicrotasks(6);
    }

    const finalIds = JSON.parse(mockEnv.storeData.get(WIDGET_FORM_IDS_KEY) || '[]');
    const finalDims = JSON.parse(mockEnv.storeData.get(WIDGET_FORM_DIMS_KEY) || '{}');
    for (const [fid, st] of expectedState.entries()) {
      if (st.removed) {
        assert.equal(finalIds.includes(fid), false, `seed=${seed}: deleted form ${fid} was resurrected`);
        assert.equal(finalDims[fid], undefined, `seed=${seed}: deleted form ${fid} retained stale dim`);
      } else if (st.added) {
        assert.equal(finalIds.includes(fid), true, `seed=${seed}: live form ${fid} missing`);
        assert.equal(finalDims[fid], st.dim, `seed=${seed}: form ${fid} regressed dim to ${finalDims[fid]} instead of ${st.dim}`);
      }
    }
  }
});
