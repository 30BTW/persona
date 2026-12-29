import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { stripTypeScriptTypes } from 'node:module';
import * as publishing from '../entry/src/main/ets/core/WebPublish.ts';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const etsRoot = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets');
const source = fs.readFileSync(path.join(etsRoot, 'components', 'WebPublishPage.ets'), 'utf8');
const wireSrc = fs.readFileSync(path.join(etsRoot, 'models', 'Wire.ets'), 'utf8');

const compile = (text) => stripTypeScriptTypes(text, { mode: 'transform' });
const Wire = new Function('return ' + compile(wireSrc.slice(wireSrc.indexOf('class Wire {'), wireSrc.indexOf('export class ImageLimits'))))();

const fullMethods = source
  .slice(source.indexOf('  @Monitor('), source.indexOf('  @Builder originBanner'))
  .replace(/@Local\s+/g, '')
  .replace(/@Monitor\([^)]*\)\s*/g, '');

const cfgOk = { enabled: true, public_origin: 'https://pages.example.test' };
const liveArtifact = {
  artifact_id: 'site-1',
  title: 'Docs',
  summary: 'Summary',
  status: 'active',
  revision: 4,
  current_version: 2,
  url: 'https://pages.example.test/s/docs/'
};
const revokedArtifact = {
  ...liveArtifact,
  artifact_id: 'site-revoked',
  status: 'revoked',
  revision: 5
};
const pendingDraft = {
  draft_id: 'draft-1',
  revision: 2,
  status: 'pending',
  content_sha256: 'sha-2',
  title: 'Docs',
  target_artifact_id: 'site-1',
  suggested_expiry_days: -1
};

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function mountPage(callHandler, pasteHandler) {
  const calls = [];
  const errors = [];
  const successes = [];
  const haptics = [];
  const dialogs = [];
  const scope = {
    ...publishing,
    Wire,
    Edge: { Top: 'top' },
    tr: (k) => k,
    util: { generateRandomUUID: () => 'req-id' },
    picker: { DocumentSelectOptions: class {}, DocumentViewPicker: class { async select() { return []; } } },
    fileIo: { OpenMode: {}, openSync: () => ({ fd: 1 }), statSync: () => ({ size: 1 }), readSync: () => 1, closeSync() {} },
    pasteboard: {
      MIMETYPE_TEXT_PLAIN: 'text/plain',
      createData: (_type, text) => text,
      getSystemPasteboard: () => ({
        setData: (text) => (pasteHandler ? pasteHandler(text) : Promise.resolve())
      })
    },
    nativeEnvironment: { enterTextInput() {}, leaveTextInput() {} },
    Haptics: {
      error() { haptics.push('error'); },
      success() { haptics.push('success'); },
      selection() { haptics.push('selection'); }
    },
    Colors: { danger: 'danger' },
    toastCenter: {
      error: (t) => errors.push(t),
      success: (t) => successes.push(t)
    }
  };
  const Page = new Function(...Object.keys(scope), 'return ' + compile('class Page {\n' + fullMethods + '\n}'))(...Object.values(scope));
  const page = new Page();
  page.pageScroll = { scrollEdge() {} };
  page.getUIContext = () => ({
    getHostContext: () => ({}),
    showAlertDialog: (d) => dialogs.push(d)
  });

  const makeModel = (scopeId, responder) => {
    let gen = 1;
    const repo = {
      call(url, method = 'GET', body = {}, op = '', admit) {
        const entry = { scope: scopeId, url, method, body, op, admit };
        calls.push(entry);
        return responder(entry);
      },
      uploadArtifactDraft(url, bytes, type) {
        const entry = { scope: scopeId, url, method: 'POST', bytes, type };
        calls.push(entry);
        return responder(entry);
      }
    };
    const model = {
      connected: true,
      demo: false,
      viewerRole: 'full',
      profile: { id: scopeId, baseUrl: 'https://app.example.test' },
      repo: () => repo,
      scope: () => scopeId,
      connectionGeneration: () => gen,
      owns: (g, s) => model.connected && g === gen && s === scopeId,
      bumpGeneration() { gen++; },
      disconnect() { model.connected = false; gen++; },
      reconnect() { model.connected = true; gen++; }
    };
    return model;
  };

  const defaultRespond = (entry) => {
    if (callHandler) return callHandler(entry);
    if (entry.url === '/api/v1/artifacts/config') return Promise.resolve(cfgOk);
    if (entry.url === '/api/v1/artifacts') return Promise.resolve({ artifacts: [liveArtifact, revokedArtifact], globally_paused: false });
    if (entry.url === '/api/v1/artifact-drafts' && entry.method === 'GET') return Promise.resolve({ drafts: [pendingDraft] });
    if (entry.url.endsWith('/versions')) return Promise.resolve({ versions: [{ version: 2 }, { version: 1 }] });
    if (entry.url.endsWith('/link')) return Promise.resolve({ url: liveArtifact.url });
    return Promise.resolve({ ok: true });
  };

  const model = makeModel('hub-a', defaultRespond);
  page.model = model;
  page.mounted = true;
  return { page, model, makeModel, calls, errors, successes, haptics, dialogs };
}

