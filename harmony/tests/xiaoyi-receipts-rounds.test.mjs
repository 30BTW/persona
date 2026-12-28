import test from 'node:test';
import assert from 'node:assert/strict';
import {
  a2a, ark, fixture, HttpFailure, request, routes, runtime, sink, State, XiaoYiA2AEngine
} from './xiaoyi-runtime-fixture.mjs';
import { heldReceipt202 } from '../entry/src/main/ets/core/TransportPolicy.ts';

const { HeadlessA2ABridge } = ark('xiaoyi/agent/PersonaAgentExtensionAbility', 'HeadlessA2ABridge',
  { ...runtime, ...a2a, AgentExtensionAbility: class {} });

async function execute(f, text) {
  const result = sink();
  const engine = new XiaoYiA2AEngine(new HeadlessA2ABridge(f.hub));
  await engine.handleMethod('Execute', { ...request('capture', text), messageId: 'voice' }, result);
  return { state: result.states.at(-1)[1], artifacts: result.parts.map(p => p.artifact) };
}

function agentFixture(state) {
  const f = fixture();
  f.respond = (path, method) => {
    if (method !== 'POST' || !path.endsWith('/messages')) return;
    if (state === 'offline') throw new HttpFailure(503);
    if (state === 'delivered') return { delivered: 'yes' };
    const id = f.calls.at(-1).opId;
    const receipt = { delivered: 'later', undelivered: { id, computer: 'Computer', state, text: 'Review' } };
    assert.equal(heldReceipt202(JSON.stringify(receipt), id), 'held');
    return receipt;
  };
  return f;
}

function assertSinglePost(f) {
  const writes = f.writes();
  assert.equal(writes.length, 1, 'a held or failed operation must not be submitted twice');
  assert.match(writes[0].path, /\/messages$/);
  assert.ok(writes[0].opId);
  assert.equal(JSON.parse(writes[0].body).client_msg_id, writes[0].opId);
}

for (const state of ['waiting', 'failed']) {
  const wording = state === 'waiting' ? /queued|waiting|kept|pending/i : /failed|could not|couldn.t|not delivered|needs attention/i;
  test(`B46 SendAgentTask Intent reports manager-held ${state} separately from delivery`, async () => {
    const f = agentFixture(state);
    const { result } = await f.run('SendAgentTask');
    assertSinglePost(f);
    assert.equal(result.status, state === 'waiting' ? 'queued' : 'needs_screen', result.summary);
    assert.match(result.summary, wording);
    assert.doesNotMatch(result.summary, /\bsent to\b/i);
    assert.equal(routes.parseXiaoYiUri(result.deepLinkUri)?.session, 's1');
  });

  test(`B46 A2A reports manager-held ${state} to the owner without a false sent receipt`, async () => {
    const f = agentFixture(state);
    const { artifacts, state: outcome } = await execute(f, 'Send to agent: Review');
    assertSinglePost(f);
    assert.equal(artifacts.length, 1);
    const receipt = artifacts[0];
    assert.match(receipt.parts[0].text, wording);
    assert.doesNotMatch(receipt.parts[0].text, /\bsent to\b/i);
    assert.equal(routes.parseXiaoYiUri(receipt.metadata.deepLinkUri)?.session, 's1');
    assert.equal(receipt.metadata.delivery, state);
    assert.notEqual(outcome, State.COMPLETED);
  });
}

test('B46 a delivered reply, an offline send and an unpaired user remain distinguishable', async () => {
  const sent = agentFixture('delivered');
  const { result } = await sent.run('SendAgentTask');
  assert.equal(result.status, 'ok');
  assert.match(result.summary, /sent to/i);
  assertSinglePost(sent);
  const offline = agentFixture('offline');
  assert.equal((await offline.run('SendAgentTask')).result.status, 'error');
  assertSinglePost(offline);
  const unpaired = fixture();
  unpaired.store.delete('profiles');
  assert.equal((await unpaired.run('SendAgentTask')).result.status, 'auth_required');
  assert.deepEqual(unpaired.writes(), []);
});

test('B46 pending, unknown and mismatched write receipts are never a successful send', async () => {
  for (const [response, expected] of [
    [{ state: 'pending' }, 'pending'],
    [{ delivered: 'unknown' }, 'unknown'],
    [{ delivered: 'later', undelivered: { id: 'unrelated', computer: 'Computer', state: 'waiting' } }, 'unknown'],
    [{ delivered: 'unrecognized' }, 'unknown'],
    [Object.assign(new HttpFailure(202), { resultPending: true, resultUnknown: true }), 'pending'],
    [Object.assign(new HttpFailure(0), { resultUnknown: true }), 'unknown']
  ]) {
    const f = fixture();
    f.respond = (path, method) => {
      if (method !== 'POST' || !path.endsWith('/messages')) return;
      if (response instanceof Error) throw response;
      return response;
    };
    const { result } = await f.run('SendAgentTask');
    assertSinglePost(f);
    assert.equal(result.status, expected, result.summary);
    assert.match(result.summary, expected === 'pending' ? /processing/i : /unconfirmed/i);
    assert.equal(routes.parseXiaoYiUri(result.deepLinkUri)?.session, 's1');
  }
});

test('B46 a held Assistant question cannot consume an unrelated answer or trigger a second send', async () => {
  const f = agentFixture('waiting');
  const { result } = await f.run('AskPersona');
  assertSinglePost(f);
  assert.equal(f.writes()[0].receiptTarget, 'assistant');
  assert.equal(result.status, 'queued', result.summary);
  assert.match(result.summary, /queued/i);
  assert.ok(!f.calls.some(c => c.path.includes('after_seq')));
  assert.equal(routes.parseXiaoYiUri(result.deepLinkUri)?.session, 'main');
});

