import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers } from './support/test-resources.mjs';
import { sideSessionPage } from './support/side-session-page.mjs';

const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ChatDraftStore, ChatOutboxEntry } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
const { sideReplyDrafts } = await import('../entry/src/main/ets/core/SideReplyDrafts.ts');

const Page = await sideSessionPage(Wire);
const drain = async (ticks = 4) => {
  for (let i = 0; i < ticks; i++) await new Promise(resolve => setImmediate(resolve));
};

function mulberry32(seed) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function makeModelHarness(t, seed) {
  const root = new ClientModel();
  const mounted = new Set();
  const hubA = new HubProfile('model-hub-a-' + seed);
  hubA.manager = 'personal';
  const hubB = new HubProfile('model-hub-b-' + seed);
  hubB.manager = 'personal';
  root.profile = hubA;

  const pairingEpochs = new Map([[hubA.id, 1], [hubB.id, 1]]);
  const pairingOf = (id = root.profile.id) => pairingEpochs.get(id) || 0;
  root.pairingRevision = pairingOf;

  const makeRow = (id) => {
    const row = new ResourceRow(id, 'Side ' + id, 'session');
    row.machine = 'machine-one';
    row.session = id;
    row.raw = JSON.stringify({ capabilities: { read: true, send: true } });
    return row;
  };
  const rows = [makeRow('side-a'), makeRow('side-b')];

  const inflight = [];
  const posts = [];
  const opResults = new Map();
  const makeRepo = (profile) => {
    const repo = new HubRepository({ managerId: profile.manager, hubId: profile.id }, root.local, () => {
      for (const model of mounted) {
        if (model.repository === repo) model.unresolvedWrites = repo.mutations.blocked();
      }
      if (root.repository === repo) root.unresolvedWrites = repo.mutations.blocked();
    }, profile.manager, {
      async request(path, method, body, op) {
        if (method === 'GET' && path.startsWith('/api/v1/ops/')) {
          const id = decodeURIComponent(path.slice('/api/v1/ops/'.length));
          return JSON.stringify({ state: opResults.get(id) || 'unknown' });
        }
        const parsed = JSON.parse(body);
        const gate = Promise.withResolvers();
        const record = {
          index: posts.length,
          path,
          method,
          body: parsed,
          op,
          hubId: profile.id,
          pairing: pairingOf(profile.id),
          gate,
          settled: false,
          outcome: ''
        };
        posts.push(record);
        inflight.push(record);
        return JSON.stringify(await gate.promise);
      }
    });
    return repo;
  };
  const repos = new Map([[hubA.id, makeRepo(hubA)], [hubB.id, makeRepo(hubB)]]);
  root.repository = repos.get(hubA.id);
  root.connected = true;
  root.features = ['client_ops'];

  root.createSideOverlayModel = (target) => {
    const model = new ClientModel(root.local);
    model.profile = root.profile;
    model.pairingRevision = (id = model.profile.id) => pairingOf(id);
    model.selected = target;
    model.decisionReadyTarget = model.target();
    model.connected = true;
    model.context = {};
    model.canSend = () => true;
    model.loadChat = async () => {};
    const repo = repos.get(root.profile.id);
    model.repository = repo;
    model.unresolvedWrites = repo.mutations.blocked();
    mounted.add(model);
    return model;
  };

  const allPages = [];
  const mountPane = (row) => {
    const page = Object.assign(new Page(), { sideRow: row, parentModel: root });
    allPages.push(page);
    page.aboutToAppear();
    return page;
  };

  t.after(() => {
    for (const page of allPages) page.aboutToDisappear();
    for (const model of mounted) stopClientTimers(model);
    stopClientTimers(root);
  });

  return {
    root, hubA, hubB, rows, pairingEpochs, pairingOf, repos, opResults,
    posts, inflight, mounted, mountPane, store: new ChatDraftStore(root.local)
  };
}

function typeDraft(page, text) {
  page.replyDraft = text;
  page.rememberDraft(page.currentDraftKey, text);
}

