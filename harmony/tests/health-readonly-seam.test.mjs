import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/HealthHistoryModel.ets')) {
      if (specifier === './Wire') return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/HealthHistory') return { url: new URL('../core/HealthHistory.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '@kit.ArkTS') {
        return {
          url: 'data:text/javascript,' + encodeURIComponent(
            'export const util = { TextDecoder: { create: () => ({ decodeToString: (u8) => Buffer.from(u8).toString("utf8") }) }, TextEncoder: class { encodeInto(s) { return new Uint8Array(Buffer.from(s, "utf8")); } } };'
          ),
          shortCircuit: true
        };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  HEALTH_HISTORY_DATASETS,
  HEALTH_HISTORY_MANAGER_HEADER,
  appendUniqueHealthHistoryRows,
  countHealthHistoryNdjsonLines,
  formatHealthHistorySampleType,
  healthHistoryExportPath,
  healthHistoryHeaders,
  healthHistoryPath,
  healthHistoryRowKey,
  normalizeHealthHistoryPage,
  parseHealthHistoryExportFilename
} = await import('../entry/src/main/ets/core/HealthHistory.ts');

const {
  HEALTH_EXTENSION_HOME_UI_ID,
  HEALTH_EXTENSION_ID,
  hasHealthExtensionHomeSlot,
  healthExtensionScopeMatchesDefault,
  isHealthRouteTabAvailable,
  parseHealthExtensionHomeFromSlotsPayload,
  resolveHealthRouteDefaultTab,
  resolveHealthRouteMode,
  resolveHealthSyncSettingsPage,
  shouldFallbackHealthRouteToLegacy
} = await import('../entry/src/main/ets/core/HealthRouteResolver.ts');

const { HealthHistoryModel } = await import('../entry/src/main/ets/models/HealthHistoryModel.ets');

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function makeHistoryClient(options = {}) {
  const calls = [];
  const state = {
    connected: options.connected !== false,
    demo: options.demo === true,
    scope: options.scope || 'hub-1:work',
    generation: options.generation || 1,
    manager: options.manager || 'work',
    rosterDefaultId: options.rosterDefaultId || 'health-owner',
    features: options.features || ['modules'],
    onCall: options.onCall,
    onExport: options.onExport
  };

  const transport = {
    async requestBytes(path, method, _body, _contentType, _op, _reqLimit, _resLimit, _binOpts, extraHeaders) {
      const entry = { kind: 'export', path, method, headers: { ...(extraHeaders || {}) } };
      calls.push(entry);
      if (state.onExport) return await state.onExport(entry, state);
      const text = '{"seq":1,"id":"r1"}\n{"seq":2,"id":"r2"}\n';
      const bytes = new Uint8Array(Buffer.from(text, 'utf8'));
      return {
        data: bytes.buffer,
        contentType: 'application/x-ndjson; charset=utf-8',
        status: 200,
        headers: { 'content-disposition': 'attachment; filename="health-intake-history.ndjson"' }
      };
    }
  };

  const repo = {
    transport,
    async call(path, method = 'GET', body = {}, _op = '', _admit, _ack, _check, _empty, _reqBytes, extraHeaders) {
      const entry = { kind: 'call', path, method, body, headers: { ...(extraHeaders || {}) } };
      calls.push(entry);
      if (state.onCall) return await state.onCall(entry, state);
      return { changes: [], next: '0', has_more: false };
    }
  };

  const client = {
    get connected() { return state.connected; },
    get demo() { return state.demo; },
    get features() { return state.features; },
    get rosterDefaultId() { return state.rosterDefaultId; },
    profile: { id: 'hub-1', get manager() { return state.manager; } },
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (g, s) => state.connected && g === state.generation && s === state.scope,
    repo: () => repo
  };

  return { client, state, calls };
}

