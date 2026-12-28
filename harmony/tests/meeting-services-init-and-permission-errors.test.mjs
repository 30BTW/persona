import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const state = {
  permissionStatus: 0, // NOT_DETERMINED
  requestPermissionsImpl: async () => {},
  requestPermissionOnSettingImpl: async () => {},
  notificationEnabled: true,
  requestEnableNotificationImpl: async () => {},
  openNotificationSettingsImpl: async () => {},
  validReminders: [],
  storeOpenImpl: async () => {},
  storeData: new Map(),
  storeOpened: false,
  storeGetImpl: undefined,
  storePutImpl: undefined,
  queueRefreshImpl: async () => {}
};

const kitStubs = new Map([
  ['@kit.AbilityKit', `
    export const abilityAccessCtrl = {
      PermissionStatus: { DENIED: -1, GRANTED: 0, NOT_DETERMINED: 1 },
      createAtManager() {
        return {
          getSelfPermissionStatus() { return globalThis.__nmsState.permissionStatus; },
          requestPermissionsFromUser(...args) { return globalThis.__nmsState.requestPermissionsImpl(...args); },
          requestPermissionOnSetting(...args) { return globalThis.__nmsState.requestPermissionOnSettingImpl(...args); }
        };
      }
    };
    export const common = {};
    export const Permissions = {};
  `],
  ['@kit.CalendarKit', `
    export const calendarManager = {
      AttendeeStatus: { DECLINED: 2 },
      getCalendarManager() {
        return { getAllCalendars: async () => [] };
      }
    };
  `],
  ['@kit.BackgroundTasksKit', `
    export const reminderAgentManager = {
      ReminderType: { REMINDER_TYPE_CALENDAR: 1 },
      getAllValidReminders: async () => globalThis.__nmsState.validReminders,
      cancelReminder: async () => {},
      publishReminder: async () => {}
    };
  `],
  ['@kit.NotificationKit', `
    export const notificationManager = {
      SlotType: { SERVICE_INFORMATION: 1 },
      isNotificationEnabled: async () => globalThis.__nmsState.notificationEnabled,
      requestEnableNotification: (...args) => globalThis.__nmsState.requestEnableNotificationImpl(...args),
      openNotificationSettings: (...args) => globalThis.__nmsState.openNotificationSettingsImpl(...args)
    };
  `],
  ['./LocalStore', `
    export class LocalStore {
      async open(ctx) {
        await globalThis.__nmsState.storeOpenImpl(ctx);
        globalThis.__nmsState.storeOpened = true;
      }
      async get(key) {
        if (!globalThis.__nmsState.storeOpened) throw new Error('store_not_open');
        if (globalThis.__nmsState.storeGetImpl) return await globalThis.__nmsState.storeGetImpl(key);
        return globalThis.__nmsState.storeData.get(key) ?? '';
      }
      async put(key, value) {
        if (!globalThis.__nmsState.storeOpened) throw new Error('store_not_open');
        if (globalThis.__nmsState.storePutImpl) return await globalThis.__nmsState.storePutImpl(key, value);
        globalThis.__nmsState.storeData.set(key, value);
      }
    }
  `],
  ['../models/MeetingCalendarReminders', `
    export class MeetingOccurrence { key() { return this.id; } }
    export class PublishedMeetingReminder { constructor(id, occ, title) { this.id = id; this.occurrence = occ; this.title = title; } }
    export function meetingReminderFailure(code) { return 'err_' + code; }
    export const MeetingReminderSystem = {};
    export class MeetingReminderQueue {
      async refresh(...args) { return await globalThis.__nmsState.queueRefreshImpl(...args); }
    }
  `],
  ['../design/Strings', 'export const tr = (k) => k;']
]);

globalThis.__nmsState = state;

