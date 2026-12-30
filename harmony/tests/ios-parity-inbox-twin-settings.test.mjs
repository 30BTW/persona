import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const HARMONY_ROOT = path.resolve(HERE, '..');
const ETS_ROOT = path.join(HARMONY_ROOT, 'entry/src/main/ets');
const RES_ROOT = path.join(HARMONY_ROOT, 'entry/src/main/resources');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

registerHooks({
  resolve(spec, ctx, next) {
    if (ctx.parentURL?.includes('/entry/src/main/ets/') && spec.startsWith('.')) {
      return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const twinCore = await import('../entry/src/main/ets/core/InboxTwinSettings.ts');
const hubModules = await import('../entry/src/main/ets/core/HubModules.ts');
const registry = await import('../entry/src/main/ets/core/SettingsV2Registry.ts');
const phoneNav = await import('../entry/src/main/ets/core/PhoneSettingsNavigation.ts');
const labsSettings = await import('../entry/src/main/ets/core/LabsSettings.ts');
const routeState = await import('../entry/src/main/ets/core/ShellRouteState.ts');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { NavigationContext } = await import('../entry/src/main/ets/models/NavigationContext.ets');
const { machineOnline } = await import('../entry/src/main/ets/models/MachineDashboard.ets');

class FakeHttpFailure extends Error {
  constructor(status, code = 'http_error', rawBody = '') {
    super(code);
    this.name = 'HttpFailure';
    this.status = status;
    this.code = code;
    this.rawBody = rawBody;
  }
}

function compileInboxTwinPage() {
  const pagePath = path.join(ETS_ROOT, 'components/settings/InboxTwinSettingsPage.ets');
  const raw = readFileSync(pagePath, 'utf8');
  const start = raw.indexOf('export struct InboxTwinSettingsPage {') + 'export struct InboxTwinSettingsPage {'.length;
  const stop = raw.indexOf('  @Builder\n  private machineCheckRow(', start);
  assert.ok(start > 0 && stop > start, 'Failed to extract InboxTwinSettingsPage controller body');
  const body = raw
    .slice(start, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...twinCore,
    hasExtensionManagerFeature: hubModules.hasExtensionManagerFeature,
    managerHeader: labsSettings.managerHeader,
    Wire,
    machineOnline,
    HttpFailure: FakeHttpFailure,
    Haptics: { tap() {}, selection() {}, success() {}, error() {} },
    nativeEnvironment: { isCompactSlab: false, dark: false, fontScale: 1 },
    tr: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, raw };
}

const { Cls: InboxTwinSettingsPage, raw: pageSrc } = compileInboxTwinPage();

function makeMachineRow(id, name, online, group = 'hub-a', manager = 'mgr-1') {
  const row = ResourceRow.from({ id, name, title: name, online, state: online ? 'online' : 'offline' }, 'machine');
  row.group = group;
  row.manager = manager;
  return row;
}

function createModel(callImpl, opts = {}) {
  let gen = 1;
  let scope = `${opts.hubId || 'hub-a'}:${opts.manager || 'mgr-1'}`;
  const model = {
    connected: opts.connected ?? true,
    demo: opts.demo ?? false,
    features: opts.features !== undefined ? opts.features : ['extension_manager', 'modules'],
    profile: { id: opts.hubId !== undefined ? opts.hubId : 'hub-a', manager: opts.manager || 'mgr-1' },
    rosterDefaultId: opts.rosterDefaultId || 'default',
    machines: opts.machines !== undefined ? opts.machines : [makeMachineRow('m-1', 'Mac Studio', true)],
    directoryMachines: opts.directoryMachines !== undefined ? opts.directoryMachines : [],
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call: callImpl }),
    reconnect() { gen++; },
    switchHub(nextHub, nextMgr = 'mgr-1', nextFeatures = ['extension_manager', 'modules']) {
      gen++;
      scope = `${nextHub}:${nextMgr}`;
      model.profile = { id: nextHub, manager: nextMgr };
      model.features = nextFeatures;
    },
    switchManager(nextMgr) {
      scope = `${model.profile.id}:${nextMgr}`;
      model.profile = { id: model.profile.id, manager: nextMgr };
    }
  };
  return model;
}

function makePage(model, manager = '', allowed = undefined) {
  const page = new InboxTwinSettingsPage();
  page.model = model;
  page.manager = manager;
  page.active = true;
  page.elevated = false;
  page.allowed = allowed;
  return page;
}

function flushMicrotasks() {
  return new Promise((r) => setImmediate(r)).then(() => new Promise((r) => setImmediate(r)));
}

// ---------------------------------------------------------------------------
// 1. Core Parser, Single-Field Patch Builder, Missing Machine & Error Classifier
// ---------------------------------------------------------------------------

test('parseInboxTwinSettings preserves exact field presence for full and older hubs', () => {
  const full = twinCore.parseInboxTwinSettings({
    enabled: true,
    auto_start_agent: false,
    machine: 'mac-studio',
    writable: true,
    source: 'database',
    concurrency: 3,
    group_debounce_seconds: 15
  });
  assert.deepEqual(full, {
    enabled: true,
    auto_start_agent: false,
    machine: 'mac-studio',
    writable: true,
    hasAutoStartAgent: true,
    hasMachine: true,
    hasWritable: true
  });
  assert.equal(twinCore.isInboxTwinWritable(full), true);

  const legacy = twinCore.parseInboxTwinSettings({ enabled: false });
  assert.deepEqual(legacy, {
    enabled: false,
    auto_start_agent: undefined,
    machine: undefined,
    writable: undefined,
    hasAutoStartAgent: false,
    hasMachine: false,
    hasWritable: false
  });
  assert.equal(twinCore.isInboxTwinWritable(legacy), false);

  const defaultMachine = twinCore.parseInboxTwinSettings({
    enabled: true,
    machine: '',
    writable: false
  });
  assert.equal(defaultMachine.hasAutoStartAgent, false);
  assert.equal(defaultMachine.hasMachine, true);
  assert.equal(defaultMachine.machine, '');
  assert.equal(defaultMachine.hasWritable, true);
  assert.equal(twinCore.isInboxTwinWritable(defaultMachine), false);

  // Prototype-inherited keys must never satisfy own-property presence checks
  const proto = { auto_start_agent: true, machine: 'spoof', writable: true };
  const derived = Object.create(proto);
  derived.enabled = true;
  const parsedDerived = twinCore.parseInboxTwinSettings(derived);
  assert.equal(parsedDerived.hasAutoStartAgent, false);
  assert.equal(parsedDerived.hasMachine, false);
  assert.equal(parsedDerived.hasWritable, false);

  assert.equal(twinCore.parseInboxTwinSettings(null), null);
  assert.equal(twinCore.parseInboxTwinSettings(undefined), null);
  assert.equal(twinCore.parseInboxTwinSettings([]), null);
  assert.equal(twinCore.parseInboxTwinSettings({}), null);
  assert.equal(twinCore.parseInboxTwinSettings({ enabled: 'true' }), null);
});

test('buildInboxTwinPatch emits strict single-field PUT payloads matching server DisallowUnknownFields', () => {
  const pEnabled = twinCore.buildInboxTwinPatch({ kind: 'enabled', value: false });
  assert.deepEqual(Object.keys(pEnabled), ['enabled']);
  assert.deepEqual(pEnabled, { enabled: false });

  const pAutoStart = twinCore.buildInboxTwinPatch({ kind: 'auto_start_agent', value: true });
  assert.deepEqual(Object.keys(pAutoStart), ['auto_start_agent']);
  assert.deepEqual(pAutoStart, { auto_start_agent: true });

  const pMachine = twinCore.buildInboxTwinPatch({ kind: 'machine', value: 'desktop-1' });
  assert.deepEqual(Object.keys(pMachine), ['machine']);
  assert.deepEqual(pMachine, { machine: 'desktop-1' });

  const pDefault = twinCore.buildInboxTwinPatch({ kind: 'machine', value: '' });
  assert.deepEqual(Object.keys(pDefault), ['machine']);
  assert.deepEqual(pDefault, { machine: '' });
});

test('applyInboxTwinPatchOptimistically enforces writability, AI twin dependency, field presence, and no-ops', () => {
  const base = twinCore.parseInboxTwinSettings({
    enabled: false,
    auto_start_agent: false,
    machine: '',
    writable: true
  });
  assert.equal(twinCore.applyInboxTwinPatchOptimistically(base, { kind: 'auto_start_agent', value: true }), null);
  assert.equal(twinCore.applyInboxTwinPatchOptimistically(base, { kind: 'enabled', value: false }), null);
  const turnedOn = twinCore.applyInboxTwinPatchOptimistically(base, { kind: 'enabled', value: true });
  assert.equal(turnedOn.enabled, true);
  assert.equal(base.enabled, false);
  const autoOn = twinCore.applyInboxTwinPatchOptimistically(turnedOn, { kind: 'auto_start_agent', value: true });
  assert.equal(autoOn.auto_start_agent, true);

  const readOnly = twinCore.withInboxTwinReadOnly(turnedOn);
  assert.equal(twinCore.isInboxTwinWritable(readOnly), false);
  assert.equal(twinCore.applyInboxTwinPatchOptimistically(readOnly, { kind: 'enabled', value: false }), null);
  assert.equal(twinCore.applyInboxTwinPatchOptimistically(readOnly, { kind: 'auto_start_agent', value: true }), null);
  assert.equal(twinCore.applyInboxTwinPatchOptimistically(readOnly, { kind: 'machine', value: 'm1' }), null);

  const legacyWritable = twinCore.parseInboxTwinSettings({ enabled: true, writable: true });
  assert.equal(twinCore.applyInboxTwinPatchOptimistically(legacyWritable, { kind: 'auto_start_agent', value: true }), null);
  assert.equal(twinCore.applyInboxTwinPatchOptimistically(legacyWritable, { kind: 'machine', value: 'm1' }), null);
  assert.equal(twinCore.applyInboxTwinPatchOptimistically(legacyWritable, { kind: 'enabled', value: false }).enabled, false);
});

test('findMissingTwinMachine, formatTwinMachineLabel, and parseInboxTwinMachinesResponse handle known, offline, duplicate, and missing machines', () => {
  const parsed = twinCore.parseInboxTwinMachinesResponse({
    machines: [
      { id: 'mac-1', name: 'Mac Studio', online: true },
      { id: 'mac-1', name: 'Duplicate', online: false },
      { id: 'box-2', name: '', state: 'offline', online: true },
      { id: 'box-3', title: 'Linux Rig', online: false },
      { id: '' }
    ]
  });
  assert.deepEqual(parsed, [
    { id: 'mac-1', name: 'Mac Studio', online: true },
    { id: 'box-2', name: 'box-2', online: false },
    { id: 'box-3', name: 'Linux Rig', online: false }
  ]);
  assert.deepEqual(twinCore.parseInboxTwinMachinesResponse(null), []);
  assert.deepEqual(twinCore.parseInboxTwinMachinesResponse({}), []);

  assert.equal(twinCore.findMissingTwinMachine('', parsed), null);
  assert.equal(twinCore.findMissingTwinMachine(undefined, parsed), null);
  assert.equal(twinCore.findMissingTwinMachine('mac-1', parsed), null);
  assert.equal(twinCore.findMissingTwinMachine('box-2', parsed), null);
  assert.equal(twinCore.findMissingTwinMachine('retired-box', parsed), 'retired-box');
  assert.equal(twinCore.findMissingTwinMachine('retired-box', []), 'retired-box');

  assert.equal(twinCore.formatTwinMachineLabel(parsed[0], 'Online', 'Offline'), 'Mac Studio · Online');
  assert.equal(twinCore.formatTwinMachineLabel({ id: 'box-2', name: '', online: false }, 'Online', 'Offline'), 'box-2 · Offline');
});

test('parseInboxTwinMachinesResponse filters merged /api/v1/machines fleet by targetManager and defaultManager before deduplication', () => {
  const mixedFleet = {
    machines: [
      { id: 'shared-box', name: 'A Shared', manager: 'mgr-a', online: true },
      { id: 'shared-box', name: 'B Shared', manager: 'mgr-b', online: true },
      { id: 'a-only', name: 'A Mac', manager: 'mgr-a', online: true },
      { id: 'b-only', name: 'B Linux', manager: 'mgr-b', online: false },
      { id: 'default-omitted', name: 'Default Box', online: true },
      { id: 'b-dup', name: 'B Dup 1', manager: 'mgr-b', online: true },
      { id: 'b-dup', name: 'B Dup 2', manager: 'mgr-b', online: false }
    ]
  };

  // Assistant B on multi-manager hub (default = mgr-a): sees ONLY mgr-b rows, NEVER mgr-a or omitted-manager default rows;
  // duplicate machine ID across managers keeps mgr-b's row because filtering runs before ID deduplication.
  assert.deepEqual(twinCore.parseInboxTwinMachinesResponse(mixedFleet, 'mgr-b', 'mgr-a'), [
    { id: 'shared-box', name: 'B Shared', online: true },
    { id: 'b-only', name: 'B Linux', online: false },
    { id: 'b-dup', name: 'B Dup 1', online: true }
  ]);

  // Default assistant A sees both explicit mgr-a rows and rows omitting manager, never mgr-b.
  assert.deepEqual(twinCore.parseInboxTwinMachinesResponse(mixedFleet, 'mgr-a', 'mgr-a'), [
    { id: 'shared-box', name: 'A Shared', online: true },
    { id: 'a-only', name: 'A Mac', online: true },
    { id: 'default-omitted', name: 'Default Box', online: true }
  ]);
  assert.deepEqual(twinCore.parseInboxTwinMachinesResponse(mixedFleet, '', 'mgr-a'), [
    { id: 'shared-box', name: 'A Shared', online: true },
    { id: 'a-only', name: 'A Mac', online: true },
    { id: 'default-omitted', name: 'Default Box', online: true }
  ]);

  // Non-default target with empty defaultManager fails closed (never leaks omitted-manager rows).
  assert.deepEqual(twinCore.parseInboxTwinMachinesResponse(mixedFleet, 'mgr-b', ''), [
    { id: 'shared-box', name: 'B Shared', online: true },
    { id: 'b-only', name: 'B Linux', online: false },
    { id: 'b-dup', name: 'B Dup 1', online: true }
  ]);

  // Legacy single-manager hub (both target and default empty) includes only omitted-manager rows.
  assert.deepEqual(twinCore.parseInboxTwinMachinesResponse(mixedFleet, '', ''), [
    { id: 'default-omitted', name: 'Default Box', online: true }
  ]);
});

test('classifyInboxTwinError handles 404/405, 503 inbox_twin_read_only, 400/403/503 unavailable, and network failures', () => {
  for (const status of [404, 405]) {
    assert.deepEqual(twinCore.classifyInboxTwinError('GET', status), {
      kind: 'unsupported',
      messageKey: 'inbox_twin_unsupported',
      revert: false,
      markReadOnly: false,
      unsupported: true
    });
  }
  for (const status of [400, 403, 500, 503, 0]) {
    assert.deepEqual(twinCore.classifyInboxTwinError('GET', status), {
      kind: 'load_failed',
      messageKey: 'inbox_twin_load_failed',
      revert: false,
      markReadOnly: false,
      unsupported: false
    });
  }
  for (const [status, code] of [[404, 'not_found'], [405, 'method_not_allowed'], [503, 'inbox_twin_read_only']]) {
    assert.deepEqual(twinCore.classifyInboxTwinError('PUT', status, code), {
      kind: 'read_only',
      messageKey: 'inbox_twin_save_failed',
      revert: true,
      markReadOnly: true,
      unsupported: false
    });
  }
  for (const [status, code] of [[400, 'invalid_machine'], [403, 'inbox_twin_full_access'], [503, 'inbox_twin_unavailable'], [500, 'internal'], [0, 'offline']]) {
    assert.deepEqual(twinCore.classifyInboxTwinError('PUT', status, code), {
      kind: 'save_failed',
      messageKey: 'inbox_twin_save_failed',
      revert: true,
      markReadOnly: false,
      unsupported: false
    });
  }
  assert.equal(
    twinCore.extractInboxTwinErrorCode('http_error', '{"code":"inbox_twin_read_only","error":"read only"}'),
    'inbox_twin_read_only'
  );
  assert.equal(twinCore.extractInboxTwinErrorCode('inbox_twin_read_only', ''), 'inbox_twin_read_only');
});

// ---------------------------------------------------------------------------
// 2. SettingsV2Registry Visibility, Search, Deep Links & ShellRoutes.openReader
// ---------------------------------------------------------------------------

test('SettingsV2Registry exposes inbox_twin under automation ONLY for paired non-demo hubs with extension_manager', () => {
  const pairedWithExt = {
    pairedHub: true,
    connected: true,
    features: ['extension_manager', 'modules'],
    hasExtensionManager: true,
    isDemo: false,
    hasScreenSharing: false,
    hasAlarms: false
  };
  const autoEntries = registry.settingsV2EntriesInCategory('automation', pairedWithExt);
  const entry = autoEntries.find((e) => e.id === 'inbox_twin');
  assert.ok(entry, 'inbox_twin must appear in automation for paired non-demo hub with extension_manager');
  assert.equal(entry.titleKey, 'inbox_twin_title');
  assert.equal(entry.assistantScoped, true);
  assert.equal(entry.requiresPairedHub, true);
  assert.equal(entry.requiresExtensionManager, true);

  assert.equal(registry.settingsV2CategoryMeta('inbox_twin'), undefined);
  assert.equal(registry.resolveSettingsV2CategoryDestination('automation', pairedWithExt).kind, 'category');

  const demoCtx = { ...pairedWithExt, isDemo: true };
  assert.equal(registry.settingsV2EntriesInCategory('automation', demoCtx).some((e) => e.id === 'inbox_twin'), false);

  const unpairedCtx = { ...pairedWithExt, pairedHub: false, connected: false };
  assert.equal(registry.settingsV2EntriesInCategory('automation', unpairedCtx).some((e) => e.id === 'inbox_twin'), false);

  const noExtExplicit = { ...pairedWithExt, hasExtensionManager: false };
  assert.equal(registry.settingsV2EntriesInCategory('automation', noExtExplicit).some((e) => e.id === 'inbox_twin'), false);

  const noExtFeatures = {
    pairedHub: true,
    connected: true,
    features: ['model_configuration', 'modules'],
    hasScreenSharing: false,
    hasAlarms: false
  };
  assert.equal(registry.settingsV2EntriesInCategory('automation', noExtFeatures).some((e) => e.id === 'inbox_twin'), false);

  const legacyPluginMgr = {
    pairedHub: true,
    connected: true,
    features: ['plugin_manager'],
    hasScreenSharing: false,
    hasAlarms: false
  };
  assert.equal(registry.settingsV2EntriesInCategory('automation', legacyPluginMgr).some((e) => e.id === 'inbox_twin'), true);

  for (const query of ['Inbox AI Twin', 'AI twin computer', '收件箱 AI 分身', '运行电脑', '受信トレイの AI 分身']) {
    assert.ok(
      registry.searchSettingsV2(query, pairedWithExt, (k) => k).entries.some((m) => m.entry.id === 'inbox_twin'),
      `expected search hit for "${query}"`
    );
    assert.equal(registry.searchSettingsV2(query, demoCtx, (k) => k).entries.some((m) => m.entry.id === 'inbox_twin'), false);
    assert.equal(registry.searchSettingsV2(query, noExtExplicit, (k) => k).entries.some((m) => m.entry.id === 'inbox_twin'), false);
  }
});

test('PhoneSettingsNavigation, LabsSettings, ShellRouteState, and resolveHubSettingsDeepLink enforce Hub origin safety', () => {
  assert.equal(phoneNav.phoneSettingsSearchCatalog.includes('inbox_twin'), true);
  assert.equal(phoneNav.phoneSettingsLink('inbox_twin'), 'inbox_twin');
  assert.equal(phoneNav.phoneSettingsLink('inbox_twin?manager=other'), 'inbox_twin?manager=other');
  assert.deepEqual(phoneNav.pushPhoneSetting([], 'inbox_twin'), ['inbox_twin']);
  assert.deepEqual(phoneNav.pushPhoneSetting(['v2_category:automation'], 'inbox_twin'), ['v2_category:automation', 'inbox_twin']);

  assert.deepEqual(labsSettings.resolveLegacySettingsRedirect('persona', '#inbox-twin'), { tab: 'inbox-twin', anchor: 'inbox-twin' });
  assert.deepEqual(labsSettings.resolveLegacySettingsRedirect('persona', 'inbox-twin'), { tab: 'inbox-twin', anchor: 'inbox-twin' });
  assert.equal(labsSettings.resolveLegacySettingsRedirect('persona', 'other'), null);

  assert.equal(labsSettings.resolveSettingsRouteTarget('/settings?tab=persona#inbox-twin'), 'inbox_twin');
  assert.equal(labsSettings.resolveSettingsRouteTarget('/settings?tab=persona&manager=other#inbox-twin'), 'inbox_twin?manager=other');
  assert.equal(labsSettings.resolveSettingsRouteTarget('/settings?manager=work%20team&tab=persona#inbox-twin'), 'inbox_twin?manager=work%20team');
  assert.equal(labsSettings.resolveSettingsRouteTarget('https://hub.example/settings?tab=persona&manager=ops#inbox-twin'), 'inbox_twin?manager=ops');
  assert.equal(labsSettings.resolveSettingsRouteTarget('?tab=persona#inbox-twin'), 'inbox_twin');
  assert.equal(labsSettings.resolveSettingsRouteTarget('persona#inbox-twin'), 'inbox_twin');
  assert.equal(labsSettings.resolveSettingsRouteTarget('/settings?tab=persona&manager=#inbox-twin'), 'inbox_twin');
  assert.equal(labsSettings.resolveSettingsRouteTarget('/inbox?tab=persona#inbox-twin'), '/inbox?tab=persona#inbox-twin');
  assert.equal(labsSettings.resolveSettingsRouteTarget('/settings?tab=models#inbox-twin'), '/settings?tab=models#inbox-twin');
  assert.equal(labsSettings.resolveSettingsRouteTarget('task-workspace#workspace-naming'), 'assistant');
  assert.equal(labsSettings.resolveSettingsRouteTarget('?tab=task-workspace#workspace-preference'), 'assistant');
  assert.equal(labsSettings.resolveSettingsRouteTarget('notifications'), 'notifications');

  // Astra P1 #3: resolveHubSettingsDeepLink origin + relative routing for ShellRoutes.openReader()
  const hubUrls = ['https://my-hub.local:8443/', 'http://192.168.1.50:8080/prefix/'];
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('/settings?tab=persona#inbox-twin', hubUrls),
    'inbox_twin'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('/settings?tab=persona&manager=other#inbox-twin', hubUrls),
    'inbox_twin?manager=other'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('/settings?tab=persona#inbox-twin', hubUrls, 'scoped-mgr'),
    'inbox_twin?manager=scoped-mgr'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('/settings?tab=persona&manager=explicit#inbox-twin', hubUrls, 'scoped-mgr'),
    'inbox_twin?manager=explicit'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('https://MY-HUB.local:8443/settings?tab=persona&manager=ops#inbox-twin', hubUrls),
    'inbox_twin?manager=ops'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('http://192.168.1.50:8080/prefix/settings?tab=persona#inbox-twin', hubUrls),
    'inbox_twin'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('/prefix/settings?tab=task-workspace#workspace-naming', hubUrls),
    'assistant'
  );

  // External websites, mismatched ports, wrong base path, userinfo, and protocol-relative URLs MUST NOT be hijacked
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('https://evil.example/settings?tab=persona#inbox-twin', hubUrls),
    null
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('https://my-hub.local:9999/settings?tab=persona#inbox-twin', hubUrls),
    null
  );
  // Strict same-origin scheme matching (Seat B P2 #1): http:// vs https:// on identical host+port MUST NOT match
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('http://my-hub.local:8443/settings?tab=persona#inbox-twin', hubUrls),
    null,
    'http:// must not match https:// Hub origin on same port'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('https://192.168.1.50:8080/prefix/settings?tab=persona#inbox-twin', hubUrls),
    null,
    'https:// must not match http:// Hub origin on same port'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('https://user@my-hub.local:8443/settings?tab=persona#inbox-twin', hubUrls),
    null
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('http://192.168.1.50:8080/settings?tab=persona#inbox-twin', hubUrls),
    null,
    'mismatched base prefix on Hub URL must not match'
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('//my-hub.local:8443/settings?tab=persona#inbox-twin', hubUrls),
    null
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('https://my-hub.local:8443/settings?tab=models#other', hubUrls),
    null
  );
  assert.equal(
    labsSettings.resolveHubSettingsDeepLink('/settings?tab=models', hubUrls),
    null
  );

  assert.equal(routeState.resolveSettingsLabelKey('inbox_twin'), 'inbox_twin_title');
  assert.equal(routeState.resolveSettingsLabelKey('inbox_twin?manager=other'), 'inbox_twin_title');

  // Verify ShellRoutes.openReader() preserves originating Hub owner across detached conversations (Seat A P1 #2)
  assert.equal(labsSettings.resolveSettingsRouteTarget('/settings?tab=persona&manager=other#inbox-twin', hubUrls), 'inbox_twin?manager=other');
  assert.equal(labsSettings.resolveSettingsRouteTarget('https://evil.example/settings?tab=persona#inbox-twin', hubUrls), '');
  const shellRoutesSrc = readFileSync(path.join(ETS_ROOT, 'models/ShellRoutes.ets'), 'utf8');
  const openReaderStart = shellRoutesSrc.indexOf('private resolveReaderOwner(');
  const openReaderEnd = shellRoutesSrc.indexOf('async restoreScope():', openReaderStart);
  assert.ok(openReaderStart > 0 && openReaderEnd > openReaderStart);
  const openReaderBlock = shellRoutesSrc.slice(openReaderStart, openReaderEnd);
  assert.match(openReaderBlock, /resolveSettingsRouteTarget\(address,\s*hubUrls,\s*manager\)/);
  assert.match(openReaderBlock, /this\.openSettings\(hubSettingsRoute,\s*scoped,\s*scoped \? this\.scopedSettingsTarget\(owner\) : undefined\)/);
});