test('HealthHistory builds all 6 permanent history/export routes and enforces strict Manager header isolation', () => {
  assert.deepEqual([...HEALTH_HISTORY_DATASETS], ['intake', 'strength', 'samples']);

  assert.equal(healthHistoryPath('intake'), '/api/v1/assistant/health/history/intake?space=health');
  assert.equal(healthHistoryExportPath('intake'), '/api/v1/assistant/health/history/intake/export?space=health');
  assert.equal(
    healthHistoryPath('strength', { after: '42', limit: 250 }),
    '/api/v1/assistant/health/history/strength?space=health&after=42&limit=250'
  );
  assert.equal(
    healthHistoryExportPath('strength', { after: 0, limit: 5000 }),
    '/api/v1/assistant/health/history/strength/export?space=health&limit=1000'
  );
  assert.equal(
    healthHistoryPath('samples', { after: 9, limit: 0, types: [' heart_rate ', '', 'sleep_analysis'] }),
    '/api/v1/assistant/health/history/samples?space=health&after=9&limit=1&types=heart_rate%2Csleep_analysis'
  );
  assert.equal(
    healthHistoryExportPath('samples', { types: ['  '] }),
    '/api/v1/assistant/health/history/samples/export?space=health'
  );
  // `types` is only emitted for the samples dataset.
  assert.equal(
    healthHistoryPath('intake', { types: ['heart_rate'] }),
    '/api/v1/assistant/health/history/intake?space=health'
  );

  // Default manager explicitly suppresses any active secondary-manager header on HubTransport.
  assert.deepEqual(healthHistoryHeaders(), { [HEALTH_HISTORY_MANAGER_HEADER]: '' });
  assert.deepEqual(healthHistoryHeaders('', 'health-owner'), { [HEALTH_HISTORY_MANAGER_HEADER]: '' });
  assert.deepEqual(healthHistoryHeaders('health-owner', 'health-owner'), { [HEALTH_HISTORY_MANAGER_HEADER]: '' });
  // Explicit non-default manager targets that manager directly.
  assert.deepEqual(healthHistoryHeaders('m-2', 'health-owner'), { [HEALTH_HISTORY_MANAGER_HEADER]: 'm-2' });

  // Safe Content-Disposition filename parsing rejects path traversal and control characters.
  assert.equal(
    parseHealthHistoryExportFilename('attachment; filename="health-custom.ndjson"', 'intake'),
    'health-custom.ndjson'
  );
  assert.equal(
    parseHealthHistoryExportFilename('attachment; filename="../escape.ndjson"', 'strength'),
    'health-strength-history.ndjson'
  );
  assert.equal(parseHealthHistoryExportFilename('', 'samples'), 'health-samples-history.ndjson');

  // Partial/empty JSON responses normalize safely for older hubs.
  assert.deepEqual(normalizeHealthHistoryPage('intake', {}, 12), { changes: [], next: '12', has_more: false });
  assert.equal(formatHealthHistorySampleType('resting_heart_rate'), 'Resting heart rate');
  assert.equal(countHealthHistoryNdjsonLines('{"seq":1}\n\n{"seq":2}\n'), 2);

  // Row deduplication across pages preserves sequence uniqueness.
  const merged = appendUniqueHealthHistoryRows(
    'samples',
    [{ seq: 1, op: 'upsert', uuid: 'u1', revision: 1, type: 'steps', value: 100, unit: 'count', source_bundle_id: '', source_name: '', source_version: '', generation: 1 }],
    [
      { seq: 1, op: 'upsert', uuid: 'u1', revision: 1, type: 'steps', value: 100, unit: 'count', source_bundle_id: '', source_name: '', source_version: '', generation: 1 },
      { seq: 2, op: 'upsert', uuid: 'u2', revision: 1, type: 'steps', value: 200, unit: 'count', source_bundle_id: '', source_name: '', source_version: '', generation: 1 }
    ]
  );
  assert.deepEqual(merged.map((r) => healthHistoryRowKey('samples', r)), ['1:u1', '2:u2']);
});

