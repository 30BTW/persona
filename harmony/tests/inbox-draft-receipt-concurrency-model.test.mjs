/**
 * Deterministic 64-seed randomized interleaving concurrency model (REVIEW.md:56-61):
 *   (a) InboxDraftStore multi-window / cross-handle CAS writes, conflict epochs, rebasing,
 *       peer-handle failover, durable external-draft preservation (non-vacuous against CAS removal!),
 *       and delivery revision monotonicity;
 *   (b) InboxMailDraft uncertain mail-receipt lifecycle transitions (send -> unknown/pending ->
 *       reconcile via journal or /api/v1/ops/{id} -> retry/settle, zero duplicate send,
 *       zero lost draft, zero overwrite of newer external drafts);
 *   (c) InboxWorkspace + real HubRepository.retryFailedInbox bulk-retry per-manager <=1000 chunking,
 *       live failed->looking transitions before dispatch, exit+reselect newer-version preservation,
 *       concurrent pick preservation, stale-generation/scope fencing, partial batch failure accounting,
 *       double-tap serialization, and zero cross-manager/draft leakage.
 */
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

let uuidCounter = 0;
globalThis.__modelTestUUID = () => `00000000-0000-4000-8000-${String(++uuidCounter).padStart(12, '0')}`;
globalThis.__modelHubRequest = async () => '{}';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'conc-model:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/platform/HubTransport'))
      return { url: 'conc-model:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore' || specifier.endsWith('/platform/LocalStore'))
      return { url: 'conc-model:local', shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/InboxWorkspace.ets'))
      return { url: 'conc-model:client', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/'))
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'conc-model:arkts')
      return { format: 'module', source: 'export const util = { generateRandomUUID: globalThis.__modelTestUUID };', shortCircuit: true };
    if (url === 'conc-model:client')
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'conc-model:local')
      return { format: 'module', source: 'export class LocalStore {}', shortCircuit: true };
    if (url === 'conc-model:transport') {
      return {
        format: 'module',
        source: `
          export class EndpointConfig {}
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '') {
              super(code);
              this.status = status; this.code = code; this.resultUnknown = resultUnknown;
              this.resultPending = resultPending; this.userMessage = userMessage;
            }
          }
          export class HubTransport {
            async request(...args) { return globalThis.__modelHubRequest(...args); }
            async requestBytes() { return new ArrayBuffer(0); }
          }
        `,
        shortCircuit: true
      };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { InboxDraftStore } = await import('../entry/src/main/ets/models/InboxDraftStore.ets');
const { InboxMailDraft } = await import('../entry/src/main/ets/models/InboxMailDraft.ets');
const { MutationStore } = await import('../entry/src/main/ets/models/MutationStore.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { InboxWorkspace } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('conc-model:transport');

const SEED_COUNT = 64;

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6D2B79F5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function randInt(rng, min, max) {
  return min + Math.floor(rng() * (max - min + 1));
}

function makeDraftPayload(text) {
  return JSON.stringify({ text, reply_to: '', thread: false });
}

function extractTexts(raw) {
  if (!raw) return [''];
  const parsed = JSON.parse(raw);
  const out = [parsed.text || ''];
  if (Array.isArray(parsed.reply_variants)) {
    for (const v of parsed.reply_variants) {
      try {
        const sub = JSON.parse(v.record);
        out.push(sub.text || '');
      } catch (_) {}
    }
  }
  return out;
}

// ===========================================================================
// Model A: InboxDraftStore 64-seed randomized interleaving concurrency model
// (Non-vacuous: kills unconditional-write / CAS-removal mutants!)
// ===========================================================================

test('Model A (64 seeds): InboxDraftStore multi-window CAS, external-draft durability, conflict epochs, handle failover & delivery monotonicity', async () => {
  const stats = {
    casRejectedCount: 0,
    casAcceptedCount: 0,
    externalPreservedAfterAutoWrite: 0,
    externalPreservedAfterEditRebase: 0,
    transientIoFailures: 0,
    handleFailovers: 0,
    deliveriesSent: 0,
    deliveriesFailed: 0,
    choicesResolved: 0,
    reopensRecovered: 0
  };

  for (let seed = 1; seed <= SEED_COUNT; seed++) {
    const rng = mulberry32(0xA11CE000 + seed);
    const storageOwner = { id: 'owner-' + seed };
    const backing = new Map();
    const storageKey = 'scope:work:draft:item-' + seed;
    backing.set(storageKey, makeDraftPayload('initial-' + seed));

    let nextIoFail = false;
    let openHandles = 2;

    function makeClient(name) {
      const h = { open: true, valid: true };
      const client = {
        name,
        handle: h,
        scope: () => 'scope:work',
        captureView(key) {
          return {
            storageOwner,
            storageKey: 'scope:work:' + key,
            epoch: 1,
            valid: () => h.valid,
            async read() {
              if (!h.open) throw new Error('storage_unavailable');
              await Promise.resolve();
              return backing.get('scope:work:' + key) || '';
            },
            async write(value) {
              if (!h.open) throw new Error('storage_unavailable');
              await Promise.resolve();
              if (nextIoFail) { nextIoFail = false; throw new Error('disk_io_error'); }
              backing.set('scope:work:' + key, value);
            },
            async compareAndWrite(expected, value) {
              if (!h.open) throw new Error('storage_unavailable');
              await Promise.resolve();
              if (nextIoFail) { nextIoFail = false; throw new Error('disk_io_error'); }
              const cur = backing.get('scope:work:' + key) || '';
              if (cur !== expected) {
                stats.casRejectedCount++;
                throw new Error('request_updated');
              }
              stats.casAcceptedCount++;
              backing.set('scope:work:' + key, value);
            }
          };
        },
        async loadView(key) { return backing.get('scope:work:' + key) || ''; },
        async saveView(key, value) { backing.set('scope:work:' + key, value); }
      };
      return client;
    }

    const client1 = makeClient('W1');
    const client2 = makeClient('W2');
    let store1 = InboxDraftStore.acquire(client1, 'draft:item-' + seed);
    let store2 = InboxDraftStore.acquire(client2, 'draft:item-' + seed);
    assert.equal(store1, store2, 'peer windows on same owner/key must share one InboxDraftStore');
    await store1.load();
    await store2.load();

    let maxRevisionSeen = store1.edits.capture();
    let maxClearedRevision = -1;
    let activeDelivery = '';
    const deliveryEvents = [];
    let stopDelivery = store1.onReplyDelivery(async (state, clearedRev) => {
      deliveryEvents.push({ state, clearedRev });
      if (clearedRev >= 0) {
        assert.ok(clearedRev >= maxClearedRevision, `seed ${seed}: clearedRevision must be monotonic`);
        maxClearedRevision = clearedRev;
      }
    });

    const inFlight = [];
    let stepCounter = 0;

    const checkInvariants = () => {
      const curRev = store1.edits.capture();
      assert.ok(curRev >= maxRevisionSeen, `seed ${seed}: edits revision regressed (${curRev} < ${maxRevisionSeen})`);
      maxRevisionSeen = curRev;
    };

    for (let step = 0; step < 22; step++) {
      stepCounter++;
      const roll = rng();
      checkInvariants();

      if (roll < 0.25) {
        // User edit from W1 or W2 (possibly with stale displayed revision to trigger branching).
        const editorId = rng() < 0.5 ? 'e1' : 'e2';
        const displayed = rng() < 0.65 ? store1.edits.capture() : Math.max(0, store1.edits.capture() - 1);
        const text = `${editorId}-s${seed}-t${stepCounter}`;
        if (rng() < 0.12) { nextIoFail = true; stats.transientIoFailures++; }
        inFlight.push(store1.editReply(displayed, editorId, makeDraftPayload(text)).catch(() => {}));
      } else if (roll < 0.44) {
        // External writer advances SQLite directly, then immediately test BOTH:
        // (1) automatic non-edit writeback MUST NOT clobber the external draft, OR
        // (2) colliding local edit MUST preserve the external draft in storage as a branch!
        await Promise.allSettled(inFlight.splice(0));
        if (!activeDelivery && store1.hasBaseline()) {
          const extText = `ext-s${seed}-t${stepCounter}`;
          const extPayload = makeDraftPayload(extText);
          const staleEpoch = store1.epoch();
          backing.set(storageKey, extPayload);
          if (rng() < 0.5) {
            // Non-edit writeback against stale baseline MUST fail CAS and preserve extPayload verbatim!
            let rejected = false;
            try {
              await store1.saveAtEpoch(staleEpoch, makeDraftPayload(`auto-overwrite-attempt-${stepCounter}`));
            } catch (err) {
              rejected = err.message === 'request_updated';
            }
            assert.equal(rejected, true, `seed ${seed}: non-edit writeback over external write must reject via CAS`);
            assert.equal(backing.get(storageKey), extPayload,
              `seed ${seed}: non-edit writeback must durably preserve external draft without overwriting`);
            stats.externalPreservedAfterAutoWrite++;
          } else {
            // Local edit over external write MUST rebase via CAS rejection and keep BOTH extText and localText!
            const localText = `rebase-s${seed}-t${stepCounter}`;
            await store1.editReply(store1.edits.capture(), 'e1', makeDraftPayload(localText));
            const storedTexts = extractTexts(backing.get(storageKey));
            assert.ok(storedTexts.includes(extText),
              `seed ${seed}: edit rebase must preserve external draft "${extText}", got ${JSON.stringify(storedTexts)}`);
            assert.ok(storedTexts.includes(localText),
              `seed ${seed}: edit rebase must persist local branch "${localText}", got ${JSON.stringify(storedTexts)}`);
            stats.externalPreservedAfterEditRebase++;
          }
        }
      } else if (roll < 0.56) {
        // Asynchronous non-edit saveAtEpoch while edits may be in flight.
        const epoch = store1.epoch();
        inFlight.push(store1.saveAtEpoch(epoch, makeDraftPayload(`auto-s${seed}-t${stepCounter}`)).catch(() => {}));
      } else if (roll < 0.74) {
        // Begin or finish reply delivery.
        if (!activeDelivery) {
          const rev = store1.edits.capture();
          const opId = `op-${seed}-${stepCounter}`;
          const started = store1.beginReplyDelivery(opId, rev);
          if (started) {
            activeDelivery = opId;
            // Concurrent second delivery must ALWAYS be rejected while one is active.
            assert.equal(store1.beginReplyDelivery(`dup-${opId}`, rev), false);
            assert.equal(store1.sendingReply(), true);
          } else {
            assert.ok(store1.sendingReply() || store1.replyChoices().length > 0 || !store1.edits.current(rev));
          }
        } else {
          const opId = activeDelivery;
          activeDelivery = '';
          const outcome = rng() < 0.7 ? 'sent' : 'failed';
          if (outcome === 'sent') stats.deliveriesSent++;
          else stats.deliveriesFailed++;
          inFlight.push(store1.finishReplyDelivery(opId, outcome));
        }
      } else if (roll < 0.86) {
        // Resolve conflict choice if present.
        const choices = store1.replyChoices();
        if (choices.length > 1) {
          const pick = choices[randInt(rng, 0, choices.length - 1)];
          inFlight.push(store1.chooseReply(pick).then(ok => {
            if (ok) stats.choicesResolved++;
          }).catch(() => {}));
        }
      } else if (roll < 0.94 && client1.handle.open && openHandles > 1) {
        // Close W1 handle while W2 remains open — exercises peer-handle failover.
        client1.handle.open = false;
        openHandles--;
        stats.handleFailovers++;
      } else {
        // Drain pending writes and test close+reopen recovery on surviving client2.
        await Promise.allSettled(inFlight.splice(0));
        if (!activeDelivery) {
          const prevStore = store1;
          stopDelivery();
          store1.release();
          store2.release();
          const reopened = InboxDraftStore.acquire(client2, 'draft:item-' + seed);
          await reopened.load();
          assert.equal(reopened.hasBaseline(), true, `seed ${seed}: reopened store must have valid baseline`);
          if (reopened !== prevStore) {
            maxRevisionSeen = reopened.edits.capture();
            maxClearedRevision = -1;
          }
          store1 = reopened;
          store2 = InboxDraftStore.acquire(client2, 'draft:item-' + seed);
          stopDelivery = store1.onReplyDelivery(async (state, clearedRev) => {
            deliveryEvents.push({ state, clearedRev });
            if (clearedRev >= 0) {
              assert.ok(clearedRev >= maxClearedRevision, `seed ${seed}: clearedRevision must be monotonic`);
              maxClearedRevision = clearedRev;
            }
          });
          stats.reopensRecovered++;
        }
      }
    }

    // Drain any remaining delivery and queued writes.
    if (activeDelivery) {
      inFlight.push(store1.finishReplyDelivery(activeDelivery, 'sent'));
      activeDelivery = '';
      stats.deliveriesSent++;
    }
    nextIoFail = false;
    await Promise.allSettled(inFlight);
    checkInvariants();

    // Final quiescence check: store is NOT wedged — closing, reopening via live client2, and writing a fresh edit succeeds cleanly.
    stopDelivery();
    store1.release();
    store2.release();
    const finalStore = InboxDraftStore.acquire(client2, 'draft:item-' + seed);
    await finalStore.load();
    assert.equal(finalStore.hasBaseline(), true, `seed ${seed}: final reopen must recover baseline`);
    const choices = finalStore.replyChoices();
    if (choices.length > 1) {
      try {
        await finalStore.chooseReply(choices[0]);
      } catch (err) {
        assert.equal(err.message, 'request_updated', `seed ${seed}: unexpected chooseReply error ${err.message}`);
        assert.equal(finalStore.value(), backing.get(storageKey), `seed ${seed}: chooseReply conflict must reload external baseline without clobbering`);
      }
    }
    const finalText = `final-ok-${seed}`;
    await finalStore.editReply(finalStore.edits.capture(), 'e2', makeDraftPayload(finalText));
    assert.ok(extractTexts(backing.get(storageKey)).includes(finalText), `seed ${seed}: post-recovery edit must persist`);
    finalStore.release();
  }

  // Non-vacuous anti-vacuity assertions: ALL require actual CAS rejections & durable preservation!
  assert.ok(stats.casRejectedCount >= 50, `expected >=50 real compareAndWrite rejections, got ${stats.casRejectedCount}`);
  assert.ok(stats.casAcceptedCount >= 100, `expected >=100 real compareAndWrite commits, got ${stats.casAcceptedCount}`);
  assert.ok(stats.externalPreservedAfterAutoWrite >= 25,
    `expected >=25 external drafts preserved against non-edit writebacks, got ${stats.externalPreservedAfterAutoWrite}`);
  assert.ok(stats.externalPreservedAfterEditRebase >= 25,
    `expected >=25 external drafts preserved during edit rebases, got ${stats.externalPreservedAfterEditRebase}`);
  assert.ok(stats.transientIoFailures >= 10, `expected >=10 transient I/O failures, got ${stats.transientIoFailures}`);
  assert.ok(stats.handleFailovers >= 20, `expected >=20 peer-handle failovers, got ${stats.handleFailovers}`);
  assert.ok(stats.deliveriesSent >= 40, `expected >=40 sent deliveries, got ${stats.deliveriesSent}`);
  assert.ok(stats.deliveriesFailed >= 10, `expected >=10 failed deliveries, got ${stats.deliveriesFailed}`);
  assert.ok(stats.reopensRecovered >= 10, `expected >=10 close/reopen recoveries, got ${stats.reopensRecovered}`);
});

// ===========================================================================
// Model B: InboxMailDraft 64-seed uncertain mail-receipt lifecycle model
// ===========================================================================

test('Model B (64 seeds): InboxMailDraft uncertain mail receipts, journal/ops reconcile, zero duplicate send & zero lost draft', async () => {
  const stats = {
    sentOk: 0,
    failedClean: 0,
    uncertainToDone: 0,
    uncertainToFailed: 0,
    uncertainToChecked: 0,
    opsFallbackSettled: 0,
    forgedReceiptsRejected: 0,
    casProtectedExternal: 0,
    duplicateBlocked: 0,
    reopenedWhileBlocked: 0
  };

  for (let seed = 1; seed <= SEED_COUNT; seed++) {
    const rng = mulberry32(0xBEEF0000 + seed);
    const storageOwner = { id: 'mail-owner-' + seed };
    const backing = new Map();
    const journalBacking = new Map();
    const draftKey = 'mail-draft:acct-' + seed;
    const storageKey = 'scope:work:' + draftKey;
    const accountId = 'acct-' + seed;

    let nextWriteFail = false;
    const localJournalStore = {
      async get(k) { return journalBacking.get(k) || ''; },
      async put(k, v) { journalBacking.set(k, v); },
      async remove(k) { journalBacking.delete(k); }
    };
    const journal = new MutationStore(localJournalStore, JSON.stringify(['hub-' + seed, 'work']));
    await journal.load();

    const opsReceipts = new Map();
    const repo = {
      mutations: journal,
      async call(path) {
        const id = decodeURIComponent(path.split('/').pop());
        return opsReceipts.get(id) || { state: 'unknown' };
      }
    };

    const client = {
      scope: () => 'scope:work',
      captureView(key) {
        return {
          storageOwner,
          storageKey: 'scope:work:' + key,
          epoch: 1,
          valid: () => true,
          async read() { return backing.get('scope:work:' + key) || ''; },
          async write(v) {
            if (nextWriteFail) { nextWriteFail = false; throw new Error('disk_full'); }
            backing.set('scope:work:' + key, v);
          },
          async compareAndWrite(expected, value) {
            if (nextWriteFail) { nextWriteFail = false; throw new Error('disk_full'); }
            const cur = backing.get('scope:work:' + key) || '';
            if (cur !== expected) throw new Error('request_updated');
            backing.set('scope:work:' + key, value);
          }
        };
      },
      async loadView(key) { return backing.get('scope:work:' + key) || ''; },
      async saveView(key, v) { backing.set('scope:work:' + key, v); }
    };

    let draft = InboxMailDraft.acquire(client, draftKey, accountId);
    await draft.loaded;
    assert.equal(draft.ready, true);

    for (let round = 0; round < 6; round++) {
      const bodyText = `Mail body seed=${seed} round=${round}`;
      if (!draft.blocked()) {
        draft.edit('to', `alice-${seed}@example.com`);
        draft.edit('subject', `Subj ${round}`);
        draft.edit('text', bodyText);
        await draft.flushed();
      }

      const snap = draft.snapshot(true);
      const injectCasConflict = rng() < 0.2;
      let externalSentinel = '';
      if (injectCasConflict) {
        externalSentinel = JSON.stringify({
          account_id: accountId, to: 'ext@example.com', cc: '', bcc: '',
          subject: 'External', text: `external-draft-${seed}-${round}`, state: 'draft', operation_id: ''
        });
        backing.set(storageKey, externalSentinel);
      }

      const began = await draft.begin(snap);
      if (injectCasConflict) {
        assert.equal(began, false);
        assert.equal(backing.get(storageKey), externalSentinel, `seed ${seed}: rollback must never overwrite external draft`);
        stats.casProtectedExternal++;
        draft.release();
        draft = InboxMailDraft.acquire(client, draftKey, accountId);
        await draft.loaded;
        continue;
      }

      if (!began) continue;
      assert.equal(await draft.begin(snap), false);
      stats.duplicateBlocked++;

      const outcomeRoll = rng();
      if (outcomeRoll < 0.25) {
        if (rng() < 0.35) nextWriteFail = true;
        await draft.finish(snap, 'sent', '');
        stats.sentOk++;
        assert.equal(draft.text, '', 'confirmed sent must clear in-memory text');
        await draft.reconcile(repo, 'work', true, () => true);
      } else if (outcomeRoll < 0.45) {
        await draft.finish(snap, 'draft', 'failed');
        stats.failedClean++;
        assert.equal(draft.text, bodyText, 'definite failure must never lose draft text');
        assert.equal(draft.blocked(), false);
      } else {
        const rec = await journal.begin('/api/v1/mail/send', 'POST', '{}', snap.operationId, 'work');
        const uncertainState = rng() < 0.5 ? 'unknown' : 'pending';
        await journal.finish(rec, uncertainState);
        await draft.finish(snap, uncertainState, 'result_unknown');

        assert.equal(draft.blocked(), true, `seed ${seed}: uncertain state must stay blocked`);
        assert.equal(draft.text, bodyText, `seed ${seed}: uncertain send must preserve draft text`);
        assert.equal(await draft.begin(draft.snapshot(true)), false, `seed ${seed}: duplicate send while uncertain forbidden`);
        stats.duplicateBlocked++;
        draft.edit('text', 'mutated-while-blocked');
        assert.equal(draft.text, bodyText, `seed ${seed}: edit while blocked must be ignored`);

        if (rng() < 0.5) {
          draft.release();
          draft = InboxMailDraft.acquire(client, draftKey, accountId);
          await draft.loaded;
          assert.equal(draft.blocked(), true, `seed ${seed}: reopened uncertain draft must stay blocked`);
          assert.equal(draft.text, bodyText);
          stats.reopenedWhileBlocked++;
        }

        const settleMode = rng();
        if (settleMode < 0.35) {
          await draft.reconcile(repo, 'work', true, () => true);
          await journal.finish(rec, 'done');
          await draft.flushed();
          assert.equal(draft.blocked(), false);
          assert.equal(draft.text, '', 'reconciled done receipt must clear draft');
          stats.uncertainToDone++;
        } else if (settleMode < 0.6) {
          await draft.reconcile(repo, 'work', true, () => true);
          await journal.finish(rec, 'failed');
          await draft.flushed();
          assert.equal(draft.blocked(), false);
          assert.equal(draft.state, 'draft');
          assert.equal(draft.text, bodyText, 'reconciled failed receipt must preserve draft');
          stats.uncertainToFailed++;
        } else if (settleMode < 0.78 && uncertainState === 'unknown') {
          await draft.reconcile(repo, 'work', true, () => true);
          await journal.acknowledge(rec.id);
          await draft.flushed();
          assert.equal(draft.blocked(), false);
          assert.equal(draft.state, 'draft');
          assert.equal(draft.text, bodyText);
          stats.uncertainToChecked++;
        } else {
          await journal.finish(rec, 'failed');
          for (let k = 0; k < 101; k++) {
            const filler = await journal.begin('/api/v1/other/' + seed + '/' + round + '/' + k, 'POST', '{}');
            await journal.finish(filler, 'done');
          }
          assert.equal(journal.record(snap.operationId), undefined, 'record must be evicted from bounded journal');

          opsReceipts.set(snap.operationId, {
            id: snap.operationId.toLowerCase(),
            state: 'done',
            target: { path: '/api/v1/mail/send', query: 'manager=wrong_mgr' }
          });
          await draft.reconcile(repo, 'work', true, () => true);
          assert.equal(draft.blocked(), true, `seed ${seed}: forged wrong-manager ops receipt must not unblock`);
          assert.equal(draft.text, bodyText);
          stats.forgedReceiptsRejected++;

          const finalState = rng() < 0.5 ? 'done' : 'failed';
          opsReceipts.set(snap.operationId, {
            id: snap.operationId.toLowerCase(),
            state: finalState,
            target: { path: '/api/v1/mail/send', query: 'manager=work' }
          });
          await draft.reconcile(repo, 'work', true, () => true);
          assert.equal(draft.blocked(), false);
          assert.equal(draft.text, finalState === 'done' ? '' : bodyText);
          stats.opsFallbackSettled++;
        }
      }
    }
    draft.release();
  }

  assert.ok(stats.sentOk >= 30);
  assert.ok(stats.failedClean >= 20);
  assert.ok(stats.uncertainToDone >= 25);
  assert.ok(stats.uncertainToFailed >= 15);
  assert.ok(stats.uncertainToChecked >= 5);
  assert.ok(stats.opsFallbackSettled >= 15);
  assert.ok(stats.forgedReceiptsRejected >= 15);
  assert.ok(stats.casProtectedExternal >= 30);
  assert.ok(stats.duplicateBlocked >= 100);
  assert.ok(stats.reopenedWhileBlocked >= 30);
});

// ===========================================================================
// Model C: Inbox bulk-retry 64-seed real HubRepository.retryFailedInbox model
// ===========================================================================

test('Model C (64 seeds): real HubRepository.retryFailedInbox chunking, live transitions, re-select safety & fencing', async () => {
  const stats = {
    multiChunkRuns: 0,
    partialFailures: 0,
    allFailures: 0,
    midFlightFenced: 0,
    doubleTapsBlocked: 0,
    liveTransitionsExcluded: 0,
    reselectPreserved: 0,
    concurrentPickPreserved: 0,
    realHubRepoCalls: 0
  };

  for (let seed = 1; seed <= SEED_COUNT; seed++) {
    const rng = mulberry32(0xC0DE0000 + seed);
    const managerPool = ['work', 'personal', 'ops', 'team-alpha'];
    const numManagers = randInt(rng, 1, 4);
    const activeManagers = managerPool.slice(0, numManagers);
    const profileManager = activeManagers[0];
    const defaultOwner = numManagers > 1 && rng() < 0.4 ? activeManagers[1] : '';

    const largeRun = (seed % 4 === 0);
    const serverItems = [];
    const expectedRetryableByManager = new Map();
    for (const m of activeManagers) expectedRetryableByManager.set(m, new Set());

    for (const mgr of activeManagers) {
      if (largeRun && mgr === profileManager) {
        // Guarantee >= 1005 eligible failed items under one manager so multi-chunk (>1000) dispatch truly runs!
        const eligibleCount = randInt(rng, 1020, 1250);
        for (let i = 0; i < eligibleCount; i++) {
          const id = `${mgr}-item-${i}`;
          serverItems.push({ id, manager: mgr, version: 'v1', title: 'Failed ' + id, handling: { state: 'failed' } });
          expectedRetryableByManager.get(mgr).add(id);
        }
        // Mix in a few ineligible rows as well.
        for (let i = eligibleCount; i < eligibleCount + 12; i++) {
          const id = `${mgr}-item-${i}`;
          serverItems.push({ id, manager: mgr, version: 'v1', title: 'Working ' + id, handling: { state: 'looking' } });
        }
        continue;
      }
      const count = randInt(rng, 3, 18);
      for (let i = 0; i < count; i++) {
        const id = `${mgr}-item-${i}`;
        const kindRoll = rng();
        let data;
        let retryable = false;
        if (kindRoll < 0.72) {
          data = { id, manager: mgr, version: 'v1', title: 'Failed ' + id, handling: { state: 'failed' } };
          retryable = true;
        } else if (kindRoll < 0.82) {
          data = { id, manager: mgr, version: 'v1', title: 'Done ' + id, done_at: '2026-12-28T00:00:00Z', handling: { state: 'failed' } };
        } else if (kindRoll < 0.91) {
          data = { id, manager: mgr, version: 'v1', title: 'Working ' + id, handling: { state: 'looking' } };
        } else {
          data = { id, manager: mgr, version: 'v1', title: 'Suggested ' + id, suggestion: { text: 'Reply' }, handling: { state: 'failed' } };
        }
        serverItems.push(data);
        if (retryable) expectedRetryableByManager.get(mgr).add(id);
      }
    }

    const fenceOnBatch = rng() < 0.18 ? randInt(rng, 1, 2) : 0;
    const doReselectRace = !fenceOnBatch && !largeRun && rng() < 0.45;
    const doConcurrentPickRace = !fenceOnBatch && !doReselectRace && !largeRun && rng() < 0.5;
    let liveServerItems = serverItems.slice();
    const batchCalls = [];
    const state = { generation: 1, connected: true, manager: profileManager };
    let expectedQueued = 0, expectedUnchanged = 0, expectedSkipped = 0, expectedFailed = 0;
    let holdFirstBatch = false;
    let releaseFirstBatch;
    let firstBatchEntered;
    const firstBatchGate = new Promise(resolve => { releaseFirstBatch = resolve; });
    const firstBatchReady = new Promise(resolve => { firstBatchEntered = resolve; });

    globalThis.__modelHubRequest = async (path, method = 'GET', payload = '', _op = '', _bytes, _timeout, extraHeaders) => {
      if (method === 'GET' && path.startsWith('/api/v1/inbox') && !path.includes('/folders') && !path.includes('/sources')) {
        return JSON.stringify({ items: liveServerItems, as_of: '2026-12-28T12:00:00Z' });
      }
      if (method === 'POST' && path.startsWith('/api/v1/inbox/bulk')) {
        const body = JSON.parse(payload);
        const qIdx = path.indexOf('?');
        const queryMgr = qIdx >= 0 ? (new URLSearchParams(path.slice(qIdx + 1)).get('manager') || '') : '';
        const headerMgr = extraHeaders ? extraHeaders['X-Persona-Manager'] : undefined;
        const expectedHeader = (defaultOwner && queryMgr === defaultOwner) ? '' : queryMgr;
        batchCalls.push({ path, queryMgr, headerMgr, ids: body.ids.slice(), action: body.action });
        stats.realHubRepoCalls++;

        // Invariant R1: strict single-manager & <=1000-ID limit & exact action='retry' & exact X-Persona-Manager header!
        assert.equal(body.action, 'retry');
        assert.ok(body.ids.length >= 1 && body.ids.length <= 1000, `seed ${seed}: batch exceeded 1000 (${body.ids.length})`);
        assert.equal(headerMgr, expectedHeader, `seed ${seed}: X-Persona-Manager mismatch (${headerMgr} !== ${expectedHeader})`);
        const allowedSet = expectedRetryableByManager.get(queryMgr);
        assert.ok(allowedSet, `seed ${seed}: unexpected manager ${queryMgr}`);
        for (const id of body.ids) {
          assert.ok(allowedSet.has(id), `seed ${seed}: cross-manager or stale transitioned id ${id} in batch for ${queryMgr}`);
        }

        if (holdFirstBatch && batchCalls.length === 1) {
          firstBatchEntered();
          await firstBatchGate;
        }

        if (fenceOnBatch && batchCalls.length === fenceOnBatch) {
          state.generation++;
          stats.midFlightFenced++;
        }

        // Fault injection: 22% batch HTTP failure (disabled during reselect/concurrent-pick success races so selection settling runs!).
        if (!doReselectRace && !doConcurrentPickRace && rng() < 0.22) {
          expectedFailed += body.ids.length;
          throw new HttpFailure(503, 'inbox_unavailable', false, false, 'Temporarily unavailable');
        }

        const changed = [], ids = [], unchanged = [], skipped = [], failed = [];
        for (const id of body.ids) {
          const p = (doReselectRace || doConcurrentPickRace) ? 0.1 : rng();
          if (p < 0.65) {
            changed.push({ id, manager: queryMgr, version: 'v2', handling: { state: 'looking' } });
            ids.push(id);
            expectedQueued++;
          } else if (p < 0.8) {
            unchanged.push(id);
            expectedUnchanged++;
          } else if (p < 0.92) {
            skipped.push({ id, reason: 'changed' });
            expectedSkipped++;
          } else {
            failed.push(id);
            expectedFailed++;
          }
        }
        return JSON.stringify({ action: 'retry', changed, ids, unchanged, skipped, failed });
      }
      return '{}';
    };

    const realRepo = new HubRepository({ hubId: 'hub-' + seed, managerId: profileManager }, undefined, undefined, defaultOwner);
    const client = {
      get connected() { return state.connected; },
      demo: false,
      features: [],
      profile: { id: 'hub-' + seed, manager: profileManager },
      scope() { return 'hub:' + this.profile.id + ':' + state.manager; },
      connectionGeneration() { return state.generation; },
      repo() { return realRepo; }
    };

    const ws = new InboxWorkspace();
    await ws.open(client);
    const unsentDraft = `unsent-draft-${seed}`;
    ws.replyDraft = unsentDraft;

    // Capture stale snapshot rows before transitioning a subset from failed -> looking!
    const staleRowsSnapshot = ws.items.map(r => r.copy());
    const foreignHubRow = ResourceRow.from({ id: 'foreign-hub-item', manager: profileManager, handling: { state: 'failed' } }, 'inbox');
    foreignHubRow.group = 'other-hub-profile';
    staleRowsSnapshot.push(foreignHubRow);

    // Transition a subset of failed rows to 'looking' on the live server BEFORE dispatch -> MUST be excluded!
    // On largeRun seeds, preserve >= 1005 eligible items under profileManager so >=2 same-manager batches genuinely fire.
    if (rng() < 0.5) {
      let transitioned = 0;
      liveServerItems = liveServerItems.map(item => {
        const mgrSet = expectedRetryableByManager.get(item.manager);
        const keepMultiChunk = largeRun && item.manager === profileManager && mgrSet && mgrSet.size <= 1005;
        if (!keepMultiChunk && item.handling?.state === 'failed' && !item.done_at && !item.suggestion && rng() < 0.35) {
          mgrSet?.delete(item.id);
          transitioned++;
          return { ...item, handling: { state: 'looking' } };
        }
        return item;
      });
      if (transitioned > 0) {
        await ws.refresh();
        stats.liveTransitionsExcluded += transitioned;
      }
    }

    const totalExpectedIds = Array.from(expectedRetryableByManager.values()).reduce((acc, s) => acc + s.size, 0);
    if (totalExpectedIds === 0) {
      assert.equal(await ws.retryFailedItems(staleRowsSnapshot), null);
      continue;
    }

    // Select a local retryable row when testing reselect or concurrent-pick races.
    const localRetryable = ws.items.filter(r => r.manager === profileManager && expectedRetryableByManager.get(profileManager).has(r.id));
    const localNonRetryable = ws.items.filter(r => r.manager === profileManager && !expectedRetryableByManager.get(profileManager).has(r.id));
    let raceTargetRow = null;
    let concurrentExtraRow = null;
    if ((doReselectRace || doConcurrentPickRace) && localRetryable.length > 0) {
      raceTargetRow = localRetryable[0];
      ws.selecting = true;
      ws.selectRowKeys([raceTargetRow.key()], ws.items);
      holdFirstBatch = true;
    }

    const p1 = ws.retryFailedItems(staleRowsSnapshot, true);
    if (ws.retryingFailed) {
      const dup = await ws.retryFailedItems(staleRowsSnapshot, true);
      assert.equal(dup, null, `seed ${seed}: concurrent double-tap must be refused`);
      stats.doubleTapsBlocked++;
    }

    if (holdFirstBatch) {
      await firstBatchReady;
      if (doReselectRace && raceTargetRow) {
        // Exit selection and re-select the SAME item key (simulating newer version pick) while retry is in flight!
        ws.exitSelecting();
        ws.selecting = true;
        ws.selectRowKeys([raceTargetRow.key()], ws.items);
      } else if (doConcurrentPickRace && raceTargetRow && localNonRetryable.length > 0) {
        concurrentExtraRow = localNonRetryable[0];
        ws.selectRowKeys([raceTargetRow.key(), concurrentExtraRow.key()], ws.items, true);
      }
      releaseFirstBatch();
    }

    const summary = await p1;
    assert.equal(ws.replyDraft, unsentDraft, `seed ${seed}: unsent draft must survive bulk retry`);

    if (fenceOnBatch && state.generation > 1) {
      assert.equal(summary, null, `seed ${seed}: mid-flight generation bump must fence result to null`);
      ws.onDisconnected();
      assert.equal(ws.retryingFailed, false);
    } else {
      assert.ok(summary, `seed ${seed}: unfenced run must return summary`);
      assert.equal(summary.totalRequested, totalExpectedIds);
      assert.equal(summary.queued, expectedQueued);
      assert.equal(summary.unchanged, expectedUnchanged);
      assert.equal(summary.skipped, expectedSkipped);
      assert.equal(summary.failed, expectedFailed);
      assert.equal(
        summary.queued + summary.unchanged + summary.skipped + summary.failed,
        summary.totalRequested,
        `seed ${seed}: exact outcome conservation violated`
      );
      assert.equal(ws.retryingFailed, false, `seed ${seed}: retryingFailed must reset cleanly`);
      if (doReselectRace && raceTargetRow) {
        assert.equal(ws.selecting, true, `seed ${seed}: late retry must NOT clear re-selected item`);
        assert.deepEqual(ws.selectedIds, [raceTargetRow.id]);
        stats.reselectPreserved++;
      } else if (doConcurrentPickRace && concurrentExtraRow) {
        assert.equal(ws.selecting, true, `seed ${seed}: late retry must preserve concurrently picked item`);
        assert.deepEqual(ws.selectedIds, [concurrentExtraRow.id]);
        stats.concurrentPickPreserved++;
      }
      const batchesPerManager = new Map();
      for (const call of batchCalls) {
        batchesPerManager.set(call.queryMgr, (batchesPerManager.get(call.queryMgr) || 0) + 1);
      }
      if (Array.from(batchesPerManager.values()).some(n => n >= 2)) {
        stats.multiChunkRuns++;
      }
      if (summary.allFailed) stats.allFailures++;
      else if (summary.failure) stats.partialFailures++;
    }
  }

  assert.ok(stats.multiChunkRuns >= 10, `expected >=10 actual same-manager multi-chunk (>=2 POSTs) runs, got ${stats.multiChunkRuns}`);
  assert.ok(stats.partialFailures >= 4, `expected >=4 partial failures, got ${stats.partialFailures}`);
  assert.ok(stats.midFlightFenced >= 4, `expected >=4 mid-flight fenced runs, got ${stats.midFlightFenced}`);
  assert.ok(stats.doubleTapsBlocked >= 30, `expected >=30 double-taps blocked, got ${stats.doubleTapsBlocked}`);
  assert.ok(stats.liveTransitionsExcluded >= 20, `expected >=20 live failed->looking transitions excluded, got ${stats.liveTransitionsExcluded}`);
  assert.ok(stats.reselectPreserved >= 10, `expected >=10 re-selected picks preserved, got ${stats.reselectPreserved}`);
  assert.ok(stats.concurrentPickPreserved >= 5, `expected >=5 concurrent picks preserved, got ${stats.concurrentPickPreserved}`);
  assert.ok(stats.realHubRepoCalls >= 120, `expected >=120 real HubRepository.retryFailedInbox calls, got ${stats.realHubRepoCalls}`);
});
