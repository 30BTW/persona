import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { extractDriverDescriptor, resolveDriverResumeCommand } from '../entry/src/main/ets/core/DriverDescriptor.ts';

const devPath = new URL('../entry/src/main/ets/components/ConversationDeveloper.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeConversationRow(id, machine = 'mac-1', title = `Chat ${id}`) {
  return {
    kind: 'conversation',
    id,
    session: id,
    machine,
    title,
    path: `/work/${id}`,
    readData() {
      return { cwd: `/work/${id}`, agent: 'codex', source_kind: 'cli', capabilities: { terminal: true } };
    }
  };
}

function loadDeveloperModule({ onCall, onPasteSetData } = {}) {
  const source = readFileSync(devPath, 'utf8');
  const body = source
    .replace(/^import[\s\S]*?;\n/gm, '')
    .replace(/\bexport\s+function\b/g, 'function');

  const toasts = [];
  const calls = [];
  const alerts = [];
  const actionSheets = [];
  const pasteCalls = [];

  const toastCenter = {
    info: (msg) => toasts.push({ kind: 'info', msg }),
    success: (msg) => toasts.push({ kind: 'success', msg }),
    error: (msg) => toasts.push({ kind: 'error', msg })
  };

  const pasteboard = {
    MIMETYPE_TEXT_PLAIN: 'text/plain',
    createData: (_mime, value) => ({ value }),
    getSystemPasteboard: () => ({
      setData(data) {
        pasteCalls.push(data.value);
        if (onPasteSetData) return onPasteSetData(data.value);
        return Promise.resolve();
      }
    })
  };

  const Wire = {
    text(obj, key, fallback = '') {
      const val = obj && typeof obj === 'object' ? obj[key] : undefined;
      return typeof val === 'string' ? val : fallback;
    },
    bool(obj, key, fallback = false) {
      const val = obj && typeof obj === 'object' ? obj[key] : undefined;
      return typeof val === 'boolean' ? val : fallback;
    },
    object(obj, key) {
      const val = obj && typeof obj === 'object' ? obj[key] : undefined;
      return val && typeof val === 'object' ? val : {};
    },
    payload(keys, values) {
      const out = {};
      for (let i = 0; i < keys.length; i++) out[keys[i]] = values[i];
      return out;
    }
  };

  const tr = (key) => key;

  const fn = new Function(
    'pasteboard',
    'extractDriverDescriptor',
    'resolveDriverResumeCommand',
    'tr',
    'toastCenter',
    'Wire',
    stripTypeScriptTypes(body, { mode: 'transform' }) + '\nreturn { conversationDeveloperMenu };'
  );
  const { conversationDeveloperMenu } = fn(
    pasteboard,
    extractDriverDescriptor,
    resolveDriverResumeCommand,
    tr,
    toastCenter,
    Wire
  );

  let connGen = 1;
  let activeScope = 'hub-1:mgr-a';
  let liveCompacting = false;
  const owner = {
    connected: true,
    demo: false,
    viewerRole: 'full',
    features: ['assistant_compact'],
    selected: makeConversationRow('conv-a', 'mac-1'),
    canSend: () => true,
    hasCompactionInFlight: () => liveCompacting,
    connectionGeneration: () => connGen,
    scope: () => activeScope,
    owns: (g, s) => g === connGen && s === activeScope,
    repo: () => ({
      call(path, method = 'GET', bodyObj = {}, op = '', admit = undefined) {
        const rec = { path, method, body: bodyObj, op, admit, scope: activeScope, gen: connGen };
        calls.push(rec);
        if (onCall) return onCall(rec);
        return Promise.resolve({ ok: true });
      }
    }),
    _switchHub(hub, mgr) {
      connGen++;
      activeScope = `${hub}:${mgr}`;
    },
    _setLiveCompacting(v) {
      liveCompacting = v;
    }
  };

  const ui = {
    showActionSheet(cfg) {
      actionSheets.push(cfg);
    },
    showAlertDialog(cfg) {
      alerts.push(cfg);
    }
  };

  return {
    conversationDeveloperMenu,
    owner,
    ui,
    toasts,
    calls,
    alerts,
    actionSheets,
    pasteCalls
  };
}

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