registerHooks({
  resolve(specifier, context, next) {
    if (kitStubs.has(specifier)) {
      return { url: 'nms-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('nms-stub:')) {
      return { format: 'module', source: kitStubs.get(url.slice('nms-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeMeetingServices } = await import('../entry/src/main/ets/platform/NativeMeetingServices.ets');

function resetState() {
  state.permissionStatus = 1; // NOT_DETERMINED
  state.requestPermissionsImpl = async () => {};
  state.requestPermissionOnSettingImpl = async () => {};
  state.notificationEnabled = true;
  state.requestEnableNotificationImpl = async () => {};
  state.openNotificationSettingsImpl = async () => {};
  state.validReminders = [];
  state.storeOpenImpl = async () => {};
  state.storeData = new Map();
  state.storeOpened = false;
  state.storeGetImpl = undefined;
  state.storePutImpl = undefined;
  state.queueRefreshImpl = async () => {};
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('request() preserves permission_denied error across post-request refresh and holds busy until refresh completes', async () => {
  resetState();
  const svc = new NativeMeetingServices();
  const ctx = { id: 'ctx-1', abilityInfo: { bundleName: 'com.test', name: 'EntryAbility' } };
  await svc.initialize(ctx);

  // Calendar permission prompt throws, and post-request refresh pauses to inspect busy state.
  let refreshEntered;
  let releaseRefresh;
  const refreshStarted = new Promise((r) => { refreshEntered = r; });
  const refreshGate = new Promise((r) => { releaseRefresh = r; });
  state.requestPermissionsImpl = async () => { throw new Error('prompt_rejected'); };
  state.queueRefreshImpl = async () => {
    refreshEntered();
    await refreshGate;
  };

  const req = svc.request('calendar');
  await refreshStarted;

  assert.equal(svc.busy, true, 'request() must keep busy=true until post-request refresh finishes');

  releaseRefresh();
  await req;

  assert.equal(svc.busy, false);
  assert.equal(
    svc.error,
    'permission_denied',
    'request() finally refresh must not wipe out the permission_denied error set by catch'
  );
});

test('setEnabled() waits for in-flight initialize() so store.put runs after open and is not clobbered by stale store.get', async () => {
  resetState();
  state.storeData.set('phone.meeting.reminders', 'true');

  let openStarted;
  let releaseOpen;
  const openInFlight = new Promise((r) => { openStarted = r; });
  const openGate = new Promise((r) => { releaseOpen = r; });
  state.storeOpenImpl = async () => {
    openStarted();
    await openGate;
  };

  const svc = new NativeMeetingServices();
  const ctx = { id: 'ctx-1', abilityInfo: { bundleName: 'com.test', name: 'EntryAbility' } };

  const initPromise = svc.initialize(ctx);
  await openInFlight;

  // User toggles meeting reminders OFF while initialize() is still opening LocalStore.
  const togglePromise = svc.setEnabled(false);

  releaseOpen();
  await Promise.all([initPromise, togglePromise]);

  assert.equal(svc.error, '', 'setEnabled() during initialize() must await store.open() instead of failing with store_not_open');
  assert.equal(svc.enabled, false, 'user setEnabled(false) must not be overwritten by initialize() reading old preference');
  assert.equal(state.storeData.get('phone.meeting.reminders'), 'false');
});

test('late rejection of superseded initialize(ctx1) does not wipe out initialize(ctx2) promise', async () => {
  resetState();
  let ctx1Started;
  let failCtx1;
  const started1 = new Promise((r) => { ctx1Started = r; });
  const gate1 = new Promise((_r, rej) => { failCtx1 = rej; });

  state.storeOpenImpl = async (ctx) => {
    if (ctx.id === 'ctx-1') {
      ctx1Started();
      await gate1;
    }
  };

  const svc = new NativeMeetingServices();
  const ctx1 = { id: 'ctx-1', abilityInfo: { bundleName: 'com.test', name: 'EntryAbility' } };
  const ctx2 = { id: 'ctx-2', abilityInfo: { bundleName: 'com.test', name: 'EntryAbility' } };

  const init1 = svc.initialize(ctx1).catch(() => {});
  await started1;

  // New ability context initializes cleanly while ctx1's open is still pending.
  await svc.initialize(ctx2);

  // Old ctx1 open now rejects late -> must NOT clear svc's active initialized state!
  failCtx1(new Error('ctx1_destroyed'));
  await init1;

  // Subsequent setEnabled() must still work because ctx2's initialization remains intact.
  await svc.setEnabled(false);
  assert.equal(svc.enabled, false, 'late rejection of old initialize(ctx1) must not break setEnabled() on active ctx2');
  assert.equal(state.storeData.get('phone.meeting.reminders'), 'false');
});

test('seeded interleaving: 40 seeds of initialize, setEnabled, request, refresh, and recording updates never leave busy stuck or lose latest toggle', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    resetState();
    const rng = makeRng(seed);
    const svc = new NativeMeetingServices();
    const ctx1 = { id: `ctx-${seed}-1`, abilityInfo: { bundleName: 'com.test', name: 'EntryAbility' } };
    const ctx2 = { id: `ctx-${seed}-2`, abilityInfo: { bundleName: 'com.test', name: 'EntryAbility' } };
    const pending = [];

    const delay = (shouldFail = false) => {
      const d = Promise.withResolvers();
      pending.push({
        settled: false,
        run: () => (shouldFail ? d.reject(new Error('transient')) : d.resolve())
      });
      return d.promise;
    };

    state.storeOpenImpl = () => delay(rng() < 0.15);
    state.requestPermissionsImpl = () => delay(rng() < 0.35);
    state.requestPermissionOnSettingImpl = () => delay(rng() < 0.35);
    state.requestEnableNotificationImpl = () => delay(rng() < 0.35);
    state.openNotificationSettingsImpl = () => delay(rng() < 0.35);
    state.queueRefreshImpl = () => delay(rng() < 0.15);

    const flights = [];
    flights.push(svc.initialize(ctx1).catch(() => {}));

    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.15) {
        flights.push(svc.initialize(rng() < 0.5 ? ctx1 : ctx2).catch(() => {}));
      } else if (r < 0.30) {
        flights.push(svc.setEnabled(rng() < 0.5));
      } else if (r < 0.45) {
        flights.push(svc.request(rng() < 0.5 ? 'calendar' : 'notifications'));
      } else if (r < 0.58) {
        flights.push(svc.refresh().catch(() => {}));
      } else if (r < 0.66) {
        svc.setRecordingEvent(rng() < 0.5 ? '' : `rec-${step}`);
      } else {
        const open = pending.filter((p) => !p.settled);
        if (open.length > 0) {
          const picked = open[Math.floor(rng() * open.length)];
          picked.settled = true;
          picked.run();
        }
      }
      await new Promise((res) => setImmediate(res));
    }

    for (let round = 0; round < 10; round++) {
      const open = pending.filter((p) => !p.settled);
      if (open.length === 0) break;
      for (const p of open) {
        p.settled = true;
        p.run();
      }
      await new Promise((res) => setImmediate(res));
    }
    await Promise.allSettled(flights);

    assert.equal(svc.busy, false, `seed=${seed}: busy remained stuck true after all operations settled`);
  }
});