function compileShellRoutesReaderHarness() {
  const src = readFileSync(path.join(ETS_ROOT, 'models/ShellRoutes.ets'), 'utf8');
  const sliceMethod = (sig, nextSig) => {
    const start = src.indexOf(sig);
    const end = src.indexOf(nextSig, start);
    assert.ok(start > 0 && end > start, `Failed to slice ${sig}`);
    return src.slice(start, end);
  };
  const readerMethods = sliceMethod('  private resolveReaderOwner(', '  async restoreScope():');
  const settingsMethods = sliceMethod('  private normalizeSettingsPage(', '  isAdminPage(');
  const settingsKindLine = sliceMethod('  settingsKind(param: Object):', '  targetReady(');
  const settingsModelLine = sliceMethod('  settingsModel(param: Object):', '  private openSettingsRoot(');

  const classSrc = `class Subject {
    constructor(model, detailModel) {
      this._model = model;
      this.detailModel = detailModel;
      this.detailOwner = detailModel;
      this.shownName = '';
      this.shownParam = '';
      this.spacesShown = false;
      this.phoneSettingsShown = false;
      this.phoneSettingsDepth = -1;
      this.activityVisible = false;
      this.readerAddress = '';
      this.readerTitle = '';
      this.readerShown = false;
      this.settingsPage = '';
      this.savedCount = 0;
      this.entries = [];
      this.stack = {
        size: () => this.entries.length,
        getAllPathName: () => this.entries.map((e) => e.name),
        getParamByIndex: (i) => this.entries[i]?.param,
        pushPath: (entry) => { this.entries.push(entry); }
      };
      this.host = {
        openNavigationOrder() {},
        openStandingAuth() {},
        openWeeklyReview() {},
        openPushIntercepts() {},
        openOwnerApproval() {}
      };
    }
    get model() { return this._model; }
    savePath() { this.savedCount++; }
    ensureAgentWorkspace() {}
    openPhoneConnectorSettings() {}
    openInboxHistory() {}
    openSpace() {}
    openLinkedResource() {}
${readerMethods}
${settingsMethods}
${settingsKindLine}
${settingsModelLine}
  }`;
  const js = stripTypeScriptTypes(classSrc, { mode: 'transform' });
  const env = {
    NavigationContext,
    ResourceRow,
    Wire: { payload: (keys, values) => Object.fromEntries(keys.map((k, i) => [k, values[i]])) },
    resolveSettingsRouteTarget: labsSettings.resolveSettingsRouteTarget,
    isPhoneConnectorSettingsLink: () => false,
    parseInboxHistoryRoute: () => null,
    parseXiaoYiUri: () => null,
    assistantCardResource: () => null,
    readerLink: (addr) => (/^https?:\/\//i.test(addr) ? addr : ''),
    readerHost: (addr) => addr,
    tr: (k) => k
  };
  return new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
}

test('ShellRoutes.openReader preserves originating Hub owner for detached conversations across two paired Hubs', () => {
  const Harness = compileShellRoutesReaderHarness();
  const makeHub = (id, name, manager, baseUrl, addresses = [], detached = false, selectedId = 'conv-' + id) => {
    const selected = selectedId ? ResourceRow.from({ id: selectedId, title: name + ' Chat' }, 'conversation') : new ResourceRow();
    if (selectedId) {
      selected.group = id;
      selected.manager = manager;
    }
    return {
      demo: false,
      isDetached: () => detached,
      profile: { id, name, manager, baseUrl, addresses, viaAddresses: [] },
      selected,
      sessions: [],
      conversations: []
    };
  };

  const hubA = makeHub('hub-a', 'Hub A', 'mgr-a', 'https://hub-a.local', ['http://10.0.0.1:8080'], false);
  const hubB = makeHub('hub-b', 'Hub B', 'mgr-b', 'https://hub-b.local:8443', ['http://10.0.0.2:9000/b'], true);
  const routes = new Harness(hubA, hubB);

  // 1. Absolute Hub B settings URL clicked inside detached Hub B conversation -> scoped Hub B settings (NOT web reader, NOT Hub A)
  routes.openReader('https://hub-b.local:8443/settings?tab=persona#inbox-twin', '', hubB);
  assert.equal(routes.readerShown, false);
  assert.equal(routes.entries.length, 1);
  assert.equal(routes.entries[0].name, 'settings');
  const absB = NavigationContext.from('settings', routes.entries[0].param);
  assert.equal(absB.page, 'inbox_twin');
  assert.equal(absB.scoped, true);
  assert.equal(absB.row.group, 'hub-b');
  assert.equal(absB.row.manager, 'mgr-b');
  assert.equal(routes.settingsModel(routes.entries[0].param), hubB);

  // 2. Relative /settings?tab=persona#inbox-twin from detached Hub B -> scoped Hub B settings (NEVER crosses to Hub A!)
  routes.openReader('/settings?tab=persona#inbox-twin', '', hubB);
  assert.equal(routes.entries.length, 2);
  const relB = NavigationContext.from('settings', routes.entries[1].param);
  assert.equal(relB.page, 'inbox_twin');
  assert.equal(relB.scoped, true);
  assert.equal(relB.row.group, 'hub-b');
  assert.equal(relB.row.manager, 'mgr-b');
  assert.equal(routes.settingsModel(routes.entries[1].param), hubB);

  // 3. Relative link with explicit manager override from detached Hub B -> scoped Hub B with manager=ops
  routes.openReader('/settings?tab=persona&manager=ops#inbox-twin', '', hubB);
  assert.equal(routes.entries.length, 3);
  const relBOps = NavigationContext.from('settings', routes.entries[2].param);
  assert.equal(relBOps.page, 'inbox_twin?manager=ops');
  assert.equal(relBOps.scoped, true);
  assert.equal(relBOps.row.group, 'hub-b');
  assert.equal(routes.settingsModel(routes.entries[2].param), hubB);

  // 4. Hub B prefixed address matches Hub B
  routes.openReader('http://10.0.0.2:9000/b/settings?tab=persona#inbox-twin', '', hubB);
  assert.equal(routes.entries.length, 4);
  assert.equal(NavigationContext.from('settings', routes.entries[3].param).row.group, 'hub-b');

  // 5. Detached Hub B with empty selected row still creates a scoped settings_detail row bound to Hub B
  const hubBNoSel = makeHub('hub-b', 'Hub B', 'mgr-b', 'https://hub-b.local:8443', [], true, '');
  routes.openReader('/settings?tab=persona#inbox-twin', '', hubBNoSel);
  assert.equal(routes.entries.length, 5);
  const noSelDesc = NavigationContext.from('settings', routes.entries[4].param);
  assert.equal(noSelDesc.scoped, true);
  assert.equal(noSelDesc.row.id, 'hub-b');
  assert.equal(noSelDesc.row.group, 'hub-b');
  assert.equal(noSelDesc.row.manager, 'mgr-b');

  // 6. Absolute Hub A URL clicked from detached Hub B MUST NOT hijack Hub A or Hub B settings (falls through to reader)
  routes.openReader('https://hub-a.local/settings?tab=persona#inbox-twin', '', hubB);
  assert.equal(routes.entries.length, 5);
  assert.equal(routes.readerShown, true);
  assert.equal(routes.readerAddress, 'https://hub-a.local/settings?tab=persona#inbox-twin');

  // 7. Cross-scheme Hub B URL (http:// vs https:// on same port 8443) MUST NOT match Hub B
  routes.readerShown = false;
  routes.openReader('http://hub-b.local:8443/settings?tab=persona#inbox-twin', '', hubB);
  assert.equal(routes.entries.length, 5);
  assert.equal(routes.readerShown, true);

  // 8. Workspace Hub A caller with /settings?tab=persona#inbox-twin pushes UNSCOPED Hub A settings (must NOT dedup onto top scoped Hub B!)
  routes.readerShown = false;
  routes.openReader('/settings?tab=persona#inbox-twin');
  assert.equal(routes.entries.length, 6);
  const wsA = NavigationContext.from('settings', routes.entries[5].param);
  assert.equal(wsA.page, 'inbox_twin');
  assert.equal(wsA.scoped, false);
  assert.equal(routes.settingsModel(routes.entries[5].param), hubA);

  // 9. Workspace Hub A caller with Hub B URL MUST NOT open Hub A settings (falls through to reader)
  routes.openReader('https://hub-b.local:8443/settings?tab=persona#inbox-twin', '', hubA);
  assert.equal(routes.entries.length, 6);
  assert.equal(routes.readerShown, true);

  // 10. Scoped DevicePage fallback (originOwner omitted while scoped Hub B settings is active) resolves to Hub B;
  //     when workspace overlay (activityVisible) is open, resolves to workspace Hub A instead.
  routes.readerShown = false;
  routes.shownName = 'settings';
  routes.shownParam = routes.entries[0].param;
  routes.openReader('https://hub-b.local:8443/settings?tab=persona#inbox-twin', 'mgr-b');
  assert.equal(routes.entries.length, 7);
  const scopedFallback = NavigationContext.from('settings', routes.entries[6].param);
  assert.equal(scopedFallback.scoped, true);
  assert.equal(scopedFallback.row.group, 'hub-b');
  assert.equal(scopedFallback.page, 'inbox_twin?manager=mgr-b');

  routes.activityVisible = true;
  routes.openReader('/settings?tab=persona#inbox-twin');
  assert.equal(routes.entries.length, 8);
  assert.equal(NavigationContext.from('settings', routes.entries[7].param).scoped, false);
  assert.equal(routes.settingsModel(routes.entries[7].param), hubA);
  routes.activityVisible = false;

  // 11. Detached Hub B in demo mode skips Hub settings deep-link routing
  const hubBDemo = makeHub('hub-b', 'Hub B', 'mgr-b', 'https://hub-b.local:8443', [], true);
  hubBDemo.demo = true;
  routes.readerShown = false;
  routes.openReader('/settings?tab=persona#inbox-twin', '', hubBDemo);
  assert.equal(routes.entries.length, 8);

  // 12. Same-Hub different-manager detached conversation opens scoped target manager without switching workspace
  const hubAMgrB = makeHub('hub-a', 'Hub A', 'mgr-b', 'https://hub-a.local', [], true);
  routes.openReader('/settings?tab=persona#inbox-twin', '', hubAMgrB);
  assert.equal(routes.entries.length, 9);
  const sameHubMgrB = NavigationContext.from('settings', routes.entries[8].param);
  assert.equal(sameHubMgrB.scoped, true);
  assert.equal(sameHubMgrB.row.group, 'hub-a');
  assert.equal(sameHubMgrB.row.manager, 'mgr-b');

  // 13. Verify Index.ets detached destination callers forward originating owner to openReader
  const indexSrc = readFileSync(path.join(ETS_ROOT, 'pages/Index.ets'), 'utf8');
  assert.match(indexSrc, /private openReader\(address: string, manager: string = '', owner\?: ClientModel\): void/);
  assert.match(indexSrc, /onLink: \(address: string\) => this\.openReader\(address, '', this\.detailModel\), onScopedLink: \(address: string, manager: string\) => this\.openReader\(address, manager, this\.detailModel\)/);
});

// ---------------------------------------------------------------------------
// 3. P1 #4 Cold Directory Scoped Machines Hydration & P2 #4 Profile Isolation
// ---------------------------------------------------------------------------

test('InboxTwinSettingsPage hydrates target assistant machines via GET /api/v1/machines on cold directory and isolates profiles', async () => {
  const calls = [];
  const model = createModel((p, method, body, op, admit, _c, _ack, _e, _m, headers) => {
    const d = deferred();
    calls.push({ path: p, method, body, op, admit, headers, deferred: d });
    return d.promise;
  }, {
    hubId: 'hub-a',
    manager: 'mgr-1',
    machines: [makeMachineRow('m-default', 'Default Mac', true, 'hub-a', 'mgr-1')],
    // Cold directory: no rows for 'other', plus a row with empty group that must NOT bleed into hub-a!
    directoryMachines: [makeMachineRow('m-bleed', 'Bleed Machine', true, '', 'other')]
  });

  const page = makePage(model, 'other');
  page.aboutToAppear();

  // Both GET /api/v1/machines and GET /api/v1/settings/inbox-twin fire with X-Persona-Manager: other
  const machinesCall = calls.find((c) => c.path === '/api/v1/machines');
  const settingsCall = calls.find((c) => c.path === '/api/v1/settings/inbox-twin');
  assert.ok(machinesCall, 'manager override on cold directory must fetch GET /api/v1/machines');
  assert.ok(settingsCall, 'must fetch GET /api/v1/settings/inbox-twin');
  assert.deepEqual(machinesCall.headers, { 'X-Persona-Manager': 'other' });
  assert.deepEqual(settingsCall.headers, { 'X-Persona-Manager': 'other' });

  // Before remote load settles, empty-group row from directory must NOT bleed into hub-a
  assert.deepEqual(page.effectiveMachines, []);

  settingsCall.deferred.resolve({
    enabled: true,
    auto_start_agent: false,
    machine: 'm-other-1',
    writable: true
  });
  machinesCall.deferred.resolve({
    machines: [
      { id: 'm-default-only', name: 'Default Box', online: true },
      { id: 'm-mgr-1', name: 'Mgr 1 Box', manager: 'mgr-1', online: true },
      { id: 'm-other-1', name: 'Other Mac', manager: 'other', online: true },
      { id: 'm-other-2', name: 'Other Linux', manager: 'other', online: false }
    ]
  });
  await flushMicrotasks();

  assert.equal(page.settings.machine, 'm-other-1');
  assert.deepEqual(page.effectiveMachines, [
    { id: 'm-other-1', name: 'Other Mac', online: true },
    { id: 'm-other-2', name: 'Other Linux', online: false }
  ]);
  assert.equal(page.effectiveMachines.some((m) => m.id === 'm-mgr-1' || m.id === 'm-default-only'), false,
    'assistant B must never display assistant A or default-manager computers');
  assert.equal(page.missingMachineId, null, 'hydrated B machine must NOT be falsely marked missing');

  // Switch machine to m-other-2 -> PUT passes empty op '' (Helium P2 #2: MutationStore UUID)
  const pSave = page.savePatch({ kind: 'machine', value: 'm-other-2' });
  const putCall = calls.find((c) => c.method === 'PUT');
  assert.ok(putCall);
  assert.equal(putCall.op, '', 'PUT must pass empty op so MutationStore generates a UUID');
  assert.deepEqual(putCall.body, { machine: 'm-other-2' });
  assert.deepEqual(putCall.headers, { 'X-Persona-Manager': 'other' });

  putCall.deferred.resolve({ enabled: true, auto_start_agent: false, machine: 'm-other-2', writable: true });
  await pSave;
  assert.equal(page.settings.machine, 'm-other-2');
  assert.equal(page.saving, false);
  page.aboutToDisappear();
});

// ---------------------------------------------------------------------------
// 4. P1 #1 Reconnect Mid-PUT (Disconnected -> Generation Bump -> Reconnect)
// ---------------------------------------------------------------------------

test('InboxTwinSettingsPage blocks optimistic edits across disconnect -> generation bump -> reconnect until authoritative GET settles', async () => {
  const calls = [];
  const model = createModel((p, method, body, op, admit, _c, _ack, _e, _m, headers) => {
    const d = deferred();
    calls.push({ path: p, method, body, op, admit, headers, deferred: d });
    return d.promise;
  });

  const page = makePage(model);
  page.aboutToAppear();
  assert.equal(calls.length, 1);
  calls[0].deferred.resolve({ enabled: true, auto_start_agent: false, machine: 'm-1', writable: true });
  await flushMicrotasks();
  assert.equal(page.controlsWritable(), true);

  // Start optimistic PUT (enabled: true -> false)
  const pPut = page.savePatch({ kind: 'enabled', value: false });
  const stalePut = calls[1];
  assert.equal(page.settings.enabled, false, 'optimistic value shown while saving');
  assert.equal(page.saving, true);

  // Step 1: Disconnect mid-PUT -> optimistic write abandoned, controls stay locked!
  model.connected = false;
  page.onScopeChanged();
  assert.equal(page.saving, false);
  assert.equal(page.needsAuthoritativeReload, true);
  assert.equal(page.controlsWritable(), false, 'must stay non-writable while disconnected & unconfirmed');

  // Step 2: Generation advances while STILL disconnected!
  model.reconnect();
  page.onScopeChanged();
  assert.equal(page.needsAuthoritativeReload, true, 'generation bump while disconnected must preserve needsAuthoritativeReload');
  assert.equal(page.controlsWritable(), false);
  assert.equal(stalePut.admit(), false);
  assert.equal(calls.length, 2, 'must not issue GET while still disconnected');

  // Step 3: Reconnect -> MUST fire authoritative GET even though generation was already bound while offline!
  model.connected = true;
  page.onScopeChanged();
  assert.equal(calls.length, 3, 'reconnect must trigger authoritative reload');
  assert.equal(calls[2].method, 'GET');
  assert.equal(calls[2].path, '/api/v1/settings/inbox-twin');

  // While authoritative GET is in flight, unconfirmed optimistic value MUST NOT be editable!
  assert.equal(page.controlsWritable(), false, 'unconfirmed optimistic state must stay locked until GET resolves');
  await page.savePatch({ kind: 'machine', value: '' });
  assert.equal(calls.length, 3, 'savePatch must reject writes while needsAuthoritativeReload is true');

  // Late pre-disconnect PUT resolves with enabled: false -> MUST be ignored!
  stalePut.deferred.resolve({ enabled: false, auto_start_agent: false, machine: 'm-1', writable: true });
  await pPut;
  assert.equal(page.needsAuthoritativeReload, true);

  // Authoritative GET settles with server truth (enabled: true) -> unlocks controls cleanly!
  calls[2].deferred.resolve({ enabled: true, auto_start_agent: false, machine: 'm-1', writable: true });
  await flushMicrotasks();
  assert.equal(page.settings.enabled, true, 'authoritative GET must restore real server state');
  assert.equal(page.needsAuthoritativeReload, false);
  assert.equal(page.controlsWritable(), true, 'controls unlock only after authoritative GET succeeds');
  page.aboutToDisappear();
});

// ---------------------------------------------------------------------------
// 5. Astra P2 Destination Admission Capability Gating (Zero Spurious GETs)
// ---------------------------------------------------------------------------

test('InboxTwinSettingsPage gates destination admission on demo, unpaired, and hubs lacking extension_manager with zero GETs', async () => {
  for (const [label, opts, explicitAllowed] of [
    ['demo', { demo: true, connected: true, features: ['extension_manager'] }, undefined],
    ['unpaired', { hubId: '', connected: false, features: [] }, undefined],
    ['no_extension_manager', { demo: false, connected: true, features: ['modules'] }, undefined],
    ['explicit_disallowed', { demo: false, connected: true, features: ['extension_manager'] }, false]
  ]) {
    const calls = [];
    const model = createModel((p, method) => {
      calls.push({ path: p, method });
      return Promise.resolve({ enabled: true, writable: true });
    }, opts);
    const page = makePage(model, '', explicitAllowed);
    page.aboutToAppear();
    await flushMicrotasks();
    assert.equal(calls.length, 0, `${label}: must not issue spurious GET`);
    assert.equal(page.unsupported, true, `${label}: must render unsupported state`);
    assert.equal(page.controlsWritable(), false, `${label}: must stay non-writable`);
    page.aboutToDisappear();
  }

  // Offline paired hub with empty features waits without falsely marking unsupported, then recovers once features arrive
  const calls = [];
  const model = createModel((p, method) => {
    const d = deferred();
    calls.push({ path: p, method, deferred: d });
    return d.promise;
  }, { connected: false, features: [] });
  const page = makePage(model);
  page.aboutToAppear();
  await flushMicrotasks();
  assert.equal(calls.length, 0);
  assert.equal(page.unsupported, false);
  assert.equal(page.loadError, 'inbox_twin_load_failed');

  model.connected = true;
  model.features = ['extension_manager', 'modules'];
  page.onScopeChanged();
  assert.equal(calls.length, 1);
  calls[0].deferred.resolve({ enabled: true, writable: true });
  await flushMicrotasks();
  assert.equal(page.settings.enabled, true);
  assert.equal(page.unsupported, false);
  page.aboutToDisappear();
});

// ---------------------------------------------------------------------------
// 6. Serialization, Error Revert, Read-Only Downgrade & 32-Seed Interleaving
// ---------------------------------------------------------------------------

test('InboxTwinSettingsPage serializes rapid PUTs, fences stale GETs, handles 404/405/500/503 read-only, and passes 32-seed interleaving', async () => {
  const calls = [];
  const model = createModel((p, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path: p, method, body, admit, deferred: d });
    return d.promise;
  });

  const page = makePage(model);
  page.aboutToAppear();
  calls[0].deferred.resolve({ enabled: true, auto_start_agent: false, machine: '', writable: true });
  await flushMicrotasks();

  // Rapid toggles serialize strictly + fence overlapping GET
  const staleLoad = page.loadSettings();
  const staleGet = calls[1];
  const p1 = page.savePatch({ kind: 'enabled', value: false });
  const p2 = page.savePatch({ kind: 'enabled', value: true });
  await flushMicrotasks();
  const puts = calls.filter((c) => c.method === 'PUT');
  assert.equal(puts.length, 1);
  assert.equal(staleGet.admit(), false);
  puts[0].deferred.resolve({ enabled: false, auto_start_agent: false, machine: '', writable: true });
  await Promise.all([p1, p2]);
  staleGet.deferred.resolve({ enabled: true, auto_start_agent: false, machine: '', writable: true });
  await staleLoad;
  assert.equal(page.settings.enabled, false);

  // PUT 500 reverts + keeps writable; PUT 503 inbox_twin_read_only reverts + downgrades writable=false
  const pErr = page.savePatch({ kind: 'enabled', value: true });
  calls[3].deferred.reject(new FakeHttpFailure(500, 'internal'));
  await pErr;
  assert.equal(page.settings.enabled, false);
  assert.equal(page.settings.writable, true);
  assert.equal(page.saveError, 'inbox_twin_save_failed');

  const pRo = page.savePatch({ kind: 'enabled', value: true });
  calls[4].deferred.reject(new FakeHttpFailure(503, 'inbox_twin_read_only'));
  await pRo;
  assert.equal(page.settings.enabled, false);
  assert.equal(page.settings.writable, false);
  await page.savePatch({ kind: 'machine', value: 'm-1' });
  assert.equal(calls.length, 5);
  page.aboutToDisappear();

  // Deterministic 32-seed interleaving across disconnect, reconnect, manager override, cold directory, and rapid PUTs
  for (let seed = 1; seed <= 32; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const m = createModel((p, method, body, op, admit, _c, _ack, _e, _m, headers) => {
      const d = deferred();
      pending.push({ path: p, method, body, admit, mgr: headers?.['X-Persona-Manager'] || '', deferred: d });
      return d.promise;
    }, {
      machines: seed % 2 === 0 ? [] : [makeMachineRow('m-mgr-1', 'Box 1', true, 'hub-a', 'mgr-1')],
      directoryMachines: []
    });
    const pg = makePage(m);
    pg.aboutToAppear();
    const ops = [];

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.16) {
        ops.push(pg.loadSettings());
      } else if (r < 0.34 && pg.settings) {
        ops.push(pg.savePatch({ kind: 'enabled', value: !pg.settings.enabled }));
        if (rng() < 0.5) ops.push(pg.savePatch({ kind: 'machine', value: '' }));
      } else if (r < 0.44) {
        m.connected = !m.connected;
        pg.onScopeChanged();
      } else if (r < 0.54) {
        m.reconnect();
        pg.onScopeChanged();
      } else if (r < 0.64) {
        m.switchManager(rng() < 0.5 ? 'mgr-1' : 'mgr-2');
        pg.onScopeChanged();
      } else if (r < 0.74) {
        pg.manager = rng() < 0.5 ? '' : 'override-mgr';
        pg.onScopeChanged();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.7) {
          if (item.path === '/api/v1/machines') {
            item.deferred.resolve({
              machines: [
                { id: 'foreign-box', name: 'Foreign', manager: 'foreign-mgr', online: true },
                { id: 'default-only-box', name: 'Default Only', online: true },
                { id: item.mgr, name: 'Host ' + item.mgr, manager: item.mgr, online: true }
              ]
            });
          } else {
            item.deferred.resolve({
              enabled: item.body?.enabled ?? true,
              auto_start_agent: false,
              machine: item.mgr,
              writable: true
            });
          }
        } else {
          const status = rng() < 0.25 ? 503 : 500;
          const code = status === 503 ? 'inbox_twin_read_only' : 'internal';
          item.deferred.reject(new FakeHttpFailure(status, code));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      pending.shift().deferred.reject(new FakeHttpFailure(500, 'drain'));
    }
    await Promise.all(ops);

    assert.equal(pg.loading, false, `seed=${seed}: loading leaked true`);
    assert.equal(pg.saving, false, `seed=${seed}: saving leaked true`);
    if (pg.needsAuthoritativeReload) {
      assert.equal(pg.controlsWritable(), false, `seed=${seed}: unconfirmed state must not be writable`);
    }
    if (pg.settings && pg.settings.hasMachine && !pg.needsAuthoritativeReload) {
      assert.equal(
        pg.settings.machine,
        pg.effectiveManager(m),
        `seed=${seed}: cross-manager Inbox AI Twin state leaked`
      );
    }
    assert.equal(
      pg.effectiveMachines.some((x) => x.id === 'foreign-box'),
      false,
      `seed=${seed}: foreign-manager machine leaked into effectiveMachines`
    );
    if (pg.effectiveManager(m) !== 'default') {
      assert.equal(
        pg.effectiveMachines.some((x) => x.id === 'default-only-box'),
        false,
        `seed=${seed}: default-manager omitted-manager machine leaked into non-default manager`
      );
    }
    pg.aboutToDisappear();
  }
});