test('HealthHistoryModel reads paginated datasets & exports NDJSON when Health extension is disabled/uninstalled', async () => {
  // Modular Hub with `module.health` ABSENT (disabled/uninstalled with data retained) and secondary manager selected.
  const { client, calls } = makeHistoryClient({
    manager: 'work',
    rosterDefaultId: 'health-owner',
    features: ['modules'],
    onCall: async (req) => {
      if (req.path.startsWith('/api/v1/assistant/health/history/intake')) {
        if (req.path.includes('after=2')) {
          return {
            changes: [{ id: 'i3', kind: 'protein', amount: 25, at: '2026-12-25T10:00:00Z', note: 'shake', seq: 3, created_at: '2026-12-25T10:00:00Z' }],
            next: '3',
            has_more: false
          };
        }
        return {
          changes: [
            { id: 'i1', kind: 'water', amount: 250, at: '2026-12-25T08:00:00Z', note: '', seq: 1, created_at: '2026-12-25T08:00:00Z' },
            { id: 'i2', kind: 'water', amount: 300, at: '2026-12-25T09:00:00Z', note: '', seq: 2, created_at: '2026-12-25T09:00:00Z' }
          ],
          next: '2',
          has_more: true
        };
      }
      if (req.path.startsWith('/api/v1/assistant/health/history/strength')) {
        return {
          changes: [{ id: 's1', exercise: 'squat', exercise_name: 'Back Squat', weight: 80, reps: 5, warmup: false, at: '2026-12-25T11:00:00Z', seq: 10, created_at: '2026-12-25T11:00:00Z' }],
          next: '10',
          has_more: false
        };
      }
      if (req.path.startsWith('/api/v1/assistant/health/history/samples')) {
        return {
          changes: [{ seq: 20, op: 'upsert', uuid: 'sample-20', revision: 1, type: 'heart_rate', value: 62, unit: 'bpm', source_bundle_id: 'com.huawei.health', source_name: 'Huawei Health', source_version: '1.0', generation: 1 }],
          next: '20',
          has_more: false,
          high_water: '20'
        };
      }
      return { changes: [], next: '0', has_more: false };
    }
  });

  const model = new HealthHistoryModel();
  await model.open(client, '', '', 'health-owner');
  assert.equal(model.rows.length, 2);
  assert.equal(model.hasMore, true);
  assert.equal(model.nextCursor, '2');
  assert.equal(calls[0].headers['X-Persona-Manager'], '', 'default-manager isolation suppresses active secondary manager');

  await model.loadMore();
  assert.deepEqual(model.rows.map((r) => r.id), ['i1', 'i2', 'i3']);
  assert.equal(model.hasMore, false);
  assert.equal(calls[1].path, '/api/v1/assistant/health/history/intake?space=health&after=2&limit=50');

  await model.selectDataset('strength');
  assert.equal(model.rows.length, 1);
  assert.equal(model.rows[0].exercise_name, 'Back Squat');

  await model.selectDataset('samples');
  assert.equal(model.rows.length, 1);
  assert.equal(model.highWater, '20');

  const exported = await model.exportDataset('samples');
  assert.ok(exported);
  assert.equal(exported.filename, 'health-intake-history.ndjson');
  assert.equal(exported.recordCount, 2);
  assert.equal(calls.at(-1).path, '/api/v1/assistant/health/history/samples/export?space=health');
  assert.equal(calls.at(-1).headers['X-Persona-Manager'], '');
  model.dispose();
});

test('HealthHistoryModel strictly isolates Manager and mid switches and drops late responses from retired owners', async () => {
  const firstGate = deferred();
  const exportGate = deferred();
  const { client, state, calls } = makeHistoryClient({
    manager: 'work',
    rosterDefaultId: 'health-owner',
    onCall: async (req) => {
      if (req.headers['X-Persona-Manager'] === 'm-old') {
        return await firstGate.promise;
      }
      return {
        changes: [{ id: 'fresh-1', kind: 'water', amount: 500, at: '2026-12-25T12:00:00Z', note: '', seq: 99, created_at: '2026-12-25T12:00:00Z' }],
        next: '99',
        has_more: false
      };
    },
    onExport: async (req) => {
      if (req.headers['X-Persona-Manager'] === 'm-old') {
        return await exportGate.promise;
      }
      const bytes = new Uint8Array(Buffer.from('{"seq":99}\n', 'utf8'));
      return { data: bytes.buffer, contentType: 'application/x-ndjson', status: 200, headers: {} };
    }
  });

  const model = new HealthHistoryModel();
  const staleRead = model.open(client, 'm-old', 'machine-A', 'health-owner');
  const staleExport = model.exportDataset('intake');

  // Switch both Manager and mid before stale responses arrive.
  await model.open(client, 'm-new', 'machine-B', 'health-owner');
  assert.deepEqual(model.rows.map((r) => r.id), ['fresh-1']);
  assert.equal(model.boundManager, 'm-new');
  assert.equal(model.boundMachineId, 'machine-B');

  // Late response from m-old / machine-A resolves now — must be dropped!
  firstGate.resolve({
    changes: [{ id: 'leaked-old', kind: 'water', amount: 999, at: '2026-12-25T01:00:00Z', note: '', seq: 1, created_at: '2026-12-25T01:00:00Z' }],
    next: '1',
    has_more: true
  });
  const oldBytes = new Uint8Array(Buffer.from('{"seq":1}\n', 'utf8'));
  exportGate.resolve({ data: oldBytes.buffer, contentType: 'application/x-ndjson', status: 200, headers: {} });
  await staleRead;
  assert.equal(await staleExport, undefined);

  assert.deepEqual(model.rows.map((r) => r.id), ['fresh-1'], 'retired manager read must not overwrite active manager rows');
  assert.equal(model.hasMore, false);

  // Switching mid alone on the same manager also clears stale rows before reloading.
  state.onCall = async () => ({ changes: [], next: '0', has_more: false });
  assert.equal(model.bind(client, 'm-new', 'machine-C', 'health-owner'), true);
  assert.deepEqual(model.rows, []);
  assert.equal(calls.some((c) => c.headers['X-Persona-Manager'] === 'm-new'), true);
  model.dispose();
});

