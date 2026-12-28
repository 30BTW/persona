import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const calendarState = { hasPermission: true, ok: true, events: [] };
globalThis.__hoistTestCalendar = calendarState;

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/OverviewModel.ets')) {
      if (specifier === '../platform/HubTransport') return { url: 'hoist-stub:transport', shortCircuit: true };
      if (specifier === '../platform/NativeCalendarEvents') return { url: 'hoist-stub:calendar', shortCircuit: true };
      if (specifier === '../platform/NativeLiveView') return { url: 'hoist-stub:liveview', shortCircuit: true };
      if (specifier === './ClientModel') return { url: 'hoist-stub:client', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/ResourcesModel.ets') || context.parentURL?.endsWith('/MachineSubscriptionUsage.ets')) {
      if (specifier === '../platform/HubTransport') return { url: 'hoist-stub:transport', shortCircuit: true };
      if (specifier === './ClientModel') return { url: 'hoist-stub:client', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'hoist-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'hoist-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed') {
              super(code);
              this.status = status;
              this.code = code;
            }
          }
        `
      };
    }
    if (url === 'hoist-stub:calendar') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const NativeCalendarEvents = {
            hasReadPermission: () => globalThis.__hoistTestCalendar.hasPermission,
            readEventsChecked: async () => ({
              events: globalThis.__hoistTestCalendar.events,
              ok: globalThis.__hoistTestCalendar.ok
            }),
            readEvents: async () => globalThis.__hoistTestCalendar.events
          };
        `
      };
    }
    if (url === 'hoist-stub:liveview') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          let rev = 0;
          export const nativeLiveView = {
            reserveMeetingRevision: () => ++rev,
            syncMeetingsFromSchedule: async () => {}
          };
        `
      };
    }
    if (url === 'hoist-stub:client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url === 'hoist-stub:kit') {
      return { format: 'module', shortCircuit: true, source: 'export const util = {}; export const common = {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '')
        .replace(/@Computed\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { HttpFailure } = await import('hoist-stub:transport');
const {
  DEFAULT_SPACE_WARM_TTL_MS,
  SpaceModelHoist,
  computeSecondaryHubSignature,
  computeSpaceHoistKey
} = await import('../entry/src/main/ets/core/SpaceModelHoist.ts');
const {
  activeRecordingRepeatKey,
  fnv1a32Hex,
  localRecordingRepeatKey,
  transcriptRowRepeatKey
} = await import('../entry/src/main/ets/core/KnowledgeRepeatKeys.ts');
const {
  observeClientConnection,
  observeClientDirectory,
  publishClientConnection,
  publishClientDirectory
} = await import('../entry/src/main/ets/models/ClientConnectionObserver.ets');
const { parseResourcesSection } = await import('../entry/src/main/ets/core/ResourcesCore.ts');
const { OverviewModel } = await import('../entry/src/main/ets/models/OverviewModel.ets');
const { ResourcesModel } = await import('../entry/src/main/ets/models/ResourcesModel.ets');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { NavigationContext } = await import('../entry/src/main/ets/models/NavigationContext.ets');

const REPO_ROOT = new URL('../../', import.meta.url);
const ETS_ROOT = new URL('../entry/src/main/ets/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, ETS_ROOT), 'utf8');

function extractMethod(source, name) {
  const re = new RegExp(`^  (?:private |async )*${name}\\(`, 'm');
  const match = re.exec(source);
  assert.ok(match, `missing method ${name}`);
  const start = match.index;
  const firstLineEnd = source.indexOf('\n', start);
  if (source.slice(start, firstLineEnd).trimEnd().endsWith('}')) {
    return source.slice(start, firstLineEnd);
  }
  const end = source.indexOf('\n  }', start);
  assert.ok(end > start, `missing closing brace for ${name}`);
  return source.slice(start, end + 4);
}

function makeFakeClient(opts = {}) {
  const state = {
    hubId: opts.hubId ?? 'hub-a',
    managerId: opts.managerId ?? 'work',
    demo: opts.demo ?? false,
    connected: opts.connected ?? true,
    generation: opts.generation ?? 1,
    forgottenEpoch: opts.forgottenEpoch ?? 0,
    profiles: opts.profiles ?? [{ id: opts.hubId ?? 'hub-a' }],
    extraOwners: opts.extraOwners ?? [],
    httpCalls: 0,
    todosCount: opts.todosCount ?? 3,
    machineId: opts.machineId ?? 'box-a',
    callImpl: opts.callImpl ?? null
  };
  const client = {
    state,
    get connected() { return state.connected; },
    set connected(v) { state.connected = v; },
    get demo() { return state.demo; },
    set demo(v) { state.demo = v; },
    get forgottenEpoch() { return state.forgottenEpoch; },
    set forgottenEpoch(v) { state.forgottenEpoch = v; },
    get profiles() { return state.profiles; },
    set profiles(v) { state.profiles = v; },
    get profile() { return { id: state.hubId, manager: state.managerId, name: state.hubId || 'Hub' }; },
    features: [],
    managers: [],
    rosterDefaultId: 'work',
    machines: [],
    directoryMachines: [],
    directoryReady: false,
    directoryUnavailable: 0,
    sessions: [],
    todos: [],
    pendingDecisions: [],
    notifications: [],
    isAppInForeground: () => true,
    isDetached: () => false,
    directoryOwners: () => [client, ...state.extraOwners],
    loadView: async () => '',
    saveView: async () => {},
    scope: () => `${state.hubId}/${state.managerId}`,
    connectionGeneration: () => state.generation,
    owns: (g, s) => state.connected && g === state.generation && s === client.scope(),
    currentWidgetOwnerScope: () => `${state.hubId}\0${state.managerId}\0${state.demo ? '1' : '0'}`,
    currentWidgetMeetingEpoch: () => state.generation,
    updateWidgetMeetings: () => {},
    repo: () => ({
      call: async (path, method = 'GET') => {
        state.httpCalls++;
        if (state.callImpl) return state.callImpl(path, method, state);
        if (path.startsWith('/api/v1/tasks')) return { tasks: [], counts: { open: state.todosCount } };
        if (path === '/api/v1/assistant/tasks') return { tasks: [] };
        if (path === '/api/v1/assistant/notifications') return { notifications: [] };
        if (path === '/api/v1/interactions') return { interactions: [] };
        if (path.startsWith('/api/v1/metrics')) {
          return {
            machines: state.machineId ? [{
              machine_id: state.machineId,
              online: true,
              latest: { cpu: 12, mem_used: 2, mem_total: 8 },
              usage: { today: { in: 100, out: 50, cache_read: 0, cache_write: 0 } }
            }] : []
          };
        }
        if (path.startsWith('/api/v1/usage/hours')) return { usage: { pace: { today: 150 } } };
        if (path.startsWith('/api/v1/usage/windows')) return { accounts: [] };
        if (path.startsWith('/api/v1/recordings')) return { now: [] };
        if (path.startsWith('/api/v1/kb/stats')) return { entries: { total: 2 }, search_index: { ready: true } };
        if (path.startsWith('/api/v1/assistant/overview-digest') || path.startsWith('/api/v1/overview/')) {
          throw new HttpFailure(404, 'not_found');
        }
        return {};
      }
    })
  };
  return client;
}

function identityFor(client, includeSecondary = true) {
  const owners = typeof client.directoryOwners === 'function' ? client.directoryOwners() : [];
  const ownerEntries = owners.map((o) => `${o.scope()}@${o.connectionGeneration()}#${o.connected ? 1 : 0}`);
  const profileIds = Array.isArray(client.profiles) ? client.profiles.map((p) => p.id) : [];
  return {
    ownerToken: client,
    hubId: client.profile.id,
    managerId: client.profile.manager,
    demo: client.demo,
    scope: client.scope(),
    generation: client.connectionGeneration(),
    secondarySignature: includeSecondary
      ? computeSecondaryHubSignature(typeof client.forgottenEpoch === 'number' ? client.forgottenEpoch : 0, ownerEntries, profileIds)
      : ''
  };
}

function makeFakeStack() {
  const entries = [];
  return {
    entries,
    size: () => entries.length,
    getAllPathName: () => entries.map((e) => e.name),
    getParamByIndex: (i) => entries[i]?.param,
    pushPath: (entry) => entries.push(entry),
    popToIndex: (idx) => { entries.splice(idx + 1); },
    clear: () => { entries.length = 0; }
  };
}