test('ConversationDeveloper pins captured conversation and Hub scope when ActionSheet stays open', async () => {
  const { conversationDeveloperMenu, owner, ui, calls, alerts, pasteCalls, actionSheets } = loadDeveloperModule();
  const valid = () => true;

  // Open Developer menu while viewing conv-a.
  conversationDeveloperMenu(ui, owner, valid);
  assert.equal(actionSheets.length, 1);
  const sheetA = actionSheets[0];
  const compactItem = sheetA.sheets.find((s) => s.title === 'sharing_compact');
  const infoItem = sheetA.sheets.find((s) => s.title === 'phone_session_info');
  const copyIdItem = sheetA.sheets.find((s) => s.title === 'sharing_copy_id');
  assert.ok(compactItem && infoItem && copyIdItem);

  // Switch selected conversation to conv-b before tapping Compact on conv-a's sheet.
  owner.selected = makeConversationRow('conv-b', 'mac-2');
  compactItem.action();
  infoItem.action();
  copyIdItem.action();
  await flushMicrotasks();

  assert.equal(calls.length, 0, 'stale conv-a sheet must not POST /compact for conv-b');
  assert.equal(alerts.length, 0, 'stale conv-a sheet must not show alert dialog after switching away');
  assert.equal(pasteCalls.length, 0, 'stale conv-a sheet must not copy after switching away');

  // Reopen on conv-b, then switch Hub before tapping Compact.
  conversationDeveloperMenu(ui, owner, valid);
  const sheetB = actionSheets[1];
  const compactB = sheetB.sheets.find((s) => s.title === 'sharing_compact');
  owner._switchHub('hub-2', 'mgr-b');
  compactB.action();
  await flushMicrotasks();
  assert.equal(calls.length, 0, 'switching Hub must invalidate open sheet compact action');
});

test('ConversationDeveloper deduplicates concurrent /compact POSTs and suppresses stale toasts', async () => {
  const post1 = createDeferred();
  const post2 = createDeferred();
  const paste1 = createDeferred();
  let callIndex = 0;

  const { conversationDeveloperMenu, owner, ui, calls, toasts, actionSheets } = loadDeveloperModule({
    onCall() {
      callIndex++;
      return callIndex === 1 ? post1.promise : post2.promise;
    },
    onPasteSetData() {
      return paste1.promise;
    }
  });

  let panelMounted = true;
  const valid = () => panelMounted;

  conversationDeveloperMenu(ui, owner, valid);
  const compactItem = actionSheets[0].sheets.find((s) => s.title === 'sharing_compact');
  assert.ok(compactItem);

  // Double-tap before SSE flips liveCompacting=true: only one POST should fire.
  compactItem.action();
  compactItem.action();
  await flushMicrotasks();
  assert.equal(calls.length, 1, 'synchronous in-flight lock must block duplicate /compact POSTs');

  // Re-opening Developer menu while POST is still in flight must not offer Compact again.
  conversationDeveloperMenu(ui, owner, valid);
  const compactInReopened = actionSheets[1].sheets.find((s) => s.title === 'sharing_compact');
  assert.equal(compactInReopened, undefined, 'reopened Developer menu must omit Compact while POST is in flight');

  // Switch conversation while POST #1 is still in flight -> no stale toast on settlement.
  owner.selected = makeConversationRow('conv-b', 'mac-2');
  post1.resolve({ ok: true });
  await flushMicrotasks();
  assert.equal(toasts.length, 0, 'stale /compact resolution after switching conversation must not toast');

  // Switch back to conv-a: lock must have been released in finally so a new Compact succeeds.
  owner.selected = makeConversationRow('conv-a', 'mac-1');
  conversationDeveloperMenu(ui, owner, valid);
  const compactRetry = actionSheets[2].sheets.find((s) => s.title === 'sharing_compact');
  assert.ok(compactRetry, 'lock must release in finally after prior POST settles');
  compactRetry.action();
  assert.equal(calls.length, 2);
  post2.resolve({ ok: true });
  await flushMicrotasks();
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].msg, 'sharing_compact_requested');

  // Start async pasteboard copy, then unmount before it resolves -> no stale copied toast.
  const copyId = actionSheets[2].sheets.find((s) => s.title === 'sharing_copy_id');
  copyId.action();
  panelMounted = false;
  paste1.resolve();
  await flushMicrotasks();
  assert.equal(toasts.length, 1, 'stale pasteboard resolution after unmount must not toast');
});