test('HealthRouteResolver switches to extension home when active, falls back to legacy Manager, and serves read-only history when disabled', () => {
  assert.equal(HEALTH_EXTENSION_ID, 'health');
  assert.equal(HEALTH_EXTENSION_HOME_UI_ID, 'home');

  assert.equal(
    hasHealthExtensionHomeSlot([
      { extensionId: 'weather', uiId: 'home', placement: 'nav_page' },
      { extensionId: 'health', uiId: 'home', placement: 'nav_page' }
    ]),
    true
  );
  assert.equal(
    hasHealthExtensionHomeSlot([{ extensionId: 'health', uiId: 'home', placement: 'side_panel' }]),
    false
  );
  assert.equal(
    parseHealthExtensionHomeFromSlotsPayload({
      ui: [{ extension: 'health', id: 'home', placement: 'nav_page', title: 'Health' }]
    }),
    true
  );
  assert.equal(parseHealthExtensionHomeFromSlotsPayload({ ui: [] }), false);

  // 1. New Manager with health/home extension slot active -> extension_home takeover.
  const extInput = {
    demo: false,
    connected: true,
    features: ['extensions', 'extension_ui_slots', 'modules'],
    hasExtensionHome: true,
    extensionSlotsReady: true
  };
  assert.equal(resolveHealthRouteMode(extInput), 'extension_home');
  assert.equal(shouldFallbackHealthRouteToLegacy(extInput), false);
  assert.equal(resolveHealthRouteDefaultTab('extension_home'), 'extension_home');
  assert.equal(isHealthRouteTabAvailable('extension_home', 'extension_home'), true);
  assert.equal(isHealthRouteTabAvailable('extension_home', 'workspace'), true);
  assert.equal(isHealthRouteTabAvailable('extension_home', 'history'), true);

  // 2. Older / unmigrated Manager without extension_ui_slots -> automatic legacy HealthWorkspacePage fallback.
  const oldManagerInput = {
    demo: false,
    connected: true,
    features: ['health_intake'],
    hasExtensionHome: false,
    extensionSlotsReady: false
  };
  assert.equal(resolveHealthRouteMode(oldManagerInput), 'legacy');
  assert.equal(shouldFallbackHealthRouteToLegacy(oldManagerInput), true);
  assert.equal(resolveHealthRouteDefaultTab('legacy'), 'workspace');

  // 3. Modular Manager with legacy module.health enabled but health/home extension not yet active -> legacy fallback.
  const unmigratedModular = {
    demo: false,
    connected: true,
    features: ['extensions', 'extension_ui_slots', 'modules', 'module.health'],
    hasExtensionHome: false,
    extensionSlotsReady: true
  };
  assert.equal(resolveHealthRouteMode(unmigratedModular), 'legacy');

  // 4. Modular Manager with module.health disabled AND health extension disabled/uninstalled -> readonly_history.
  const disabledRetained = {
    demo: false,
    connected: true,
    features: ['extensions', 'extension_ui_slots', 'modules'],
    hasExtensionHome: false,
    extensionSlotsReady: true
  };
  assert.equal(resolveHealthRouteMode(disabledRetained), 'readonly_history');
  assert.equal(resolveHealthRouteDefaultTab('readonly_history'), 'history');
  assert.equal(isHealthRouteTabAvailable('readonly_history', 'history'), true);
  assert.equal(isHealthRouteTabAvailable('readonly_history', 'workspace'), false);

  // 5. Demo mode and offline always fall back to legacy workspace safely.
  assert.equal(resolveHealthRouteMode({ ...extInput, demo: true }), 'legacy');
  assert.equal(resolveHealthRouteMode({ ...extInput, connected: false }), 'legacy');

  // 6. Default-manager scope helper & settings destination routing.
  assert.equal(healthExtensionScopeMatchesDefault('', 'health-owner'), true);
  assert.equal(healthExtensionScopeMatchesDefault('health-owner', 'health-owner'), true);
  assert.equal(healthExtensionScopeMatchesDefault('work', 'health-owner'), false);
  assert.equal(resolveHealthSyncSettingsPage(true), 'phone_health_reports');
  assert.equal(resolveHealthSyncSettingsPage(false), 'phone');
});