test('WebPublishPage monitors model and model.demo in addition to profile, connected, and viewerRole', () => {
  assert.match(
    source,
    /@Monitor\([^)]*'model'[^)]*'model\.profile'[^)]*'model\.connected'[^)]*'model\.viewerRole'[^)]*'model\.demo'[^)]*\)/
  );
});

test('all WebPublishPage mutations and reads pass admit predicates to repo().call()', async () => {
  const { page, calls } = mountPage();
  await page.loadAll();
  const loadCalls = calls.slice();
  assert.equal(loadCalls.length, 3);
  for (const c of loadCalls) {
    assert.equal(typeof c.admit, 'function', `${c.method} ${c.url} must pass an admit predicate`);
  }

  // Test every mutation & detail endpoint
  calls.length = 0;
  await page.openDraftReview(page.drafts[0]);
  assert.equal(typeof calls.at(-1).admit, 'function', 'openDraftReview GET must pass admit');

  await page.declineActiveDraft();
  assert.equal(typeof calls.find((c) => c.url.endsWith('/decline')).admit, 'function', 'declineActiveDraft must pass admit');

  await page.openVersions(page.artifacts[0]);
  assert.equal(typeof calls.find((c) => c.url.endsWith('/versions')).admit, 'function', 'openVersions must pass admit');

  await page.toggleAutoUpdate(page.artifacts[0], false);
  assert.equal(typeof calls.find((c) => c.method === 'PATCH').admit, 'function', 'toggleAutoUpdate must pass admit');

  await page.revokeArtifact(page.artifacts[0]);
  assert.equal(typeof calls.find((c) => c.method === 'DELETE').admit, 'function', 'revokeArtifact must pass admit');

  await page.republishArtifact(page.artifacts[1]);
  assert.equal(typeof calls.find((c) => c.url.endsWith('/republish')).admit, 'function', 'republishArtifact must pass admit');

  await page.executePermanentDelete(page.artifacts[1]);
  assert.equal(typeof calls.find((c) => c.url.includes('permanent-delete') || c.url.endsWith('/purge') || c.method === 'POST').admit, 'function', 'executePermanentDelete must pass admit');
  const permCall = calls.find((c) => c.url === publishing.permanentDeleteArtifactPath(revokedArtifact.artifact_id));
  assert.ok(permCall);
  assert.equal(typeof permCall.admit, 'function', 'permanent delete POST must pass admit');

  // copyPublishedLink when artifact.url is empty fetches /link with admit
  calls.length = 0;
  await page.copyPublishedLink({ ...page.artifacts[0], url: '' });
  const linkCall = calls.find((c) => c.url.endsWith('/link'));
  assert.ok(linkCall);
  assert.equal(typeof linkCall.admit, 'function', 'copyPublishedLink /link GET must pass admit');
});