for (const state of ['waiting', 'failed']) {
  test(`B46 Assistant receipt without computer is classified as ${state} when Hub KeptMessage fields are present`, async () => {
    const f = fixture();
    const at = '2026-12-28T07:50:00Z';
    f.respond = (path, method) => {
      if (method !== 'POST' || !path.endsWith('/messages')) return;
      const id = f.calls.at(-1).opId;
      const receipt = { delivered: 'later', undelivered: { id, state, text: 'Question', at } };
      assert.equal(heldReceipt202(JSON.stringify(receipt), id, 'agent'), 'pending');
      assert.equal(heldReceipt202(JSON.stringify(receipt), id, 'assistant'), 'held');
      return receipt;
    };
    const { result } = await f.run('AskPersona');
    assertSinglePost(f);
    assert.equal(f.writes()[0].receiptTarget, 'assistant');
    assert.equal(result.status, state === 'waiting' ? 'queued' : 'needs_screen', result.summary);
    assert.doesNotMatch(result.summary, /\bsent to\b|processing/i);
    assert.ok(!f.calls.some(c => c.path.includes('after_seq')));

    const share = await f.hub.sendShareMessage('Note', 'home', 'personal', '', '', 'share-' + state);
    assert.equal(share.delivery, state);
    assert.equal(f.writes().at(-1).receiptTarget, 'assistant');
  });
}

test('B46 bare Assistant delivered:later without custody proof stays unconfirmed', async () => {
  const f = fixture();
  f.respond = (path, method) => {
    if (method !== 'POST' || !path.endsWith('/messages')) return;
    const id = f.calls.at(-1).opId;
    const receipt = { delivered: 'later', undelivered: { id, state: 'waiting' } };
    assert.equal(heldReceipt202(JSON.stringify(receipt), id, 'assistant'), 'pending');
    return receipt;
  };
  const { result } = await f.run('AskPersona');
  assertSinglePost(f);
  assert.equal(result.status, 'unknown', result.summary);
  assert.doesNotMatch(result.summary, /\bqueued\b|\bsent to\b/i);
});

test('B46 a confirmed share keeps an uncertain receipt associated with the original send', async () => {
  const f = fixture();
  f.respond = path => path.endsWith('/messages') ? { delivered: 'unknown' } : undefined;
  const result = await f.hub.sendShareMessage('Review', 'home', 'personal', 'm1', 's1', 'original-share');
  assertSinglePost(f);
  assert.equal(f.writes()[0].opId, 'original-share');
  assert.equal(result.delivery, 'unknown');
});

function owner(seq, client_msg_id, text) {
  return { id: String(seq), seq, client_msg_id, kind: 'text', role: 'user', text };
}

function reply(seq, text) {
  return { id: String(seq), seq, assistant_round: 'round-' + seq, kind: 'text', role: 'assistant', text };
}

function dialogue(onPage, onStatus = () => 'idle') {
  const f = fixture();
  f.rows.interactions = [];
  f.respond = (path, method) => {
    if (method === 'POST' && path.endsWith('/messages')) return { delivered: 'yes' };
    if (path.includes('/items?')) {
      const after = new URL(path, 'https://example.com').searchParams.get('after_seq');
      if (after === null) return { items: [owner(10, 'previous', 'Earlier')], to_seq: 10 };
      return onPage(Number(after), f.writes()[0].opId);
    }
    if (path === '/api/v1/sessions') return { sessions: [{ machine_id: 'm1', id: 'main', state: onStatus() }] };
  };
  return f;
}

test('B46 AskPersona clips both sides of the matching owner echo, including voice progress', async () => {
  const f = dialogue((_after, op) => ({ to_seq: 15, items: [
    reply(11, 'previous answer'), owner(12, op, 'Question'), reply(13, 'my answer'),
    owner(14, 'other-device', 'Question'), reply(15, 'other answer')
  ] }));
  const progress = [];
  const result = await f.hub.askPersona('Question', { onProgress: (text, done) => progress.push({ text, done }) });
  assertSinglePost(f);
  assert.equal(result.answer, 'my answer');
  assert.equal(result.pending, false);
  assert.ok(progress.length > 0);
  assert.ok(progress.every(item => item.text === 'my answer'));
  assert.equal(progress.at(-1).done, true);
});

test('B46 AskPersona follows to_seq while more_after remains and never finishes on a partial page', async () => {
  const seen = [];
  const f = dialogue((after, op) => {
    seen.push(after);
    if (after === 10) return { items: [owner(11, op, 'Question'), reply(12, 'part one')], to_seq: 14, more_after: true };
    return { items: [reply(15, 'part two')], to_seq: 15, more_after: false };
  });
  const result = await f.hub.askPersona('Question');
  assertSinglePost(f);
  // Forward paging (10 -> 14) followed by authoritative idle tail reconciliation (10 -> 14).
  assert.deepEqual(seen, [10, 14, 10, 14]);
  assert.equal(result.answer, 'part one\n\npart two');
  assert.equal(result.pending, false);
});

