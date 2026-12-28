import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const sim = {
  notificationEnabled: true,
  nextNativeId: 100,
  reminders: new Map(), // nativeId -> ReminderInfo
  prefsData: new Map(), // key -> string
  getPrefsImpl: null,
  flushImpl: null,
  publishImpl: null,
  cancelImpl: null,
  getAllImpl: null
};
globalThis.__npaSim = sim;

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ArkTS', `
    let counter = 0;
    export const util = {
      generateRandomUUID: () => {
        counter++;
        return '11111111-2222-4333-8444-' + String(counter).padStart(12, '0');
      }
    };
  `],
  ['@kit.ArkData', `
    const s = globalThis.__npaSim;
    export const preferences = {
      async getPreferences(ctx, name) {
        if (s.getPrefsImpl) await s.getPrefsImpl(ctx, name);
        return {
          getSync: (key, fallback) => (s.prefsData.has(key) ? s.prefsData.get(key) : fallback),
          putSync: (key, val) => { s.prefsData.set(key, val); },
          flush: async () => { if (s.flushImpl) await s.flushImpl(); }
        };
      }
    };
  `],
  ['@kit.NotificationKit', `
    const s = globalThis.__npaSim;
    export const notificationManager = {
      SlotType: { SERVICE_INFORMATION: 1 },
      isNotificationEnabled: async () => s.notificationEnabled
    };
  `],
  ['@kit.BackgroundTasksKit', `
    const s = globalThis.__npaSim;
    export const reminderAgentManager = {
      ReminderType: { REMINDER_TYPE_TIMER: 0, REMINDER_TYPE_CALENDAR: 1, REMINDER_TYPE_ALARM: 2 },
      async getAllValidReminders() {
        if (s.getAllImpl) await s.getAllImpl();
        return Array.from(s.reminders.values());
      },
      async publishReminder(req) {
        if (s.publishImpl) await s.publishImpl(req);
        const id = s.nextNativeId++;
        s.reminders.set(id, { reminderId: id, reminderReq: req });
        return id;
      },
      async cancelReminder(nativeId) {
        if (s.cancelImpl) await s.cancelImpl(nativeId);
        s.reminders.delete(nativeId);
      }
    };
  `],
  ['../design/Strings', 'export const tr = (k) => k;'],
  ['./NativePhoneWrites', 'export {};']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'npa-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('npa-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('npa-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  cancelNativeAlarm,
  nativeAlarmPlan,
  nativeAlarmRows,
  pauseNativeAlarm,
  resetPausedTimersMemory,
  resumeNativeAlarm
} = await import('../entry/src/main/ets/platform/NativePhoneAlarms.ets');

const ctx = { abilityInfo: { bundleName: 'com.test', name: 'EntryAbility' } };

function resetSim() {
  sim.notificationEnabled = true;
  sim.nextNativeId = 100;
  sim.reminders.clear();
  sim.prefsData.clear();
  sim.getPrefsImpl = null;
  sim.flushImpl = null;
  sim.publishImpl = null;
  sim.cancelImpl = null;
  sim.getAllImpl = null;
  resetPausedTimersMemory();
}

function addLiveTimer(id, label, seconds = 300) {
  const nativeId = sim.nextNativeId++;
  const endsAt = new Date(Date.now() + seconds * 1000).toISOString();
  sim.reminders.set(nativeId, {
    reminderId: nativeId,
    reminderReq: {
      reminderType: 0,
      triggerTimeInSeconds: seconds,
      groupId: 'persona.phone.alarm.' + id,
      title: label,
      notificationId: 0x50000000 + nativeId,
      wantAgent: { parameters: { personaAlarm: id, ends_at: endsAt } }
    }
  });
  return nativeId;
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

test('resuming timer A while pausing timer B does not wipe timer B from paused timers', async () => {
  resetSim();
  addLiveTimer('11111111-1111-4111-8111-111111111111', 'Tea', 180);
  addLiveTimer('22222222-2222-4222-8222-222222222222', 'Pasta', 600);

  // Pause timer A first.
  await pauseNativeAlarm(ctx, { id: '11111111-1111-4111-8111-111111111111' }, () => true);

  // Intercept publishReminder during resumeNativeAlarm(A).
  let pubEntered;
  let releasePub;
  const pubStarted = new Promise((r) => { pubEntered = r; });
  const pubGate = new Promise((r) => { releasePub = r; });
  sim.publishImpl = async () => {
    pubEntered();
    await pubGate;
  };

  const resumingA = resumeNativeAlarm(ctx, { id: '11111111-1111-4111-8111-111111111111' }, () => true);
  await pubStarted;

  // Concurrently pause timer B while timer A is publishing its OS reminder.
  await pauseNativeAlarm(ctx, { id: '22222222-2222-4222-8222-222222222222' }, () => true);

  // Now let timer A finish resuming.
  releasePub();
  await resumingA;

  const rows = await nativeAlarmRows(ctx);
  const timerA = rows.find((r) => r.id === '11111111-1111-4111-8111-111111111111');
  const timerB = rows.find((r) => r.id === '22222222-2222-4222-8222-222222222222');

  assert.equal(timerA?.state, 'countdown', 'timer A should be running');
  assert.ok(timerB, 'timer B must NOT be silently deleted when timer A finishes resuming');
  assert.equal(timerB.state, 'paused', 'timer B must remain paused');
});

test('pauseNativeAlarm rollback on cancelReminder failure does not clobber another concurrently paused timer', async () => {
  resetSim();
  const nativeA = addLiveTimer('11111111-1111-4111-8111-111111111111', 'Tea', 180);
  addLiveTimer('22222222-2222-4222-8222-222222222222', 'Pasta', 600);

  let cancelAEntered;
  let failCancelA;
  const cancelAStarted = new Promise((r) => { cancelAEntered = r; });
  const cancelAGate = new Promise((_r, rej) => { failCancelA = rej; });
  sim.cancelImpl = async (nid) => {
    if (nid === nativeA) {
      cancelAEntered();
      await cancelAGate;
    }
  };

  const pausingA = pauseNativeAlarm(ctx, { id: '11111111-1111-4111-8111-111111111111' }, () => true);
  await cancelAStarted;

  // Timer B pauses successfully while timer A's cancelReminder is pending.
  await pauseNativeAlarm(ctx, { id: '22222222-2222-4222-8222-222222222222' }, () => true);

  // Timer A's cancelReminder fails -> rollback must remove ONLY timer A, keeping timer B paused!
  failCancelA(new Error('os_cancel_failed'));
  await assert.rejects(pausingA, /os_cancel_failed/);

  const rows = await nativeAlarmRows(ctx);
  const timerB = rows.find((r) => r.id === '22222222-2222-4222-8222-222222222222');
  assert.ok(timerB, 'rollback of timer A must not wipe concurrently paused timer B');
  assert.equal(timerB.state, 'paused');
});

test('concurrent nativeAlarmRows during pauseNativeAlarm getPreferences does not overwrite memoryPausedTimers with stale disk snapshot', async () => {
  resetSim();
  addLiveTimer('11111111-1111-4111-8111-111111111111', 'Tea', 180);

  // First pause timer A and pause inside getPreferences during savePausedTimers (before putSync!).
  let savePrefsEntered;
  let releaseSavePrefs;
  const saveStarted = new Promise((r) => { savePrefsEntered = r; });
  const saveGate = new Promise((r) => { releaseSavePrefs = r; });
  let prefsCalls = 0;
  sim.getPrefsImpl = async () => {
    prefsCalls++;
    if (prefsCalls === 3) {
      // Call 1: nativeAlarmRows inside pauseNativeAlarm; Call 2: loadPausedTimers; Call 3: savePausedTimers.
      savePrefsEntered();
      await saveGate;
    }
  };

  const pausing = pauseNativeAlarm(ctx, { id: '11111111-1111-4111-8111-111111111111' }, () => true);
  await saveStarted;

  // Concurrent read while savePausedTimers hasn't written to preferences yet.
  const midRead = nativeAlarmRows(ctx);
  releaseSavePrefs();
  await Promise.all([pausing, midRead]);

  // Memory-only read (context=undefined, matching PhoneAlarmsSettings.ets:76!) MUST see paused timer A!
  const memoryRows = await nativeAlarmRows();
  assert.equal(
    memoryRows.some((r) => r.id === '11111111-1111-4111-8111-111111111111' && r.state === 'paused'),
    true,
    'memoryPausedTimers must stay consistent with saved paused timers after concurrent reads'
  );
});

test('cancelNativeAlarm re-checks admit and paused existence inside serialized turn, and publish rolls back if admit revokes mid-IPC', async () => {
  resetSim();
  addLiveTimer('11111111-1111-4111-8111-111111111111', 'Tea', 180);
  await pauseNativeAlarm(ctx, { id: '11111111-1111-4111-8111-111111111111' }, () => true);
  const shown = (await nativeAlarmRows(ctx))[0];
  assert.equal(shown.state, 'paused');

  // Revoke admit while cancelNativeAlarm is reading paused store before mutating.
  let allowed = true;
  let getPrefsCount = 0;
  sim.getPrefsImpl = async () => {
    getPrefsCount++;
    if (getPrefsCount === 2) allowed = false;
  };
  await assert.rejects(
    cancelNativeAlarm(shown, () => allowed, ctx),
    /phone_action_cancelled/,
    'cancelNativeAlarm must re-check admit before deleting paused timer'
  );
  sim.getPrefsImpl = null;
  assert.equal((await nativeAlarmRows(ctx)).length, 1, 'cancelled cancelNativeAlarm must not delete paused timer');

  // Test publish() rollback when admit revokes while publishReminder IPC is in flight.
  let pubAllowed = true;
  sim.publishImpl = async () => {
    pubAllowed = false;
  };
  const plan = await nativeAlarmPlan(ctx, 'phone_timer_start', { seconds: 60, label: 'Brief' });
  await assert.rejects(
    plan.execute(() => pubAllowed),
    /phone_action_cancelled/,
    'publish must throw phone_action_cancelled if admit revokes during publishReminder'
  );
  assert.equal(
    sim.reminders.size,
    0,
    'publish must cancel the newly created OS reminder when admit revokes mid-IPC'
  );
});

test('seeded interleaving: 40 seeds of concurrent pause, resume, cancel, and read never lose a non-cancelled timer', async () => {
  const ids = [
    '11111111-1111-4111-8111-111111111111',
    '22222222-2222-4222-8222-222222222222',
    '33333333-3333-4333-8333-333333333333',
    '44444444-4444-4444-8444-444444444444'
  ];

  for (let seed = 1; seed <= 40; seed++) {
    resetSim();
    const rng = makeRng(seed);
    for (let i = 0; i < ids.length; i++) {
      addLiveTimer(ids[i], `Timer ${i}`, 300 + i * 60);
    }

    const jitter = async () => {
      if (rng() < 0.4) await new Promise((r) => setImmediate(r));
    };
    sim.getPrefsImpl = jitter;
    sim.flushImpl = jitter;
    sim.publishImpl = jitter;
    sim.getAllImpl = jitter;
    sim.cancelImpl = async () => {
      await jitter();
      if (rng() < 0.2) throw new Error('transient_cancel');
    };

    const ops = [];
    for (let step = 0; step < 25; step++) {
      const id = ids[Math.floor(rng() * ids.length)];
      const r = rng();
      if (r < 0.40) {
        ops.push(pauseNativeAlarm(ctx, { id }, () => true).catch(() => {}));
      } else if (r < 0.75) {
        ops.push(resumeNativeAlarm(ctx, { id }, () => true).catch(() => {}));
      } else {
        ops.push(nativeAlarmRows(ctx).catch(() => []));
      }
      if (rng() < 0.3) await new Promise((res) => setImmediate(res));
    }

    await Promise.allSettled(ops);
    sim.getPrefsImpl = null;
    sim.flushImpl = null;
    sim.publishImpl = null;
    sim.cancelImpl = null;
    sim.getAllImpl = null;

    const finalRows = await nativeAlarmRows(ctx);
    const presentIds = new Set(finalRows.map((r) => r.id));
    for (const id of ids) {
      assert.equal(
        presentIds.has(id),
        true,
        `seed=${seed}: timer ${id} was silently lost during concurrent pause/resume interleaving`
      );
    }
  }
});