test('cancelUpload failure keeps user on uploadForm instead of teleporting into draft review', async () => {
  let failDecline = true;
  const { page } = mountPage((entry) => {
    if (entry.url.endsWith('/decline') && failDecline) return Promise.reject(new Error('network_fail'));
    if (entry.url === '/api/v1/artifacts/config') return Promise.resolve(cfgOk);
    if (entry.url === '/api/v1/artifacts') return Promise.resolve({ artifacts: [liveArtifact], globally_paused: false });
    if (entry.url === '/api/v1/artifact-drafts' && entry.method === 'GET') return Promise.resolve({ drafts: [] });
    return Promise.resolve({ ok: true });
  });
  await page.loadAll();
  page.startUpload(page.artifacts[0]);
  page.uploadDraft = publishing.parseWebPublishDraft(pendingDraft);
  assert.equal(page.uploadOpen, true);
  assert.equal(page.activeDraft, undefined);

  // When decline fails, user must stay on upload form rather than landing on activeDraft review
  await page.cancelUpload();
  assert.equal(page.uploadOpen, true, 'failed cancelUpload must keep uploadOpen=true');
  assert.equal(page.activeDraft, undefined, 'failed cancelUpload must not mutate activeDraft');
  assert.equal(page.busy, false);

  // When decline succeeds, upload form closes cleanly
  failDecline = false;
  await page.cancelUpload();
  assert.equal(page.uploadOpen, false);
  assert.equal(page.uploadDraft, undefined);
  assert.equal(page.activeDraft, undefined);
});

test('resetOwner clears globallyPaused/approvalRequired, copyPublishedLink fences post-pasteboard toast, and closing loading versions unlocks busy', async () => {
  const pasteGate = deferred();
  const versionsGate = deferred();
  const { page, successes, haptics, makeModel } = mountPage((entry) => {
    if (entry.url === '/api/v1/artifacts/config') return Promise.resolve(cfgOk);
    if (entry.url === '/api/v1/artifacts') return Promise.resolve({ artifacts: [liveArtifact], globally_paused: true });
    if (entry.url === '/api/v1/artifact-drafts') return Promise.resolve({ drafts: [] });
    if (entry.url.endsWith('/versions')) return versionsGate.promise;
    return Promise.resolve({ ok: true });
  }, () => pasteGate.promise);

  await page.loadAll();
  assert.equal(page.globallyPaused, true);

  // Closing version drawer while GET /versions is hanging must unlock busy immediately
  const closeBtnIdx = source.indexOf("Button(tr('close')", source.indexOf('if (this.versionArtifact)'));
  assert.ok(closeBtnIdx > 0, 'versions close button must exist in build()');
  const onClickStart = source.indexOf('.onClick(() => {', closeBtnIdx);
  const onClickEnd = source.indexOf('})', onClickStart);
  assert.ok(onClickStart > closeBtnIdx && onClickEnd > onClickStart);
  const closeOnClick = new Function(source.slice(onClickStart + '.onClick(() => {'.length, onClickEnd));

  const verP = page.openVersions(page.artifacts[0]);
  assert.equal(page.busy, true);
  closeOnClick.call(page);
  assert.equal(page.versionArtifact, undefined);
  assert.equal(page.busy, false, 'closing in-flight versions load via button onClick must release busy');

  // Helper method closeVersions() preserves the same release semantics
  const verP2 = page.openVersions(page.artifacts[0]);
  assert.equal(page.busy, true);
  page.closeVersions();
  assert.equal(page.versionArtifact, undefined);
  assert.equal(page.busy, false, 'closing in-flight versions load must release busy');

  // copyPublishedLink unmounts while pasteboard.setData is pending -> must NOT fire success toast/haptics
  const copyP = page.copyPublishedLink(page.artifacts[0]);
  assert.equal(page.busy, true);

  // Switch Hub -> resets globallyPaused and invalidates in-flight pasteboard toast
  const offlineHubB = makeModel('hub-b', () => Promise.resolve({}));
  offlineHubB.connected = false;
  page.model = offlineHubB;
  page.ownerChanged();
  assert.equal(page.globallyPaused, false, 'resetOwner on Hub switch must clear globallyPaused');
  assert.equal(page.approvalRequired, false);

  pasteGate.resolve();
  versionsGate.resolve({ versions: [{ version: 1 }] });
  await Promise.all([copyP, verP, verP2]);
  assert.equal(successes.length, 0, 'post-switch pasteboard completion must not toast');
  assert.equal(haptics.length, 0);
});

