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

const mockHaptics = { tap: 0, success: 0, error: 0 };
const mockToasts = [];

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkData') return { url: 'w38s:arkdata', shortCircuit: true };
    if (specifier === '../platform/Haptics') return { url: 'w38s:haptics', shortCircuit: true };
    if (specifier === './ToastCenter') return { url: 'w38s:toast', shortCircuit: true };
    if (specifier === '../design/Strings') return { url: 'w38s:strings', shortCircuit: true };
    if (specifier === '../design/Tokens') return { url: 'w38s:tokens', shortCircuit: true };
    if (specifier === './Wire') return { url: 'w38s:wire', shortCircuit: true };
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
    if (url === 'w38s:arkdata') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const unifiedDataChannel = {};
          export const uniformTypeDescriptor = { UniformDataType: { PLAIN_TEXT: 'text', TEXT: 'text', IMAGE: 'image', FILE_URI: 'uri' } };
        `
      };
    }
    if (url === 'w38s:haptics') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const Haptics = {
            tap() { globalThis.__w38sHaptics.tap++; },
            success() { globalThis.__w38sHaptics.success++; },
            error() { globalThis.__w38sHaptics.error++; }
          };
        `
      };
    }
    if (url === 'w38s:toast') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const toastCenter = { success(m) { globalThis.__w38sToasts.push(m); } };`
      };
    }
    if (url === 'w38s:strings') {
      return { format: 'module', shortCircuit: true, source: 'export function tr(k) { return k; }' };
    }
    if (url === 'w38s:tokens') {
      return { format: 'module', shortCircuit: true, source: 'export const Tokens = { maxMessage: 4000 };' };
    }
    if (url === 'w38s:wire') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class Wire {
            static payload(keys, vals) {
              const out = {};
              for (let i = 0; i < keys.length; i++) out[keys[i]] = vals[i];
              return out;
            }
          }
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

globalThis.__w38sHaptics = mockHaptics;
globalThis.__w38sToasts = mockToasts;

const {
  executeInlinePasteAction,
  fetchCatalogPricesForIds
} = await import('../entry/src/main/ets/models/ConversationWave38Support.ets');

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('executeInlinePasteAction releases native PixelMap when target changes during read or offer is non-image', async () => {
  mockToasts.length = 0;
  const readDef1 = createDeferred();
  let stillCurrent = true;
  const attachedPixelMaps = [];
  const drafts = [];

  const owner = {
    draft: '',
    updateDraft(next) {
      owner.draft = next;
      drafts.push(next);
    }
  };
  const attachments = {
    capturePasteOwner: (_owner, predicate) => predicate,
    attachPastedPixelMap: async (pm) => {
      attachedPixelMaps.push(pm);
      await pm.release();
      return true;
    },
    addDroppedUris: async () => 1
  };

  // Case 1: Image paste offer, target switches away while readInlinePasteOnTap() is awaiting.
  const pm1 = {
    released: false,
    release() { pm1.released = true; return Promise.resolve(); }
  };
  const p1 = executeInlinePasteAction(
    owner,
    attachments,
    { readInlinePasteOnTap: () => readDef1.promise },
    { kind: 'image' },
    () => stillCurrent
  );
  stillCurrent = false;
  readDef1.resolve({ pixelMap: pm1, text: '', uri: '' });
  await p1;

  assert.equal(attachedPixelMaps.length, 0, 'aborted paste must not attach image');
  assert.equal(pm1.released, true, 'aborted paste must release native PixelMap returned by clipboard');
  assert.equal(mockToasts.length, 0);

  // Case 2: Text paste offer, clipboard returns both text and a PixelMap -> PixelMap must be released!
  stillCurrent = true;
  const pm2 = {
    released: false,
    release() { pm2.released = true; return Promise.reject(new Error('release_err')); }
  };
  await executeInlinePasteAction(
    owner,
    attachments,
    { readInlinePasteOnTap: async () => ({ pixelMap: pm2, text: 'hello world', uri: '' }) },
    { kind: 'text' },
    () => stillCurrent
  );
  assert.equal(pm2.released, true, 'non-image offer must still release unexpected clipboard PixelMap');
  assert.equal(owner.draft, 'hello world');
});

test('fetchCatalogPricesForIds deduplicates IDs and protects newer Hub inFlightIds across Hub switches', async () => {
  const req1 = createDeferred();
  const req2 = createDeferred();
  const requests = [];
  let reqIdx = 0;

  const owner = {
    repo: () => ({
      call(path, method, body) {
        requests.push({ path, method, body });
        reqIdx++;
        return reqIdx === 1 ? req1.promise : req2.promise;
      }
    })
  };

  const cachedPrices = new Map();
  const inFlightIds = new Set();
  let hub1Alive = true;
  let hub2Alive = true;
  let updates = 0;

  // Call #1 on Hub 1 with duplicate model IDs ['claude-sonnet', 'claude-sonnet'].
  const p1 = fetchCatalogPricesForIds(
    owner,
    ['claude-sonnet', 'claude-sonnet', ''],
    cachedPrices,
    inFlightIds,
    () => hub1Alive,
    () => { updates++; }
  );
  assert.equal(requests.length, 1);
  assert.deepEqual(requests[0].body.ids, ['claude-sonnet'], 'toFetch must deduplicate model IDs');
  assert.equal(inFlightIds.has('claude-sonnet'), true);

  // Hub switches: caller clears caches/inFlightIds and starts Hub 2 fetch for the same model ID.
  hub1Alive = false;
  cachedPrices.clear();
  inFlightIds.clear();

  const p2 = fetchCatalogPricesForIds(
    owner,
    ['claude-sonnet'],
    cachedPrices,
    inFlightIds,
    () => hub2Alive,
    () => { updates++; }
  );
  assert.equal(requests.length, 2);
  assert.equal(inFlightIds.has('claude-sonnet'), true);

  // Stale Hub 1 request settles first: must NOT delete Hub 2's active inFlightIds entry or update cachedPrices!
  req1.resolve({ prices: { 'claude-sonnet': { input_per_million: 99, output_per_million: 99 } } });
  await p1;
  await flushMicrotasks();

  assert.equal(inFlightIds.has('claude-sonnet'), true, 'stale Hub 1 finally must NOT delete Hub 2 active inFlightIds entry');
  assert.equal(cachedPrices.size, 0, 'stale Hub 1 response must not populate Hub 2 cachedPrices');
  assert.equal(updates, 0);

  // Hub 2 request settles cleanly -> populates cache and releases inFlightIds.
  req2.resolve({ prices: { 'claude-sonnet': { input_per_million: 3, output_per_million: 15 } } });
  await p2;
  await flushMicrotasks();
  assert.equal(inFlightIds.has('claude-sonnet'), false, 'active Hub 2 fetch must release inFlightIds on settle');
  assert.equal(updates, 1);

  // Upfront !admit() must not issue network call or add to inFlightIds.
  await fetchCatalogPricesForIds(owner, ['gpt-5'], cachedPrices, inFlightIds, () => false, () => { updates++; });
  assert.equal(requests.length, 2, 'upfront !admit() must skip repo.call');
  assert.equal(inFlightIds.size, 0);
});

test('seeded interleaving property: concurrent inline pastes and catalog price fetches never leak PixelMaps or clobber inFlightIds', async () => {
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed * 5107);
    const createdPixelMaps = [];
    const pendingPastes = [];
    const pendingCatalog = [];
    let currentScope = 1;

    const cachedPrices = new Map();
    const inFlightIds = new Set();
    const activeHubInFlight = new Map(); // id -> scope of live in-flight request

    const owner = {
      draft: '',
      updateDraft(next) { owner.draft = next; },
      repo: () => ({
        call(_path, _method, body) {
          const uniq = new Set(body.ids);
          assert.equal(uniq.size, body.ids.length, `seed=${seed}: duplicate IDs in catalog POST`);
          const d = createDeferred();
          const scope = currentScope;
          for (const id of body.ids) activeHubInFlight.set(id, scope);
          pendingCatalog.push({ d, ids: body.ids, scope });
          return d.promise;
        }
      })
    };

    const attachments = {
      capturePasteOwner: (_owner, pred) => pred,
      attachPastedPixelMap: async (pm) => {
        await pm.release();
        return true;
      },
      addDroppedUris: async () => 1
    };

    const models = ['m1', 'm2', 'm3'];

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.25) {
        const snapScope = currentScope;
        const kind = rng() < 0.6 ? 'image' : 'text';
        const d = createDeferred();
        pendingPastes.push({ d, hasPm: rng() < 0.8 });
        void executeInlinePasteAction(
          owner,
          attachments,
          { readInlinePasteOnTap: () => d.promise },
          { kind },
          () => currentScope === snapScope
        );
      } else if (r < 0.50) {
        const snapScope = currentScope;
        const pick = [models[Math.floor(rng() * models.length)], models[Math.floor(rng() * models.length)]];
        void fetchCatalogPricesForIds(
          owner,
          pick,
          cachedPrices,
          inFlightIds,
          () => currentScope === snapScope,
          () => {}
        );
      } else if (r < 0.65) {
        currentScope++;
        if (rng() < 0.6) {
          cachedPrices.clear();
          inFlightIds.clear();
          activeHubInFlight.clear();
        }
      } else if (r < 0.82 && pendingPastes.length > 0) {
        const idx = Math.floor(rng() * pendingPastes.length);
        const item = pendingPastes.splice(idx, 1)[0];
        let pm = undefined;
        if (item.hasPm) {
          pm = {
            released: false,
            release() { pm.released = true; return Promise.resolve(); }
          };
          createdPixelMaps.push(pm);
        }
        item.d.resolve({ pixelMap: pm, text: 'txt', uri: '' });
        await flushMicrotasks(4);
      } else if (pendingCatalog.length > 0) {
        const idx = Math.floor(rng() * pendingCatalog.length);
        const item = pendingCatalog.splice(idx, 1)[0];
        if (rng() < 0.25) item.d.reject(new Error('net'));
        else item.d.resolve({ prices: {} });
        await flushMicrotasks(4);
        for (const id of item.ids) {
          if (activeHubInFlight.get(id) === item.scope) {
            activeHubInFlight.delete(id);
          } else if (activeHubInFlight.has(id)) {
            assert.equal(
              inFlightIds.has(id),
              true,
              `seed=${seed} step=${step}: stale scope ${item.scope} deleted newer scope ${activeHubInFlight.get(id)} inFlightIds[${id}]`
            );
          }
        }
      }
    }

    while (pendingPastes.length > 0) {
      const item = pendingPastes.pop();
      let pm = undefined;
      if (item.hasPm) {
        pm = { released: false, release() { pm.released = true; return Promise.resolve(); } };
        createdPixelMaps.push(pm);
      }
      item.d.resolve({ pixelMap: pm, text: '', uri: '' });
      await flushMicrotasks(4);
    }
    while (pendingCatalog.length > 0) {
      pendingCatalog.pop().d.resolve({ prices: {} });
      await flushMicrotasks(4);
    }

    for (const pm of createdPixelMaps) {
      assert.equal(pm.released, true, `seed=${seed}: native PixelMap leaked in executeInlinePasteAction`);
    }
    assert.equal(inFlightIds.size, 0, `seed=${seed}: inFlightIds not empty after draining`);
  }
});
