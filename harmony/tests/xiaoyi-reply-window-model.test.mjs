import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { XiaoYiReplyWindow } from '../entry/src/main/ets/core/XiaoYiDelivery.ts';
import { messageCustody } from '../entry/src/main/ets/core/TransportPolicy.ts';
import { utf8Bytes } from '../entry/src/main/ets/core/TranscriptCache.ts';
import { fixture } from './xiaoyi-runtime-fixture.mjs';

const MAX_ANSWER_BYTES = 128 * 1024;
const MAX_ANSWER_SEGMENTS = 512;

function mulberry32(seed) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function randInt(rand, min, max) {
  return min + Math.floor(rand() * (max - min + 1));
}

function pick(rand, values) {
  return values[Math.floor(rand() * values.length)];
}

function observeWindow(win) {
  return {
    cursor: win.cursor,
    closed: win.closed,
    acceptsQuestion: win.acceptsQuestion(),
    answer: win.answer(),
    pollCursor: win.pollCursor(),
    isReconciling: win.isReconciling(),
    matchedSeq: win.matchedSeq(),
    hasTailAfterEcho: win.hasTailAfterEcho()
  };
}

/**
 * Independent ground-truth specification computed directly from the simulated
 * authoritative server transcript — NOT a step-by-step mirror of `advance()`.
 *
 * Given the server's transcript map `seq -> Entry[]`, the submission metadata
 * (`baseline`, `operation`, `prompt`, `legacy`), the committed coverage upper bound
 * `upToSeq`, and any monotonic `priorCloseSeq`, this function scans the transcript
 * from scratch to derive the exact authoritative turn boundaries and answer text.
 */
function deriveAuthoritativeTurn(transcript, { baseline, operation, prompt, legacy, upToSeq, priorCloseSeq }) {
  const cleanPrompt = prompt.trim();
  const seqs = [...transcript.keys()]
    .filter(seq => seq > baseline && seq <= upToSeq)
    .sort((a, b) => a - b);

  let echoSeq = -1;
  let closeSeq = priorCloseSeq;
  const segments = [];

  for (const seq of seqs) {
    const entries = transcript.get(seq) || [];
    const users = entries.filter(e => e.role === 'user' && !e.withdrawn);
    const isOwn = e => operation !== '' && e.clientMsgId === operation;

    if (echoSeq < 0) {
      const matched = users.some(e => isOwn(e) || (legacy && !e.clientMsgId && (e.text || '').trim() === cleanPrompt));
      if (matched) echoSeq = seq;
      continue;
    }

    if (users.length > 0) {
      if (users.some(e => !isOwn(e))) {
        closeSeq = closeSeq < 0 ? seq : Math.min(closeSeq, seq);
      }
      continue;
    }

    if (closeSeq >= 0 && seq >= closeSeq) continue;

    for (const entry of entries) {
      if (entry.role !== 'assistant' || entry.kind !== 'text' || entry.withdrawn) continue;
      const clean = (entry.text || '').trim();
      if (clean) segments.push(clean);
    }
  }

  return {
    matchedSeq: echoSeq,
    closed: echoSeq > 0 && closeSeq >= 0,
    acceptsQuestion: echoSeq > 0 && closeSeq < 0,
    answer: echoSeq > 0 ? segments.join('\n\n') : '',
    closeSeq
  };
}

class ModelDivergenceError extends Error {
  constructor(message, witness) {
    super(message);
    this.name = 'ModelDivergenceError';
    this.witness = witness;
  }
}

/**
 * Execute one deterministic seeded trace against a candidate window factory,
 * asserting agreement with the independent ground-truth server transcript oracle
 * on every valid sync, staged isolation during multi-page reconcile, and strict
 * atomicity on every injected fault.
 */