test('B46 AskPersona honors covered but invisible baseline lines and empty Go item slices', async () => {
  for (const items of [null, [owner(3, 'old', 'Old')]]) {
    const observed = [];
    const f = dialogue((after, op) => {
      observed.push(after);
      return { items: [owner(11, op, 'Question'), reply(12, 'answer')], to_seq: 12, history: 'original' };
    });
    const respond = f.respond;
    f.respond = (path, method) => path.includes('/items?') && !path.includes('after_seq')
      ? { items, to_seq: 10, history: 'original' } : respond(path, method);
    const { result } = await f.execute('AskPersona', { question: 'Question' });
    // Initial poll from covered baseline 10, then authoritative idle reconciliation from echoSeq - 1 (10).
    assert.deepEqual(observed, [10, 10]);
    assert.equal(result.status, 'ok');
    assert.equal(result.summary, 'answer');
    assertSinglePost(f);
  }
});

test('B46 AskPersona withholds replies across a page gap, reset, withdrawn input or stale page', async () => {
  for (const mode of ['gap', 'history', 'withdrawn', 'stale', 'no-advance']) {
    const progress = [];
    const f = dialogue((_after, op) => ({
      items: [{ ...owner(12, op, 'Question'), withdrawn: mode === 'withdrawn' }, reply(13, 'outside')],
      history: mode === 'history' ? 'replacement' : 'first', from_seq: mode === 'gap' ? 11 : 10,
      to_seq: mode === 'no-advance' ? 10 : 13, more_after: mode === 'no-advance', stale: mode === 'stale'
    }));
    const respond = f.respond;
    f.respond = (path, method) => path.includes('/items?') && !path.includes('after_seq')
      ? { items: [], to_seq: 10, history: 'first' } : respond(path, method);
    const result = await f.hub.askPersona('Question', { onProgress: (text, done) => progress.push({ text, done }) });
    assertSinglePost(f);
    assert.equal(result.pending, true, mode);
    assert.equal(result.answer, '', mode);
    assert.deepEqual(progress, [], mode);
  }
});

test('B46 legacy polling never emits a delayed previous answer before matching the submitted echo', async t => {
  for (const sessionPresent of [true, false]) {
    let now = Date.now();
    t.mock.method(Date, 'now', () => now);
    const f = fixture();
    f.rows.interactions = [];
    f.respond = (path, method) => {
      if (method === 'POST' && path.endsWith('/messages')) return { delivered: 'yes' };
      if (path.includes('/items?')) {
        if (!path.includes('after_seq')) return { items: [{ id: '1', seq: 1, role: 'user', kind: 'text', text: 'Earlier' }] };
        now += 200;
        return { items: [{ id: '2', seq: 2, role: 'assistant', kind: 'text', text: 'Delayed prior answer' }] };
      }
      if (path === '/api/v1/sessions') return { sessions: sessionPresent ? [{ machine_id: 'm1', id: 'main', state: 'idle' }] : [] };
    };
    const progress = [];
    const result = await f.hub.askPersona('Current question', {
      timeoutMs: 100, onProgress: (text, done) => progress.push({ text, done })
    });
    assertSinglePost(f);
    assert.equal(result.answer, '', `sessionPresent=${sessionPresent}`);
    assert.equal(result.pending, true, `sessionPresent=${sessionPresent}`);
    assert.deepEqual(progress, [], `sessionPresent=${sessionPresent}`);
  }

  const correlated = fixture();
  correlated.rows.interactions = [];
  correlated.respond = (path, method) => {
    if (method === 'POST' && path.endsWith('/messages')) return { delivered: 'yes' };
    if (path.includes('/items?')) {
      if (!path.includes('after_seq')) return { items: [{ id: '1', seq: 1, role: 'user', kind: 'text', text: 'Earlier' }] };
      return { items: [
        { id: '2', seq: 2, role: 'assistant', kind: 'text', text: 'Delayed prior answer' },
        { id: '3', seq: 3, role: 'user', kind: 'text', text: 'Current question' },
        { id: '4', seq: 4, role: 'assistant', kind: 'text', text: 'Correlated reply' }
      ] };
    }
    if (path === '/api/v1/sessions') return { sessions: [{ machine_id: 'm1', id: 'main', state: 'idle' }] };
  };
  const progress = [];
  const res = await correlated.hub.askPersona('Current question', {
    onProgress: (text, done) => progress.push({ text, done })
  });
  assertSinglePost(correlated);
  assert.equal(res.answer, 'Correlated reply');
  assert.equal(res.pending, false);
  assert.ok(progress.every(item => item.text === 'Correlated reply'));
});

test('B46 failed polling after a committed question returns pending without posting again', async () => {
  const f = dialogue(() => { throw new HttpFailure(503); });
  const { result } = await f.run('AskPersona');
  assertSinglePost(f);
  assert.equal(result.status, 'pending', result.summary);
  assert.match(result.summary, /not final/i);
});

test('B46 A2A keeps a partial turn open when the session status cannot be verified', async () => {
  const f = dialogue((_after, op) => ({ items: [owner(11, op, 'Question'), reply(12, 'partial')], to_seq: 12 }),
    () => { throw new HttpFailure(503); });
  const { state, artifacts } = await execute(f, 'Question');
  assertSinglePost(f);
  assert.equal(state, State.INPUT_REQUIRED);
  assert.match(artifacts.at(-1).parts[0].text, /not final/i);
});