function compileShellRoutesHarness() {
  const src = readEts('models/ShellRoutes.ets');
  const names = [
    'childKey',
    'markDetailReady',
    'targetReady',
    'dismissDeletedDestination',
    'onConversationDeleted',
    'openLinkedResource',
    'restoreTarget'
  ];
  const body = names.map((n) => extractMethod(src, n)).join('\n');
  const code = stripTypeScriptTypes(`class Harness {\n${body}\n}`, { mode: 'transform' });
  const Harness = new Function('Wire', 'NavigationContext', 'ResourceRow', `${code}\nreturn Harness;`)(
    Wire,
    NavigationContext,
    ResourceRow
  );
  return Harness;
}

function makeShellRoutesInstance(Harness, opts = {}) {
  const stack = makeFakeStack();
  const errors = [];
  let openMainCount = 0;
  let savePathCount = 0;
  const baseModel = opts.model ?? {
    section: 0,
    profile: { id: 'hub-a', manager: 'work' },
    selected: new ResourceRow(),
    connected: true,
    generation: 1,
    scope: () => 'hub-a/work',
    connectionGeneration: () => baseModel.generation,
    owns: (g, s) => baseModel.connected && g === baseModel.generation && s === baseModel.scope(),
    viewFor: async () => baseModel,
    select: async () => {},
    showConversation: () => {},
    hideConversation: () => {},
    watchDecisions: () => {},
    revisionConversationRow: () => undefined,
    reportError: (e) => errors.push(e)
  };
  const routes = Object.assign(new Harness(), {
    model: baseModel,
    detailModel: baseModel,
    detailOwner: undefined,
    detailRoute: '',
    detailSelection: '',
    chatReady: false,
    routeRevision: 0,
    navigationIntent: 0,
    activeChild: '',
    shownName: '',
    shownParam: '',
    inFlightLinkKey: '',
    inFlightLinkIntent: -1,
    inFlightLinkOwner: undefined,
    inFlightLinkStack: undefined,
    pendingInboxHandoff: '',
    pendingSearchHit: '',
    pendingSearchTarget: '',
    stack,
    routeTarget: (row) => {
      const copy = new ResourceRow(row.id, row.title, row.kind);
      copy.group = row.group;
      copy.manager = row.manager;
      copy.machine = row.machine;
      copy.session = row.session;
      copy.raw = row.raw;
      return copy;
    },
    hitIdentity: (row) => row.key(),
    savePath: () => { savePathCount++; },
    openMain: async () => { openMainCount++; }
  });
  return {
    routes,
    stack,
    model: baseModel,
    errors,
    get openMainCount() { return openMainCount; },
    get savePathCount() { return savePathCount; }
  };
}

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

async function flushMicrotasks(rounds = 10) {
  for (let i = 0; i < rounds; i++) await Promise.resolve();
}

test('Hoisted SpaceModelHoist + OverviewModel/ResourcesModel reuse warm state across space switches and retire across scope/generation/logout', async () => {
  const hoist = new SpaceModelHoist(() => new OverviewModel(), () => new ResourcesModel());
  const clientA = makeFakeClient({ hubId: 'hub-a', managerId: 'work', todosCount: 7, machineId: 'box-a' });

  // First visit to Overview & Resources warms both models.
  const ov1 = hoist.overviewFor(identityFor(clientA));
  const res1 = hoist.resourcesFor(identityFor(clientA));
  assert.equal(ov1.isWarmFor(clientA), false);
  assert.equal(res1.isWarmFor(clientA), false);

  await ov1.refresh(clientA, false);
  await res1.refresh(clientA, false);
  assert.equal(ov1.openTodosCount, 7);
  assert.equal(res1.fleetMachines[0]?.id, 'box-a');
  assert.equal(ov1.isWarmFor(clientA), true);
  assert.equal(res1.isWarmFor(clientA), true);

  const callsAfterWarm = clientA.state.httpCalls;

  // Switching Persona <-> Overview <-> Resources <-> Inbox <-> Todos within same (hub, manager, gen) reuses EXACT instances with 0 refetches.
  for (const space of ['persona', 'inbox', 'overview', 'todo', 'resources', 'persona', 'overview', 'resources']) {
    const ovNext = hoist.overviewFor(identityFor(clientA));
    const resNext = hoist.resourcesFor(identityFor(clientA));
    assert.strictEqual(ovNext, ov1, `space ${space} must reuse warm OverviewModel`);
    assert.strictEqual(resNext, res1, `space ${space} must reuse warm ResourcesModel`);
    if (space === 'overview' && !ovNext.isWarmFor(clientA)) await ovNext.refresh(clientA, false);
    if (space === 'resources' && !resNext.isWarmFor(clientA)) await resNext.refresh(clientA, false);
  }
  assert.equal(clientA.state.httpCalls, callsAfterWarm, 'same-scope space switches must perform 0 redundant HTTP GETs while warm');

  // After warm TTL expires, isWarmFor flips false so stale data refreshes.
  const futureMs = Date.now() + DEFAULT_SPACE_WARM_TTL_MS + 1;
  assert.equal(ov1.isWarmFor(clientA, futureMs), false);
  assert.equal(res1.isWarmFor(clientA, futureMs), false);

  // Manager switch within same Hub retires & resets both models immediately.
  const retireBefore = hoist.retireCount;
  clientA.state.managerId = 'personal';
  const ovMgr2 = hoist.overviewFor(identityFor(clientA));
  const resMgr2 = hoist.resourcesFor(identityFor(clientA));
  assert.notStrictEqual(ovMgr2, ov1, 'manager switch must replace OverviewModel');
  assert.notStrictEqual(resMgr2, res1, 'manager switch must replace ResourcesModel');
  assert.equal(hoist.retireCount, retireBefore + 1);
  assert.equal(ov1.lastLoadedMs, 0, 'retired OverviewModel must be reset');
  assert.equal(res1.lastUpdatedMs, 0, 'retired ResourcesModel must be reset');

  // Connection generation bump retires & replaces both models.
  await ovMgr2.refresh(clientA, false);
  assert.equal(ovMgr2.isWarmFor(clientA), true);
  clientA.state.generation++;
  assert.equal(ovMgr2.isWarmFor(clientA), false, 'generation bump invalidates warm flag immediately');
  const ovGen2 = hoist.overviewFor(identityFor(clientA));
  assert.notStrictEqual(ovGen2, ovMgr2, 'generation bump must retire hoisted OverviewModel');
  assert.equal(ovMgr2.lastLoadedMs, 0);

  // Hub switch retires & isolates data cleanly.
  const clientB = makeFakeClient({ hubId: 'hub-b', managerId: 'work', todosCount: 19, machineId: 'box-b' });
  const ovB = hoist.overviewFor(identityFor(clientB));
  assert.notStrictEqual(ovB, ovGen2);
  await ovB.refresh(clientB, false);
  assert.equal(ovB.openTodosCount, 19);

  // Logout / forget clears scopeKey and resets immediately.
  clientB.state.hubId = '';
  clientB.state.demo = false;
  assert.equal(computeSpaceHoistKey(identityFor(clientB)), '');
  const changed = hoist.reconcile(identityFor(clientB));
  assert.equal(changed, true);
  assert.equal(hoist.scopeKey, '');
  assert.equal(ovB.lastLoadedMs, 0, 'logout must reset prior OverviewModel');
  assert.equal(hoist.overviewModel.openTodosCount, 0);
  assert.equal(hoist.resourcesModel.fleetMachines.length, 0);

  // Production wiring in Index.ets, OverviewPage.ets, and ResourcesPage.ets.
  const indexSrc = readEts('pages/Index.ets');
  const overviewPageSrc = readEts('components/OverviewPage.ets');
  const resourcesPageSrc = readEts('components/ResourcesPage.ets');
  assert.ok(indexSrc.trimEnd().split('\n').length < 4000, 'Index.ets must stay strictly < 4000 lines');
  assert.match(indexSrc, /new SpaceModelHoist<OverviewModel, ResourcesModel>/);
  assert.match(indexSrc, /overviewModel:\s*this\.hoistedOverview/);
  assert.match(indexSrc, /resourcesModel:\s*this\.hoistedResources/);
  assert.match(indexSrc, /this\.spaceModels\.retire\(\)/);
  assert.match(overviewPageSrc, /@Param overviewModel\?: OverviewModel = undefined;/);
  assert.match(overviewPageSrc, /!this\.overview\.isWarmFor\(this\.model\)/);
  assert.match(resourcesPageSrc, /@Param resourcesModel\?: ResourcesModel = undefined;/);
  assert.match(resourcesPageSrc, /this\.resources\.isWarmFor\(this\.model\)/);
});