function runSeededTrace(seed, createWindow, stats) {
  const rand = mulberry32(seed * 2654435761 + 0x9e3779b9);
  const isLegacyTrace = seed > 480;
  const baseline = randInt(rand, 0, 12);
  const operation = `op-${seed}`;
  const prompt = `Question ${seed}`;
  const initHistory = isLegacyTrace ? '' : (rand() < 0.7 ? `hist-${seed}` : '');
  const cfg = { operation, prompt, baseline, history: initHistory, legacy: isLegacyTrace };

  const win = createWindow(cfg);
  const transcript = new Map(); // Ground-truth server transcript: seq -> Entry[]
  let serverTop = baseline;
  let version = 0;
  const activeHistory = initHistory || (isLegacyTrace ? '' : `hist-${seed}`);
  let committedHistory = initHistory;
  let expectedCursor = baseline;
  let committedCloseSeq = -1;
  let lastAcceptedPage = null;

  // When a multi-page reconcile is active, committed state must remain frozen until more=false.
  let reconcileCtx = null;

  const nextToken = prefix => `${prefix}-s${seed}-v${++version}`;

  const emitServerSlice = (afterSeq, upToSeq) => {
    const items = [];
    const seqs = [...transcript.keys()].filter(s => s > afterSeq && s <= upToSeq).sort((a, b) => a - b);
    for (const seq of seqs) {
      for (const entry of transcript.get(seq)) items.push({ ...entry });
    }
    return items;
  };

  const assertMatchesGroundTruth = (label, isSameSeqRewrite = false) => {
    const expected = deriveAuthoritativeTurn(transcript, {
      baseline,
      operation,
      prompt,
      legacy: isLegacyTrace,
      upToSeq: expectedCursor,
      priorCloseSeq: committedCloseSeq
    });
    committedCloseSeq = expected.closeSeq;
    const obs = observeWindow(win);
    if (obs.cursor !== expectedCursor) {
      throw new ModelDivergenceError(
        `seed=${seed} label=${label}: cursor diverged (got ${obs.cursor}, expected ${expectedCursor})`,
        { kind: 'cursor_divergence', seed, label, isSameSeqRewrite, observed: obs, expected: { ...expected, cursor: expectedCursor } }
      );
    }
    if (obs.answer !== expected.answer) {
      throw new ModelDivergenceError(
        `seed=${seed} label=${label}: answer diverged (got ${JSON.stringify(obs.answer)}, expected ${JSON.stringify(expected.answer)})`,
        { kind: 'answer_divergence', seed, label, isSameSeqRewrite, observed: obs, expected: { ...expected, cursor: expectedCursor } }
      );
    }
    if (obs.matchedSeq !== expected.matchedSeq || obs.closed !== expected.closed || obs.acceptsQuestion !== expected.acceptsQuestion) {
      throw new ModelDivergenceError(
        `seed=${seed} label=${label}: turn boundary diverged (got ${JSON.stringify(obs)}, expected ${JSON.stringify(expected)})`,
        { kind: 'boundary_divergence', seed, label, isSameSeqRewrite, observed: obs, expected: { ...expected, cursor: expectedCursor } }
      );
    }
  };

  const expectAccepted = (items, from, to, history, more, label, isSameSeqRewrite = false) => {
    const gotOk = win.advance(items, from, to, history, more);
    if (!gotOk) {
      throw new ModelDivergenceError(
        `seed=${seed} label=${label}: expected advance() to accept valid page`,
        { kind: 'unexpected_reject', seed, label, isSameSeqRewrite, observed: observeWindow(win) }
      );
    }
    const pageMax = items.reduce((m, it) => Math.max(m, it.seq), 0);
    if (!reconcileCtx) {
      const pageEnd = to >= 0 ? to : Math.max(expectedCursor, pageMax);
      expectedCursor = Math.max(expectedCursor, pageEnd);
      if (history) committedHistory = history;
      lastAcceptedPage = { items: items.map(e => ({ ...e })), from, to, history, more };
      assertMatchesGroundTruth(label, isSameSeqRewrite);
    }
  };

  const expectRejectedAtomically = (items, from, to, history, more, label) => {
    const before = observeWindow(win);
    const gotOk = win.advance(items, from, to, history, more);
    if (gotOk) {
      throw new ModelDivergenceError(
        `seed=${seed} label=${label}: expected advance() to reject invalid page`,
        { kind: 'unexpected_accept', seed, label, isSameSeqRewrite: false, observed: observeWindow(win), before }
      );
    }
    const after = observeWindow(win);
    assert.deepEqual(after, before, `seed=${seed} label=${label}: rejected advance() mutated window state`);
    stats.rejectionAtomicityChecks++;
  };

  const appendNewLine = entries => {
    serverTop++;
    const normalized = entries.map((e, idx) => ({
      id: e.id ?? `${serverTop}#${idx}`,
      seq: serverTop,
      kind: e.kind ?? 'text',
      role: e.role,
      text: e.text ?? '',
      clientMsgId: e.clientMsgId ?? '',
      withdrawn: !!e.withdrawn,
      truncated: !!e.truncated
    }));
    transcript.set(serverTop, normalized);
    return serverTop;
  };

  assertMatchesGroundTruth('init');

  const steps = randInt(rand, 28, 42);
  for (let step = 0; step < steps; step++) {
    // Active staged reconciliation pass: verify staged isolation, faults, cancel, or completion.
    if (reconcileCtx !== null) {
      const r = rand();
      if (r < 0.16) {
        // Cancel mid-reconcile: committed snapshot must remain 100% untouched.
        win.cancelReconcile();
        assert.equal(win.isReconciling(), false);
        assert.deepEqual(observeWindow(win), reconcileCtx.preSnapshot, `seed=${seed} step=${step}: cancelReconcile mutated committed state`);
        // Restore transcript snapshot if we staged silent mutations only for that cancelled reconcile!
        transcript.clear();
        for (const [k, v] of reconcileCtx.savedTranscript) transcript.set(k, v.map(e => ({ ...e })));
        serverTop = reconcileCtx.savedServerTop;
        reconcileCtx = null;
        stats.reconcileCancelledCleanly++;
        continue;
      }
      if (!isLegacyTrace && r < 0.28) {
        // Incomplete modern reconcile with missing to_seq (-1) must fail closed atomically.
        expectRejectedAtomically([], -1, -1, '', false, `step${step}:reconcile_missing_to`);
        stats.incompleteReconcileRejected++;
        continue;
      }
      if (isLegacyTrace && r < 0.28) {
        // Incomplete legacy reconcile returning empty [] must fail closed atomically.
        expectRejectedAtomically([], -1, -1, '', false, `step${step}:legacy_empty_reconcile`);
        stats.incompleteReconcileRejected++;
        continue;
      }
      if (!isLegacyTrace && reconcileCtx.stagedCursor > expectedCursor && r < 0.55) {
        // Regressing final reconcile page stopping at old committed cursor (< stagedCursor) must fail closed atomically.
        expectRejectedAtomically([], expectedCursor, expectedCursor, activeHistory, false, `step${step}:reconcile_regressing_final`);
        stats.reconcileRegressingFinalRejected++;
        continue;
      }
      if (!isLegacyTrace && r < 0.44 && reconcileCtx.stagedCursor < expectedCursor) {
        // Early-stop fault: more=false with to < cursor must fail closed atomically.
        const shortTo = Math.max(reconcileCtx.stagedCursor, expectedCursor - 1);
        const items = emitServerSlice(reconcileCtx.stagedCursor, shortTo);
        expectRejectedAtomically(items, reconcileCtx.stagedCursor, shortTo, activeHistory, false, `step${step}:reconcile_early_stop`);
        stats.reconcileEarlyStopRejected++;
        continue;
      }

      const canSplit = !isLegacyTrace && reconcileCtx.stagedCursor + 1 < serverTop && rand() < 0.55;
      const pageTo = canSplit ? randInt(rand, reconcileCtx.stagedCursor + 1, serverTop - 1) : serverTop;
      const more = canSplit;
      const items = emitServerSlice(reconcileCtx.stagedCursor, pageTo);
      const from = isLegacyTrace ? -1 : reconcileCtx.stagedCursor;
      const to = isLegacyTrace ? -1 : pageTo;
      const hist = isLegacyTrace ? '' : activeHistory;
      const pageMax = items.reduce((m, it) => Math.max(m, it.seq), 0);

      expectAccepted(items, from, to, hist, more, `step${step}:reconcile_page`, !more && reconcileCtx.effects.rewritten);
      if (more) {
        reconcileCtx.sawSplit = true;
        reconcileCtx.stagedCursor = to >= 0 ? to : Math.max(reconcileCtx.stagedCursor, pageMax);
        // Staged isolation: committed observations must remain frozen until more=false commits!
        assert.equal(win.isReconciling(), true);
        assert.equal(win.pollCursor(), reconcileCtx.stagedCursor);
        assert.equal(win.cursor, expectedCursor, `seed=${seed} step=${step}: intermediate reconcile mutated cursor`);
        assert.equal(win.answer(), reconcileCtx.preSnapshot.answer, `seed=${seed} step=${step}: intermediate reconcile mutated answer`);
        assert.equal(win.closed, reconcileCtx.preSnapshot.closed, `seed=${seed} step=${step}: intermediate reconcile mutated closed`);
      } else {
        // Final reconcile page committed atomically — advance independent expectedCursor and verify ground truth!
        assert.equal(win.isReconciling(), false);
        const finishedCtx = reconcileCtx;
        const pageEnd = to >= 0 ? to : Math.max(finishedCtx.stagedCursor, pageMax);
        const prevExpectedCursor = expectedCursor;
        expectedCursor = Math.max(expectedCursor, finishedCtx.stagedCursor, pageEnd);
        reconcileCtx = null;
        if (hist) committedHistory = hist;
        assertMatchesGroundTruth(`step${step}:reconcile_complete`, finishedCtx.effects.rewritten);
        if (finishedCtx.sawSplit) stats.reconcileCompletedMultiPage++;
        else stats.reconcileCompletedSinglePage++;
        if (expectedCursor > prevExpectedCursor) stats.reconcileAdvancedCursor++;
        if (finishedCtx.effects.pruned) stats.authoritativeSpanPrune++;
        if (finishedCtx.effects.rewritten) stats.sameSeqPartialToFinal++;
        if (finishedCtx.effects.earlierSeq) stats.earlierSeqInTurnRewrite++;
      }
      continue;
    }

    const roll = rand();

    // 1. Before echo is matched: delayed prior answers, other users, own-echo withdrawn fault, or our owner echo.
    if (win.matchedSeq() < 0 && roll < 0.55) {
      const sub = rand();
      if (sub < 0.25) {
        const trunc = rand() < 0.3;
        appendNewLine([{ role: 'assistant', kind: 'text', text: nextToken('prior-ans'), truncated: trunc }]);
        if (trunc) stats.truncatedOutsideTurnIgnored++;
      } else if (sub < 0.4) {
        appendNewLine([{ role: 'user', kind: 'text', text: 'Other question', clientMsgId: 'other-op', withdrawn: rand() < 0.4 }]);
      } else if (sub < 0.5) {
        const badSeq = serverTop + 1;
        expectRejectedAtomically(
          [{ id: `${badSeq}#0`, seq: badSeq, role: 'user', kind: 'text', text: prompt, clientMsgId: operation, withdrawn: true }],
          isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : badSeq, isLegacyTrace ? '' : activeHistory, false,
          `step${step}:own_echo_withdrawn`
        );
        stats.ownEchoWithdrawnRejected++;
        continue;
      } else {
        appendNewLine([{
          role: 'user',
          kind: 'text',
          text: `  ${prompt}  `,
          clientMsgId: isLegacyTrace ? '' : operation
        }]);
        if (rand() < 0.7) {
          appendNewLine([{ role: 'assistant', kind: 'text', text: rand() < 0.35 ? '' : nextToken('partial') }]);
        }
      }
      const items = emitServerSlice(win.cursor, serverTop);
      const beforeMatch = win.matchedSeq();
      expectAccepted(items, isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : serverTop,
        isLegacyTrace ? '' : activeHistory, false, `step${step}:pre_or_echo_page`);
      if (beforeMatch < 0 && win.matchedSeq() > 0) {
        if (isLegacyTrace) stats.matchedLegacy++;
        else stats.matchedModern++;
      }
      continue;
    }

    // 2. Same-seq rewrites (streaming, empty->nonempty, withdrawn, multi-block, out-of-span sibling renewal, same-ID dedup, pre-echo, post-close).
    if (win.matchedSeq() > 0 && roll < 0.44) {
      const echoSeq = win.matchedSeq();
      const inTurnSeqs = [...transcript.keys()].filter(s => s > echoSeq && (committedCloseSeq < 0 || s < committedCloseSeq));
      const preEchoSeqs = [...transcript.keys()].filter(s => s > baseline && s < echoSeq);
      const postCloseSeqs = committedCloseSeq > 0 ? [...transcript.keys()].filter(s => s > committedCloseSeq) : [];

      const sub = rand();
      if (sub < 0.11 && preEchoSeqs.length > 0) {
        const s = pick(rand, preEchoSeqs);
        const renewed = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: nextToken('prior-renewed') }];
        transcript.set(s, renewed);
        const beforeAns = win.answer();
        expectAccepted(renewed, isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
          isLegacyTrace ? '' : activeHistory, false, `step${step}:pre_echo_rewrite`);
        assert.equal(win.answer(), beforeAns);
        stats.preEchoRewriteIgnored++;
        continue;
      }
      if (sub < 0.22 && postCloseSeqs.length > 0) {
        const s = pick(rand, postCloseSeqs);
        const trunc = rand() < 0.35;
        const renewed = [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: nextToken('post-renewed'), truncated: trunc }];
        transcript.set(s, renewed);
        const beforeAns = win.answer();
        expectAccepted(renewed, isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
          isLegacyTrace ? '' : activeHistory, false, `step${step}:post_close_rewrite`);
        assert.equal(win.answer(), beforeAns);
        stats.postCloseRewriteIgnored++;
        if (trunc) stats.truncatedOutsideTurnIgnored++;
        continue;
      }
      if (inTurnSeqs.length > 0) {
        const s = pick(rand, inTurnSeqs);
        const currentBlocks = transcript.get(s) || [];
        const hasTwoTextSiblings = currentBlocks.filter(e => e.role === 'assistant' && e.kind === 'text' && !e.withdrawn && e.id).length >= 2;
        const mode = rand();

        if (hasTwoTextSiblings && mode < 0.3) {
          // Out-of-span single-block sibling renewal or withdrawal: unchanged sibling MUST survive!
          const textBlocks = currentBlocks.filter(e => e.role === 'assistant' && e.kind === 'text' && !e.withdrawn);
          const target = pick(rand, textBlocks);
          const withdrawOne = rand() < 0.4;
          const updatedBlock = withdrawOne
            ? { ...target, text: '', withdrawn: true }
            : { ...target, text: nextToken('sibling-upd'), withdrawn: false };
          transcript.set(s, currentBlocks.map(b => (b.id === target.id ? updatedBlock : b)));
          expectAccepted([updatedBlock], isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:out_of_span_sibling_preserve`, true);
          stats.outOfSpanSiblingPreserved++;
          continue;
        }

        if (mode < 0.28) {
          // Multi-step streaming same-seq rewrite on seq s (updating the exact block ID in place).
          const blockId = `${s}#0`;
          for (let k = 1; k <= 3; k++) {
            const updated = [{ id: blockId, seq: s, role: 'assistant', kind: 'text', text: nextToken(`stream-${k}`) }];
            transcript.set(s, updated);
            // Send in-span if multi-block previously existed so full line matches, else out-of-span renewal.
            const outOfSpanOnlyOne = currentBlocks.length <= 1 || currentBlocks.every(b => b.id === blockId);
            if (outOfSpanOnlyOne) {
              expectAccepted(updated, isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
                isLegacyTrace ? '' : activeHistory, false, `step${step}:same_seq_stream_${k}`, true);
            } else {
              // Full-line withdrawal of extra siblings + update of block 0 on out-of-span page.
              const withdraws = currentBlocks.filter(b => b.id !== blockId).map(b => ({ ...b, text: '', withdrawn: true }));
              expectAccepted([...updated, ...withdraws], isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
                isLegacyTrace ? '' : activeHistory, false, `step${step}:same_seq_stream_${k}`, true);
            }
          }
          stats.multiStepStreamingRewrite++;
          stats.sameSeqPartialToFinal++;
          if (s < win.cursor) stats.earlierSeqInTurnRewrite++;
          continue;
        } else if (mode < 0.44) {
          // Empty-to-nonempty rewrite on a single-block seq.
          const blockId = `${s}#0`;
          const withdraws = currentBlocks.filter(b => b.id !== blockId).map(b => ({ ...b, text: '', withdrawn: true }));
          const emptyEntry = { id: blockId, seq: s, role: 'assistant', kind: 'text', text: '   ' };
          transcript.set(s, [emptyEntry]);
          expectAccepted([emptyEntry, ...withdraws], isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:same_seq_empty`, true);
          const filledEntry = { id: blockId, seq: s, role: 'assistant', kind: 'text', text: nextToken('filled') };
          transcript.set(s, [filledEntry]);
          expectAccepted([filledEntry], isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:same_seq_empty_to_nonempty`, true);
          stats.emptyToNonemptyRewrite++;
          continue;
        } else if (mode < 0.58) {
          // Withdraw every block on seq s in place (#41424).
          const ids = currentBlocks.length > 0 ? currentBlocks.map(b => b.id) : [`${s}#0`];
          const withdrawnEntries = ids.map(id => ({ id, seq: s, role: 'assistant', kind: 'text', text: '', withdrawn: true }));
          transcript.set(s, withdrawnEntries);
          expectAccepted(withdrawnEntries, isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:same_seq_withdrawn`, true);
          stats.nonemptyToWithdrawn++;
          continue;
        } else if (mode < 0.74) {
          // Create a multi-block #part sibling line (fresh seq or full-group update) so sibling tests trigger often.
          const newSeq = appendNewLine([
            { role: 'assistant', kind: 'thinking', text: 'internal' },
            { role: 'assistant', kind: 'text', text: nextToken('blkA') },
            { role: 'assistant', kind: 'text', text: nextToken('blkB') }
          ]);
          const items = emitServerSlice(win.cursor, newSeq);
          expectAccepted(items, isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : newSeq,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:multi_block_seq`);
          stats.multiBlockSameSeq++;
          continue;
        } else if (mode < 0.88) {
          // Same-ID duplicate inside one seq group (last write wins), preserving any other siblings.
          const targetId = currentBlocks[0]?.id || `${s}#0`;
          const finalText = nextToken('dedup-final');
          const dupPayload = [
            { id: targetId, seq: s, role: 'assistant', kind: 'text', text: 'stale-copy' },
            { id: targetId, seq: s, role: 'assistant', kind: 'text', text: finalText }
          ];
          const nextBlocks = currentBlocks.some(b => b.id === targetId)
            ? currentBlocks.map(b => (b.id === targetId ? { id: targetId, seq: s, role: 'assistant', kind: 'text', text: finalText } : b))
            : [...currentBlocks, { id: targetId, seq: s, role: 'assistant', kind: 'text', text: finalText }];
          transcript.set(s, nextBlocks);
          expectAccepted(dupPayload, isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:same_seq_id_dedup`, true);
          stats.sameIdDedup++;
          continue;
        } else {
          // Truncated in-turn rewrite -> must fail closed atomically without mutating server transcript!
          expectRejectedAtomically(
            [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: 'cut…', truncated: true }],
            isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
            isLegacyTrace ? '' : activeHistory, false, `step${step}:truncated_in_turn`
          );
          stats.truncatedInTurnRejected++;
          continue;
        }
      }
    }

    // 3. Normal forward progression.
    if (roll < 0.68) {
      const sub = rand();
      if (sub < 0.42) {
        appendNewLine([{ role: 'assistant', kind: 'text', text: rand() < 0.2 ? '' : nextToken('ans') }]);
      } else if (sub < 0.64) {
        appendNewLine([{ role: 'assistant', kind: pick(rand, ['thinking', 'tool_use', 'turn_duration']), text: 'meta' }]);
      } else if (sub < 0.78) {
        appendNewLine([{ role: 'user', kind: 'text', text: 'aborted prompt', clientMsgId: 'other-aborted', withdrawn: true }]);
      } else {
        appendNewLine([{ role: 'user', kind: 'text', text: 'Follow-up on other device', clientMsgId: isLegacyTrace ? '' : 'other-device' }]);
        if (rand() < 0.6) {
          appendNewLine([{ role: 'assistant', kind: 'text', text: nextToken('next-turn-ans') }]);
        }
      }
      const items = emitServerSlice(win.cursor, serverTop);
      const wasClosed = win.closed;
      expectAccepted(items, isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : serverTop,
        isLegacyTrace ? '' : activeHistory, false, `step${step}:forward_page`);
      if (!wasClosed && win.closed) stats.closed++;
      continue;
    }

    // 4. Begin staged authoritative reconciliation (effects counted ONLY on completion!).
    if (win.matchedSeq() > 0 && roll < 0.82) {
      const echoSeq = win.matchedSeq();
      const savedTranscript = new Map();
      for (const [k, v] of transcript) savedTranscript.set(k, v.map(e => ({ ...e })));
      const savedServerTop = serverTop;
      const effects = { pruned: false, rewritten: false, earlierSeq: false };

      const inTurnSeqs = [...transcript.keys()].filter(s => s > echoSeq && (committedCloseSeq < 0 || s < committedCloseSeq));
      if (inTurnSeqs.length > 0 && rand() < 0.65) {
        const s = pick(rand, inTurnSeqs);
        if (!isLegacyTrace && rand() < 0.35) {
          transcript.delete(s);
          effects.pruned = true;
        } else {
          transcript.set(s, [{ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: nextToken('reconciled') }]);
          effects.rewritten = true;
          if (s < expectedCursor) effects.earlierSeq = true;
        }
      }
      // Often append a new tail line (or two!) before reconciliation so final reconcile also advances committed cursor.
      if (rand() < 0.45) {
        appendNewLine([{ role: 'assistant', kind: 'text', text: nextToken('tail-new') }]);
        if (!isLegacyTrace && rand() < 0.5) {
          appendNewLine([{ role: 'assistant', kind: 'text', text: nextToken('tail-new-2') }]);
        }
      }
      const preSnapshot = observeWindow(win);
      const startCursor = Math.max(baseline, echoSeq - 1);
      assert.equal(win.beginReconcile(), true);
      assert.equal(win.isReconciling(), true);
      assert.equal(win.pollCursor(), startCursor);
      reconcileCtx = { preSnapshot, savedTranscript, savedServerTop, stagedCursor: startCursor, effects, sawSplit: false };
      continue;
    }

    // 5. Duplicate & fault injection (all faults must fail closed atomically!).
    const fault = rand();
    if (fault < 0.15 && lastAcceptedPage && !lastAcceptedPage.more &&
      (lastAcceptedPage.to < 0 || lastAcceptedPage.to >= expectedCursor)) {
      const p = lastAcceptedPage;
      // Only replay if p is still an exact duplicate of the current authoritative slice.
      const sliceMatches = p.from >= 0 && p.to >= 0
        ? JSON.stringify(emitServerSlice(p.from, p.to)) === JSON.stringify(p.items)
        : p.items.every(it => {
          const live = transcript.get(it.seq);
          return live && live.some(e => e.id === it.id && e.text === it.text && !!e.withdrawn === !!it.withdrawn);
        });
      if (sliceMatches) {
        expectAccepted(p.items, p.from, p.to, p.history, p.more, `step${step}:duplicate_page`);
        stats.duplicatePageIdempotent++;
      }
    } else if (fault < 0.3) {
      const hi = Math.max(win.cursor + 2, 3);
      const lo = hi - 1;
      expectRejectedAtomically([
        { id: `${hi}#0`, seq: hi, role: 'assistant', kind: 'text', text: 'later' },
        { id: `${lo}#0`, seq: lo, role: 'assistant', kind: 'text', text: 'earlier' }
      ], isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : hi, isLegacyTrace ? '' : activeHistory, false, `step${step}:unsorted_items`);
      stats.unsortedPageRejected++;
    } else if (fault < 0.45 && win.cursor > 0 && !isLegacyTrace) {
      const staleTo = win.cursor - 1;
      expectRejectedAtomically([], Math.max(0, staleTo - 1), staleTo, activeHistory, false, `step${step}:stale_to`);
      stats.staleToRejected++;
    } else if (fault < 0.6 && !isLegacyTrace) {
      const gapFrom = win.cursor + 1;
      const gapTo = gapFrom + 1;
      expectRejectedAtomically(
        [{ id: `${gapTo}#0`, seq: gapTo, role: 'assistant', kind: 'text', text: 'after-gap' }],
        gapFrom, gapTo, activeHistory, false, `step${step}:forward_gap`
      );
      stats.forwardGapRejected++;
    } else if (fault < 0.74 && committedHistory !== '') {
      expectRejectedAtomically(
        [{ id: `${win.cursor + 1}#0`, seq: win.cursor + 1, role: 'assistant', kind: 'text', text: 'new-hist' }],
        win.cursor, win.cursor + 1, `${committedHistory}-reset`, false, `step${step}:history_reset`
      );
      stats.historyResetRejected++;
    } else if (fault < 0.86) {
      expectRejectedAtomically([], isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
        isLegacyTrace ? '' : activeHistory, true, `step${step}:no_progress_more`);
      stats.noProgressMoreRejected++;
    } else if (win.matchedSeq() > 0 && !isLegacyTrace) {
      const from = Math.max(0, win.matchedSeq() - 1);
      const to = Math.max(win.cursor, win.matchedSeq());
      const items = emitServerSlice(from, to).filter(it => it.seq !== win.matchedSeq());
      expectRejectedAtomically(items, from, to, activeHistory, false, `step${step}:vanished_echo`);
      stats.vanishedEchoRejected++;
    } else {
      expectAccepted([], isLegacyTrace ? -1 : win.cursor, isLegacyTrace ? -1 : win.cursor,
        isLegacyTrace ? '' : activeHistory, false, `step${step}:empty_poll`);
    }
  }
}