for (const reason of ['working', 'offline']) {
  test(`B46 AskPersona keeps partial text pending when status is ${reason} at deadline`, async t => {
    let now = Date.now();
    t.mock.method(Date, 'now', () => now);
    const f = dialogue((_after, op) => ({ items: [owner(11, op, 'Question'), reply(12, 'progress')], to_seq: 12 }), () => {
      now += 200;
      if (reason === 'offline') throw new HttpFailure(503);
      return 'working';
    });
    const progress = [];
    const result = await f.hub.askPersona('Question', {
      timeoutMs: 100, onProgress: (text, done) => progress.push({ text, done })
    });
    assertSinglePost(f);
    assert.equal(result.pending, true, JSON.stringify(progress));
    assert.ok(!progress.some(p => p.done), 'the final flag must not be inferred from nonempty text');
  });
}

const cjk = '\u8ba1';
const exactLimit = cjk.repeat(1813) + '123456';
for (const [label, content] of [
  ['1900 CJK characters', cjk.repeat(1900)],
  ['one encoded byte beyond the route budget', exactLimit + '7']
]) {
  test(`B47 QuickVoiceCapture never reports a ready draft with missing text for ${label}`, async () => {
    const f = fixture();
    const { result } = await f.execute('QuickVoiceCapture', { target: 'draft', content });
    assert.deepEqual(f.writes(), []);
    assert.equal(result.status, 'needs_screen',
      'draft reported as ' + result.status + ' with ' + routes.parseXiaoYiUri(result.deepLinkUri)?.text.length + ' characters retained');
    assert.ok(result.summary.length > 0);
    assert.doesNotMatch(result.summary, /draft prepared/i);
    assert.ok(!result.deepLinkUri || !routes.parseXiaoYiUri(result.deepLinkUri)?.text);
  });

  test(`B47 A2A does not complete a lossy voice draft for ${label}`, async () => {
    const f = fixture();
    const { state, artifacts } = await execute(f, 'Save draft: ' + content);
    assert.deepEqual(f.writes(), []);
    assert.equal(state, State.REJECTED,
      'A2A returned ' + state + ' with ' + routes.parseXiaoYiUri(artifacts.at(-1)?.metadata?.deepLinkUri)?.text.length + ' characters retained');
    assert.ok(artifacts.some(artifact => artifact.name === 'persona_voice_capture_blocked'));
    assert.ok(!artifacts.some(artifact => artifact.name === 'persona_voice_capture'));
  });
}

test('B47 valid drafts round-trip through the real selection, encoder and parser, including 16384 exactly', async () => {
  for (const content of [exactLimit, 'q'.repeat(2000), '\u{1f4dd}'.repeat(1000), '+&=%/?']) {
    const f = fixture();
    const { result } = await f.execute('QuickVoiceCapture', { target: 'draft', content });
    assert.equal(result.status, 'ok');
    const route = routes.parseXiaoYiUri(result.deepLinkUri);
    assert.equal(route?.dest, 'share');
    assert.equal(route?.profile, 'home');
    assert.equal(route?.manager, 'personal');
    assert.equal(route?.text, content);
    if (content === exactLimit) assert.equal(result.deepLinkUri.length, 16384);
    assert.deepEqual(f.writes(), []);
  }
  const f = fixture();
  const { state, artifacts } = await execute(f, 'Save draft: ' + exactLimit);
  assert.equal(state, State.COMPLETED);
  assert.equal(routes.parseXiaoYiUri(artifacts.at(-1).metadata.deepLinkUri).text, exactLimit);
  assert.deepEqual(f.writes(), []);
});

test('B47 draft transport preserves dictation line breaks and spacing independently of the spoken summary', async () => {
  const f = fixture();
  const content = 'First line\n  +&=%/?';
  const { result } = await f.execute('QuickVoiceCapture', { target: 'draft', content });
  assert.equal(result.status, 'ok');
  assert.equal(routes.parseXiaoYiUri(result.deepLinkUri)?.text, content);
  assert.deepEqual(f.writes(), []);
});

test('B47 a draft receipt tells the user to open Persona without reading out the note as sent', async () => {
  const f = fixture();
  const content = 'Remember the overnight train';
  const { result } = await f.execute('QuickVoiceCapture', { target: 'draft', content });
  assert.equal(routes.parseXiaoYiUri(result.deepLinkUri)?.text, content);
  assert.match(result.summary, /open persona/i);
  assert.ok(!result.summary.includes(content));
  assert.deepEqual(f.writes(), []);
});

test('B47 the encoded route accounts for the actual workspace and manager identifiers', async () => {
  const f = fixture();
  const id = 'workspace-' + 'q'.repeat(40);
  const manager = 'work';
  f.store.set('profiles', JSON.stringify({ active: id, profiles: [{ id, manager, baseUrl: 'https://example.com' }] }));
  const { result } = await f.execute('QuickVoiceCapture', { target: 'draft', content: exactLimit });
  assert.equal(result.status, 'needs_screen');
  assert.match(result.summary, /too long/i);
  assert.equal(result.deepLinkUri, '');
  assert.deepEqual(f.writes(), []);
});

test('B47 a disconnected, locked or invalid capture never reports a successful draft', async () => {
  for (const [mode, expected] of [['unpaired', 'auth_required'], ['locked', 'needs_screen'], ['invalid', 'needs_screen']]) {
    const f = fixture();
    if (mode === 'unpaired') f.store.delete('profiles');
    if (mode === 'locked') f.locked = true;
    const content = mode === 'invalid' ? 'q'.repeat(2001) : 'Review';
    const { result } = await f.execute('QuickVoiceCapture', { target: 'draft', content });
    assert.equal(result.status, expected);
    assert.ok(!result.deepLinkUri || !routes.parseXiaoYiUri(result.deepLinkUri)?.text);
    assert.deepEqual(f.writes(), []);
  }
});