test('KnowledgeWorkspacePage Repeat keys distinguish all mutable fields for active recordings, local recordings, and transcript rows', () => {
  // 1. Active recordings Repeat.key (#47845 line ~3418)
  const baseActive = { id: 'rec-1', name: 'Meeting', device: 'mac', startedAt: '2026-12-28T10:00:00Z', startedAtMs: 1_700_000_000_000 };
  const activeKey0 = activeRecordingRepeatKey(baseActive, false);
  const activeRenamed = activeRecordingRepeatKey({ ...baseActive, name: 'Q4 Design Sync' }, false);
  const activeStopping = activeRecordingRepeatKey(baseActive, true);
  const activeDeviceChanged = activeRecordingRepeatKey({ ...baseActive, device: 'phone' }, false);
  const activeStartChanged = activeRecordingRepeatKey({ ...baseActive, startedAtMs: 1_700_000_060_000 }, false);
  assert.notEqual(activeRenamed, activeKey0, 'active recording rename must change Repeat key');
  assert.notEqual(activeStopping, activeKey0, 'stopping state must change Repeat key');
  assert.notEqual(activeDeviceChanged, activeKey0, 'device change must change Repeat key');
  assert.notEqual(activeStartChanged, activeKey0, 'startedAtMs change must change Repeat key');
  // Length-prefixed segments prevent separator-injection collisions (`name="a|d=1:b", device=""` vs `name="a", device="b"`).
  assert.notEqual(
    activeRecordingRepeatKey({ ...baseActive, name: 'a|d=1:b', device: '' }, false),
    activeRecordingRepeatKey({ ...baseActive, name: 'a', device: 'b' }, false)
  );

  // 2. Local recordings Repeat.key (#47845 line ~3436)
  const localArgs = ['loc-1', 'Standup', 0, '2026-12-28T10:00:00Z', '', 'recording', 'pending', 'idle', '', 1];
  const localKey0 = localRecordingRepeatKey(...localArgs);
  const localStopped = localRecordingRepeatKey('loc-1', 'Standup', 142, '2026-12-28T10:00:00Z', '2026-12-28T10:02:22Z', 'stopped', 'pending', 'idle', '', 2);
  const localRenamed = localRecordingRepeatKey('loc-1', 'Weekly Architecture', 0, '2026-12-28T10:00:00Z', '', 'recording', 'pending', 'idle', '', 1);
  const localUploaded = localRecordingRepeatKey('loc-1', 'Standup', 0, '2026-12-28T10:00:00Z', '', 'recording', 'done', 'uploaded', 'ready', 1);
  assert.notEqual(localStopped, localKey0, 'stopping local recording (duration/endedAt/captureState) must change Repeat key');
  assert.notEqual(localRenamed, localKey0, 'renaming local recording must change Repeat key');
  assert.notEqual(localUploaded, localKey0, 'transcription/upload/server status change must change Repeat key');

  // 3. Transcript rows Repeat.key (#47845 line ~6353)
  const row0 = { id: 't-1', seconds: 12, clock: '00:12', text: 'Ship the fix today.', bookmark: false, speaker: 'Alice' };
  const tKey0 = transcriptRowRepeatKey(row0);
  assert.notEqual(transcriptRowRepeatKey({ ...row0, clock: '00:13' }), tKey0, 'clock edit must change transcript Repeat key');
  assert.notEqual(transcriptRowRepeatKey({ ...row0, speaker: 'Bob' }), tKey0, 'speaker edit must change transcript Repeat key');
  assert.notEqual(transcriptRowRepeatKey({ ...row0, bookmark: true }), tKey0, 'bookmark toggle must change transcript Repeat key');
  assert.notEqual(transcriptRowRepeatKey({ ...row0, text: 'Ship the fix tomorrow.' }), tKey0, 'length-changing text edit must change key');
  // Critical: same-length 1-character text edit MUST still change the key via FNV-1a content hash!
  assert.equal('Ship the fix today.'.length, 'Ship the fix tobay.'.length);
  assert.notEqual(fnv1a32Hex('Ship the fix today.'), fnv1a32Hex('Ship the fix tobay.'));
  assert.notEqual(transcriptRowRepeatKey({ ...row0, text: 'Ship the fix tobay.' }), tKey0, 'same-length text edit must change key');

  // Verify all 3 Repeat slots in KnowledgeWorkspacePage.ets use these exact helpers.
  const kbSrc = readEts('components/KnowledgeWorkspacePage.ets');
  assert.match(kbSrc, /Repeat\(this\.activeOtherRecordings\)[\s\S]*?\.key\(\(activeItem: ActiveHubRecording\): string => activeRecordingRepeatKey\(activeItem, this\.activeRecordings\.isStopping\(activeItem\.id\)\)\)/);
  assert.match(kbSrc, /Repeat\(this\.visibleLocalEntries\)[\s\S]*?\.key\(\(entry: KnowledgeRecordingEntry\): string => localRecordingRepeatKey\(entry\.id, entry\.title, entry\.duration, entry\.startedAt, entry\.endedAt, entry\.captureState, entry\.transcriptionState, entry\.uploadState, entry\.serverStatus, entry\.revision\)\)/);
  assert.match(kbSrc, /Repeat\(this\.activeTranscriptShownRows\)[\s\S]*?\.key\(\(line: TranscriptRow\): string => transcriptRowRepeatKey\(line\)\)/);
});