function emptyStats() {
  return {
    matchedModern: 0,
    matchedLegacy: 0,
    closed: 0,
    sameSeqPartialToFinal: 0,
    multiStepStreamingRewrite: 0,
    emptyToNonemptyRewrite: 0,
    nonemptyToWithdrawn: 0,
    multiBlockSameSeq: 0,
    outOfSpanSiblingPreserved: 0,
    sameIdDedup: 0,
    earlierSeqInTurnRewrite: 0,
    preEchoRewriteIgnored: 0,
    postCloseRewriteIgnored: 0,
    duplicatePageIdempotent: 0,
    authoritativeSpanPrune: 0,
    vanishedEchoRejected: 0,
    unsortedPageRejected: 0,
    staleToRejected: 0,
    forwardGapRejected: 0,
    historyResetRejected: 0,
    noProgressMoreRejected: 0,
    ownEchoWithdrawnRejected: 0,
    truncatedInTurnRejected: 0,
    truncatedOutsideTurnIgnored: 0,
    reconcileCompletedSinglePage: 0,
    reconcileCompletedMultiPage: 0,
    reconcileAdvancedCursor: 0,
    reconcileCancelledCleanly: 0,
    reconcileEarlyStopRejected: 0,
    reconcileRegressingFinalRejected: 0,
    incompleteReconcileRejected: 0,
    rejectionAtomicityChecks: 0
  };
}