test('seeded interleaving property: concurrent menus, compacts, copies, and Hub/chat switches never double-POST or leak toasts', async () => {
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
    const rng = mulberry32(seed * 7919);
    const inflightPosts = [];
    const activeTargetKeys = new Set();
    const inflightPastes = [];

    const { conversationDeveloperMenu, owner, ui, toasts, actionSheets } = loadDeveloperModule({
      onCall(rec) {
        const d = createDeferred();
        const key = `${rec.scope}|${rec.gen}|${rec.body.machine_id}|${rec.path}`;
        assert.equal(
          activeTargetKeys.has(key),
          false,
          `seed=${seed}: duplicate concurrent compact POST for ${key}`
        );
        // Verify dispatched target matches active selection and scope at call time.
        const activeKey = `${owner.scope()}|${owner.connectionGeneration()}|${owner.selected.machine}|/api/v1/assistant/conversations/${encodeURIComponent(owner.selected.id)}/compact`;
        assert.equal(key, activeKey, `seed=${seed}: POST targeted ${key} instead of active ${activeKey}`);
        activeTargetKeys.add(key);
        inflightPosts.push({ d, key, rec });
        return d.promise;
      },
      onPasteSetData(val) {
        const d = createDeferred();
        inflightPastes.push({
          d,
          val,
          originScope: owner.scope(),
          originGen: owner.connectionGeneration(),
          originId: owner.selected.id,
          originMachine: owner.selected.machine
        });
        return d.promise;
      }
    });

    let panelMounted = true;
    const valid = () => panelMounted;
    const convs = [
      { id: 'conv-a', machine: 'mac-1' },
      { id: 'conv-b', machine: 'mac-2' },
      { id: 'conv-c', machine: 'mac-1' }
    ];
    const openSheets = [];

    for (let step = 0; step < 35; step++) {
      const r = rng();
      if (r < 0.25) {
        const before = actionSheets.length;
        conversationDeveloperMenu(ui, owner, valid);
        if (actionSheets.length > before) {
          openSheets.push({
            sheet: actionSheets[actionSheets.length - 1],
            originScope: owner.scope(),
            originGen: owner.connectionGeneration(),
            originId: owner.selected.id,
            originMachine: owner.selected.machine
          });
        }
      } else if (r < 0.45 && openSheets.length > 0) {
        const pick = openSheets[Math.floor(rng() * openSheets.length)];
        const compactItem = pick.sheet.sheets.find((s) => s.title === 'sharing_compact');
        const copyItem = pick.sheet.sheets.find((s) => s.title === 'sharing_copy_id');
        if (rng() < 0.65 && compactItem) {
          compactItem.action();
        } else if (copyItem) {
          copyItem.action();
        }
      } else if (r < 0.62) {
        const c = convs[Math.floor(rng() * convs.length)];
        owner.selected = makeConversationRow(c.id, c.machine);
      } else if (r < 0.72) {
        owner._switchHub(rng() < 0.5 ? 'hub-1' : 'hub-2', rng() < 0.5 ? 'mgr-a' : 'mgr-b');
      } else if (r < 0.78) {
        panelMounted = !panelMounted;
      } else if (r < 0.90 && inflightPosts.length > 0) {
        const idx = Math.floor(rng() * inflightPosts.length);
        const item = inflightPosts.splice(idx, 1)[0];
        const toastsBefore = toasts.length;
        const stillSame = panelMounted &&
          owner.owns(item.rec.gen, item.rec.scope) &&
          owner.selected.id === decodeURIComponent(item.rec.path.split('/')[5]) &&
          owner.selected.machine === item.rec.body.machine_id;
        activeTargetKeys.delete(item.key);
        if (rng() < 0.3) item.d.reject(new Error('net_fail'));
        else item.d.resolve({ ok: true });
        await flushMicrotasks(4);
        if (!stillSame) {
          assert.equal(toasts.length, toastsBefore, `seed=${seed} step=${step}: stale compact leaked toast`);
        }
      } else if (inflightPastes.length > 0) {
        const idx = Math.floor(rng() * inflightPastes.length);
        const item = inflightPastes.splice(idx, 1)[0];
        const toastsBefore = toasts.length;
        const stillSame = panelMounted &&
          owner.owns(item.originGen, item.originScope) &&
          owner.selected.id === item.originId &&
          owner.selected.machine === item.originMachine;
        if (rng() < 0.25) item.d.reject(new Error('paste_fail'));
        else item.d.resolve();
        await flushMicrotasks(4);
        if (!stillSame) {
          assert.equal(toasts.length, toastsBefore, `seed=${seed} step=${step}: stale copy leaked toast`);
        }
      }
    }

    while (inflightPosts.length > 0) {
      const item = inflightPosts.pop();
      activeTargetKeys.delete(item.key);
      item.d.resolve({ ok: true });
    }
    while (inflightPastes.length > 0) {
      inflightPastes.pop().d.resolve();
    }
    await flushMicrotasks(6);
  }
});