test('NativeHealthSync card is relocated to Device/Health settings while HealthWorkspacePage remains intact for legacy fallback', () => {
  const workspacePage = readEts('components/HealthWorkspacePage.ets');
  const syncCard = readEts('components/health/HealthKitSyncCard.ets');
  const syncShortcut = readEts('components/health/HealthSyncSettingsCard.ets');
  const deviceSettings = readEts('components/PhoneSettingsDevicePages.ets');
  const phoneDevicePage = readEts('components/DevicePage.ets');
  const routePage = readEts('components/health/HealthRoutePage.ets');
  const shellRoutes = readEts('models/ShellRoutes.ets');
  const indexEts = readEts('pages/Index.ets');

  // HealthKitSyncCard owns the relocated NativeHealthSync controls with zero /api/v1/ calls.
  assert.match(syncCard, /nativeHealthSync\.isOptedIn/);
  assert.match(syncCard, /nativeHealthSync\.setOptIn/);
  assert.match(syncCard, /nativeHealthSync\.requestAuthorization/);
  assert.match(syncCard, /nativeHealthSync\.syncDailySummary/);
  assert.match(syncCard, /health\.kit\.sync\.toggle/);
  assert.match(syncCard, /health\.kit\.sync\.now/);
  assert.equal(/\/api\/v1\//.test(syncCard), false, 'HealthKitSyncCard must stay strictly local');

  // Mounted in both Health Settings (phone_health_reports) and Device Settings (phone).
  assert.match(deviceSettings, /HealthKitSyncCard\(\{\s*model:\s*this\.model,\s*embedded:\s*true\s*\}\)/);
  assert.match(phoneDevicePage, /HealthKitSyncCard\(\{\s*model:\s*this\.model,\s*embedded:\s*true\s*\}\)/);

  // HealthWorkspacePage no longer embeds nativeHealthSync directly, keeps settings jump + read-only history,
  // and preserves PhotoViewPicker 8-item / 32 MiB report upload, memory editor, and Health conversation creation.
  assert.doesNotMatch(workspacePage, /import\s+\{\s*nativeHealthSync\s*\}/);
  assert.match(workspacePage, /HealthSyncSettingsCard\(/);
  assert.match(syncShortcut, /health\.kit\.sync\.settings/);
  assert.match(workspacePage, /HealthReadOnlyHistorySection\(/);
  assert.match(workspacePage, /HEALTH_REPORT_LIMIT:\s*number\s*=\s*32 \* 1024 \* 1024/);
  assert.match(workspacePage, /HEALTH_REPORT_SELECTION_LIMIT:\s*number\s*=\s*8/);
  assert.match(workspacePage, /photoAccessHelper\.PhotoViewPicker/);
  assert.match(workspacePage, /health\.memory\.editor/);
  assert.match(workspacePage, /workspace\.startConversation/);

  // HealthRoutePage, ShellRoutes, and Index wire extension-home takeover + legacy HealthWorkspacePage fallback.
  assert.match(routePage, /ExtensionPage\(\{/);
  assert.match(routePage, /HealthWorkspacePage\(\{/);
  assert.match(routePage, /HealthReadOnlyHistorySection\(\{/);
  assert.match(routePage, /resolveHealthRouteMode\(/);
  assert.match(shellRoutes, /openHealthSettings\(\): void/);
  assert.match(shellRoutes, /healthExtensionHomeEntry\(\)/);
  assert.match(indexEts, /HealthRoutePage\(\{/);
});

test('health_readonly.json has 4-locale parity, non-empty strings, and zero collisions across element/*.json', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  for (const locale of locales) {
    const dirUrl = new URL(`${locale}/element/`, resRoot);
    const parsed = JSON.parse(readFileSync(new URL('health_readonly.json', dirUrl), 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length > 0, `${locale} health_readonly.json`);
    const own = new Set();
    for (const entry of parsed.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${locale} empty value for ${entry.name}`);
      assert.equal(own.has(entry.name), false, `${locale} duplicate key ${entry.name}`);
      own.add(entry.name);
    }
    keySets.set(locale, own);

    const otherKeys = new Set();
    for (const file of readdirSync(dirUrl)) {
      if (!file.endsWith('.json') || file === 'health_readonly.json') continue;
      const other = JSON.parse(readFileSync(new URL(file, dirUrl), 'utf8'));
      for (const entry of (other.string || [])) otherKeys.add(entry.name);
    }
    const collisions = [...own].filter((k) => otherKeys.has(k));
    assert.deepEqual(collisions, [], `${locale} key collisions: ${collisions.join(', ')}`);
  }

  const baseKeys = keySets.get('base');
  for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
    const locKeys = keySets.get(locale);
    assert.deepEqual([...baseKeys].filter((k) => !locKeys.has(k)), [], `${locale} missing keys`);
    assert.deepEqual([...locKeys].filter((k) => !baseKeys.has(k)), [], `${locale} extra keys`);
  }
});

test('HealthToday gauge is hidden only in the extension-home workspace tab and stays mounted on every legacy surface', () => {
  const workspacePage = readEts('components/HealthWorkspacePage.ets');
  const routePage = readEts('components/health/HealthRoutePage.ets');

  // The workspace keeps the legacy gauge by default; only the extension-home companion tab opts out.
  assert.match(workspacePage, /@Param extensionHome:\s*boolean\s*=\s*false/);

  // HealthToday stays embedded with its original arguments, but the home column guards it on the switch.
  const gaugeMarker = 'HealthToday({intake:';
  const gaugeAt = workspacePage.indexOf(gaugeMarker);
  assert.notEqual(gaugeAt, -1, 'the legacy HealthToday gauge must remain in the workspace');
  const beforeGauge = workspacePage.slice(Math.max(0, gaugeAt - 160), gaugeAt);
  assert.match(beforeGauge, /if\s*\(\s*!this\.extensionHome\s*\)\s*\{\s*$/);
  const afterGauge = workspacePage.slice(gaugeAt, gaugeAt + 320);
  assert.match(afterGauge, /\}\)\s*\n\s*\}\s*\n\s*if \(this\.healthColumns\(\) > 1\)/);

  // Exactly one call site opts out: the workspace tab inside the active extension_home branch.
  const homeBranchStart = routePage.indexOf("if (this.routeMode === 'extension_home')");
  const readonlyStart = routePage.indexOf("} else if (this.routeMode === 'readonly_history')");
  assert.notEqual(homeBranchStart, -1);
  assert.notEqual(readonlyStart, -1);
  const homeBranch = routePage.slice(homeBranchStart, readonlyStart);
  assert.match(
    homeBranch,
    /selectedTab === 'workspace'[\s\S]*?HealthWorkspacePage\(\{[\s\S]*?extensionHome:\s*true/
  );
  const legacyBranch = routePage.slice(readonlyStart);
  assert.match(
    legacyBranch,
    /else \{\s*HealthWorkspacePage\(\{[\s\S]*?extensionHome:\s*false/
  );

  // The four legacy/unchanged surfaces resolve to the workspace, where extensionHome stays false and the gauge renders.
  const extInput = {
    demo: false,
    connected: true,
    features: ['extensions', 'extension_ui_slots', 'modules'],
    hasExtensionHome: true,
    extensionSlotsReady: true
  };
  const legacyCases = {
    offline: { ...extInput, connected: false },
    demo: { ...extInput, demo: true },
    oldManager: {
      demo: false,
      connected: true,
      features: ['health_intake'],
      hasExtensionHome: false,
      extensionSlotsReady: false
    },
    modularManagerWithBuiltinHealthWithoutSlot: {
      demo: false,
      connected: true,
      features: ['extensions', 'extension_ui_slots', 'modules', 'module.health'],
      hasExtensionHome: false,
      extensionSlotsReady: true
    }
  };
  for (const [name, input] of Object.entries(legacyCases)) {
    assert.equal(resolveHealthRouteMode(input), 'legacy', `${name} must keep the legacy workspace`);
  }
  assert.equal(resolveHealthRouteMode(extInput), 'extension_home');

  // A modular hub with Health switched off and no extension keeps the existing archive-only view;
  // HealthWorkspacePage (and therefore the gauge) is not mounted there, unchanged from before.
  const disabledRetained = {
    demo: false,
    connected: true,
    features: ['extensions', 'extension_ui_slots', 'modules'],
    hasExtensionHome: false,
    extensionSlotsReady: true
  };
  assert.equal(resolveHealthRouteMode(disabledRetained), 'readonly_history');
});