/**
 * Compile the REAL production `XiaoYiDelivery.ts` source with a single targeted
 * mutation so anti-vacuity isolates one exact defect class at a time.
 */
function loadSingleLineMutant(anchor, replacement) {
  const source = readFileSync(new URL('../entry/src/main/ets/core/XiaoYiDelivery.ts', import.meta.url), 'utf8');
  assert.ok(source.includes(anchor), `mutant injection anchor missing in XiaoYiDelivery.ts: ${anchor}`);
  const mutatedTs = source
    .replace(anchor, replacement)
    .replace(/^import [^;]+;\n/gm, '')
    .replace(/^export /gm, '');
  const js = stripTypeScriptTypes(mutatedTs, { mode: 'transform' });
  return new Function('messageCustody', 'utf8Bytes', `${js}\nreturn XiaoYiReplyWindow;`)(messageCustody, utf8Bytes);
}

test('model checker: 600 seeded traces match independent ground-truth transcript oracle with non-vacuous coverage', () => {
  const stats = emptyStats();
  const factory = ({ operation, prompt, baseline, history, legacy }) =>
    new XiaoYiReplyWindow(operation, prompt, baseline, history, legacy);

  for (let seed = 1; seed <= 600; seed++) {
    runSeededTrace(seed, factory, stats);
  }

  for (const [metric, count] of Object.entries(stats)) {
    assert.ok(count >= 10, `expected non-vacuous completed coverage for ${metric}, got ${count}`);
  }
});