test('B47 A2A rejects an oversized draft instead of treating it as an empty follow-up prompt', async () => {
  const f = fixture();
  const { state } = await execute(f, 'Save draft: ' + 'x'.repeat(2001));
  assert.equal(state, State.REJECTED);
  assert.deepEqual(f.writes(), []);
});

test('B46 AskPersona reconciles same-seq partial -> final rewrites on idle settlement', async () => {
  let stage = 0;
  const seenAfter = [];
  const f = dialogue((after, op) => {
    seenAfter.push(after);
    // Simulate real sessioncache serveAfterLocked: after_seq=N only returns seq > N.
    const all = [
      owner(11, op, 'Question'),
      reply(12, stage === 0 ? 'Partial streaming draft' : 'Authoritative final answer')
    ];
    return { from_seq: after, to_seq: 12, history: 'h1', items: all.filter(it => it.seq > after) };
  }, () => {
    stage++;
    return stage === 1 ? 'working' : 'idle';
  });
  const progress = [];
  const result = await f.hub.askPersona('Question', { onProgress: (text, done) => progress.push({ text, done }) });
  assertSinglePost(f);
  assert.deepEqual(seenAfter, [10, 12, 10]);
  assert.equal(result.pending, false);
  assert.equal(result.answer, 'Authoritative final answer');
  assert.deepEqual(progress, [
    { text: 'Partial streaming draft', done: false },
    { text: 'Authoritative final answer', done: true }
  ]);
});

test('B46 AskPersona reconciles live in-place streaming rewrites and earlier-seq rewrites past non-text tail', async () => {
  let polls = 0;
  const f = dialogue((after, op) => {
    polls++;
    if (polls === 1) {
      return {
        from_seq: after, to_seq: 13, history: 'h1',
        items: [owner(11, op, 'Question'), reply(12, 'Draft 1'), { id: '13', seq: 13, kind: 'thinking', role: 'assistant', text: 'thought' }]
      };
    }
    if (polls === 2) {
      // Orca-style renewed seq <= cursor returned on after_seq=13 poll.
      return { from_seq: after, to_seq: 13, history: 'h1', items: [reply(12, 'Draft 2')] };
    }
    // Authoritative idle tail reconciliation from echoSeq - 1 (10).
    return {
      from_seq: after, to_seq: 13, history: 'h1',
      items: [owner(11, op, 'Question'), reply(12, 'Final reconciled answer'), { id: '13', seq: 13, kind: 'turn_duration', role: 'assistant', text: '' }]
    };
  }, () => (polls < 2 ? 'working' : 'idle'));
  const progress = [];
  const result = await f.hub.askPersona('Question', { onProgress: (text, done) => progress.push({ text, done }) });
  assertSinglePost(f);
  assert.equal(result.pending, false);
  assert.equal(result.answer, 'Final reconciled answer');
  assert.deepEqual(progress, [
    { text: 'Draft 1', done: false },
    { text: 'Draft 2', done: false },
    { text: 'Final reconciled answer', done: true }
  ]);
});

test('B46 AskPersona reconciles empty-to-nonempty same-seq rewrite on idle settlement', async () => {
  let phase = 0;
  const f = dialogue((after, op) => {
    const all = [owner(11, op, 'Question'), reply(12, phase === 0 ? '' : 'Populated final answer')];
    return { from_seq: after, to_seq: 12, history: 'h1', items: all.filter(it => it.seq > after) };
  }, () => {
    phase++;
    return 'idle';
  });
  const result = await f.hub.askPersona('Question');
  assertSinglePost(f);
  assert.equal(result.pending, false);
  assert.equal(result.answer, 'Populated final answer');
});

function reconstructArtifactText(artifacts, name = 'persona_answer') {
  let text = '';
  for (const art of artifacts) {
    if (art.name !== name) continue;
    const chunk = (art.parts || []).map(p => p.text || '').join('');
    text = art.append ? text + chunk : chunk;
  }
  return text;
}

test('B46 AskPersona clears retracted partial reply on same-seq withdrawal and fails closed on truncated final text', async t => {
  for (const mode of ['withdrawn', 'truncated']) {
    let now = Date.now();
    t.mock.method(Date, 'now', () => now);
    let polls = 0;
    const makeFixture = () => {
      polls = 0;
      return dialogue((after, op) => {
        polls++;
        if (polls === 1) {
          return { from_seq: after, to_seq: 12, history: 'h1', items: [owner(11, op, 'Question'), reply(12, 'Partial text')] };
        }
        now += 200;
        const tail = mode === 'withdrawn'
          ? { ...reply(12, ''), withdrawn: true }
          : { ...reply(12, 'Truncated final…'), full_size: 48000 };
        return { from_seq: after, to_seq: 12, history: 'h1', items: [owner(11, op, 'Question'), tail] };
      }, () => 'idle');
    };

    const f = makeFixture();
    const progress = [];
    const result = await f.hub.askPersona('Question', {
      timeoutMs: 100, onProgress: (text, done) => progress.push({ text, done })
    });
    assertSinglePost(f);
    assert.equal(result.pending, true, mode);
    assert.equal(result.answer, '', mode);
    assert.deepEqual(progress, [
      { text: 'Partial text', done: false },
      { text: '', done: false }
    ], `${mode}: must explicitly retract previously emitted partial progress`);

    // End-to-end A2A verification: retracted text must be overwritten, never left ahead of pending notice.
    now = Date.now();
    const fA2A = makeFixture();
    const { state, artifacts } = await execute(fA2A, 'Question');
    assertSinglePost(fA2A);
    assert.equal(state, State.FAILED, `${mode}: retracted/invalidated answer is unreadable`);
    const finalText = reconstructArtifactText(artifacts, 'persona_answer');
    assert.ok(!finalText.includes('Partial text'), `${mode}: stale partial text leaked into artifact: ${finalText}`);
    assert.match(finalText, /not final/i, `${mode}: expected pending notice in artifact`);
  }
});

