import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { HUB_MODULES_MARKER } from '../entry/src/main/ets/core/HubModules.ts';
import {
  HEALTH_EXTENSION_HOME_UI_ID,
  HEALTH_EXTENSION_ID,
  hasHealthExtensionHomeSlot,
  healthExtensionScopeMatchesDefault,
  isHealthRouteTabAvailable,
  parseHealthExtensionHomeFromSlotsPayload,
  resolveHealthRouteDefaultTab,
  resolveHealthRouteMode,
  supportsExtensionUISlots
} from '../entry/src/main/ets/core/HealthRouteResolver.ts';

const SOURCE_URL = new URL('../entry/src/main/ets/components/health/HealthRoutePage.ets', import.meta.url);

function loadHealthRoutePageClass() {
  const source = readFileSync(SOURCE_URL, 'utf8');
  const start = source.indexOf('export struct HealthRoutePage {');
  assert.notEqual(start, -1, 'HealthRoutePage struct must exist');
  const bodyStart = source.indexOf('{', start) + 1;
  const builderStart = source.indexOf('@Builder modeTabBar()', bodyStart);
  assert.notEqual(builderStart, -1, 'modeTabBar builder must exist');

  let body = source.slice(bodyStart, builderStart);
  body = body
    .replace(/@Require\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const tsWrapped = `class HealthRoutePage {\n${body}\n}`;
  const jsCode = `${stripTypeScriptTypes(tsWrapped, { mode: 'transform' })}\nreturn HealthRoutePage;`;

  const Wire = {
    text(obj, key) {
      if (!obj || typeof obj !== 'object') return '';
      const v = obj[key];
      return typeof v === 'string' ? v : '';
    },
    rows(obj, key) {
      if (!obj || typeof obj !== 'object') return [];
      const v = obj[key];
      return Array.isArray(v) ? v : [];
    },
    bool(obj, key) {
      if (!obj || typeof obj !== 'object') return false;
      return Boolean(obj[key]);
    }
  };

  const ResourceRow = {
    from(info, kind) {
      return { ...(info || {}), kind, manager: '' };
    }
  };

  const factory = new Function(
    'HEALTH_EXTENSION_HOME_UI_ID',
    'HEALTH_EXTENSION_ID',
    'hasHealthExtensionHomeSlot',
    'healthExtensionScopeMatchesDefault',
    'isHealthRouteTabAvailable',
    'parseHealthExtensionHomeFromSlotsPayload',
    'resolveHealthRouteDefaultTab',
    'resolveHealthRouteMode',
    'supportsExtensionUISlots',
    'extensionSlotsPath',
    'Wire',
    'ResourceRow',
    'nativeEnvironment',
    'workspaceHorizontalPadding',
    'Tokens',
    jsCode
  );

  return {
    source,
    HealthRoutePage: factory(
      HEALTH_EXTENSION_HOME_UI_ID,
      HEALTH_EXTENSION_ID,
      hasHealthExtensionHomeSlot,
      healthExtensionScopeMatchesDefault,
      isHealthRouteTabAvailable,
      parseHealthExtensionHomeFromSlotsPayload,
      resolveHealthRouteDefaultTab,
      resolveHealthRouteMode,
      supportsExtensionUISlots,
      () => '/api/v1/extensions/-/ui?placement=nav_page',
      Wire,
      ResourceRow,
      { isCompactSlab: false, fontScale: 1, dark: false },
      () => 16,
      { isCompactWidth: () => false }
    )
  };
}

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush(turns = 8) {
  for (let i = 0; i < turns; i++) {
    await Promise.resolve();
  }
}

function createFakeClient(opts = {}) {
  let gen = opts.generation ?? 1;
  let currentScope = opts.scope ?? 'hub-a:mgr-b';
  const calls = [];
  const viewForCalls = [];
  const client = {
    demo: opts.demo ?? false,
    connected: opts.connected ?? true,
    profile: opts.profile ?? { id: 'hub-a', manager: 'mgr-b' },
    features: opts.features ?? ['extension_ui_slots', HUB_MODULES_MARKER],
    rosterDefaultId: opts.rosterDefaultId ?? 'mgr-default',
    calls,
    viewForCalls,
    scope() {
      return currentScope;
    },
    setScope(next) {
      currentScope = next;
    },
    connectionGeneration() {
      return gen;
    },
    bumpGeneration() {
      gen++;
      return gen;
    },
    owns(g, s) {
      return g === gen && s === currentScope;
    },
    repo() {
      return {
        call: (path, method = 'GET', body = {}, op = '', admit) => {
          const entry = { path, method, body, op, admit, deferred: createDeferred() };
          calls.push(entry);
          if (opts.onCall) return opts.onCall(entry, client);
          return entry.deferred.promise;
        }
      };
    },
    viewFor(ref) {
      const entry = { ref, deferred: createDeferred() };
      viewForCalls.push(entry);
      if (opts.onViewFor) return opts.onViewFor(entry, client);
      return entry.deferred.promise;
    }
  };
  return client;
}

function createApps(opts = {}) {
  return {
    ready: opts.ready ?? false,
    loading: opts.loading ?? false,
    revision: opts.revision ?? 0,
    entries: opts.entries ?? [],
    refreshCalls: 0,
    refresh() {
      this.refreshCalls++;
      return Promise.resolve();
    }
  };
}

function mulberry32(seed) {
  let t = seed >>> 0;
  return () => {
    t = (t + 0x6d2b79f5) >>> 0;
    let r = Math.imul(t ^ (t >>> 15), 1 | t);
    r ^= r + Math.imul(r ^ (r >>> 7), 61 | r);
    return ((r ^ (r >>> 14)) >>> 0) / 4294967296;
  };
}

test('catch branch fences owner.owns(generation, scope) and silent generation drift re-probes under live generation', async () => {
  const { HealthRoutePage } = loadHealthRoutePageClass();
  const owner = createFakeClient();
  const page = new HealthRoutePage();
  page.model = owner;
  page.applications = createApps();

  page.aboutToAppear();
  assert.equal(owner.calls.length, 1);
  assert.equal(owner.calls[0].path, '/api/v1/managers');
  assert.equal(typeof owner.calls[0].admit, 'function', '/api/v1/managers must pass admit predicate');
  assert.equal(owner.calls[0].admit(), true);

  // Silent connection generation bump on same live owner (without Monitor re-firing).
  owner.bumpGeneration();
  assert.equal(owner.calls[0].admit(), false, 'admit must turn false after silent generation bump');

  // Stale request rejects after silent bump: must NOT finalize defaultOwnerSlotsReady=true under stale generation,
  // and MUST trigger a fresh probe under the live generation.
  owner.calls[0].deferred.reject(new Error('stale transport reset'));
  await flush();

  assert.equal(owner.calls.length, 2, 'silent generation drift must trigger a fresh probe under live generation');
  assert.equal(page.defaultOwnerSlotsReady, false, 'stale rejection must not mark slots ready before live re-probe resolves');

  // Resolve the live re-probe to extension_home.
  const view = createFakeClient({ profile: { id: 'hub-a', manager: 'mgr-default' }, scope: 'hub-a:mgr-default' });
  owner.calls[1].deferred.resolve({
    default: 'mgr-default',
    managers: [{ id: 'mgr-default', online: true, installing: false }]
  });
  await flush();
  assert.equal(owner.viewForCalls.length, 1);
  owner.viewForCalls[0].deferred.resolve(view);
  await flush();
  assert.equal(view.calls.length, 1);
  assert.equal(typeof view.calls[0].admit, 'function', 'extensionSlotsPath call must pass admit predicate');
  view.calls[0].deferred.resolve({
    ui: [{ extension: 'health', id: 'home', placement: 'nav_page' }]
  });
  await flush();

  assert.equal(page.defaultOwnerClient, view);
  assert.equal(page.defaultOwnerSlotsReady, true);
  assert.equal(page.defaultOwnerHasExtensionHome, true);
  assert.equal(page.routeMode, 'extension_home');
  assert.equal(page.selectedTab, 'extension_home');
});

test('disconnected or generation-drifted default-manager view settles defaultOwnerSlotsReady=true instead of hanging unresolved', async () => {
  const { HealthRoutePage } = loadHealthRoutePageClass();
  const owner = createFakeClient();
  const page = new HealthRoutePage();
  page.model = owner;
  page.applications = createApps();

  page.aboutToAppear();
  owner.calls[0].deferred.resolve({
    default: 'mgr-default',
    managers: [{ id: 'mgr-default', online: true, installing: false }]
  });
  await flush();

  // Case 1: viewFor resolves a disconnected view.
  const offlineView = createFakeClient({
    connected: false,
    profile: { id: 'hub-a', manager: 'mgr-default' },
    scope: 'hub-a:mgr-default'
  });
  owner.viewForCalls[0].deferred.resolve(offlineView);
  await flush();

  assert.equal(page.defaultOwnerClient, undefined);
  assert.equal(page.defaultOwnerHasExtensionHome, false);
  assert.equal(page.defaultOwnerSlotsReady, true, 'disconnected default-manager view must still settle slotsReady');
  assert.equal(page.routeMode, 'readonly_history');
  assert.equal(page.selectedTab, 'history');

  // Case 2: view connects initially, then view's own connectionGeneration bumps while slots call is in flight.
  page.ownerOrConnectionChanged();
  await flush();
  owner.calls[1].deferred.resolve({
    default: 'mgr-default',
    managers: [{ id: 'mgr-default', online: true, installing: false }]
  });
  await flush();
  const liveView = createFakeClient({
    connected: true,
    profile: { id: 'hub-a', manager: 'mgr-default' },
    scope: 'hub-a:mgr-default'
  });
  owner.viewForCalls[1].deferred.resolve(liveView);
  await flush();
  assert.equal(liveView.calls.length, 1);
  assert.equal(liveView.calls[0].admit(), true);

  // Bump view generation before slots payload returns.
  liveView.bumpGeneration();
  assert.equal(liveView.calls[0].admit(), false, 'view admit must reject after view generation drift');
  liveView.calls[0].deferred.resolve({
    ui: [{ extension: 'health', id: 'home', placement: 'nav_page' }]
  });
  await flush();

  assert.equal(page.defaultOwnerClient, undefined, 'stale slots response after view generation drift must not attach view');
  assert.equal(page.defaultOwnerHasExtensionHome, false);
  assert.equal(page.defaultOwnerSlotsReady, true);
  assert.equal(page.routeMode, 'readonly_history');
  assert.equal(page.selectedTab, 'history');
});

test('Monitors cover model.demo and defaultOwnerConnected so routeMode and selectedTab stay synchronized', async () => {
  const { source, HealthRoutePage } = loadHealthRoutePageClass();
  assert.match(source, /@Monitor\([^)]*'model\.demo'[^)]*\)/, 'ownerOrConnectionChanged must monitor model.demo');
  assert.match(
    source,
    /@Computed get defaultOwnerConnected\(\): boolean \{\s*return this\.defaultOwnerClient\?\.connected === true;/,
    'HealthRoutePage must expose @Computed defaultOwnerConnected reading defaultOwnerClient?.connected'
  );
  assert.match(
    source,
    /@Monitor\([^)]*'defaultOwnerConnected'[^)]*\)/,
    'HealthRoutePage must monitor defaultOwnerConnected'
  );
  assert.doesNotMatch(
    source,
    /@Monitor\([^)]*'defaultOwnerClient\.connected'/,
    'HealthRoutePage must not monitor union property path defaultOwnerClient.connected directly'
  );

  const owner = createFakeClient();
  const page = new HealthRoutePage();
  page.model = owner;
  page.applications = createApps();

  page.aboutToAppear();
  owner.calls[0].deferred.resolve({
    default: 'mgr-default',
    managers: [{ id: 'mgr-default', online: true, installing: false }]
  });
  await flush();
  const view = createFakeClient({
    connected: true,
    profile: { id: 'hub-a', manager: 'mgr-default' },
    scope: 'hub-a:mgr-default'
  });
  owner.viewForCalls[0].deferred.resolve(view);
  await flush();
  view.calls[0].deferred.resolve({
    ui: [{ extension: 'health', id: 'home', placement: 'nav_page' }]
  });
  await flush();

  assert.equal(page.routeMode, 'extension_home');
  assert.equal(page.selectedTab, 'extension_home');

  // Default manager client disconnects later while primary owner stays connected.
  view.connected = false;
  assert.equal(typeof page.defaultOwnerConnectionChanged, 'function', 'defaultOwnerConnectionChanged monitor handler must exist');
  page.defaultOwnerConnectionChanged();
  assert.equal(page.routeMode, 'readonly_history');
  assert.equal(page.selectedTab, 'history', 'selectedTab must fall back to history when defaultOwnerClient disconnects');

  // Reconnect restores extension_home and syncs selectedTab.
  view.connected = true;
  page.defaultOwnerConnectionChanged();
  assert.equal(page.routeMode, 'extension_home');
  assert.equal(page.selectedTab, 'extension_home');
});