// ---------------------------------------------------------------------------
// 7. P1 #2 Reactive @Builder Check, Design System, Unique IDs & 4-Locale Parity
// ---------------------------------------------------------------------------

test('InboxTwinSettingsPage uses reactive @Builder reads, single-read @Computed machines, unique IDs, and 4-locale parity', () => {
  const pagePath = path.join(ETS_ROOT, 'components/settings/InboxTwinSettingsPage.ets');
  assert.equal(existsSync(pagePath), true, 'InboxTwinSettingsPage.ets MUST live under components/settings/');

  // P1 #2 & P2 #3: computerPickerSection takes zero snapshot params and reads reactive this.settings / this.effectiveMachines
  assert.match(pageSrc, /private computerPickerSection\(\)/);
  assert.doesNotMatch(pageSrc, /private computerPickerSection\(\s*current/);
  assert.match(pageSrc, /@Computed get effectiveMachines\(\)/);
  assert.match(pageSrc, /@Computed get missingMachineId\(\)/);
  assert.doesNotMatch(pageSrc, /private scopedMachines\(/, 'unused scopedMachines() alias must be removed');
  assert.match(pageSrc, /\(this\.settings\?\.machine \|\| ''\) === machineId/);
  assert.doesNotMatch(pageSrc, /controlsWritable\(\)\s*\?\s*'w'\s*:\s*'r'/, 'ForEach key must not churn on controlsWritable()');

  // Helium P2 #2: PUT passes empty op ''
  assert.doesNotMatch(pageSrc, /'inbox-twin-' \+ String\(Date\.now\(\)\)/);

  // Helium P2 #4: strict profile.id isolation
  assert.match(pageSrc, /if \(profile\.id && row\.group !== profile\.id\) return false;/);

  // Zero hardcoded hex colors & zero JSON.stringify ForEach keys
  assert.equal(/["']#[0-9A-Fa-f]{3,8}\b["']/.test(pageSrc), false, 'InboxTwinSettingsPage must have zero hex literals');
  assert.doesNotMatch(pageSrc, /ForEach\([\s\S]*JSON\.stringify/);

  // Unique .id('settings.inbox_twin.*') strings across page
  const literalIds = [...pageSrc.matchAll(/\.id\('([^']+)'\)/g)].map((m) => m[1]);
  assert.ok(literalIds.length >= 9, 'expected dedicated settings.inbox_twin.* IDs');
  assert.equal(new Set(literalIds).size, literalIds.length, `duplicate static IDs: ${literalIds.join(', ')}`);
  for (const id of literalIds) {
    assert.ok(id.startsWith('settings.inbox_twin.'), `unexpected ID prefix: ${id}`);
  }

  // Wiring checks across SettingsV2View, SettingsPage, SettingsDirectory
  const v2ViewSrc = readFileSync(path.join(ETS_ROOT, 'components/SettingsV2View.ets'), 'utf8');
  const settingsPageSrc = readFileSync(path.join(ETS_ROOT, 'components/SettingsPage.ets'), 'utf8');
  const settingsDirSrc = readFileSync(path.join(ETS_ROOT, 'components/SettingsDirectory.ets'), 'utf8');

  assert.match(v2ViewSrc, /hasExtensionManager:\s*hasExtensionManagerFeature\(model\.features\)/);
  assert.match(v2ViewSrc, /isDemo:\s*model\.demo/);
  assert.match(settingsPageSrc, /isInboxTwinSettingsRoute\(this\.page\)/);
  assert.match(settingsPageSrc, /allowed:\s*!this\.model\.demo && !!this\.model\.profile\.id/);
  assert.match(settingsDirSrc, /const aliases = rawAliases === aliasKey \? '' : rawAliases;/);
  assert.match(settingsDirSrc, /!hasExtensionManagerFeature\(this\.model\.features\)/);
  assert.match(settingsDirSrc, /allowed:\s*!this\.model\.demo && !!this\.model\.profile\.id/);

  // 4-locale parity, zero collisions, non-empty values, zero unused keys (including phone_search_alias_inbox_twin)
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const fileName = 'inbox_twin_settings.json';
  const expectedKeys = [
    'inbox_twin_title',
    'inbox_twin_switch_title',
    'inbox_twin_switch_footer',
    'inbox_twin_auto_start_title',
    'inbox_twin_auto_start_footer',
    'inbox_twin_auto_start_off_footer',
    'inbox_twin_computer_section',
    'inbox_twin_computer_default',
    'inbox_twin_unsupported',
    'inbox_twin_read_only',
    'inbox_twin_load_failed',
    'inbox_twin_save_failed',
    'phone_search_alias_inbox_twin'
  ];

  const baseEntries = JSON.parse(readFileSync(path.join(RES_ROOT, 'base/element', fileName), 'utf8')).string;
  assert.deepEqual(baseEntries.map((e) => e.name), expectedKeys);

  const combinedCode = [
    pageSrc,
    v2ViewSrc,
    settingsDirSrc,
    readFileSync(path.join(ETS_ROOT, 'core/InboxTwinSettings.ts'), 'utf8'),
    readFileSync(path.join(ETS_ROOT, 'core/SettingsV2Registry.ts'), 'utf8'),
    readFileSync(path.join(ETS_ROOT, 'core/ShellRouteState.ts'), 'utf8')
  ].join('\n');

  for (const key of expectedKeys) {
    if (key === 'phone_search_alias_inbox_twin') {
      assert.match(combinedCode, /'phone_search_alias_' \+ /);
    } else {
      assert.ok(combinedCode.includes(`'${key}'`), `unused i18n key ${key}`);
    }
  }

  for (const locale of locales) {
    const dir = path.join(RES_ROOT, locale, 'element');
    const data = JSON.parse(readFileSync(path.join(dir, fileName), 'utf8'));
    assert.deepEqual(data.string.map((e) => e.name), expectedKeys, `${locale}/${fileName} key mismatch`);
    for (const item of data.string) {
      assert.ok(typeof item.value === 'string' && item.value.trim().length > 0, `${locale}:${item.name} empty`);
    }
    for (const sibling of readdirSync(dir)) {
      if (!sibling.endsWith('.json') || sibling === fileName || sibling === 'color.json' || sibling === 'float.json') continue;
      const other = JSON.parse(readFileSync(path.join(dir, sibling), 'utf8'));
      const collisions = (other.string || []).filter((e) => expectedKeys.includes(e.name)).map((e) => e.name);
      assert.deepEqual(collisions, [], `collision in ${locale}/${sibling}: ${collisions.join(', ')}`);
    }
  }
});