test('anti-vacuity: single-line seq <= cursor skip mutant is killed specifically by a same-sequence rewrite answer divergence', () => {
  const anchor = '      if (seq > this.baseline) {';
  const SeqSkipMutant = loadSingleLineMutant(anchor, '      if (seq <= this.cursor) { i = j; continue; }\n' + anchor);
  let witness = null;
  for (let seed = 1; seed <= 25; seed++) {
    try {
      runSeededTrace(seed, cfg => new SeqSkipMutant(cfg.operation, cfg.prompt, cfg.baseline, cfg.history, cfg.legacy), emptyStats());
    } catch (err) {
      if (err instanceof ModelDivergenceError) {
        witness = err.witness;
        break;
      }
      throw err;
    }
  }
  assert.ok(witness !== null, 'model checker must kill the isolated seq <= cursor skip mutant');
  assert.equal(witness.kind, 'answer_divergence', `expected answer_divergence witness, got ${JSON.stringify(witness)}`);
  assert.equal(witness.isSameSeqRewrite, true, `expected same-sequence rewrite witness, got ${JSON.stringify(witness)}`);
  assert.notEqual(witness.observed.answer, witness.expected.answer);
});

test('anti-vacuity: single-line mutant disabling final reconciliation cursor advance is killed specifically by cursor_divergence', () => {
  const anchor = '      this.cursor = Math.max(reconcileHighWater, nextCursorTarget);';
  const NoAdvanceMutant = loadSingleLineMutant(anchor, '      // mutant: omit final reconcile cursor advance');
  let witness = null;
  for (let seed = 1; seed <= 40; seed++) {
    try {
      runSeededTrace(seed, cfg => new NoAdvanceMutant(cfg.operation, cfg.prompt, cfg.baseline, cfg.history, cfg.legacy), emptyStats());
    } catch (err) {
      if (err instanceof ModelDivergenceError) {
        witness = err.witness;
        break;
      }
      throw err;
    }
  }
  assert.ok(witness !== null, 'model checker must kill the omitted final reconcile cursor-advance mutant');
  assert.equal(witness.kind, 'cursor_divergence', `expected cursor_divergence witness, got ${JSON.stringify(witness)}`);
  assert.notEqual(witness.observed.cursor, witness.expected.cursor);
});