test('B46 AskPersona withholds follow-up prompts and retracts streamed text when pendingAsk reconcile fails or loses ownership', async () => {
  for (const mode of ['closed', 'invalid', 'transient']) {
    let polls = 0;
    const makeFixture = () => {
      polls = 0;
      const f = dialogue((after, op) => {
        polls++;
        if (polls === 1) {
          return { from_seq: after, to_seq: 12, history: 'h1', items: [owner(11, op, 'Question'), reply(12, 'Partial before prompt')] };
        }
        if (mode === 'transient') throw new HttpFailure(503);
        if (mode === 'invalid') {
          return { from_seq: after, to_seq: 12, history: 'h1', items: [owner(11, op, 'Question'), { ...reply(12, 'Cut…'), full_size: 48000 }] };
        }
        // Ownership lost: a subsequent user message closed our turn before the interaction.
        return {
          from_seq: after, to_seq: 14, history: 'h1',
          items: [owner(11, op, 'Question'), reply(12, 'Final own text'), owner(13, 'other-device', 'Next'), reply(14, 'Next reply')]
        };
      }, () => 'working');
      f.rows.interactions = [{
        id: 'ix-1', kind: 'question', status: 'open', machine_id: 'm1', session_id: 'main',
        summary: 'Confirm foreign turn?'
      }];
      return f;
    };

    const f = makeFixture();
    const progress = [];
    const result = await f.hub.askPersona('Question', {
      onProgress: (text, done) => progress.push({ text, done })
    });
    assertSinglePost(f);
    assert.equal(result.pending, true, mode);
    assert.equal(result.askUserPrompt, '', `${mode}: must not expose follow-up prompt after failed/closed reconcile`);
    assert.equal(result.answer, '', `${mode}: must clear stale partial answer`);
    assert.deepEqual(progress, [
      { text: 'Partial before prompt', done: false },
      { text: '', done: false }
    ], `${mode}: must retract streamed partial text`);

    const fA2A = makeFixture();
    const { state, artifacts } = await execute(fA2A, 'Question');
    assertSinglePost(fA2A);
    assert.equal(state, State.FAILED, mode);
    assert.ok(!artifacts.some(a => a.name === 'persona_input_required'), `${mode}: must not emit ask_user artifact`);
    const finalText = reconstructArtifactText(artifacts, 'persona_answer');
    assert.ok(!finalText.includes('Partial before prompt'), `${mode}: retracted text leaked into A2A artifact`);
  }
});

test('B46 AskPersona shares deadline and MAX_ASK_PAGES budget with reconcileReplyTail (zero post-timeout calls)', async t => {
  // 1. Deadline exhausted before idle reconciliation -> zero reconcile /items call after deadline.
  {
    let now = Date.now();
    t.mock.method(Date, 'now', () => now);
    const seenAfter = [];
    const f = dialogue((after, op) => {
      seenAfter.push(after);
      return { from_seq: after, to_seq: 12, history: 'h1', items: [owner(11, op, 'Question'), reply(12, 'Partial')] };
    }, () => {
      now += 200; // Deadline expires right as /sessions reports idle.
      return 'idle';
    });
    const result = await f.hub.askPersona('Question', { timeoutMs: 100 });
    assertSinglePost(f);
    assert.deepEqual(seenAfter, [10], 'must not issue a reconcile read after deadline expires');
    assert.equal(result.pending, true);
    assert.equal(result.answer, '', 'unverified draft must be cleared when idle reconciliation cannot complete');
  }

  // 2. Total /items?after_seq= calls across polling + reconciliation never exceed MAX_ASK_PAGES (48).
  {
    let afterCalls = 0;
    const f = dialogue((after, op) => {
      afterCalls++;
      // Return 47 working pages with no progress, then page 48 echoes + partial, then idle triggers reconcile with 0 budget left.
      if (afterCalls < 48) {
        return { from_seq: after, to_seq: 10, history: 'h1', items: [] };
      }
      return { from_seq: after, to_seq: 12, history: 'h1', items: [owner(11, op, 'Question'), reply(12, 'Partial at page 48')] };
    }, () => 'idle');
    const result = await f.hub.askPersona('Question');
    assertSinglePost(f);
    assert.equal(afterCalls, 48, 'polling + reconcile must share MAX_ASK_PAGES=48 cap');
    assert.equal(result.pending, true);
  }

  // 3. Deadline expired during /items or /interactions suppresses /interactions and /sessions HTTP calls.
  for (const expireAt of ['items', 'interactions']) {
    let now = Date.now();
    t.mock.method(Date, 'now', () => now);
    const f = fixture();
    f.rows.interactions = [];
    let interCalls = 0;
    let sessionCalls = 0;
    f.respond = (path, method) => {
      if (method === 'POST' && path.endsWith('/messages')) return { delivered: 'yes' };
      if (path.includes('/items?')) {
        const after = new URL(path, 'https://example.com').searchParams.get('after_seq');
        if (after === null) return { items: [owner(10, 'prev', 'Earlier')], to_seq: 10 };
        if (expireAt === 'items') now += 200;
        return { from_seq: Number(after), to_seq: 12, history: 'h1', items: [owner(11, f.writes()[0].opId, 'Question'), reply(12, 'Partial')] };
      }
      if (path === '/api/v1/interactions') {
        interCalls++;
        if (expireAt === 'interactions') now += 200;
        return { interactions: [] };
      }
      if (path === '/api/v1/sessions') {
        sessionCalls++;
        return { sessions: [{ machine_id: 'm1', id: 'main', state: 'idle' }] };
      }
    };
    const result = await f.hub.askPersona('Question', { timeoutMs: 100 });
    assertSinglePost(f);
    assert.equal(result.pending, true, expireAt);
    if (expireAt === 'items') {
      assert.equal(interCalls, 0, 'must not call /interactions after deadline expires during /items');
      assert.equal(sessionCalls, 0, 'must not call /sessions after deadline expires during /items');
    } else {
      assert.equal(interCalls, 1);
      assert.equal(sessionCalls, 0, 'must not call /sessions after deadline expires during /interactions');
    }
  }
});