test('REVIEW.md:56-61 64-seed real-production SideReplyDrafts + SideSessionPage + ClientMessagingController concurrency model', async t => {
  const SEEDS = 64;
  const STEPS = 34;
  const oracleViolations = [];
  const stats = {
    totalSubmits: 0,
    duplicateBlocked: 0,
    abaPreserved: 0,
    staleEchoIgnored: 0,
    remountAckClears: 0,
    explicitRejectReleases: 0,
    unknownThenEchoClears: 0,
    parentReconcileUnblocks: 0,
    restoreCleanupRaceRescued: 0,
    profileIsolated: 0,
    pairingInvalidated: 0,
    concurrentRestores: 0
  };
  const prevCommits = globalThis.clientAttachmentCommits;
  const prevGate = globalThis.clientAttachmentCommitGate;
  globalThis.clientAttachmentCommits = [];
  t.after(() => {
    globalThis.clientAttachmentCommits = prevCommits;
    globalThis.clientAttachmentCommitGate = prevGate;
  });

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rng = mulberry32(seed * 2654435761);
    const h = makeModelHarness(t, seed);
    let seqCounter = 1;

    // Reference oracle state per draft key = sideReplyDrafts.key(target, pairing).
    // Tracks expected text, logical editor version, active/indeterminate operations, and acked ops.
    const oracle = new Map();
    const getOracle = (key) => {
      let state = oracle.get(key);
      if (!state) {
        state = {
          text: '',
          version: 0,
          activeAttemptVersion: -1,
          boundOp: '',
          boundOpVersion: -1,
          // Map<opId, { version, text, status: 'inflight'|'done'|'unknown'|'pending'|'failed', echoed: boolean, retiredMountedCheck: boolean }>
          ops: new Map(),
          lastSubmittedText: ''
        };
        oracle.set(key, state);
      }
      return state;
    };

    const keyFor = (row, profile = h.root.profile) => {
      const prev = h.root.profile;
      h.root.profile = profile;
      const target = h.root.target(row);
      const pairing = h.pairingOf(profile.id);
      h.root.profile = prev;
      return sideReplyDrafts.key(target, pairing);
    };

    const activePanes = [h.mountPane(h.rows[0])];
    const opMeta = new Map(); // opId -> { key, row, hubId, pairing, version, text, trimmed, foldedBeforeAck }

    const verifyMountedPanes = (contextLabel) => {
      for (const pane of activePanes) {
        const key = pane.currentDraftKey;
        const expected = getOracle(key);
        if (pane.replyDraft !== expected.text) {
          oracleViolations.push(
            `seed=${seed} ${contextLabel}: replyDraft mismatch for ${key}: got=${JSON.stringify(pane.replyDraft)} expected=${JSON.stringify(expected.text)}`
          );
        }
      }
    };

    for (let step = 0; step < STEPS; step++) {
      const paneIdx = Math.floor(rng() * activePanes.length);
      const pane = activePanes[paneIdx];
      const key = pane.currentDraftKey;
      const st = getOracle(key);
      const roll = rng();

      if (roll < 0.25) {
        // Edit draft (including whitespace-padded text and explicit A -> B -> A retyping!)
        if (pane.sending) continue;
        const editRoll = rng();
        const hadPriorOp = !!st.boundOp;
        if (editRoll < 0.45 && st.boundOp && st.text.trim()) {
          // Explicit ABA edit sequence on a remounted/sibling pane while an earlier op is still bound!
          const originalText = st.text;
          const midText = `aba-mid-s${seed}-t${step}`;
          st.version++;
          st.text = midText;
          st.boundOp = '';
          st.boundOpVersion = -1;
          typeDraft(pane, midText);
          st.version++;
          st.text = originalText;
          typeDraft(pane, originalText);
          // Also verify mid-flight edit on a sibling pane cannot bypass draft.sending to fire a concurrent POST!
          if (h.inflight.some((r) => opMeta.get(r.op)?.key === key)) {
            const before = h.posts.length;
            pane.sendFollowUp();
            if (pane.sending || h.posts.length > before) {
              oracleViolations.push(`seed=${seed} step=${step}: mid-flight edit bypassed draft.sending lock and started a concurrent send`);
            }
            stats.duplicateBlocked++;
          }
          verifyMountedPanes(`step=${step}:abaEdit`);
          continue;
        }
        let nextText;
        if (editRoll < 0.62 && st.lastSubmittedText && st.text !== st.lastSubmittedText) {
          nextText = st.lastSubmittedText;
        } else if (editRoll < 0.78) {
          nextText = `  msg-s${seed}-t${step}  `;
        } else if (editRoll < 0.92) {
          nextText = `msg-s${seed}-t${step}`;
        } else {
          nextText = '';
        }
        if (nextText !== st.text) {
          st.version++;
          st.text = nextText;
          st.boundOp = '';
          st.boundOpVersion = -1;
        }
        typeDraft(pane, nextText);
        if (nextText.trim() && h.inflight.some((r) => opMeta.get(r.op)?.key === key)) {
          const before = h.posts.length;
          pane.sendFollowUp();
          if (pane.sending || h.posts.length > before) {
            oracleViolations.push(`seed=${seed} step=${step}: mid-flight edit bypassed draft.sending lock`);
          }
          stats.duplicateBlocked++;
        }
        verifyMountedPanes(`step=${step}:edit`);
      } else if (roll < 0.48) {
        // Submit (or test duplicate blocking while in-flight / unknown / pending)
        const postsBefore = h.posts.length;
        const versionAtSubmit = st.version;
        const textAtSubmit = st.text;
        const hadPendingOrUnknown = Array.from(st.ops.values()).some(
          (o) => o.status === 'inflight' || o.status === 'unknown' || o.status === 'pending'
        ) || h.inflight.some((r) => opMeta.get(r.op)?.key === key);
        const alreadySending = pane.sending || st.activeAttemptVersion !== -1;
        const submitterModel = pane.sideModel;
        // When two panes observe the same key, also exercise same-tick concurrent double-submit!
        const siblingPane = activePanes.find((other) => other !== pane && other.currentDraftKey === key);
        const raceSibling = !!siblingPane && !siblingPane.sending && rng() < 0.6;
        pane.sendFollowUp();
        if (raceSibling) {
          siblingPane.sendFollowUp();
          if (siblingPane.sending) {
            oracleViolations.push(`seed=${seed} step=${step}: sibling pane entered sending=true concurrently while primary submit held draft.sending lock`);
          }
          if (textAtSubmit.trim()) stats.duplicateBlocked++;
        }
        await drain(3);

        if (h.posts.length > postsBefore) {
          const dispatched = h.posts.slice(postsBefore);
          if (dispatched.length !== 1) {
            oracleViolations.push(`seed=${seed} step=${step}: single sendFollowUp dispatched ${dispatched.length} POSTs`);
          }
          const post = dispatched[0];
          if (hadPendingOrUnknown || alreadySending) {
            oracleViolations.push(
              `seed=${seed} step=${step}: duplicate POST ${post.op} dispatched while prior operation was inflight/pending/unknown`
            );
          }
          if (!textAtSubmit.trim()) {
            oracleViolations.push(`seed=${seed} step=${step}: empty draft dispatched POST ${post.op}`);
          }
          if (post.body.text !== textAtSubmit.trim()) {
            oracleViolations.push(`seed=${seed} step=${step}: POST body ${JSON.stringify(post.body.text)} != ${JSON.stringify(textAtSubmit.trim())}`);
          }
          stats.totalSubmits++;
          st.activeAttemptVersion = versionAtSubmit;
          st.boundOp = post.op;
          st.boundOpVersion = versionAtSubmit;
          st.lastSubmittedText = textAtSubmit;
          st.ops.set(post.op, {
            version: versionAtSubmit,
            text: textAtSubmit,
            status: 'inflight',
            echoed: false,
            submitterModel
          });
          opMeta.set(post.op, {
            key,
            row: pane.sideRow,
            hubId: h.root.profile.id,
            pairing: h.pairingOf(h.root.profile.id),
            version: versionAtSubmit,
            text: textAtSubmit,
            trimmed: textAtSubmit.trim(),
            foldedBeforeAck: false
          });
        } else if (textAtSubmit.trim() && (hadPendingOrUnknown || alreadySending)) {
          stats.duplicateBlocked++;
        }
        verifyMountedPanes(`step=${step}:submit`);
      } else if (roll < 0.66 && h.inflight.length > 0) {
        // Resolve one suspended HTTP POST (direct ok, done, unknown, pending, or explicit 409 rejection)
        const idx = Math.floor(rng() * h.inflight.length);
        const req = h.inflight.splice(idx, 1)[0];
        req.settled = true;
        const meta = opMeta.get(req.op);
        const ost = getOracle(meta.key);
        const opRec = ost.ops.get(req.op);
        const outcomeRoll = rng();
        const isABA = ost.version !== meta.version && ost.text.trim() === meta.trimmed && ost.text.trim().length > 0;

        if (outcomeRoll < 0.35) {
          req.outcome = 'done';
          req.gate.resolve(rng() < 0.5 ? { ok: true } : { state: 'done' });
          await drain(4);
          opRec.status = 'done';
          if (ost.activeAttemptVersion === meta.version) ost.activeAttemptVersion = -1;
          if (ost.version === meta.version && ost.text !== '') {
            ost.version++;
            ost.text = '';
            ost.boundOp = '';
            ost.boundOpVersion = -1;
            if (meta.foldedBeforeAck) stats.remountAckClears++;
          } else if (isABA) {
            stats.abaPreserved++;
          }
        } else if (outcomeRoll < 0.60) {
          req.outcome = 'unknown';
          req.gate.resolve({ state: 'unknown' });
          await drain(4);
          if (!opRec.echoed) opRec.status = 'unknown';
          if (ost.activeAttemptVersion === meta.version) ost.activeAttemptVersion = -1;
        } else if (outcomeRoll < 0.78) {
          req.outcome = 'pending';
          req.gate.resolve({ state: 'pending' });
          await drain(4);
          if (!opRec.echoed) opRec.status = 'pending';
          if (ost.activeAttemptVersion === meta.version) ost.activeAttemptVersion = -1;
        } else {
          req.outcome = 'failed';
          req.gate.reject(new HttpFailure(409, 'request_updated'));
          await drain(4);
          if (!opRec.echoed) opRec.status = 'failed';
          if (ost.activeAttemptVersion === meta.version) ost.activeAttemptVersion = -1;
          if (meta.foldedBeforeAck) {
            // Verify remounted panes on this key are NOT stuck in pending!
            for (const p of activePanes) {
              if (p.currentDraftKey === meta.key && p.sideModel.operationState === 'pending') {
                oracleViolations.push(`seed=${seed} step=${step}: remounted pane stayed stuck in pending after 409 on ${req.op}`);
              }
            }
            stats.explicitRejectReleases++;
          }
        }
        verifyMountedPanes(`step=${step}:http:${req.outcome}`);
      } else if (roll < 0.78) {
        // Either parent reconciles an unknown op (P1 #2) or publish a transcript echo!
        const unknownOps = Array.from(st.ops.entries()).filter(([, o]) => o.status === 'unknown');
        const hasPeerWithUnknown = unknownOps.length > 0 && activePanes.some((p) => p.currentDraftKey === key && p.sideModel.operationState === 'unknown');
        if (hasPeerWithUnknown && rng() < 0.55) {
          const [opId, opRec] = unknownOps[Math.floor(rng() * unknownOps.length)];
          h.root.repository = h.repos.get(h.root.profile.id);
          if (rng() < 0.5) {
            h.root.features = ['client_ops'];
            h.opResults.set(opId, 'failed');
            await h.root.reconcileWrites();
          } else {
            h.root.features = [];
            await h.root.acknowledgeWrite(opId);
          }
          await drain(4);
          opRec.status = 'failed';
          for (const p of activePanes) {
            if (p.currentDraftKey === key && (p.sideModel.operationState === 'unknown' || p.sideModel.operationState === 'pending')) {
              oracleViolations.push(`seed=${seed} step=${step}: peer pane stayed blocked (${p.sideModel.operationState}) after parent reconciled ${opId} as failed`);
            }
          }
          stats.parentReconcileUnblocks++;
          verifyMountedPanes(`step=${step}:parentReconcile`);
          continue;
        }
        // Publish transcript echo (either matching an op or a stale/unrelated ID!)
        const matchingOps = Array.from(st.ops.entries()).filter(([, o]) => o.status !== 'failed');
        const sendStale = matchingOps.length === 0 || rng() < 0.4;
        if (sendStale) {
          const fakeId = `stale-op-${seed}-${step}`;
          const beforeText = pane.replyDraft;
          pane.sideModel.publishTranscript([{
            id: `item-${seqCounter}`,
            seq: seqCounter++,
            role: 'user',
            kind: 'text',
            text: beforeText.trim() || 'unrelated',
            client_msg_id: fakeId
          }], false);
          await drain(3);
          if (pane.replyDraft !== beforeText) {
            oracleViolations.push(`seed=${seed} step=${step}: stale echo ${fakeId} altered draft from ${JSON.stringify(beforeText)} to ${JSON.stringify(pane.replyDraft)}`);
          }
          if (beforeText) stats.staleEchoIgnored++;
        } else {
          const [opId, opRec] = matchingOps[Math.floor(rng() * matchingOps.length)];
          const meta = opMeta.get(opId);
          const wasUncertain = opRec.status === 'unknown' || opRec.status === 'pending';
          const isABA = st.version !== meta.version && st.text.trim() === meta.trimmed && st.text.trim().length > 0;
          // Ensure the target pane has outbox loaded if it's a remounted model
          if (!pane.sideModel.localMessages.some((e) => e.id === opId)) {
            await pane.sideModel.restoreLocalDelivery();
            await drain(2);
          }
          const casedId = rng() < 0.35 ? opId.toUpperCase() : opId;
          pane.sideModel.publishTranscript([{
            id: `item-${seqCounter}`,
            seq: seqCounter++,
            role: 'user',
            kind: 'text',
            text: meta.trimmed,
            client_msg_id: casedId
          }], false);
          await drain(4);
          opRec.echoed = true;
          opRec.status = 'done';
          if (st.boundOp === opId && st.version === meta.version && st.text !== '') {
            st.version++;
            st.text = '';
            st.boundOp = '';
            st.boundOpVersion = -1;
            if (wasUncertain) stats.unknownThenEchoClears++;
            if (meta.foldedBeforeAck) stats.remountAckClears++;
          } else if (isABA) {
            stats.abaPreserved++;
          }
        }
        verifyMountedPanes(`step=${step}:echo`);
      } else if (roll < 0.91) {
        // Fold/remount (unmount current pane, mount replacement, optionally race restore old-row cleanup vs 409!)
        const row = pane.sideRow;
        for (const [, meta] of opMeta) {
          if (meta.key === key) meta.foldedBeforeAck = true;
        }
        pane.aboutToDisappear();
        const replacement = h.mountPane(row);
        activePanes[paneIdx] = replacement;
        const inflightForKey = h.inflight.find((r) => opMeta.get(r.op)?.key === key);
        if (inflightForKey && rng() < 0.22) {
          // P1 #1 race: seed an older completed row with unfinished attachment cleanup ahead of the pending row,
          // start restore, settle the in-flight op with 409 during the cleanup await, and assert restore never publishes stale pending!
          const scope = replacement.sideModel.scope();
          const outboxIndexKey = 'outbox:' + scope;
          const cleanupEntry = Object.assign(new ChatOutboxEntry(), {
            id: `old-done-${seed}-${step}`,
            target: replacement.sideModel.target(),
            revision: `rev-old-${seed}-${step}`,
            text: 'old done',
            state: 'done',
            attachmentSnapshot: `snap-${seed}-${step}`
          });
          const existingIndex = Wire.strings(Wire.parse(await h.root.local.get(outboxIndexKey)), 'ids');
          await h.root.local.put(outboxIndexKey + ':' + cleanupEntry.id, JSON.stringify(cleanupEntry));
          await h.root.local.put(outboxIndexKey, JSON.stringify({ ids: [cleanupEntry.id, ...existingIndex] }));
          const entered = Promise.withResolvers(), release = Promise.withResolvers();
          let tripped = false;
          globalThis.clientAttachmentCommitGate = async () => {
            if (!tripped) {
              tripped = true;
              entered.resolve();
              await release.promise;
            }
          };
          const restoring = replacement.sideModel.restoreLocalDelivery();
          await entered.promise;
          const idx = h.inflight.indexOf(inflightForKey);
          if (idx >= 0) h.inflight.splice(idx, 1);
          inflightForKey.settled = true;
          inflightForKey.outcome = 'failed';
          const meta = opMeta.get(inflightForKey.op);
          const ost = getOracle(meta.key);
          const opRec = ost.ops.get(inflightForKey.op);
          inflightForKey.gate.reject(new HttpFailure(409, 'request_updated'));
          await drain(4);
          if (!opRec.echoed) opRec.status = 'failed';
          if (ost.activeAttemptVersion === meta.version) ost.activeAttemptVersion = -1;
          release.resolve();
          await restoring;
          globalThis.clientAttachmentCommitGate = undefined;
          await drain(3);
          if (replacement.sideModel.operationState === 'pending') {
            oracleViolations.push(`seed=${seed} step=${step}: restore resurrected stale pending state after 409 during old-row cleanup`);
          }
          stats.restoreCleanupRaceRescued++;
          stats.explicitRejectReleases++;
          stats.concurrentRestores++;
        } else if (rng() < 0.75) {
          if (h.inflight.length > 0) stats.concurrentRestores++;
          await replacement.sideModel.restoreLocalDelivery();
          await drain(2);
        }
        verifyMountedPanes(`step=${step}:foldRemount`);
      } else if (roll < 0.95) {
        // Toggle a second concurrent pane OR switch A <-> B
        if (activePanes.length < 2 && rng() < 0.65) {
          const targetRow = h.rows[Math.floor(rng() * h.rows.length)];
          const second = h.mountPane(targetRow);
          activePanes.push(second);
          if (h.inflight.length > 0) {
            stats.concurrentRestores++;
            await second.sideModel.restoreLocalDelivery();
            await drain(2);
          }
        } else if (activePanes.length > 1) {
          const removed = activePanes.pop();
          removed.aboutToDisappear();
        } else {
          const otherRow = pane.sideRow === h.rows[0] ? h.rows[1] : h.rows[0];
          pane.sideRow = otherRow;
          pane.sideRowChanged();
        }
        verifyMountedPanes(`step=${step}:paneSwitch`);
      } else {
        // Profile switch isolation probe (switch to hubB, verify isolated & zero bleed, switch back!)
        const savedText = st.text;
        const originalProfile = h.root.profile;
        const otherProfile = originalProfile === h.hubA ? h.hubB : h.hubA;
        h.root.profile = otherProfile;
        for (const p of activePanes) p.sideRowChanged();
        const otherKey = keyFor(pane.sideRow, otherProfile);
        const otherExpected = getOracle(otherKey);
        if (pane.replyDraft !== otherExpected.text) {
          oracleViolations.push(`seed=${seed} step=${step}: profile switch leaked draft ${JSON.stringify(pane.replyDraft)} into ${otherProfile.id}`);
        }
        const postsBefore = h.posts.length;
        if (!otherExpected.text.trim()) {
          pane.sendFollowUp();
          await drain(2);
          if (h.posts.length !== postsBefore) {
            oracleViolations.push(`seed=${seed} step=${step}: profile switch allowed submitting previous profile's draft`);
          }
        }
        stats.profileIsolated++;
        h.root.profile = originalProfile;
        for (const p of activePanes) p.sideRowChanged();
        if (pane.replyDraft !== savedText) {
          oracleViolations.push(`seed=${seed} step=${step}: returning to original profile lost draft`);
        }
        verifyMountedPanes(`step=${step}:profileProbe`);
      }
    }

    // End-of-seed drain: settle all remaining in-flight HTTP requests and deliver echoes for all
    // done/unknown/pending ops so we verify full liveness convergence!
    while (h.inflight.length > 0) {
      const req = h.inflight.shift();
      const meta = opMeta.get(req.op);
      const ost = getOracle(meta.key);
      const opRec = ost.ops.get(req.op);
      req.gate.resolve({ ok: true });
      await drain(4);
      opRec.status = 'done';
      if (ost.activeAttemptVersion === meta.version) ost.activeAttemptVersion = -1;
      if (ost.version === meta.version && ost.text !== '') {
        ost.version++;
        ost.text = '';
        ost.boundOp = '';
        ost.boundOpVersion = -1;
        if (meta.foldedBeforeAck) stats.remountAckClears++;
      }
    }

    // Deliver authoritative echoes for all non-failed ops and verify storage + mutation convergence
    for (const [opId, meta] of opMeta) {
      const ost = getOracle(meta.key);
      const opRec = ost.ops.get(opId);
      if (opRec.status === 'failed' || opRec.echoed) continue;
      const pane = h.mountPane(meta.row);
      await pane.sideModel.restoreLocalDelivery();
      pane.sideModel.publishTranscript([{
        id: `final-${seqCounter}`,
        seq: seqCounter++,
        role: 'user',
        kind: 'text',
        text: meta.trimmed,
        client_msg_id: opId
      }], false);
      await drain(4);
      opRec.echoed = true;
      opRec.status = 'done';
      if (ost.boundOp === opId && ost.version === meta.version && ost.text !== '') {
        ost.version++;
        ost.text = '';
        ost.boundOp = '';
        ost.boundOpVersion = -1;
        if (meta.foldedBeforeAck) stats.remountAckClears++;
      }
      pane.aboutToDisappear();
    }

    await drain(6);
    verifyMountedPanes('endOfSeed');

    // Strict peer liveness check WITHOUT forced test-end restoreLocalDelivery():
    // live settlement notifications and version-fenced restore must unblock every mounted pane on their own!
    for (const p of activePanes) {
      if (p.sending) {
        oracleViolations.push(`seed=${seed}: pane stuck with sending=true after full drain`);
      }
      if (p.sideModel.operationState === 'pending' || p.sideModel.operationState === 'unknown') {
        oracleViolations.push(`seed=${seed}: pane stuck with operationState=${p.sideModel.operationState} without manual restore after all ops settled & echoed`);
      }
    }

    // Pairing invalidation check on every 4th seed
    if (seed % 4 === 0) {
      const p = activePanes[0];
      if (!p.replyDraft) typeDraft(p, `retained-before-unpair-${seed}`);
      const oldText = p.replyDraft;
      assert.ok(oldText.length > 0);
      p.aboutToDisappear();
      h.pairingEpochs.set(h.root.profile.id, h.pairingOf(h.root.profile.id) + 1);
      const reopened = h.mountPane(p.sideRow);
      if (reopened.replyDraft !== '') {
        oracleViolations.push(`seed=${seed}: pairing revision bump leaked old draft ${JSON.stringify(reopened.replyDraft)}`);
      }
      reopened.aboutToDisappear();
      stats.pairingInvalidated++;
    }
  }

  // Outer assertions (never swallowed by any catch/allSettled)
  assert.deepEqual(oracleViolations, [], `concurrency model detected ${oracleViolations.length} violations:\n${oracleViolations.slice(0, 10).join('\n')}`);
  assert.ok(stats.totalSubmits >= 80, `vacuity guard: expected >= 80 submits, got ${stats.totalSubmits}`);
  assert.ok(stats.duplicateBlocked >= 15, `vacuity guard: expected >= 15 blocked duplicates, got ${stats.duplicateBlocked}`);
  assert.ok(stats.abaPreserved >= 15, `vacuity guard: expected >= 15 ABA preservations, got ${stats.abaPreserved}`);
  assert.ok(stats.staleEchoIgnored >= 15, `vacuity guard: expected >= 15 stale echoes ignored, got ${stats.staleEchoIgnored}`);
  assert.ok(stats.remountAckClears >= 10, `vacuity guard: expected >= 10 remount ACK clears, got ${stats.remountAckClears}`);
  assert.ok(stats.explicitRejectReleases >= 5, `vacuity guard: expected >= 5 explicit reject releases, got ${stats.explicitRejectReleases}`);
  assert.ok(stats.parentReconcileUnblocks >= 8, `vacuity guard: expected >= 8 parent reconcile unblocks, got ${stats.parentReconcileUnblocks}`);
  assert.ok(stats.restoreCleanupRaceRescued >= 5, `vacuity guard: expected >= 5 restore-cleanup 409 races rescued, got ${stats.restoreCleanupRaceRescued}`);
  assert.ok(stats.profileIsolated >= 10, `vacuity guard: expected >= 10 profile isolations, got ${stats.profileIsolated}`);
  assert.ok(stats.pairingInvalidated === 16, `vacuity guard: expected 16 pairing invalidations, got ${stats.pairingInvalidated}`);
  assert.ok(stats.concurrentRestores >= 15, `vacuity guard: expected >= 15 concurrent restores, got ${stats.concurrentRestores}`);
});