test('minimized: incomplete reconciliation (missing to_seq, missing echo, or truncated legacy tail) fails closed', () => {
  // 1. Modern window: missing to_seq (-1) on reconcile MUST be rejected, never certifying stale draft.
  const modern = new XiaoYiReplyWindow('op-m', 'Q', 10, 'h1', false);
  assert.equal(modern.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-m' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Stale draft' }
  ], 10, 12, 'h1', false), true);
  assert.equal(modern.beginReconcile(), true);
  const beforeModern = observeWindow(modern);
  assert.equal(modern.advance([], -1, -1, '', false), false, 'modern reconcile without to_seq must fail closed');
  assert.deepEqual(observeWindow(modern), beforeModern);
  assert.equal(modern.advance([], -1, 12, 'h1', false), false, 'modern reconcile omitting echo must fail closed');
  assert.deepEqual(observeWindow(modern), beforeModern);
  modern.cancelReconcile();
  assert.equal(modern.isReconciling(), false);
  assert.equal(modern.answer(), 'Stale draft');

  // 2. Legacy window: empty [] or truncated [echo] missing tail seq must fail closed.
  const legacy = new XiaoYiReplyWindow('op-l', 'Hello', 1, '', true);
  assert.equal(legacy.advance([
    { seq: 2, role: 'user', kind: 'text', text: 'Hello' },
    { seq: 3, role: 'assistant', kind: 'text', text: 'Stale legacy draft' }
  ], -1, -1, '', false), true);
  assert.equal(legacy.beginReconcile(), true);
  const beforeLegacy = observeWindow(legacy);
  assert.equal(legacy.advance([], -1, -1, '', false), false, 'empty legacy reconcile must fail closed');
  assert.deepEqual(observeWindow(legacy), beforeLegacy);
  assert.equal(legacy.advance([{ seq: 2, role: 'user', kind: 'text', text: 'Hello' }], -1, -1, '', false), false,
    'truncated legacy reconcile stopping short of cursor=3 must fail closed');
  assert.deepEqual(observeWindow(legacy), beforeLegacy);
  // Complete legacy reconcile with authoritative seq 3 succeeds.
  assert.equal(legacy.advance([
    { seq: 2, role: 'user', kind: 'text', text: 'Hello' },
    { seq: 3, role: 'assistant', kind: 'text', text: 'Authoritative legacy' }
  ], -1, -1, '', false), true);
  assert.equal(legacy.isReconciling(), false);
  assert.equal(legacy.answer(), 'Authoritative legacy');
});

test('minimized: out-of-span ID renewal/withdrawal preserves unchanged sibling blocks while in-span replaces full seq', () => {
  const win = new XiaoYiReplyWindow('op-sib', 'Q', 10, 'h1', false);
  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-sib' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'A' },
    { id: '12#1', seq: 12, role: 'assistant', kind: 'text', text: 'B' },
    { id: '13#0', seq: 13, role: 'assistant', kind: 'thinking', text: 'thought' }
  ], 10, 13, 'h1', false), true);
  assert.equal(win.answer(), 'A\n\nB');

  // Catch-up page covering (13, 13] renews ONLY 12#1 -> 12#0 ('A') MUST be preserved!
  assert.equal(win.advance([
    { id: '12#1', seq: 12, role: 'assistant', kind: 'text', text: 'B2' }
  ], 13, 13, 'h1', false), true);
  assert.equal(win.answer(), 'A\n\nB2');

  // Catch-up page covering (13, 13] withdraws ONLY 12#1 -> 12#0 ('A') STILL preserved!
  assert.equal(win.advance([
    { id: '12#1', seq: 12, role: 'assistant', kind: 'text', text: '', withdrawn: true }
  ], 13, 13, 'h1', false), true);
  assert.equal(win.answer(), 'A');

  // Restore second sibling, then perform authoritative in-span (10, 13] replacement returning only 12#0 -> replaces full seq.
  assert.equal(win.advance([
    { id: '12#1', seq: 12, role: 'assistant', kind: 'text', text: 'B3' }
  ], 13, 13, 'h1', false), true);
  assert.equal(win.answer(), 'A\n\nB3');

  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-sib' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'A-final' }
  ], 10, 13, 'h1', false), true);
  assert.equal(win.answer(), 'A-final');

  // Mixed ID-bearing + ID-less siblings `[A, B(no ID), C]` + out-of-span `[C2]` preserves A and B!
  const mixed = new XiaoYiReplyWindow('op-mix', 'Q', 10, 'h1', false);
  assert.equal(mixed.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-mix' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'A' },
    { seq: 12, role: 'assistant', kind: 'text', text: 'B' },
    { id: '12#2', seq: 12, role: 'assistant', kind: 'text', text: 'C' },
    { id: '13#0', seq: 13, role: 'assistant', kind: 'thinking', text: 'meta' }
  ], 10, 13, 'h1', false), true);
  assert.equal(mixed.answer(), 'A\n\nB\n\nC');
  assert.equal(mixed.advance([
    { id: '12#2', seq: 12, role: 'assistant', kind: 'text', text: 'C2' }
  ], 13, 13, 'h1', false), true);
  assert.equal(mixed.answer(), 'A\n\nB\n\nC2');

  // Entirely ID-less existing group `[A, B]` + out-of-span ID-addressed withdrawal/update preserves `[A, B]`!
  const idless = new XiaoYiReplyWindow('op-idless', 'Q', 10, 'h1', false);
  assert.equal(idless.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-idless' },
    { seq: 12, role: 'assistant', kind: 'text', text: 'A' },
    { seq: 12, role: 'assistant', kind: 'text', text: 'B' },
    { id: '13#0', seq: 13, role: 'assistant', kind: 'thinking', text: 'meta' }
  ], 10, 13, 'h1', false), true);
  assert.equal(idless.answer(), 'A\n\nB');
  // Out-of-span withdrawal naming an unrelated ID leaves `[A, B]` intact!
  assert.equal(idless.advance([
    { id: '12#2', seq: 12, role: 'assistant', kind: 'text', text: '', withdrawn: true }
  ], 13, 13, 'h1', false), true);
  assert.equal(idless.answer(), 'A\n\nB');
  // Out-of-span non-withdrawn text block with ID `12#2` appends cleanly after `[A, B]` and updates in place!
  assert.equal(idless.advance([
    { id: '12#2', seq: 12, role: 'assistant', kind: 'text', text: 'C' }
  ], 13, 13, 'h1', false), true);
  assert.equal(idless.answer(), 'A\n\nB\n\nC');
  assert.equal(idless.advance([
    { id: '12#2', seq: 12, role: 'assistant', kind: 'text', text: 'C2' }
  ], 13, 13, 'h1', false), true);
  assert.equal(idless.answer(), 'A\n\nB\n\nC2');
});

test('minimized: multi-step streaming same-seq rewrite (600 updates) never overflows segment or byte budgets', () => {
  const win = new XiaoYiReplyWindow('op-stream', 'Summarize', 10, 'h1', false);
  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Summarize', clientMsgId: 'op-stream' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Token 0' }
  ], 10, 12, 'h1', false), true);
  assert.equal(win.answer(), 'Token 0');

  for (let step = 1; step <= 600; step++) {
    assert.equal(win.advance([
      { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: `Token ${step}` }
    ], 12, 12, 'h1', false), true, `rewrite step ${step} failed`);
  }
  assert.equal(win.answer(), 'Token 600');
  assert.equal(win.cursor, 12);
});