test('B46 A2A unchanged final progress preserves visible answer with zero retraction and single terminal chunk', async () => {
  // 1. Direct unchanged final progress (`Visible`, false -> `Visible`, true) in normal completion.
  {
    const f = dialogue((after, op) => ({
      from_seq: after, to_seq: 12, history: 'h1',
      items: [owner(11, op, 'Question'), reply(12, 'Visible')]
    }), () => 'idle');
    const { state, artifacts } = await execute(f, 'Question');
    assertSinglePost(f);
    assert.equal(state, State.COMPLETED);
    const answerArts = artifacts.filter(a => a.name === 'persona_answer');
    assert.ok(!answerArts.some(a => a.append === false && (a.parts || []).every(p => !p.text)),
      `unexpected empty retraction artifact: ${JSON.stringify(answerArts)}`);
    assert.equal(answerArts.filter(a => a.lastChunk).length, 1,
      `expected exactly one terminal chunk, got: ${JSON.stringify(answerArts)}`);
    assert.equal(reconstructArtifactText(artifacts, 'persona_answer'), 'Visible');
  }

  // 2. Unchanged final progress before a valid follow-up prompt preserves visible answer and emits ask_user.
  {
    const f = dialogue((after, op) => ({
      from_seq: after, to_seq: 12, history: 'h1',
      items: [owner(11, op, 'Question'), reply(12, 'Visible before prompt')]
    }), () => 'working');
    f.rows.interactions = [{
      id: 'ix-valid', kind: 'question', status: 'open', machine_id: 'm1', session_id: 'main',
      summary: 'Choose option A or B?'
    }];
    const { state, artifacts } = await execute(f, 'Question');
    assertSinglePost(f);
    assert.equal(state, State.INPUT_REQUIRED);
    const answerArts = artifacts.filter(a => a.name === 'persona_answer');
    assert.ok(!answerArts.some(a => a.append === false && (a.parts || []).every(p => !p.text)),
      `unexpected empty retraction artifact before prompt: ${JSON.stringify(answerArts)}`);
    assert.equal(answerArts.filter(a => a.lastChunk).length, 1);
    assert.equal(reconstructArtifactText(artifacts, 'persona_answer'), 'Visible before prompt');
    assert.equal(reconstructArtifactText(artifacts, 'persona_input_required'), 'Choose option A or B?');
  }
});

test('B46 AskPersona retracts streamed draft on invalid normal poll (withdrawn echo / truncated renewal) and more_after withdrawal + 503', async () => {
  for (const mode of ['withdrawn-echo', 'truncated-renewal', 'more-after-withdraw-503']) {
    let polls = 0;
    const makeFixture = () => {
      polls = 0;
      return dialogue((after, op) => {
        polls++;
        if (polls === 1) {
          return { from_seq: after, to_seq: 12, history: 'h1', items: [owner(11, op, 'Question'), reply(12, 'Streamed draft')] };
        }
        if (mode === 'withdrawn-echo') {
          return { from_seq: after, to_seq: 12, history: 'h1', items: [{ ...owner(11, op, 'Question'), withdrawn: true }] };
        }
        if (mode === 'truncated-renewal') {
          return { from_seq: after, to_seq: 12, history: 'h1', items: [{ ...reply(12, 'Cut…'), full_size: 48000 }] };
        }
        // more-after-withdraw-503: page 2 withdraws seq 12 with more_after=true, page 3 throws HTTP 503.
        if (polls === 2) {
          return { from_seq: after, to_seq: 13, history: 'h1', more_after: true, items: [{ ...reply(12, ''), withdrawn: true }] };
        }
        throw new HttpFailure(503);
      }, () => 'working');
    };

    const f = makeFixture();
    const progress = [];
    const result = await f.hub.askPersona('Question', {
      onProgress: (text, done) => progress.push({ text, done })
    });
    assertSinglePost(f);
    assert.equal(result.pending, true, mode);
    assert.equal(result.answer, '', `${mode}: stale draft must be cleared`);
    assert.deepEqual(progress, [
      { text: 'Streamed draft', done: false },
      { text: '', done: false }
    ], `${mode}: must explicitly retract streamed draft`);

    const fA2A = makeFixture();
    const { state, artifacts } = await execute(fA2A, 'Question');
    assertSinglePost(fA2A);
    assert.equal(state, State.FAILED, mode);
    const finalText = reconstructArtifactText(artifacts, 'persona_answer');
    assert.ok(!finalText.includes('Streamed draft'), `${mode}: stale draft leaked into A2A artifact: ${finalText}`);
    assert.match(finalText, /not final/i, mode);
  }
});