test('ShellRoutes deletion-destination retirement & openLinkedResource intent fencing (deferred #48199 hunks)', async () => {
  const Harness = compileShellRoutesHarness();

  // 1. Active matching conversation deletion dismisses destination once, clears state, and opens main on empty section 0.
  const h1 = makeShellRoutesInstance(Harness);
  const rowA = new ResourceRow('conv-a', 'Chat A', 'conversation');
  rowA.group = 'hub-a';
  rowA.manager = 'work';
  rowA.machine = 'm1';
  rowA.session = 'conv-a';
  const paramA = JSON.stringify(rowA);
  h1.stack.pushPath({ name: 'conversation', param: paramA });
  h1.routes.shownName = 'conversation';
  h1.routes.shownParam = paramA;
  h1.routes.activeChild = h1.routes.childKey('conversation', paramA);
  h1.model.selected = rowA;
  h1.routes.markDetailReady(h1.routes.activeChild);

  // Unrelated Hub / non-deleted marker must be ignored.
  h1.routes.onConversationDeleted('conv-a');
  assert.equal(h1.stack.size(), 1, 'must ignore deletion without ClientConnectionController deleted tombstone');

  // Real deletion tombstone from ClientConnectionController.ets:2015.
  const removed = new ResourceRow();
  removed.machine = 'm1';
  removed.session = 'conv-a';
  removed.raw = JSON.stringify(Wire.payload(['deleted', 'previousKey'], [true, rowA.key()]));
  h1.model.selected = removed;

  // Wrong deletedId ignored.
  h1.routes.onConversationDeleted('conv-other');
  assert.equal(h1.stack.size(), 1);

  // Matching deletedId dismisses cleanly.
  h1.routes.onConversationDeleted('conv-a');
  assert.equal(h1.stack.size(), 0);
  assert.equal(h1.routes.activeChild, '');
  assert.equal(h1.routes.detailRoute, '');
  assert.equal(h1.routes.detailSelection, '');
  assert.equal(h1.routes.chatReady, false);
  assert.equal(h1.openMainCount, 1);

  // Duplicate deletion event is an idempotent no-op.
  h1.routes.onConversationDeleted('conv-a');
  assert.equal(h1.openMainCount, 1);

  // 2. Deletion racing during restoreTarget's await view.select() dismisses the deleted conversation destination.
  const h2 = makeShellRoutesInstance(Harness);
  h2.stack.pushPath({ name: 'conversation', param: paramA });
  h2.routes.shownName = 'conversation';
  h2.routes.shownParam = paramA;
  h2.routes.activeChild = h2.routes.childKey('conversation', paramA);
  h2.model.selected = new ResourceRow('other', 'Other', 'conversation');
  h2.model.select = async () => {
    // Simulate deletion retiring rowA before select settles.
    h2.model.selected = removed;
  };
  h2.model.revisionConversationRow = () => undefined;
  await h2.routes.restoreTarget('conversation', paramA);
  assert.equal(h2.stack.size(), 0, 'restoreTarget must dismiss deleted conversation destination');
  assert.equal(h2.openMainCount, 1);

  // 3. openLinkedResource fences section switch, out-of-order completion, error suppression, and identical coalescing.
  const h3 = makeShellRoutesInstance(Harness);
  h3.model.section = 4;
  const gates = [];
  h3.model.viewFor = () => {
    const g = Promise.withResolvers();
    gates.push(g);
    return g.promise;
  };
  const mkLink = (id) => {
    const r = new ResourceRow(id, 'Link ' + id, 'session');
    r.group = 'hub-a';
    r.manager = 'work';
    r.machine = 'm1';
    r.session = id;
    return r;
  };
  // Identical links coalesce to 1 viewFor and snapshot target before mutation.
  const linkMut = mkLink('S1');
  const p1 = h3.routes.openLinkedResource(linkMut);
  const p2 = h3.routes.openLinkedResource(linkMut);
  assert.equal(gates.length, 1);
  linkMut.id = linkMut.session = 'MUTATED';
  gates[0].resolve(h3.model);
  await Promise.all([p1, p2]);
  assert.deepEqual(h3.stack.entries.map((e) => JSON.parse(e.param).id), ['S1']);

  // Out-of-order distinct links: latest wins even when earlier resolves first.
  h3.stack.clear();
  const a = h3.routes.openLinkedResource(mkLink('A'));
  const b = h3.routes.openLinkedResource(mkLink('B'));
  gates[1].resolve(h3.model);
  await a;
  assert.equal(h3.stack.size(), 0, 'superseded link A must not push');
  gates[2].resolve(h3.model);
  await b;
  assert.deepEqual(h3.stack.entries.map((e) => JSON.parse(e.param).id), ['B']);

  // Section change cancels stale push and suppresses stale error reporting.
  h3.stack.clear();
  const c = h3.routes.openLinkedResource(mkLink('C'));
  h3.model.section = 2;
  gates[3].reject(new Error('stale_view_error'));
  await c;
  assert.equal(h3.stack.size(), 0);
  assert.equal(h3.errors.length, 0, 'stale link rejection after section switch must not reportError');
});