test('40-seed deterministic interleaving: Hub switches, silent generation drift, view disconnects, and unmount', async () => {
  const { HealthRoutePage } = loadHealthRoutePageClass();

  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed);
    const hubs = [
      createFakeClient({ profile: { id: 'hub-1', manager: 'mgr-sec-1' }, scope: 'hub-1:mgr-sec-1', rosterDefaultId: 'mgr-def-1' }),
      createFakeClient({ profile: { id: 'hub-2', manager: 'mgr-sec-2' }, scope: 'hub-2:mgr-sec-2', rosterDefaultId: 'mgr-def-2' })
    ];
    const views = [];
    const pendingOps = [];

    const attachHooks = (client, hubIdx) => {
      client.repo = () => ({
        call: (path, method = 'GET', body = {}, op = '', admit) => {
          const d = createDeferred();
          const entry = { kind: 'roster', client, hubIdx, path, admit, deferred: d };
          client.calls.push(entry);
          pendingOps.push(entry);
          return d.promise;
        }
      });
      client.viewFor = (ref) => {
        const d = createDeferred();
        const entry = { kind: 'viewFor', client, hubIdx, ref, deferred: d };
        client.viewForCalls.push(entry);
        pendingOps.push(entry);
        return d.promise;
      };
    };
    attachHooks(hubs[0], 0);
    attachHooks(hubs[1], 1);

    const page = new HealthRoutePage();
    page.model = hubs[0];
    page.applications = createApps();
    page.aboutToAppear();

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.14 && page.mounted) {
        // Switch active Hub model
        const nextHub = hubs[rng() < 0.5 ? 0 : 1];
        page.model = nextHub;
        nextHub.connected = rng() > 0.15;
        nextHub.demo = rng() < 0.1;
        page.ownerOrConnectionChanged();
      } else if (r < 0.26) {
        // Silent generation bump on active model
        page.model.bumpGeneration();
      } else if (r < 0.36 && views.length > 0) {
        // Disconnect or generation-bump an existing view
        const v = views[Math.floor(rng() * views.length)];
        if (rng() < 0.5) {
          v.connected = !v.connected;
          if (page.defaultOwnerClient === v && typeof page.defaultOwnerConnectionChanged === 'function') {
            page.defaultOwnerConnectionChanged();
          }
        } else {
          v.bumpGeneration();
        }
      } else if (r < 0.44 && page.mounted && step > 18) {
        page.aboutToDisappear();
      } else if (pendingOps.length > 0) {
        const idx = Math.floor(rng() * pendingOps.length);
        const op = pendingOps.splice(idx, 1)[0];
        if (op.kind === 'roster') {
          if (rng() < 0.25) {
            op.deferred.reject(new Error('roster failed'));
          } else {
            const defId = op.client.rosterDefaultId;
            op.deferred.resolve({
              default: defId,
              managers: [{ id: defId, online: rng() > 0.15, installing: false }]
            });
          }
        } else if (op.kind === 'viewFor') {
          if (rng() < 0.2) {
            op.deferred.reject(new Error('viewFor failed'));
          } else {
            const v = createFakeClient({
              connected: rng() > 0.2,
              profile: { id: op.client.profile.id, manager: op.ref.manager },
              scope: `${op.client.profile.id}:${op.ref.manager}`
            });
            v.repo = () => ({
              call: (path, method = 'GET', body = {}, opId = '', admit) => {
                const d = createDeferred();
                const entry = { kind: 'slots', client: op.client, view: v, path, admit, deferred: d };
                v.calls.push(entry);
                pendingOps.push(entry);
                return d.promise;
              }
            });
            views.push(v);
            op.deferred.resolve(v);
          }
        } else if (op.kind === 'slots') {
          if (rng() < 0.25) {
            op.deferred.reject(new Error('slots failed'));
          } else {
            op.deferred.resolve(
              rng() < 0.65
                ? { ui: [{ extension: 'health', id: 'home', placement: 'nav_page' }] }
                : { ui: [] }
            );
          }
        }
      }
      await flush(3);

      // Invariants at every step:
      if (!page.mounted) {
        assert.equal(page.defaultOwnerClient, undefined, `seed=${seed}: unmounted must have no defaultOwnerClient`);
        assert.equal(page.defaultOwnerSlotsReady, false, `seed=${seed}: unmounted must stay cleared`);
      } else if (page.defaultOwnerClient) {
        assert.equal(
          page.defaultOwnerClient.profile.id,
          page.model.profile.id,
          `seed=${seed}: cross-Hub defaultOwnerClient leak`
        );
      }
      if (page.mounted) {
        assert.equal(
          isHealthRouteTabAvailable(page.routeMode, page.selectedTab),
          true,
          `seed=${seed}: selectedTab=${page.selectedTab} must be valid for routeMode=${page.routeMode}`
        );
      }
    }

    // Drain while still mounted (if mounted): connected non-demo non-default owner must settle slotsReady=true.
    let guard = 0;
    while (pendingOps.length > 0 && guard++ < 200) {
      const op = pendingOps.shift();
      if (op.kind === 'roster') {
        const defId = op.client.rosterDefaultId;
        op.deferred.resolve({
          default: defId,
          managers: [{ id: defId, online: true, installing: false }]
        });
      } else if (op.kind === 'viewFor') {
        const v = createFakeClient({
          connected: true,
          profile: { id: op.client.profile.id, manager: op.ref.manager },
          scope: `${op.client.profile.id}:${op.ref.manager}`
        });
        v.repo = () => ({
          call: (path, method = 'GET', body = {}, opId = '', admit) => {
            const d = createDeferred();
            const entry = { kind: 'slots', client: op.client, view: v, path, admit, deferred: d };
            v.calls.push(entry);
            pendingOps.push(entry);
            return d.promise;
          }
        });
        views.push(v);
        op.deferred.resolve(v);
      } else {
        op.deferred.resolve({ ui: [{ extension: 'health', id: 'home', placement: 'nav_page' }] });
      }
      await flush(3);
    }
    if (page.mounted && !page.model.demo && page.model.connected && !page.usesActiveApplications()) {
      assert.equal(page.defaultOwnerSlotsReady, true, `seed=${seed}: live mounted page must settle defaultOwnerSlotsReady`);
      assert.equal(isHealthRouteTabAvailable(page.routeMode, page.selectedTab), true);
    }

    // Now unmount and verify clean teardown.
    page.aboutToDisappear();
    assert.equal(page.defaultOwnerClient, undefined, `seed=${seed}: unmounted must stay clean`);
    assert.equal(page.defaultOwnerSlotsReady, false, `seed=${seed}: unmounted slotsReady must stay false`);
  }
});