test('B46 AskPersona retracts stale streamed text on partial withdrawal + 503 during normal polling and idle/closed reconciliation', async () => {
  // 1. Streamed 'A' -> more_after=true withdraws A, adds B -> HTTP 503.
  // 2. Streamed 'A\n\nB' -> more_after=true withdraws A, keeps B -> HTTP 503.
  for (const mode of ['replace-a-with-b', 'withdraw-a-keep-b']) {
    let polls = 0;
    const makeFixture = () => {
      polls = 0;
      return dialogue((after, op) => {
        polls++;
        if (polls === 1) {
          const init = mode === 'replace-a-with-b'
            ? [owner(11, op, 'Question'), reply(12, 'Draft A')]
            : [owner(11, op, 'Question'), reply(12, 'Draft A'), reply(13, 'Keep B')];
          return { from_seq: after, to_seq: mode === 'replace-a-with-b' ? 12 : 13, history: 'h1', items: init };
        }
        if (polls === 2) {
          const items = mode === 'replace-a-with-b'
            ? [{ ...reply(12, ''), withdrawn: true }, reply(13, 'Replacement B')]
            : [{ ...reply(12, ''), withdrawn: true }];
          return { from_seq: after, to_seq: 14, history: 'h1', more_after: true, items };
        }
        throw new HttpFailure(503);
      }, () => 'working');
    };

    const f = makeFixture();
    const progress = [];
    const result = await f.hub.askPersona('Question', {
      onProgress: (text, done) => progress.push({ text, done })
    });
    assertSinglePost(f);
    assert.equal(result.pending, true, mode);
    assert.equal(result.answer, '', `${mode}: withdrawn text must not remain in pending answer`);
    assert.equal(progress.at(-1)?.text, '', `${mode}: must explicitly retract streamed text`);
    assert.equal(progress.at(-1)?.done, false, mode);

    const fA2A = makeFixture();
    const { state, artifacts } = await execute(fA2A, 'Question');
    assertSinglePost(fA2A);
    assert.equal(state, State.FAILED, mode);
    const finalText = reconstructArtifactText(artifacts, 'persona_answer');
    assert.ok(!finalText.includes('Draft A'), `${mode}: withdrawn Draft A leaked into A2A artifact: ${finalText}`);
    assert.match(finalText, /not final/i, mode);
  }

  // 3. Streamed 'Draft' -> idle or closed-turn reconciliation stages a withdrawal on more_after=true -> HTTP 503.
  for (const trigger of ['idle', 'closed']) {
    let polls = 0;
    const makeFixture = () => {
      polls = 0;
      return dialogue((after, op) => {
        polls++;
        if (polls === 1) {
          const items = trigger === 'closed'
            ? [owner(11, op, 'Question'), reply(12, 'Draft to withdraw'), owner(13, 'other-device', 'Next')]
            : [owner(11, op, 'Question'), reply(12, 'Draft to withdraw')];
          return { from_seq: after, to_seq: trigger === 'closed' ? 13 : 12, history: 'h1', items };
        }
        if (polls === 2) {
          // Reconcile page 1 (more_after=true) withdraws seq 12.
          return {
            from_seq: after, to_seq: 12, history: 'h1', more_after: true,
            items: [owner(11, op, 'Question'), { ...reply(12, ''), withdrawn: true }]
          };
        }
        throw new HttpFailure(503);
      }, () => (trigger === 'idle' ? 'idle' : 'working'));
    };

    const f = makeFixture();
    const progress = [];
    const result = await f.hub.askPersona('Question', {
      onProgress: (text, done) => progress.push({ text, done })
    });
    assertSinglePost(f);
    assert.equal(result.pending, true, trigger);
    assert.equal(result.answer, '', `${trigger}: unverified/withdrawn draft must be cleared on reconcile 503`);
    assert.deepEqual(progress, [
      { text: 'Draft to withdraw', done: false },
      { text: '', done: false }
    ], `${trigger}: must retract streamed draft on failed reconcile`);

    const fA2A = makeFixture();
    const { state, artifacts } = await execute(fA2A, 'Question');
    assertSinglePost(fA2A);
    assert.equal(state, State.FAILED, trigger);
    const finalText = reconstructArtifactText(artifacts, 'persona_answer');
    assert.ok(!finalText.includes('Draft to withdraw'), `${trigger}: draft leaked into A2A artifact: ${finalText}`);
    assert.match(finalText, /not final/i, trigger);
  }
});

test('B46 AskPersona reconciles rewritten assistant text when a subsequent user input closes the turn', async () => {
  let polls = 0;
  const f = dialogue((after, op) => {
    polls++;
    if (polls === 1) {
      return { from_seq: after, to_seq: 12, history: 'h1', items: [owner(11, op, 'Question'), reply(12, 'Partial before next turn')] };
    }
    if (polls === 2) {
      return { from_seq: after, to_seq: 14, history: 'h1', items: [owner(13, 'other-device', 'Next'), reply(14, 'Next answer')] };
    }
    return {
      from_seq: after, to_seq: 14, history: 'h1',
      items: [owner(11, op, 'Question'), reply(12, 'Final before next turn'), owner(13, 'other-device', 'Next'), reply(14, 'Next answer')]
    };
  }, () => 'working');
  const result = await f.hub.askPersona('Question');
  assertSinglePost(f);
  assert.equal(result.pending, false);
  assert.equal(result.answer, 'Final before next turn');
});