test('P1 #1-#4 + Round-2 secondary-owner observer regressions: observeClientConnection across root & secondary owners, secondary Hub forget, ResourcesPage section & Quotas consistency, and openLinkedResource reconnect retry', async () => {
  // P1 #1 + Round-2 P1: Disconnected root generation-only bump AND secondary-owner generation-only bump
  // automatically trigger observeClientConnection -> reconcileSpaceModels WITHOUT manual reconciliation,
  // rebind on directory membership changes, and dispose cleanly on aboutToDisappear.
  const indexSrc = readEts('pages/Index.ets');
  const clientSrc = readEts('models/ClientModel.ets');
  assert.ok(clientSrc.trimEnd().split('\n').length < 6000, 'ClientModel.ets must stay strictly < 6000 lines');
  assert.match(clientSrc, /this\.views\.set\(key, view\);\s*publishClientDirectory\(this\);/);
  assert.match(clientSrc, /private publishDirectory\(\): void \{ this\.sessionStore\.publishDirectory\(\); publishClientDirectory\(this\); \}/);
  assert.match(clientSrc, /this\.views\.delete\(key\);\s*publishClientDirectory\(this\);/);
  assert.match(clientSrc, /publishClientConnection\(this\);\s*if \(this\.directoryParent\) publishClientDirectory\(this\.directoryParent\);/);

  const IndexHoist = new Function(
    'observeClientConnection',
    'observeClientDirectory',
    'computeSecondaryHubSignature',
    stripTypeScriptTypes(
      `class IndexHoist {\n${extractMethod(indexSrc, 'releaseSpaceModelObservers')}\n${extractMethod(indexSrc, 'bindSpaceModelConnection')}\n${extractMethod(indexSrc, 'spaceHoistIdentity')}\n${extractMethod(indexSrc, 'reconcileSpaceModels')}\n}`,
      { mode: 'transform' }
    ) + '\nreturn IndexHoist;'
  )(observeClientConnection, observeClientDirectory, computeSecondaryHubSignature);

  const clientDisc = makeFakeClient({ hubId: 'hub-a', managerId: 'work', connected: false, generation: 1 });
  const spaceModels = new SpaceModelHoist(() => new OverviewModel(), () => new ResourcesModel());
  const indexHost = Object.assign(new IndexHoist(), {
    model: clientDisc,
    spaceModels,
    hoistedOverview: spaceModels.overviewModel,
    hoistedResources: spaceModels.resourcesModel,
    releaseSpaceModelDirectory: undefined,
    spaceModelDirectoryRoot: undefined,
    releaseSpaceModelConnections: [],
    spaceModelObservedOwners: []
  });
  indexHost.reconcileSpaceModels();
  const beforeGenOv = indexHost.hoistedOverview;
  const beforeGenRes = indexHost.hoistedResources;

  // Advance root generation while ALREADY disconnected (connected stays false; profile/features/demo unchanged!).
  clientDisc.state.generation = 2;
  publishClientConnection(clientDisc);
  assert.notStrictEqual(indexHost.hoistedOverview, beforeGenOv, 'P1 #1: disconnected generation-only bump must retire OverviewModel via observeClientConnection');
  assert.notStrictEqual(indexHost.hoistedResources, beforeGenRes, 'P1 #1: disconnected generation-only bump must retire ResourcesModel via observeClientConnection');

  // Round-3 P1: Secondary owner joins with 0 machines (directoryMachines remains empty []) ->
  // ClientModel emits publishClientDirectory(root) -> Index AUTOMATICALLY rebinds secondary observer WITHOUT any manual reconcile!
  const secOwner = makeFakeClient({ hubId: 'hub-sec-obs', managerId: 'work', machineId: '', generation: 1 });
  clientDisc.state.connected = true;
  clientDisc.directoryMachines = [];
  clientDisc.state.extraOwners = [secOwner];
  clientDisc.state.profiles = [{ id: 'hub-a' }, { id: 'hub-sec-obs' }];
  publishClientDirectory(clientDisc);
  assert.ok(indexHost.spaceModelObservedOwners.includes(secOwner), 'Round-3 P1: 0-machine secondary owner join must automatically subscribe via observeClientDirectory without manual callback');
  assert.equal(clientDisc.directoryMachines.length, 0, 'proves rebinding happened with 0 machines');

  await indexHost.hoistedOverview.refresh(clientDisc, false);
  await indexHost.hoistedResources.refresh(clientDisc, false);
  const beforeSecOv = indexHost.hoistedOverview;
  const beforeSecRes = indexHost.hoistedResources;
  assert.equal(beforeSecOv.isWarmFor(clientDisc), true);
  assert.equal(beforeSecRes.isWarmFor(clientDisc), true);

  // Secondary owner alone advances generation and publishes connection event (root client untouched; NO manual reconcile!).
  secOwner.state.generation = 2;
  publishClientConnection(secOwner);
  assert.notStrictEqual(indexHost.hoistedOverview, beforeSecOv, 'Round-2/3 P1: 0-machine secondary owner reconnect must automatically retire OverviewModel without manual reconcile');
  assert.notStrictEqual(indexHost.hoistedResources, beforeSecRes, 'Round-2/3 P1: 0-machine secondary owner reconnect must automatically retire ResourcesModel without manual reconcile');
  assert.equal(beforeSecOv.lastLoadedMs, 0, 'retired OverviewModel must be reset');
  assert.equal(beforeSecRes.lastUpdatedMs, 0, 'retired ResourcesModel must be reset');

  // Mutation kill (Round-2/3 P1): a buggy observer watching ONLY root `observeClientConnection` (omitting `observeClientDirectory` + secondary owners)
  // misses both the 0-machine secondary owner join AND its subsequent reconnect!
  const buggySpaceModels = new SpaceModelHoist(() => new OverviewModel(), () => new ResourcesModel());
  const buggyHost = {
    model: clientDisc,
    spaceModels: buggySpaceModels,
    hoistedOverview: buggySpaceModels.overviewModel,
    hoistedResources: buggySpaceModels.resourcesModel,
    reconcileSpaceModels() {
      this.spaceModels.reconcile(identityFor(this.model));
      this.hoistedOverview = this.spaceModels.overviewModel;
      this.hoistedResources = this.spaceModels.resourcesModel;
    }
  };
  const releaseBuggy = observeClientConnection(clientDisc, () => buggyHost.reconcileSpaceModels());
  buggyHost.reconcileSpaceModels();
  const buggyBeforeOv = buggyHost.hoistedOverview;
  const lateZeroMachineOwner = makeFakeClient({ hubId: 'hub-sec-zero', managerId: 'work', machineId: '', generation: 1 });
  clientDisc.state.extraOwners = [secOwner, lateZeroMachineOwner];
  publishClientDirectory(clientDisc);
  assert.ok(indexHost.spaceModelObservedOwners.includes(lateZeroMachineOwner), 'real Index host automatically subscribed newly joined 0-machine owner');
  const realBeforeLateOv = indexHost.hoistedOverview;
  lateZeroMachineOwner.state.generation = 2;
  publishClientConnection(lateZeroMachineOwner);
  assert.strictEqual(buggyHost.hoistedOverview, buggyBeforeOv, 'root-only mutant demonstrably misses 0-machine secondary owner join & reconnect');
  assert.notStrictEqual(indexHost.hoistedOverview, realBeforeLateOv, 'real Index host automatically retired on newly joined 0-machine owner reconnect');
  releaseBuggy();

  // Cleanup on aboutToDisappear detaches ALL observers (directory + root + secondary) cleanly.
  const afterGenOv = indexHost.hoistedOverview;
  indexHost.releaseSpaceModelObservers();
  clientDisc.state.generation = 3;
  secOwner.state.generation = 4;
  lateZeroMachineOwner.state.generation = 5;
  publishClientDirectory(clientDisc);
  publishClientConnection(clientDisc);
  publishClientConnection(secOwner);
  publishClientConnection(lateZeroMachineOwner);
  assert.strictEqual(indexHost.hoistedOverview, afterGenOv, 'disposed directory + root + secondary observers must not fire after aboutToDisappear');
  assert.match(indexSrc, /this\.releaseSpaceModelObservers\(\);/);
  assert.match(indexSrc, /observeClientDirectory\(this\.model/);
  assert.match(indexSrc, /@Monitor\('model', 'model\.profile', 'model\.connected', 'model\.features', 'model\.demo', 'model\.forgottenEpoch', 'model\.profiles'\) applicationOwnerChanged/);
  assert.doesNotMatch(indexSrc, /spaceModelDirectoryChanged/);

  // P1 #2: Forgetting a secondary Hub invalidates ResourcesModel & OverviewModel warm reuse even though root (hubId, managerId) stays unchanged!
  const secHub = makeFakeClient({ hubId: 'hub-sec', managerId: 'work', machineId: 'sec-box' });
  const rootHub = makeFakeClient({
    hubId: 'hub-root',
    managerId: 'work',
    machineId: 'root-box',
    profiles: [{ id: 'hub-root' }, { id: 'hub-sec' }],
    extraOwners: [secHub]
  });
  const hoist2 = new SpaceModelHoist(() => new OverviewModel(), () => new ResourcesModel());
  const ovRoot = hoist2.overviewFor(identityFor(rootHub));
  const resRoot = hoist2.resourcesFor(identityFor(rootHub));
  await ovRoot.refresh(rootHub, false);
  await resRoot.refresh(rootHub, false);
  assert.equal(ovRoot.isWarmFor(rootHub), true);
  assert.equal(resRoot.isWarmFor(rootHub), true);
  assert.deepEqual(resRoot.fleetMachines.map((m) => m.id).sort(), ['root-box', 'sec-box']);

  // Forget secondary Hub (root hub-root/work stays unchanged!).
  rootHub.state.extraOwners = [];
  rootHub.state.profiles = [{ id: 'hub-root' }];
  rootHub.state.forgottenEpoch++;
  assert.equal(ovRoot.isWarmFor(rootHub), false, 'P1 #2: forgetting secondary Hub must invalidate OverviewModel warm flag');
  assert.equal(resRoot.isWarmFor(rootHub), false, 'P1 #2: forgetting secondary Hub must invalidate ResourcesModel warm flag');
  const resAfterForget = hoist2.resourcesFor(identityFor(rootHub));
  const ovAfterForget = hoist2.overviewFor(identityFor(rootHub));
  assert.notStrictEqual(resAfterForget, resRoot, 'P1 #2: SpaceModelHoist must retire ResourcesModel on secondary Hub forget');
  assert.notStrictEqual(ovAfterForget, ovRoot, 'P1 #2: SpaceModelHoist must retire OverviewModel on secondary Hub forget');
  assert.equal(resRoot.fleetMachines.length, 0, 'P1 #2: retired ResourcesModel must purge secondary Hub machines');
  await resAfterForget.refresh(rootHub, false);
  assert.deepEqual(resAfterForget.fleetMachines.map((m) => m.id), ['root-box'], 'reloaded ResourcesModel must contain only remaining root Hub');

  // P1 #3 + Round-2 Quotas consistency: ResourcesPage preserves selected Computers/Quotas tab across resourcesModel replacement,
  // AND selecting Quotas when non-warm (e.g. secondary owner reconnected) runs full refresh() rather than wiping Usage/Fleet!
  const resPageSrc = readEts('components/ResourcesPage.ets');
  const ResPage = new Function(
    'parseResourcesSection',
    'Haptics',
    stripTypeScriptTypes(
      `class ResPage {\n${extractMethod(resPageSrc, 'aboutToAppear')}\n${extractMethod(resPageSrc, 'onInitialSectionChanged')}\n${extractMethod(resPageSrc, 'onScopeOrConnectionChanged')}\n${extractMethod(resPageSrc, 'syncSubscriptionsAndRefresh')}\n${extractMethod(resPageSrc, 'selectSection')}\n}`,
      { mode: 'transform' }
    ) + '\nreturn ResPage;'
  )(parseResourcesSection, { selection: () => {} });

  const pageSec = makeFakeClient({ hubId: 'hub-sec-q', managerId: 'work', machineId: 'sec-q-box' });
  const pageClient = makeFakeClient({
    hubId: 'hub-a',
    managerId: 'work',
    machineId: 'root-q-box',
    profiles: [{ id: 'hub-a' }, { id: 'hub-sec-q' }],
    extraOwners: [pageSec]
  });
  const initialResModel = new ResourcesModel();
  const page = Object.assign(new ResPage(), {
    model: pageClient,
    initialSection: 'usage',
    active: true,
    activeSection: 'usage',
    resourcesModel: initialResModel,
    ownedResources: new ResourcesModel()
  });
  Object.defineProperty(page, 'resources', {
    get() { return this.resourcesModel ?? this.ownedResources; }
  });
  page.aboutToAppear();
  await flushMicrotasks(20);
  assert.equal(page.resources.section, 'usage');
  assert.equal(page.resources.isWarmFor(pageClient), true);
  assert.deepEqual(page.resources.fleetMachines.map((m) => m.id).sort(), ['root-q-box', 'sec-q-box']);

  // User switches to Computers, then reconnect replaces resourcesModel with a fresh ResourcesModel (defaulting to 'usage').
  page.selectSection('computers');
  assert.equal(page.resources.section, 'computers');
  const replacedAfterReconnect = new ResourcesModel();
  assert.equal(replacedAfterReconnect.section, 'usage');
  page.resourcesModel = replacedAfterReconnect;
  page.onScopeOrConnectionChanged();
  await flushMicrotasks(20);
  assert.equal(page.resources.section, 'computers', 'P1 #3: ResourcesPage must preserve Computers tab across resourcesModel replacement');

  // Now secondary owner bumps generation (making resources non-warm) BEFORE user taps Quotas:
  // selectSection('quotas') must trigger full refresh() so Usage & Fleet are repopulated instead of wiped to empty!
  pageSec.state.generation++;
  assert.equal(page.resources.isWarmFor(pageClient), false);
  page.selectSection('quotas');
  await flushMicrotasks(20);
  assert.equal(page.resources.section, 'quotas');
  assert.deepEqual(page.resources.fleetMachines.map((m) => m.id).sort(), ['root-q-box', 'sec-q-box'], 'selecting Quotas when non-warm must refresh full Usage/Fleet/Quotas, not leave Fleet empty');
  assert.equal(page.resources.todaySummary.todayTokens, 150, 'selecting Quotas when non-warm must keep Usage populated');

  // Subsequent replacement preserves Quotas too.
  const replacedAgain = new ResourcesModel();
  page.resourcesModel = replacedAgain;
  page.onScopeOrConnectionChanged();
  assert.equal(page.resources.section, 'quotas', 'P1 #3: ResourcesPage must preserve Quotas tab across resourcesModel replacement');

  // P1 #4: openLinkedResource retry after reconnect succeeds while pre-reconnect viewFor is still pending,
  // and old finally does NOT wipe the new flight's coalescing state!
  const Harness = compileShellRoutesHarness();
  const h4 = makeShellRoutesInstance(Harness);
  h4.model.section = 4;
  const retryGates = [];
  h4.model.viewFor = () => {
    const g = Promise.withResolvers();
    retryGates.push(g);
    return g.promise;
  };
  const detachedLink = new ResourceRow('S-retry', 'Detached', 'session');
  detachedLink.group = 'hub-b';
  detachedLink.manager = 'work';
  detachedLink.machine = 'm1';
  detachedLink.session = 'S-retry';

  // Tap 1 on gen 1 -> pending viewFor (gates[0]).
  const flight1 = h4.routes.openLinkedResource(detachedLink);
  assert.equal(retryGates.length, 1);

  // Reconnect bumps generation 1 -> 2 WITHOUT changing navigationIntent!
  h4.model.generation = 2;

  // Tap 2 (valid retry on gen 2 while flight1 is still pending) MUST NOT be suppressed!
  const flight2 = h4.routes.openLinkedResource(detachedLink);
  assert.equal(retryGates.length, 2, 'P1 #4: retry after reconnect must start a fresh viewFor instead of coalescing into stale gen-1 flight');

  // Old flight1 resolves/rejects FIRST -> must NOT push AND its finally must NOT wipe flight2's coalescing token!
  retryGates[0].resolve(h4.model);
  await flight1;
  assert.equal(h4.stack.size(), 0, 'stale gen-1 flight must not push');

  // Immediate duplicate tap on gen 2 MUST STILL coalesce into active flight2 (gates stays 2, NOT 3!).
  const dupFlight2 = h4.routes.openLinkedResource(detachedLink);
  assert.equal(retryGates.length, 2, 'P1 #4: old flight1 finally must not wipe active flight2 coalescing token');

  // Active flight2 resolves -> pushes S-retry cleanly!
  retryGates[1].resolve(h4.model);
  await Promise.all([flight2, dupFlight2]);
  assert.deepEqual(h4.stack.entries.map((e) => JSON.parse(e.param).id), ['S-retry']);
});

async function runRandomizedConcurrencyModel(options = {}) {
  const {
    seeds = 32,
    steps = 36,
    omitManagerAndGenInHoist = false,
    omitSecondarySignature = false,
    skipResetOnRetire = false,
    unscopedDeletionCallback = false,
    staleLinkCoalesceBug = false
  } = options;

  const Harness = compileShellRoutesHarness();
  const metrics = {
    warmReuseHits: 0,
    scopeRetirements: 0,
    logoutRetirements: 0,
    secondaryForgetRetirements: 0,
    staleInflightDropped: 0,
    deletedRouteDismissed: 0,
    unrelatedDeletionIgnored: 0,
    staleLinkBlocked: 0,
    reconnectLinkRetries: 0
  };

  for (let seed = 1; seed <= seeds; seed++) {
    const rand = mulberry32(seed * 2654435761 + 17);
    const pendingHttp = [];

    const makeScopeClient = (hubId, managerId, todosVal, machineId, extraOwners = [], profiles = [{ id: hubId }]) => {
      return makeFakeClient({
        hubId,
        managerId,
        todosCount: todosVal,
        machineId,
        extraOwners,
        profiles,
        callImpl: (path, _method, st) => {
          const gate = Promise.withResolvers();
          pendingHttp.push({
            path,
            hubId: st.hubId,
            managerId: st.managerId,
            todosCount: st.todosCount,
            machineId: st.machineId,
            gate
          });
          return gate.promise;
        }
      });
    };

    const secPeer = makeScopeClient('hub-sec', 'work', 5, 'box-sec');
    const clientA = makeScopeClient('hub-a', 'work', 11, 'box-a-work', [secPeer], [{ id: 'hub-a' }, { id: 'hub-sec' }]);
    const clientB = makeScopeClient('hub-b', 'work', 22, 'box-b-work', [], [{ id: 'hub-b' }]);
    let activeClient = clientA;
    let activeSpace = 'persona';

    const hoist = new SpaceModelHoist(
      () => {
        const m = new OverviewModel();
        if (skipResetOnRetire) m.reset = () => {};
        return m;
      },
      () => {
        const m = new ResourcesModel();
        if (skipResetOnRetire) m.reset = () => {};
        if (omitSecondarySignature) m.secondarySignatureFor = () => '';
        return m;
      }
    );
    const retiredModels = [];
    const reconcileHoist = (reason = 'scope') => {
      const id = identityFor(activeClient, !omitSecondarySignature);
      if (omitManagerAndGenInHoist) {
        // Mutation 1: broken scope key ignoring managerId, generation, and directory-owner signature!
        const brokenId = { ...id, managerId: 'const', scope: id.hubId, generation: 1, secondarySignature: '' };
        hoist.reconcile(brokenId);
        return;
      }
      const prevOv = hoist.overviewModel;
      const prevRes = hoist.resourcesModel;
      const prevKey = hoist.scopeKey;
      const wasLoggedOut = !id.hubId && !id.demo;
      const changed = hoist.reconcile(id);
      if (changed && prevKey) {
        retiredModels.push(prevOv, prevRes);
        if (wasLoggedOut) metrics.logoutRetirements++;
        else if (reason === 'secondary_forget') metrics.secondaryForgetRetirements++;
        else metrics.scopeRetirements++;
      }
    };

    // ShellRoutes harness for interleaved conversation deletion + linked opens.
    const sh = makeShellRoutesInstance(Harness);
    if (unscopedDeletionCallback) {
      // Mutation 3: exact legacy pre-PR ShellRoutes.onConversationDeleted body (unscoped ID match without tombstone/owner).
      sh.routes.onConversationDeleted = function (deletedId) {
        if ((this.detailModel.selected.session || this.detailModel.selected.id) === deletedId) void this.openMain();
      };
    }
    if (staleLinkCoalesceBug) {
      // Mutation 5: revert openLinkedResource coalescing to ignore generation/scope/owner/stack.
      const origOpen = sh.routes.openLinkedResource.bind(sh.routes);
      sh.routes.openLinkedResource = async function (row, beforePush, hit = '') {
        const cand = this.routeTarget(row, false);
        const key = this.childKey(NavigationContext.destination(cand), JSON.stringify(cand)) + '|' + hit;
        if (this._bugKey === key && this._bugIntent === this.navigationIntent) return;
        this._bugKey = key;
        this._bugIntent = this.navigationIntent + 1;
        return origOpen(row, beforePush, hit);
      };
    }
    const linkGates = [];
    sh.model.viewFor = () => {
      const g = Promise.withResolvers();
      linkGates.push(g);
      return g.promise;
    };

    const mountConversation = (hubId, convId) => {
      sh.stack.clear();
      const row = new ResourceRow(convId, 'Chat ' + convId, 'conversation');
      row.group = hubId;
      row.manager = 'work';
      row.machine = 'm1';
      row.session = convId;
      const param = JSON.stringify(row);
      sh.model.profile = { id: hubId, manager: 'work' };
      sh.model.scope = () => `${hubId}/work`;
      sh.stack.pushPath({ name: 'conversation', param });
      sh.routes.shownName = 'conversation';
      sh.routes.shownParam = param;
      sh.routes.activeChild = sh.routes.childKey('conversation', param);
      sh.model.selected = row;
      sh.routes.markDetailReady(sh.routes.activeChild);
      return row;
    };

    const settlePendingHttp = async (idx) => {
      const [item] = pendingHttp.splice(idx, 1);
      if (item.path.startsWith('/api/v1/tasks')) {
        item.gate.resolve({ tasks: [], counts: { open: item.todosCount } });
      } else if (item.path.startsWith('/api/v1/metrics')) {
        item.gate.resolve({
          machines: [{
            machine_id: item.machineId,
            online: true,
            latest: { cpu: 10, mem_used: 2, mem_total: 8 },
            usage: { today: { in: 10, out: 5, cache_read: 0, cache_write: 0 } }
          }]
        });
      } else if (item.path.startsWith('/api/v1/usage/hours')) {
        item.gate.resolve({ usage: { pace: { today: 15 } } });
      } else if (item.path.startsWith('/api/v1/usage/windows')) {
        item.gate.resolve({ accounts: [] });
      } else if (item.path.startsWith('/api/v1/kb/stats')) {
        item.gate.resolve({ entries: { total: 1 }, search_index: { ready: true } });
      } else if (item.path === '/api/v1/assistant/tasks') {
        item.gate.resolve({ tasks: [] });
      } else if (item.path === '/api/v1/assistant/notifications') {
        item.gate.resolve({ notifications: [] });
      } else if (item.path === '/api/v1/interactions') {
        item.gate.resolve({ interactions: [] });
      } else if (item.path.startsWith('/api/v1/recordings')) {
        item.gate.resolve({ now: [] });
      } else {
        item.gate.reject(new HttpFailure(404, 'not_found'));
      }
      await flushMicrotasks(4);
    };

    const inflightOps = [];
    reconcileHoist();

    for (let step = 0; step < steps; step++) {
      const r = rand();
      if (r < 0.30) {
        // Space switch within active scope: Overview or Resources or Persona/Inbox/Todo
        const spaces = ['persona', 'overview', 'resources', 'overview', 'resources', 'inbox', 'todo'];
        activeSpace = spaces[Math.floor(rand() * spaces.length)];
        reconcileHoist();
        if (activeSpace === 'overview' && (activeClient.profile.id || activeClient.demo)) {
          const ov = hoist.overviewModel;
          if (ov.isWarmFor(activeClient)) {
            metrics.warmReuseHits++;
          } else {
            inflightOps.push(ov.refresh(activeClient, false));
          }
        } else if (activeSpace === 'resources' && (activeClient.profile.id || activeClient.demo)) {
          const res = hoist.resourcesModel;
          if (res.isWarmFor(activeClient)) {
            metrics.warmReuseHits++;
          } else {
            inflightOps.push(res.refresh(activeClient, false));
          }
        }
      } else if (r < 0.45) {
        // Hub switch or manager switch
        if (rand() < 0.5) {
          activeClient = activeClient === clientA ? clientB : clientA;
          if (!activeClient.state.hubId) activeClient.state.hubId = activeClient === clientA ? 'hub-a' : 'hub-b';
        } else {
          if (!activeClient.state.hubId) activeClient.state.hubId = activeClient === clientA ? 'hub-a' : 'hub-b';
          const nextMgr = activeClient.state.managerId === 'work' ? 'personal' : 'work';
          activeClient.state.managerId = nextMgr;
          activeClient.state.todosCount = activeClient === clientA ? (nextMgr === 'work' ? 11 : 13) : (nextMgr === 'work' ? 22 : 24);
          activeClient.state.machineId = `${activeClient.state.hubId}-${nextMgr}`;
        }
        reconcileHoist();
      } else if (r < 0.56) {
        // Generation bump OR secondary Hub forget (P1 #2)
        if (rand() < 0.5) {
          activeClient.state.generation++;
          reconcileHoist();
        } else if (activeClient === clientA && activeClient.state.hubId) {
          // Toggle/forget secondary Hub while root (hub-a, work) stays unchanged!
          if (clientA.state.extraOwners.length > 0) {
            clientA.state.extraOwners = [];
            clientA.state.profiles = [{ id: 'hub-a' }];
            clientA.state.forgottenEpoch++;
            reconcileHoist('secondary_forget');
          } else {
            clientA.state.extraOwners = [secPeer];
            clientA.state.profiles = [{ id: 'hub-a' }, { id: 'hub-sec' }];
            reconcileHoist();
          }
        }
      } else if (r < 0.62) {
        // Logout / forget
        activeClient.state.hubId = '';
        activeClient.state.demo = false;
        reconcileHoist();
      } else if (r < 0.80 && pendingHttp.length > 0) {
        // Settle either a single out-of-order response or a burst to complete an in-flight refresh so warm reuse is exercised.
        const burst = rand() < 0.55 ? Math.min(pendingHttp.length, 14) : 1;
        for (let b = 0; b < burst && pendingHttp.length > 0; b++) {
          const idx = Math.floor(rand() * pendingHttp.length);
          const item = pendingHttp[idx];
          const stale = item.hubId !== activeClient.state.hubId || item.managerId !== activeClient.state.managerId;
          await settlePendingHttp(idx);
          if (stale) metrics.staleInflightDropped++;
        }
      } else if (r < 0.90) {
        // ShellRoutes deletion retirement check (matching vs unrelated cross-Hub same-ID deletion)
        const activeRow = mountConversation('hub-a', 'c-shared');
        if (rand() < 0.5) {
          // Matching active deletion with real tombstone.
          const tomb = new ResourceRow();
          tomb.machine = 'm1';
          tomb.session = 'c-shared';
          tomb.raw = JSON.stringify(Wire.payload(['deleted', 'previousKey'], [true, activeRow.key()]));
          sh.model.selected = tomb;
          sh.routes.onConversationDeleted('c-shared');
          assert.equal(sh.stack.size(), 0, `seed ${seed}: matching deletion must dismiss active route`);
          assert.equal(sh.routes.activeChild, '');
          metrics.deletedRouteDismissed++;
        } else {
          // Unrelated Hub B deletion with same session ID c-shared (active Hub A row NOT tombstoned).
          const openMainBefore = sh.openMainCount;
          sh.routes.onConversationDeleted('c-shared');
          assert.equal(sh.stack.size(), 1, `seed ${seed}: cross-Hub same-ID deletion must NOT dismiss active Hub A route`);
          assert.equal(sh.openMainCount, openMainBefore, `seed ${seed}: cross-Hub same-ID deletion must NOT trigger openMain`);
          metrics.unrelatedDeletionIgnored++;
        }
      } else {
        // ShellRoutes openLinkedResource raced against section switch OR reconnect retry (P1 #4)
        sh.stack.clear();
        sh.model.section = 4;
        sh.routes.activeChild = '';
        const link = new ResourceRow('sess-x', 'Sess X', 'session');
        link.group = 'hub-a'; link.manager = 'work'; link.machine = 'm1'; link.session = 'sess-x';
        if (rand() < 0.5) {
          const op = sh.routes.openLinkedResource(link);
          sh.model.section = 2;
          linkGates[linkGates.length - 1].resolve(sh.model);
          await op;
          assert.equal(sh.stack.size(), 0, `seed ${seed}: stale link after section switch must not push`);
          metrics.staleLinkBlocked++;
        } else {
          const beforeGates = linkGates.length;
          const staleOp = sh.routes.openLinkedResource(link);
          sh.model.generation++;
          const retryOp = sh.routes.openLinkedResource(link);
          assert.equal(linkGates.length, beforeGates + 2, `seed ${seed}: reconnect link retry must not be suppressed by stale gen flight`);
          linkGates[beforeGates].resolve(sh.model);
          await staleOp;
          linkGates[beforeGates + 1].resolve(sh.model);
          await retryOp;
          assert.equal(sh.stack.size(), 1, `seed ${seed}: reconnect link retry must push`);
          metrics.reconnectLinkRetries++;
        }
      }

      // Per-step invariants!
      for (const retired of retiredModels) {
        if ('lastLoadedMs' in retired) {
          assert.equal(retired.lastLoadedMs, 0, `seed ${seed}: retired OverviewModel was not reset`);
        }
        if ('lastUpdatedMs' in retired) {
          assert.equal(retired.lastUpdatedMs, 0, `seed ${seed}: retired ResourcesModel was not reset`);
        }
      }
      const isLoggedOut = !activeClient.state.hubId && !activeClient.state.demo;
      if (isLoggedOut) {
        assert.equal(hoist.scopeKey, '', `seed ${seed}: logged-out scopeKey must be empty`);
        assert.equal(hoist.overviewModel.openTodosCount, 0, `seed ${seed}: logged-out overview leaked todos`);
        assert.equal(hoist.resourcesModel.fleetMachines.length, 0, `seed ${seed}: logged-out resources leaked machines`);
      } else {
        // Published Overview todos & Resources machines MUST belong to current (hubId, managerId, active secondary owners)!
        const ov = hoist.overviewModel;
        const res = hoist.resourcesModel;
        if (ov.lastLoadedMs > 0) {
          assert.equal(
            ov.openTodosCount,
            activeClient.state.todosCount,
            `seed ${seed}: cross-scope Overview leak! got ${ov.openTodosCount}, expected ${activeClient.state.todosCount} for ${activeClient.scope()}`
          );
        }
        if (res.lastUpdatedMs > 0 && res.fleetMachines.length > 0) {
          const allowedMachines = new Set([activeClient.state.machineId, ...activeClient.state.extraOwners.map((o) => o.state.machineId)]);
          for (const m of res.fleetMachines) {
            assert.ok(
              allowedMachines.has(m.id),
              `seed ${seed}: cross-scope or forgotten-secondary Resources leak! got ${m.id}, allowed=${Array.from(allowedMachines).join(',')}`
            );
          }
        }
      }
    }

    // Drain all remaining HTTP promises & verify quiescence invariants.
    while (pendingHttp.length > 0) {
      await settlePendingHttp(0);
    }
    await Promise.allSettled(inflightOps);
    await flushMicrotasks(8);
    assert.equal(hoist.overviewModel.loading, false, `seed ${seed}: overview loading wedged true`);
    assert.equal(hoist.resourcesModel.loading, false, `seed ${seed}: resources loading wedged true`);
    hoist.retire();
  }

  return metrics;
}

test('32-seed randomized concurrency model: hoisted space models + deletion retirement + P1 fixes satisfy all invariants with non-vacuity and 5 mutation kills', async () => {
  const metrics = await runRandomizedConcurrencyModel({ seeds: 32, steps: 36 });

  // Non-vacuity gates: every exercised transition class must fire > 0 times across the 32-seed sweep.
  assert.ok(metrics.warmReuseHits > 0, `non-vacuity failed: warmReuseHits=${metrics.warmReuseHits}`);
  assert.ok(metrics.scopeRetirements > 0, `non-vacuity failed: scopeRetirements=${metrics.scopeRetirements}`);
  assert.ok(metrics.logoutRetirements > 0, `non-vacuity failed: logoutRetirements=${metrics.logoutRetirements}`);
  assert.ok(metrics.secondaryForgetRetirements > 0, `non-vacuity failed: secondaryForgetRetirements=${metrics.secondaryForgetRetirements}`);
  assert.ok(metrics.staleInflightDropped > 0, `non-vacuity failed: staleInflightDropped=${metrics.staleInflightDropped}`);
  assert.ok(metrics.deletedRouteDismissed > 0, `non-vacuity failed: deletedRouteDismissed=${metrics.deletedRouteDismissed}`);
  assert.ok(metrics.unrelatedDeletionIgnored > 0, `non-vacuity failed: unrelatedDeletionIgnored=${metrics.unrelatedDeletionIgnored}`);
  assert.ok(metrics.staleLinkBlocked > 0, `non-vacuity failed: staleLinkBlocked=${metrics.staleLinkBlocked}`);
  assert.ok(metrics.reconnectLinkRetries > 0, `non-vacuity failed: reconnectLinkRetries=${metrics.reconnectLinkRetries}`);

  // Mutation kill 1: omitting managerId & generation from SpaceModelHoist scope key must fail cross-scope invariant.
  await assert.rejects(
    () => runRandomizedConcurrencyModel({ seeds: 16, steps: 48, omitManagerAndGenInHoist: true }),
    /cross-scope Overview leak|cross-scope or forgotten-secondary Resources leak/,
    'Mutation 1 (omitting managerId/generation in hoist scope key) must be killed'
  );

  // Mutation kill 2: disabling reset() on retired hoisted models must fail retirement invariant.
  await assert.rejects(
    () => runRandomizedConcurrencyModel({ seeds: 8, steps: 36, skipResetOnRetire: true }),
    /retired (OverviewModel|ResourcesModel) was not reset/,
    'Mutation 2 (skipping reset on hoist retirement) must be killed'
  );

  // Mutation kill 3: reverting onConversationDeleted to legacy unscoped ID check fails deletion-route dismissal and/or cross-Hub isolation.
  await assert.rejects(
    () => runRandomizedConcurrencyModel({ seeds: 8, steps: 36, unscopedDeletionCallback: true }),
    /matching deletion must dismiss active route|cross-Hub same-ID deletion must NOT trigger openMain/,
    'Mutation 3 (legacy unscoped onConversationDeleted) must be killed'
  );

  // Mutation kill 4 (P1 #2): omitting secondary Hub signature from SpaceModelHoist allows forgotten secondary Hub machines to survive!
  await assert.rejects(
    () => runRandomizedConcurrencyModel({ seeds: 16, steps: 48, omitSecondarySignature: true }),
    /forgotten-secondary Resources leak/,
    'Mutation 4 (omitting secondarySignature on secondary Hub forget) must be killed'
  );

  // Mutation kill 5 (P1 #4): omitting generation/scope/owner/stack from openLinkedResource coalescing suppresses valid retry after reconnect!
  await assert.rejects(
    () => runRandomizedConcurrencyModel({ seeds: 8, steps: 36, staleLinkCoalesceBug: true }),
    /reconnect link retry must not be suppressed/,
    'Mutation 5 (stale deep-link coalescing suppressing reconnect retry) must be killed'
  );
});

test('spec/cross-client-tracking.yaml and docs/cross-client-tracking.md mark inbox-twin-computer-and-retry as shipped on Harmony with valid evidence', () => {
  const yamlSrc = readFileSync(new URL('spec/cross-client-tracking.yaml', REPO_ROOT), 'utf8');
  const docSrc = readFileSync(new URL('docs/cross-client-tracking.md', REPO_ROOT), 'utf8');
  const entryEnd = yamlSrc.indexOf('  - id: workspace-project-groups');
  assert.ok(entryEnd > 0);
  const entry = yamlSrc.slice(0, entryEnd);
  assert.match(entry, /id:\s*inbox-twin-computer-and-retry/);
  assert.match(entry, /harmony:\s*\n\s*status:\s*shipped/);
  for (const rel of [
    'harmony/entry/src/main/ets/core/InboxTwinSettings.ts',
    'harmony/entry/src/main/ets/components/settings/InboxTwinSettingsPage.ets',
    'harmony/entry/src/main/ets/core/InboxBulkRetry.ts',
    'harmony/entry/src/main/ets/models/InboxWorkspace.ets',
    'harmony/entry/src/main/ets/components/InboxWorkspacePage.ets'
  ]) {
    assert.ok(entry.includes(rel), `missing evidence path ${rel} in cross-client-tracking.yaml`);
    assert.ok(existsSync(new URL(rel, REPO_ROOT)), `evidence path missing on disk: ${rel}`);
  }
  assert.match(docSrc, /\|\s*\[inbox-twin-computer-and-retry\]\(#inbox-twin-computer-and-retry\)\s*\|\s*`P2`\s*\|\s*`feature`\s*\|\s*`shipped`\s*\|\s*`shipped`\s*\|\s*`shipped`\s*\|\s*`gap`\s*\|\s*`shipped`\s*\|/);
});