test('minimized: empty-to-nonempty, same-ID dedup, and sibling-preserving withdrawal in place', () => {
  const win = new XiaoYiReplyWindow('op-1', 'Q', 5, 'h1', false);
  assert.equal(win.advance([
    { id: '6#0', seq: 6, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-1' },
    { id: '7#0', seq: 7, role: 'assistant', kind: 'text', text: '   ' }
  ], 5, 7, 'h1', false), true);
  assert.equal(win.answer(), '');
  assert.equal(win.hasTailAfterEcho(), true);

  // Empty -> multi-block #part rewrite with same-ID duplicate superseded in place.
  assert.equal(win.advance([
    { id: '7#0', seq: 7, role: 'assistant', kind: 'text', text: 'draft-a' },
    { id: '7#0', seq: 7, role: 'assistant', kind: 'text', text: 'Part A' },
    { id: '7#1', seq: 7, role: 'assistant', kind: 'text', text: 'Part B' }
  ], 7, 7, 'h1', false), true);
  assert.equal(win.answer(), 'Part A\n\nPart B');

  // Out-of-span withdrawal of ONLY 7#0 preserves sibling 7#1 ('Part B').
  assert.equal(win.advance([
    { id: '7#0', seq: 7, role: 'assistant', kind: 'text', text: '', withdrawn: true }
  ], 7, 7, 'h1', false), true);
  assert.equal(win.answer(), 'Part B');

  // Withdrawing the remaining sibling 7#1 clears seq 7 completely.
  assert.equal(win.advance([
    { id: '7#1', seq: 7, role: 'assistant', kind: 'text', text: '', withdrawn: true }
  ], 7, 7, 'h1', false), true);
  assert.equal(win.answer(), '');
});

test('minimized: staged multi-page reconciliation isolates committed state, supports clean cancel, and evaluates final budget', () => {
  const win = new XiaoYiReplyWindow('op-mp', 'Q', 10, 'h1', false);
  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-mp' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Partial 1' },
    { id: '13#0', seq: 13, role: 'assistant', kind: 'text', text: 'Folded draft' },
    { id: '15#0', seq: 15, role: 'assistant', kind: 'text', text: 'Partial 2' }
  ], 10, 15, 'h1', false), true);
  const committedBefore = observeWindow(win);

  assert.equal(win.beginReconcile(), true);
  assert.equal(win.pollCursor(), 10);

  // Page 1 covers (10, 14] with more=true: committed state MUST stay untouched until more=false!
  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-mp' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Final 1' }
  ], 10, 14, 'h1', true), true);
  assert.equal(win.isReconciling(), true);
  assert.equal(win.pollCursor(), 14);
  assert.equal(win.cursor, committedBefore.cursor);
  assert.equal(win.answer(), committedBefore.answer, 'intermediate reconcile page must not mutate committed answer');

  // Cancel after Page 1 drops staged state leaving committed state 100% untouched.
  win.cancelReconcile();
  assert.deepEqual(observeWindow(win), committedBefore);

  // Re-run full 2-page reconcile: early-stop fails closed, final page commits atomically.
  assert.equal(win.beginReconcile(), true);
  assert.equal(win.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-mp' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Final 1' }
  ], 10, 14, 'h1', true), true);
  assert.equal(win.advance([], 14, 14, 'h1', false), false);
  assert.equal(win.isReconciling(), true);
  assert.equal(win.answer(), committedBefore.answer);
  assert.equal(win.advance([
    { id: '15#0', seq: 15, role: 'assistant', kind: 'text', text: 'Final 2' }
  ], 14, 15, 'h1', false), true);
  assert.equal(win.isReconciling(), false);
  assert.equal(win.pollCursor(), 15);
  assert.equal(win.answer(), 'Final 1\n\nFinal 2');

  // Cross-page byte budget test: old seq 12 (70 KiB) + old seq 15 (50 KiB) = 120 KiB.
  // Reconcile shifts weight to seq 12 (95 KiB) + seq 15 (25 KiB) = 120 KiB (old+new mixture would be 145 KiB > 128 KiB!).
  const budgeted = new XiaoYiReplyWindow('op-b', 'Q', 10, 'h1', false);
  const kb = n => 'a'.repeat(n * 1024);
  assert.equal(budgeted.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-b' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: kb(70) },
    { id: '15#0', seq: 15, role: 'assistant', kind: 'text', text: kb(50) }
  ], 10, 15, 'h1', false), true);
  assert.equal(budgeted.beginReconcile(), true);
  assert.equal(budgeted.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-b' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: kb(95) }
  ], 10, 14, 'h1', true), true, 'staged Page 1 must not mix old 50 KiB seq 15 with new 95 KiB seq 12');
  assert.equal(budgeted.advance([
    { id: '15#0', seq: 15, role: 'assistant', kind: 'text', text: kb(25) }
  ], 14, 15, 'h1', false), true, 'final staged 120 KiB must commit cleanly');
  assert.equal(budgeted.answer(), `${kb(95)}\n\n${kb(25)}`);

  // Regressing final reconciliation page: committed cursor 12 -> staged through seq 13 (more=true)
  // -> regressing (12, 12] (more=false) MUST fail closed atomically without certifying seq 13!
  const reg = new XiaoYiReplyWindow('op-reg', 'Q', 10, 'h1', false);
  assert.equal(reg.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-reg' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Initial' }
  ], 10, 12, 'h1', false), true);
  assert.equal(reg.beginReconcile(), true);
  assert.equal(reg.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-reg' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Updated 12' },
    { id: '13#0', seq: 13, role: 'assistant', kind: 'text', text: 'New 13' }
  ], 10, 13, 'h1', true), true);
  const midStage = observeWindow(reg);
  assert.equal(reg.advance([], 12, 12, 'h1', false), false, 'regressing (12, 12] final page after staging seq 13 must fail closed');
  assert.deepEqual(observeWindow(reg), midStage);
  // Final page covering through 13 commits both answer AND cursor=13 atomically.
  assert.equal(reg.advance([], 13, 13, 'h1', false), true);
  assert.equal(reg.cursor, 13);
  assert.equal(reg.answer(), 'Updated 12\n\nNew 13');

  // Intermediate staged single block > 128 KiB shrunk by a later renewal before final commit succeeds;
  // if left > 128 KiB at final commit, fails closed atomically!
  const shrink = new XiaoYiReplyWindow('op-shrink', 'Q', 10, 'h1', false);
  assert.equal(shrink.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-shrink' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'Small' }
  ], 10, 12, 'h1', false), true);
  assert.equal(shrink.beginReconcile(), true);
  assert.equal(shrink.advance([
    { id: '11#0', seq: 11, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-shrink' },
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: kb(140) }
  ], 10, 12, 'h1', true), true, 'intermediate staged block > 128 KiB defers budget check to final commit');
  // Without shrinking on final page -> fails closed atomically!
  assert.equal(shrink.advance([
    { id: '13#0', seq: 13, role: 'assistant', kind: 'text', text: 'Tail' }
  ], 12, 13, 'h1', false), false);
  assert.equal(shrink.answer(), 'Small');
  // Out-of-span renewal shrinking seq 12 to 20 KiB on final page -> commits cleanly!
  assert.equal(shrink.advance([
    { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: kb(20) },
    { id: '13#0', seq: 13, role: 'assistant', kind: 'text', text: 'Tail' }
  ], 12, 13, 'h1', false), true);
  assert.equal(shrink.cursor, 13);
  assert.equal(shrink.answer(), `${kb(20)}\n\nTail`);
});