test('REVIEW.md:56-61 SideReplyDrafts retains in-flight attempt across 70-session LRU churn, honors true LRU, and isolates observer throws', () => {
  const { SideReplyDrafts } = sideReplyDrafts.constructor
    ? { SideReplyDrafts: sideReplyDrafts.constructor }
    : { SideReplyDrafts: null };
  assert.ok(SideReplyDrafts);
  const store = new SideReplyDrafts();
  const activeKey = store.key('["hub:m","session","mac","inflight-side"]', 1);
  const owner = { id: 'owner-1' };
  const stopActive = store.observe(activeKey, () => {}, () => {});
  store.edit(activeKey, 'must survive LRU pressure');
  const attempt = store.begin(activeKey, owner);
  assert.ok(attempt);
  store.staged(owner, '["hub:m","session","mac","inflight-side"]', 1, 'op-inflight');
  // Unmount the active view while its send is still in flight.
  stopActive();

  // Churn 72 other idle retained drafts (> retainedLimit = 64).
  for (let i = 0; i < 72; i++) {
    const k = store.key(`["hub:m","session","mac","other-${i}"]`, 1);
    const stop = store.observe(k, () => {}, () => {});
    store.edit(k, `draft-${i}`);
    stop();
  }

  // Re-observe activeKey: its in-flight text & sending lock MUST NOT have been evicted!
  let observedB = '';
  let settledB = '';
  let throwerCalls = 0;
  const stopThrower = store.observe(
    activeKey,
    () => { if (++throwerCalls > 1) throw new Error('boom-changed'); },
    () => { throw new Error('boom-settled'); }
  );
  const stopHealthy = store.observe(activeKey, (text) => { observedB = text; }, (op) => { settledB = op; });
  assert.equal(observedB, 'must survive LRU pressure', 'in-flight unmounted draft must never be evicted by LRU churn');
  assert.equal(store.begin(activeKey, { id: 'owner-2' }), undefined, 'in-flight attempt lock must survive LRU churn');

  // Observer throw isolation on settled() and acknowledge()/edit():
  store.settled('["hub:m","session","mac","inflight-side"]', 1, 'op-inflight', owner, 'done');
  assert.equal(settledB, 'op-inflight', 'throwing sibling observer must not block healthy observer settled notification');
  store.acknowledge('["hub:m","session","mac","inflight-side"]', 1, 'op-inflight');
  assert.equal(observedB, '', 'throwing sibling observer must not block healthy observer changed notification');
  stopThrower();
  stopHealthy();

  // True LRU check: after activeKey retired, 63 idle drafts (other-9..other-71) remain.
  // Reopening & editing the oldest surviving retained draft (other-9), then adding 2 new drafts
  // brings total to 65 (> 64), forcing eviction of other-10 (true LRU) while preserving other-9!
  const oldestSurviving = store.key('["hub:m","session","mac","other-9"]', 1);
  let beforeEdit = '';
  const stopOldest = store.observe(oldestSurviving, (v) => { beforeEdit = v; }, () => {});
  assert.equal(beforeEdit, 'draft-9');
  store.edit(oldestSurviving, 'draft-9-refreshed');
  stopOldest();
  for (let i = 1; i <= 2; i++) {
    const extraKey = store.key(`["hub:m","session","mac","other-extra-${i}"]`, 1);
    const stopExtra = store.observe(extraKey, () => {}, () => {});
    store.edit(extraKey, `draft-extra-${i}`);
    stopExtra();
  }
  let afterExtra = '';
  let secondOldest = '';
  store.observe(oldestSurviving, (v) => { afterExtra = v; }, () => {})();
  store.observe(store.key('["hub:m","session","mac","other-10"]', 1), (v) => { secondOldest = v; }, () => {})();
  assert.equal(afterExtra, 'draft-9-refreshed', 'recently edited oldest draft must survive true LRU eviction');
  assert.equal(secondOldest, '', 'true LRU must evict least-recently-used idle draft other-10');
});