test('50-seed deterministic interleaving never wedges loading/busy or leaks cross-Hub artifacts/globallyPaused', async () => {
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  for (let seed = 1; seed <= 50; seed++) {
    const rand = mulberry32(seed * 911 + 31);
    const pending = [];
    const env = mountPage((entry) => {
      const g = deferred();
      pending.push({ entry, gate: g });
      return g.promise;
    });
    const { page, makeModel } = env;
    const hubs = [
      env.model,
      makeModel('hub-b', (entry) => {
        const g = deferred();
        pending.push({ entry, gate: g });
        return g.promise;
      })
    ];
    let cur = 0;
    void page.loadAll();

    for (let step = 0; step < 22; step++) {
      const r = rand();
      if (r < 0.14) {
        cur = 1 - cur;
        page.model = hubs[cur];
        page.ownerChanged();
      } else if (r < 0.24) {
        if (hubs[cur].connected) hubs[cur].disconnect();
        else hubs[cur].reconnect();
        page.ownerChanged();
      } else if (r < 0.34) {
        hubs[cur].bumpGeneration();
      } else if (r < 0.44) {
        if (page.artifacts.length > 0) void page.openVersions(page.artifacts[0]);
      } else if (r < 0.52) {
        page.closeVersions();
      } else if (r < 0.60) {
        if (page.artifacts.length > 0) void page.revokeArtifact(page.artifacts[0]);
      } else if (r < 0.68) {
        if (page.drafts.length > 0) void page.openDraftReview(page.drafts[0]);
      } else if (r < 0.74) {
        void page.declineActiveDraft();
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rand() < 0.75) {
          if (item.entry.url === '/api/v1/artifacts/config') {
            item.gate.resolve(cfgOk);
          } else if (item.entry.url === '/api/v1/artifacts') {
            item.gate.resolve({
              artifacts: [{ ...liveArtifact, artifact_id: `${item.entry.scope}-art` }],
              globally_paused: item.entry.scope === 'hub-a'
            });
          } else if (item.entry.url === '/api/v1/artifact-drafts') {
            item.gate.resolve({ drafts: [{ ...pendingDraft, draft_id: `${item.entry.scope}-dr`, target_artifact_id: `${item.entry.scope}-art` }] });
          } else if (item.entry.url.endsWith('/versions')) {
            item.gate.resolve({ versions: [{ version: 2 }] });
          } else {
            item.gate.resolve({ ok: true });
          }
        } else {
          item.gate.reject(new Error('transient'));
        }
        await flush();
      }
    }

    while (pending.length > 0) {
      const item = pending.shift();
      item.gate.reject(new Error('drain'));
      await flush();
    }
    await flush();

    assert.equal(page.loading, false, `seed=${seed}: loading must never stay wedged true`);
    assert.equal(page.busy, false, `seed=${seed}: busy must never stay wedged true`);
    const activeScope = hubs[cur].scope();
    for (const art of page.artifacts) {
      assert.ok(art.id.startsWith(`${activeScope}-`), `seed=${seed}: cross-Hub artifact leaked (${art.id} vs ${activeScope})`);
    }
    if (!hubs[cur].connected) {
      assert.equal(page.globallyPaused, false, `seed=${seed}: offline Hub must not show stale globallyPaused`);
    }

    page.aboutToDisappear();
    assert.equal(page.loading, false);
    assert.equal(page.busy, false);
  }
});