test('minimized: MAX_ANSWER_SEGMENTS = 512 boundary allows 512 and in-place rewrite, rejects 513 atomically', () => {
  const win = new XiaoYiReplyWindow('op-seg', 'Q', 0, 'h1', false);
  const items = [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-seg' }];
  for (let s = 2; s <= 513; s++) {
    items.push({ id: `${s}#0`, seq: s, role: 'assistant', kind: 'text', text: `S${s}` });
  }
  assert.equal(win.advance(items, 0, 513, 'h1', false), true);
  assert.equal(win.answer().split('\n\n').length, MAX_ANSWER_SEGMENTS);
  const atCap = observeWindow(win);

  // Rewriting an existing segment in place at 512 segments stays at 512 -> accepted!
  assert.equal(win.advance([
    { id: '513#0', seq: 513, role: 'assistant', kind: 'text', text: 'S513-final' }
  ], 513, 513, 'h1', false), true);
  assert.equal(win.answer().split('\n\n').length, MAX_ANSWER_SEGMENTS);
  assert.ok(win.answer().endsWith('\n\nS513-final'));
  const afterRewrite = observeWindow(win);

  // Adding a 513th segment on a new seq -> rejected atomically!
  assert.equal(win.advance([
    { id: '514#0', seq: 514, role: 'assistant', kind: 'text', text: 'S514-overflow' }
  ], 513, 514, 'h1', false), false);
  assert.deepEqual(observeWindow(win), afterRewrite);

  // Adding a 2nd sibling block on seq 513 (513 total segments) -> rejected atomically!
  assert.equal(win.advance([
    { id: '513#1', seq: 513, role: 'assistant', kind: 'text', text: 'extra-sibling' }
  ], 513, 513, 'h1', false), false);
  assert.deepEqual(observeWindow(win), afterRewrite);
  assert.equal(atCap.cursor, 513);
});

test('minimized: legacy re-delivery of own echo at echoSeq never falsely closes the window', () => {
  const win = new XiaoYiReplyWindow('op-legacy', 'Hello', 1, '', true);
  assert.equal(win.advance([
    { seq: 2, role: 'assistant', kind: 'text', text: 'Delayed prior answer' },
    { seq: 3, role: 'user', kind: 'text', text: 'Hello' },
    { seq: 4, role: 'assistant', kind: 'text', text: 'Partial legacy' }
  ], -1, -1, '', false), true);
  assert.equal(win.matchedSeq(), 3);
  assert.equal(win.closed, false);
  assert.equal(win.answer(), 'Partial legacy');

  assert.equal(win.beginReconcile(), true);
  assert.equal(win.pollCursor(), 2);
  assert.equal(win.advance([
    { seq: 2, role: 'assistant', kind: 'text', text: 'Delayed prior renewed' },
    { seq: 3, role: 'user', kind: 'text', text: 'Hello' },
    { seq: 4, role: 'assistant', kind: 'text', text: 'Final legacy' }
  ], -1, -1, '', false), true);
  assert.equal(win.closed, false);
  assert.equal(win.acceptsQuestion(), true);
  assert.equal(win.answer(), 'Final legacy');

  assert.equal(win.advance([
    { seq: 5, role: 'user', kind: 'text', text: 'Hello' },
    { seq: 6, role: 'assistant', kind: 'text', text: 'Second turn' }
  ], -1, -1, '', false), true);
  assert.equal(win.closed, true);
  assert.equal(win.answer(), 'Final legacy');
});

test('minimized: rejection atomicity on truncated item, byte overflow, and vanished/corrupted echo', () => {
  const win = new XiaoYiReplyWindow('op-atom', 'Q', 0, 'h1', false);
  assert.equal(win.advance([
    { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'Q', clientMsgId: 'op-atom' },
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Good' }
  ], 0, 2, 'h1', false), true);
  const snap = observeWindow(win);

  assert.equal(win.advance([
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Should not commit' },
    { id: '3#0', seq: 3, role: 'assistant', kind: 'text', text: 'Cut…', truncated: true }
  ], 2, 3, 'h1', false), false);
  assert.deepEqual(observeWindow(win), snap);

  assert.equal(win.advance([
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'x'.repeat(MAX_ANSWER_BYTES + 1) }
  ], 2, 2, 'h1', false), false);
  assert.deepEqual(observeWindow(win), snap);

  assert.equal(win.advance([
    { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'Someone else', clientMsgId: 'other' },
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Hijacked' }
  ], 0, 2, 'h1', false), false);
  assert.deepEqual(observeWindow(win), snap);

  assert.equal(win.advance([
    { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Orphaned' }
  ], 0, 2, 'h1', false), false);
  assert.deepEqual(observeWindow(win), snap);
});

test('seeded HeadlessHubService idle-settlement reconciliation converges to authoritative server transcript (40 seeds)', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const rand = mulberry32(seed * 1664525 + 1013904223);
    const f = fixture();
    f.rows.interactions = [];

    const baseline = randInt(rand, 2, 10);
    const transcript = [];
    for (let s = 1; s <= baseline; s++) {
      transcript.push({ id: `${s}#0`, seq: s, role: 'user', kind: 'text', text: `Old ${s}`, client_msg_id: `old-${s}` });
    }
    let nextSeq = baseline;
    let opId = '';
    let workingStepsLeft = randInt(rand, 1, 3);
    const replySeqs = [];
    let settled = false;
    let authoritativeExpected = '';

    const pushLine = entry => {
      nextSeq++;
      const row = { id: `${nextSeq}#0`, seq: nextSeq, ...entry };
      transcript.push(row);
      return row;
    };

    f.respond = (path, method) => {
      if (method === 'POST' && path.endsWith('/messages')) {
        opId = f.calls.at(-1).opId;
        if (rand() < 0.5) {
          pushLine({ role: 'assistant', kind: 'text', text: `Delayed prior ${seed}` });
        }
        pushLine({ role: 'user', kind: 'text', text: `Prompt ${seed}`, client_msg_id: opId });
        const segCount = randInt(rand, 1, 3);
        for (let k = 0; k < segCount; k++) {
          const row = pushLine({ role: 'assistant', kind: 'text', text: k === 0 && rand() < 0.35 ? '' : `Partial-${seed}-${k}` });
          replySeqs.push(row);
          if (rand() < 0.4) {
            pushLine({ role: 'assistant', kind: 'thinking', text: 'internal' });
          }
        }
        return { delivered: 'yes' };
      }
      if (path.includes('/items?')) {
        const afterParam = new URL(path, 'https://example.com').searchParams.get('after_seq');
        if (afterParam === null) {
          return { items: transcript.slice(-2), to_seq: baseline, history: `h-${seed}` };
        }
        const after = Number(afterParam);
        const items = transcript.filter(it => it.seq > after).map(it => ({ ...it }));
        return { from_seq: after, to_seq: nextSeq, history: `h-${seed}`, items };
      }
      if (path === '/api/v1/sessions') {
        if (workingStepsLeft > 0) {
          workingStepsLeft--;
          for (let k = 0; k < replySeqs.length; k++) {
            replySeqs[k].text = `Stream-${seed}-${k}-r${workingStepsLeft}`;
          }
          if (workingStepsLeft === 0 && !settled) {
            settled = true;
            const finalParts = [];
            for (let k = 0; k < replySeqs.length; k++) {
              replySeqs[k].text = `Final-${seed}-${k}`;
              finalParts.push(replySeqs[k].text);
            }
            authoritativeExpected = finalParts.join('\n\n');
            return { sessions: [{ machine_id: 'm1', id: 'main', state: 'idle' }] };
          }
          return { sessions: [{ machine_id: 'm1', id: 'main', state: 'working' }] };
        }
        return { sessions: [{ machine_id: 'm1', id: 'main', state: 'idle' }] };
      }
    };

    const result = await f.hub.askPersona(`Prompt ${seed}`);
    assert.equal(f.writes().length, 1, `seed=${seed}`);
    assert.equal(result.pending, false, `seed=${seed}`);
    assert.equal(result.answer, authoritativeExpected, `seed=${seed}: failed to converge to authoritative final text`);
  }
});
