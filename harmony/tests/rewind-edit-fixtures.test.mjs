import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'persona-rewind-edit:transport') return { url: specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('/SessionRevision.ets')) {
      if (specifier === './ClientModel') return { url: 'persona-rewind-edit:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'persona-rewind-edit:repository', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'persona-rewind-edit:transport', shortCircuit: true };
      if (specifier === '@kit.ArkTS') return { url: 'persona-rewind-edit:arkts', shortCircuit: true };
      if (specifier === '../core/SessionRevision')
        return { url: new URL('../core/SessionRevision.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/RewindEdit')
        return { url: new URL('../core/RewindEdit.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/RewindPoints')
        return { url: new URL('../core/RewindPoints.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-rewind-edit:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'persona-rewind-edit:repository') return {
      format: 'module', source: 'export class HubRepository {}\nexport const segment = encodeURIComponent;', shortCircuit: true
    };
    if (url === 'persona-rewind-edit:transport') return {
      format: 'module', source: `export class HttpFailure extends Error {
        constructor(status, code, resultUnknown = false, resultPending = false) {
          super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending;
        }
      }`, shortCircuit: true
    };
    if (url === 'persona-rewind-edit:arkts') return {
      format: 'module', source: `let seq = 0; export const util = {
        generateRandomUUID() { seq++; return 'uuid-' + seq; },
        Base64Helper: class { decodeSync(raw) { return Buffer.from(raw, 'base64'); } },
        TextDecoder: { create: () => ({ decodeToString: data => data.toString('utf8') }) }
      };`, shortCircuit: true
    };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    if (url.endsWith('.ts')) {
      return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { parseTailBranches } = await import('../entry/src/main/ets/core/RewindEdit.ts');
const { HttpFailure } = await import('persona-rewind-edit:transport');

function loadEligibilityFixture() {
  const base = JSON.parse(
    readFileSync(new URL('../../spec/fixtures/rewind-edit/eligibility.json', import.meta.url), 'utf8')
  );
  const overlay = JSON.parse(
    readFileSync(new URL('../../spec/fixtures/rewind-edit/assistant-offline/eligibility.json', import.meta.url), 'utf8')
  );
  const byName = new Map(overlay.cases.map((c) => [c.name, c]));
  const cases = base.cases.map((c) => byName.get(c.name) ?? c);
  for (const c of overlay.cases) {
    if (!base.cases.some((b) => b.name === c.name)) cases.push(c);
  }
  return { version: base.version, cases };
}

const eligibilityFixture = loadEligibilityFixture();
const branchViewFixture = JSON.parse(
  readFileSync(new URL('../../spec/fixtures/rewind-edit/branch_view.json', import.meta.url), 'utf8')
);

const afterLocalIO = () => new Promise((resolve) => setImmediate(resolve));

function createHarness(options = {}) {
  const views = options.views ?? new Map();
  const calls = [];
  const settleDelays = [];
  const sessionRow = options.sessionRow || ResourceRow.from({
    id: 'conv-1',
    session_id: 'conv-1',
    machine_id: 'm1',
    manager: 'personal',
    title: 'Assistant',
    state: 'idle',
    status: 'idle',
    agent: 'claude',
    assistant: true,
    capabilities: { read: true, send: true, rewind: true, rewind_code: false, edit_in_place: true },
    ...(options.session || {})
  }, options.rowKind || 'session');
  const conversationRow = options.conversation ? ResourceRow.from(options.conversation, 'conversation') : undefined;
  const selected = options.selected || (options.rowKind === 'conversation' && conversationRow ? conversationRow : sessionRow);

  const repository = {
    mutations: options.mutations,
    async call(path, method = 'GET', body = {}, op = '', admit, _completedAsAck, _acknowledged, _emptyRequest, _bytes, _headers, _timeout, prepare) {
      if (method !== 'GET' && options.mutations) {
        const record = await options.mutations.begin(path, method, JSON.stringify(body), op);
        try {
          if (prepare) {
            let prepared = false;
            try { prepared = await prepare(record.id); } catch (_) { prepared = false; }
            if (!prepared) {
              await options.mutations.finish(record, 'failed');
              throw new HttpFailure(0, 'request_updated');
            }
          }
          options.beforeAdmit?.(path, method);
          if (admit && !admit()) {
            await options.mutations.finish(record, 'failed');
            throw new HttpFailure(0, 'request_updated');
          }
          const entry = { path, method, body: structuredClone(body), op: record.id };
          calls.push(entry);
          const response = options.handle ? await options.handle(entry) : undefined;
          const result = response !== undefined ? structuredClone(response)
            : path.endsWith('/rewind')
              ? { prompt: body.prompt, restore: body.restore, input_cleared: true, code_restored: false, branch_id: 'br_new_1', branch_group_id: 'bg_new_1', history: 'hist-after-rewind' }
              : path.endsWith('/messages') ? { state: 'done', id: 'new-msg#0' } : {};
          await options.mutations.finish(record, 'done');
          return result;
        } catch (error) {
          if (record.state === 'pending') {
            await options.mutations.finish(record, error instanceof HttpFailure && error.resultPending ? 'pending' :
              error instanceof HttpFailure && !error.resultUnknown ? 'failed' : 'unknown');
          }
          throw error;
        }
      }
      if (prepare) throw new HttpFailure(0, 'request_updated');
      options.beforeAdmit?.(path, method);
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      const entry = { path, method, body: structuredClone(body), op };
      calls.push(entry);
      if (options.handle) {
        const result = await options.handle(entry);
        if (result !== undefined) return structuredClone(result);
      }
      if (path.endsWith('/rewind')) {
        return {
          prompt: body.prompt,
          restore: body.restore,
          input_cleared: true,
          code_restored: false,
          branch_id: 'br_new_1',
          branch_group_id: 'bg_new_1',
          history: 'hist-after-rewind'
        };
      }
      if (path.endsWith('/messages')) {
        return { state: 'done', id: 'new-msg#0' };
      }
      return {};
    },
    async branch(row, branchId, admit) {
      const path = `/api/v1/assistant/conversations/${encodeURIComponent(row.machine)}/${encodeURIComponent(row.session || row.id)}/branches/${encodeURIComponent(branchId)}?fold_work=1&lazy_images=1`;
      return this.call(path, 'GET', {}, '', admit);
    }
  };

  const model = {
    selected,
    profile: { manager: selected.manager || 'personal' },
    connected: options.connected !== undefined ? options.connected : true,
    demo: options.demo === true,
    features: options.features || [],
    canSend: () => options.canSend?.() ?? true,
    draft: options.draft || '',
    draftRevision: options.draftRevision || 'draft-v1',
    decision: options.decision,
    viewerRole: options.viewerRole || 'full',
    scope: () => 'hub:personal',
    target: (targetRow = model.selected) => JSON.stringify(['hub:personal', targetRow.kind, targetRow.machine, targetRow.id]),
    connectionGeneration: () => 7,
    owns: (generation, scope) => generation === 7 && scope === 'hub:personal',
    repo: () => repository,
    operationBlocked: () => false,
    captureView(key) {
      return {
        storageOwner: options.storageOwner ?? views, storageKey: key, epoch: 1, valid: () => true,
        read: async () => views.get(key) || '',
        compareAndWrite: async (expected, raw) => {
          await options.beforeSave?.(raw);
          if ((views.get(key) || '') !== expected) throw new Error('request_updated');
          views.set(key, raw);
        },
        clearIfUnchanged: async (raw) => {
          if (views.get(key) === raw) views.delete(key);
        }
      };
    },
    hasLocalSendInFlight: () => options.localSending === true,
    revisionSessionRow: () => sessionRow,
    revisionConversationRow: () => conversationRow
  };

  const revision = new SessionRevision();
  revision.setSettleDelayForTests(async (ms) => { settleDelays.push(ms); });
  revision.open(
    model,
    selected,
    options.items || [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original prompt' }],
    true,
    options.history ?? 'hist-1',
    options.tailBranches || []
  );
  return { revision, model, repository, calls, settleDelays, sessionRow, conversationRow };
}

function buildItemsFromEligibilityCase(rawItem) {
  const baseEntry = rawItem.id.includes('#') ? rawItem.id.slice(0, rawItem.id.lastIndexOf('#')) : rawItem.id;
  const baseFields = {
    id: rawItem.id,
    seq: 1,
    role: rawItem.role,
    kind: rawItem.kind,
    text: rawItem.text ?? '',
    queued: rawItem.queued === true ? true : undefined,
    wake: rawItem.wake === true ? true : undefined,
    from: rawItem.from || undefined,
    injected: rawItem.injected === true ? true : undefined,
    source_kind: rawItem.source_kind || undefined,
    before_compact: rawItem.before_compact === true ? true : undefined,
    retired_segment: rawItem.retired_segment === true ? true : undefined
  };
  const items = [baseFields];
  if (rawItem.has_images === true && !rawItem.image_only) {
    items.push({ id: `${baseEntry}#1`, seq: 1, role: 'user', kind: 'image', text: '' });
  }
  return items;
}

for (const scenario of eligibilityFixture.cases) {
  test(`SessionRevision model matches eligibility fixture ${scenario.name}`, () => {
    const rawSession = scenario.input.session;
    const rawItem = scenario.input.item;
    const sessionData = {
      id: rawSession.session_id,
      session_id: rawSession.session_id,
      machine_id: 'm1',
      manager: 'personal',
      assistant: rawSession.assistant === true,
      assistant_kind: rawSession.assistant_kind || '',
      agent: rawSession.agent || '',
      source_kind: rawSession.source_kind || '',
      is_subagent: rawSession.is_subagent === true,
      guest: rawSession.guest === true,
      archived: rawSession.archived === true,
      read_only: rawSession.read_only === true,
      state: rawSession.state || 'idle',
      status: rawSession.state || 'idle',
      starting: rawSession.starting === true,
      pending_interactions: rawSession.pending_interactions || 0,
      has_queued_messages: rawSession.has_queued_messages === true,
      has_pending_input: rawSession.has_pending_input === true,
      switching: rawSession.switching === true
    };
    if (rawSession.capabilities !== null && rawSession.capabilities !== undefined) {
      sessionData.capabilities = rawSession.capabilities;
    }
    const { revision } = createHarness({
      rowKind: rawSession.assistant ? 'conversation' : 'session',
      sessionRow: ResourceRow.from(sessionData, 'session'),
      conversation: rawSession.assistant ? sessionData : undefined,
      viewerRole: scenario.input.viewer_role,
      localSending: rawSession.local_sending === true,
      items: buildItemsFromEligibilityCase(rawItem)
    });
    const actual = revision.eligibility(rawItem.id);
    assert.deepStrictEqual(
      {
        show_edit_action: actual.showEditAction,
        action_label: actual.actionLabel,
        can_edit_in_place: actual.canEditInPlace,
        can_rewind: actual.canRewind,
        can_rewind_code: actual.canRewindCode,
        block_reason: actual.blockReason,
        confirm_notice: actual.confirmNotice
      },
      scenario.expected
    );
  });
}

for (const scenario of branchViewFixture.cases) {
  test(`SessionRevision model matches branch_view fixture ${scenario.name}`, async () => {
    const payloads = scenario.input.branch_payloads || {};
    const { revision, calls } = createHarness({
      items: scenario.input.active_items || [],
      tailBranches: parseTailBranches(scenario.input.tail_branches || []),
      handle(call) {
        for (const [branchId, payload] of Object.entries(payloads)) {
          if (call.path.includes(`/branches/${encodeURIComponent(branchId)}?`)) {
            return payload;
          }
        }
        return undefined;
      }
    });

    if (scenario.input.selected_branch) {
      const ok = await revision.selectBranch(
        scenario.input.selected_branch.group_id,
        scenario.input.selected_branch.branch_id
      );
      assert.equal(ok, true);
      assert.equal(calls.length, 1);
      assert.match(calls[0].path, /\/api\/v1\/assistant\/conversations\/m1\/conv-1\/branches\/.+\?fold_work=1&lazy_images=1$/);
    }

    const view = revision.branchView(scenario.input.active_feed || []);
    assert.deepStrictEqual(
      {
        viewing_history: view.viewing_history,
        composer_read_only: view.composer_read_only,
        banner: view.banner,
        visible_item_ids: view.visible_item_ids,
        visible_feed_ids: view.visible_feed_ids,
        switchers: view.switchers,
        tail_disclosure: view.tail_disclosure
      },
      scenario.expected
    );

    if (scenario.input.selected_branch) {
      // Second selection of the same branch hits the local cache with zero extra requests.
      const cached = await revision.selectBranch(
        scenario.input.selected_branch.group_id,
        scenario.input.selected_branch.branch_id
      );
      assert.equal(cached, true);
      assert.equal(calls.length, 1);

      // Returning to current branch is synchronous and performs zero requests.
      revision.returnToCurrentBranch();
      assert.equal(revision.viewingHistory(), false);
      assert.equal(calls.length, 1);
    }
  });
}

test('assistant conversations merge live session capabilities with conversation metadata and degrade safely on old hubs', () => {
  for (const kind of ['main', 'leader', 'ordinary', 'health']) {
    const liveSession = ResourceRow.from({
      id: `asst-${kind}`,
      session_id: `asst-${kind}`,
      machine_id: 'm1',
      manager: 'personal',
      assistant: true,
      assistant_kind: kind,
      agent: 'claude',
      state: 'idle',
      capabilities: { read: true, send: true, rewind: true, rewind_code: false, edit_in_place: true }
    }, 'session');
    const convRow = {
      id: `asst-${kind}`,
      session_id: `asst-${kind}`,
      machine_id: 'm1',
      manager: 'personal',
      assistant: true,
      assistant_kind: kind,
      state: 'idle'
    };
    const { revision } = createHarness({
      rowKind: 'conversation',
      sessionRow: liveSession,
      conversation: convRow,
      items: [{ id: 'turn-1#0', seq: 1, role: 'user', kind: 'text', text: 'Plan sprint' }]
    });
    assert.equal(revision.editActionLabel('turn-1#0'), 'edit');
    assert.equal(revision.canRewind('turn-1#0'), true);
    assert.equal(revision.canRewindCode('turn-1#0'), false);
    assert.equal(revision.canEditInPlace('turn-1#0'), true);
    assert.equal(revision.confirmNotice('turn-1#0'), 'assistant_baseline');
  }

  // Archived flag on the conversation row hides edit/rewind even if the session row omits archived.
  const archivedHarness = createHarness({
    rowKind: 'conversation',
    sessionRow: ResourceRow.from({
      id: 'asst-arch',
      session_id: 'asst-arch',
      machine_id: 'm1',
      manager: 'personal',
      assistant: true,
      state: 'idle',
      capabilities: { read: true, send: true, rewind: true, edit_in_place: true }
    }, 'session'),
    conversation: { id: 'asst-arch', session_id: 'asst-arch', machine_id: 'm1', archived: true },
    items: [{ id: 'turn-1#0', seq: 1, role: 'user', kind: 'text', text: 'Archived message' }]
  });
  assert.equal(archivedHarness.revision.editActionLabel('turn-1#0'), 'none');
  assert.equal(archivedHarness.revision.canRewind('turn-1#0'), false);

  // Old hub without capabilities.rewind degrades cleanly to edit_as_new.
  const oldHub = createHarness({
    rowKind: 'conversation',
    sessionRow: ResourceRow.from({
      id: 'asst-old',
      session_id: 'asst-old',
      machine_id: 'm1',
      manager: 'personal',
      assistant: true,
      state: 'idle',
      capabilities: { read: true, send: true }
    }, 'session'),
    conversation: { id: 'asst-old', session_id: 'asst-old', machine_id: 'm1' },
    items: [{ id: 'turn-1#0', seq: 1, role: 'user', kind: 'text', text: 'Old hub message' }]
  });
  assert.equal(oldHub.revision.editActionLabel('turn-1#0'), 'edit_as_new');
  assert.equal(oldHub.revision.canRewind('turn-1#0'), false);
  assert.equal(oldHub.revision.canEditInPlace('turn-1#0'), false);
});

test('in-place edit keeps bottom draft untouched, cancels with zero requests, and completes rewind then send for non-UUID items', async () => {
  const rawWithPrefix = '<persona-context kind="quote">ctx</persona-context>\n\nOriginal request';
  const items = [
    { id: 'codex-u1#0', seq: 1, role: 'user', kind: 'text', text: rawWithPrefix },
    { id: 'codex-u1#1', seq: 1, role: 'user', kind: 'image', text: '' },
    { id: 'codex-a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'First answer' },
    { id: 'codex-u2#0', seq: 3, role: 'user', kind: 'text', text: 'Follow-up' },
    { id: 'codex-w1#0', seq: 4, role: 'user', kind: 'text', text: 'Background wake', wake: true }
  ];
  const { revision, model, calls, settleDelays } = createHarness({
    session: { agent: 'codex', assistant: true, capabilities: { read: true, send: true, rewind: true, rewind_code: false, edit_in_place: true } },
    draft: 'keep bottom composer draft',
    history: 'hist-v1',
    items
  });

  await afterLocalIO();
  // Open editor and cancel -> 0 network requests, bottom draft untouched.
  assert.equal(revision.beginEdit('codex-u1#0', 'Original request'), true);
  assert.equal(model.draft, 'keep bottom composer draft');
  assert.equal(revision.editTurnsAfter, 1);
  assert.equal(revision.editHiddenBackgroundTurns, 1);
  assert.equal(revision.canSubmitEdit(), false);
  revision.updateEditText('   ');
  assert.equal(revision.canSubmitEdit(), false);
  revision.cancelEdit();
  assert.equal(revision.editState, 'idle');
  assert.equal(calls.length, 0);

  // Re-open editor, modify text, and submit -> phase 1 rewind then phase 2 send (no settle wait on Codex).
  assert.equal(revision.beginEdit('codex-u1#0', 'Original request'), true);
  revision.updateEditText('Edited request');
  assert.equal(revision.canSubmitEdit(), true);
  const ok = await revision.submitEdit();
  assert.equal(ok, true);
  assert.equal(revision.editState, 'idle');
  assert.equal(model.draft, 'keep bottom composer draft');
  assert.deepEqual(settleDelays, []);
  assert.equal(calls.length, 2);

  assert.equal(calls[0].method, 'POST');
  assert.equal(calls[0].path, '/api/v1/sessions/m1/conv-1/rewind');
  assert.deepEqual(calls[0].body, {
    prompt: rawWithPrefix,
    occurrence: 1,
    prompts_after: 1,
    restore: 'conversation',
    target_item_id: 'codex-u1#0',
    reason: 'edit',
    expected_history: 'hist-v1'
  });

  assert.equal(calls[1].method, 'POST');
  assert.equal(calls[1].path, '/api/v1/sessions/m1/conv-1/messages');
  assert.equal(calls[1].body.text, '<persona-context kind="quote">ctx</persona-context>\n\nEdited request');
  assert.equal(calls[1].body.edit_group_id, 'bg_new_1');
  assert.equal(calls[1].body.reuse_images_from_item_id, 'codex-u1#0');
  assert.equal(calls[1].body.clear_draft, undefined);
  assert.ok(typeof calls[1].body.client_msg_id === 'string' && calls[1].body.client_msg_id.length > 0);
});

test('terminal Claude in-place edit waits 1500ms settle delay and sends clear_draft', async () => {
  const { revision, calls, settleDelays } = createHarness({
    rowKind: 'session',
    session: {
      id: 'claude-term-1',
      session_id: 'claude-term-1',
      assistant: false,
      agent: 'claude',
      source_kind: '',
      capabilities: { read: true, send: true, rewind: true, rewind_code: true, edit_in_place: true }
    },
    items: [{ id: '11111111-1111-4111-8111-111111111111#0', seq: 1, role: 'user', kind: 'text', text: 'Old command' }]
  });

  await afterLocalIO();
  assert.equal(revision.beginEdit('11111111-1111-4111-8111-111111111111#0'), true);
  revision.updateEditText('New command');
  assert.equal(await revision.submitEdit(), true);
  assert.deepEqual(settleDelays, [1500]);
  assert.equal(calls.length, 2);
  assert.equal(calls[0].body.restore, 'conversation');
  assert.equal(calls[0].body.reason, 'edit');
  assert.equal(calls[1].body.clear_draft, 'Old command');
});

test('rewind failure preserves edited draft in inline editor and never sends a replacement message', async () => {
  for (const [status, code, expectedKey, expectBranchChanged] of [
    [409, 'rewind_busy', 'session_revision_working', false],
    [409, 'rewind_before_compact', 'session_revision_before_compact', false],
    [409, 'rewind_retired_segment', 'session_revision_retired_segment', false],
    [409, 'rewind_mismatch', 'session_revision_mismatch', true],
    [404, 'not_found', 'session_revision_hub_outdated', false]
  ]) {
    const { revision, calls } = createHarness({
      items: [{ id: '12#0', seq: 1, role: 'user', kind: 'text', text: 'Before edit' }],
      handle(call) {
        if (call.path.endsWith('/rewind')) throw new HttpFailure(status, code);
        return undefined;
      }
    });
    await afterLocalIO();
    assert.equal(revision.beginEdit('12#0'), true);
    revision.updateEditText('Carefully edited draft text');
    assert.equal(await revision.submitEdit(), false);
    assert.equal(revision.editState, 'editing');
    assert.equal(revision.editText, 'Carefully edited draft text');
    assert.equal(revision.editError, expectedKey);
    assert.equal(revision.editBranchChanged, expectBranchChanged);
    assert.equal(calls.length, 1);
    assert.equal(calls[0].path.endsWith('/rewind'), true);
  }
});

test('send failure after rewind latches editRewound and retryEditSend never retries rewind', async () => {
  let sendAttempts = 0;
  const { revision, calls } = createHarness({
    items: [{ id: 'turn-7#0', seq: 1, role: 'user', kind: 'text', text: 'First text' }],
    handle(call) {
      if (call.path.endsWith('/messages')) {
        sendAttempts++;
        if (sendAttempts === 1) throw new HttpFailure(503, 'offline');
        return { state: 'done' };
      }
      return undefined;
    }
  });

  await afterLocalIO();
  assert.equal(revision.beginEdit('turn-7#0'), true);
  revision.updateEditText('Updated text');
  assert.equal(await revision.submitEdit(), false);
  assert.equal(revision.editState, 'send_failed');
  assert.equal(revision.editText, 'Updated text');
  assert.equal(revision.beginEdit('turn-7#0'), false);
  assert.equal(calls.length, 2);
  const firstClientMsgId = calls[1].body.client_msg_id;
  const firstEditGroupId = calls[1].body.edit_group_id;

  // Server delivers the rewound transcript; retry sends ONLY /messages with the exact same client_msg_id and edit_group_id.
  revision.updateItems([], 'hist-after-rewind');
  assert.equal(await revision.retryEditSend(), true);
  assert.equal(revision.editState, 'idle');
  assert.equal(calls.length, 3);
  assert.equal(calls.filter((c) => c.path.endsWith('/rewind')).length, 1);
  assert.equal(calls[2].path.endsWith('/messages'), true);
  assert.equal(calls[2].body.client_msg_id, firstClientMsgId);
  assert.equal(calls[2].body.edit_group_id, firstEditGroupId);
  assert.equal(calls[2].body.text, 'Updated text');
});

test('transcript change during inline edit blocks submit until acknowledged and keeps edited text', async () => {
  const { revision, calls } = createHarness({
    history: 'hist-a',
    items: [
      { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original' },
      { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Reply 1' }
    ]
  });

  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0'), true);
  revision.updateEditText('Edited while another device writes');
  revision.updateItems([
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original' },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Reply 1' },
    { id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'Another device message' }
  ], 'hist-b');

  assert.equal(revision.editBranchChanged, true);
  assert.equal(revision.editText, 'Edited while another device writes');
  assert.equal(revision.canSubmitEdit(), false);
  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.length, 0);

  assert.equal(revision.acknowledgeEditBranchChange(), true);
  assert.equal(revision.editBranchChanged, false);
  assert.equal(revision.editTurnsAfter, 1);
  assert.equal(await revision.submitEdit(), true);
  assert.equal(calls[0].body.expected_history, 'hist-b');
});

test('branch stepping navigates 2/2 -> 1/2 -> active, handles old-hub 404 gracefully, and opens tail branches', async () => {
  const activeItems = [
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Hi' },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Hello' },
    {
      id: 'u2_v2#0',
      seq: 5,
      role: 'user',
      kind: 'text',
      text: 'New version',
      branch_group: {
        group_id: 'bg_step',
        anchor_item_id: 'a1#0',
        current_index: 2,
        total: 2,
        versions: [
          { branch_id: 'br_old', version_index: 1, kind: 'edit', preview: 'Old version', item_count: 2 },
          { version_index: 2, current: true, item_id: 'u2_v2#0', preview: 'New version' }
        ]
      }
    }
  ];
  const { revision, calls } = createHarness({
    items: activeItems,
    handle(call) {
      if (call.path.includes('/branches/br_old?')) {
        return {
          branch_id: 'br_old',
          group_id: 'bg_step',
          anchor_item_id: 'a1#0',
          replaced_item_id: 'u2_v1#0',
          version_index: 1,
          kind: 'edit',
          read_only: true,
          partial: false,
          item_count: 2,
          items: [
            { id: 'u2_v1#0', seq: 3, role: 'user', kind: 'text', text: 'Old version' },
            { id: 'a2_v1#0', seq: 4, role: 'assistant', kind: 'text', text: 'Old answer' }
          ],
          feed: []
        };
      }
      return undefined;
    }
  });

  assert.equal(await revision.stepBranch('bg_step', -1), true);
  assert.equal(revision.viewingHistory(), true);
  assert.deepEqual(revision.branchView().visible_item_ids, ['u1#0', 'a1#0', 'u2_v1#0', 'a2_v1#0']);
  assert.equal(calls.length, 1);

  assert.equal(await revision.stepBranch('bg_step', 1), true);
  assert.equal(revision.viewingHistory(), false);
  assert.deepEqual(revision.branchView().visible_item_ids, ['u1#0', 'a1#0', 'u2_v2#0']);
  assert.equal(calls.length, 1);

  // Old hub returning 404 for /branches/{id} sets branch_unavailable and stays on active branch.
  const oldHub = createHarness({
    items: activeItems,
    handle(call) {
      if (call.path.includes('/branches/')) throw new HttpFailure(404, 'not_found');
      return undefined;
    }
  });
  assert.equal(await oldHub.revision.selectBranch('bg_step', 'br_old'), false);
  assert.equal(oldHub.revision.viewingHistory(), false);
  assert.equal(oldHub.revision.branchError, 'branch_unavailable');
});

test('HarmonyOS UI wiring and trilingual resources cover Track A in-place edit and read-only history branches', () => {
  const conversationSrc = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const liftSrc = readFileSync(new URL('../entry/src/main/ets/components/PhoneMessageLift.ets', import.meta.url), 'utf8');

  assert.match(conversationSrc, /edit_as_new/);
  assert.match(conversationSrc, /rewind_to_here/);
  assert.match(conversationSrc, /chat\.inline_edit\.input/);
  assert.match(conversationSrc, /chat\.inline_edit\.send/);
  assert.match(conversationSrc, /chat\.inline_edit\.cancel/);
  assert.match(conversationSrc, /chat\.branch\.banner/);
  assert.match(conversationSrc, /chat\.branch\.return/);
  const listSrc = readFileSync(new URL('../entry/src/main/ets/components/ConversationTranscriptList.ets', import.meta.url), 'utf8');
  assert.match(listSrc, /chat\.branch\.tail_disclosure/);
  assert.match(conversationSrc, /edit_retry_send/);
  const messagesSrc = readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets', import.meta.url), 'utf8');
  assert.match(conversationSrc, /this\.messages\.retryInPlaceEditSend\(/);
  assert.match(messagesSrc, /retryEditSend/);
  // Conversation-only rewind has no side-effect preview capability or modal.
  const rewindEditSrc = readFileSync(new URL('../entry/src/main/ets/core/RewindEdit.ts', import.meta.url), 'utf8');
  const sessionRevisionSrc = readFileSync(new URL('../entry/src/main/ets/models/SessionRevision.ets', import.meta.url), 'utf8');
  const domainSrc = readFileSync(new URL('../entry/src/main/ets/core/Domain.ts', import.meta.url), 'utf8');
  for (const src of [conversationSrc, messagesSrc, listSrc, rewindEditSrc, sessionRevisionSrc, domainSrc]) {
    assert.doesNotMatch(src, /rewind_impact|rewindImpact|assistant_impact_preview/);
  }

  assert.match(liftSrc, /editLabelKey/);
  assert.match(liftSrc, /onEdit/);
  assert.doesNotMatch(liftSrc, /['"]#[0-9a-fA-F]{6,8}['"]/);

  const requiredKeys = [
    'edit_as_new', 'rewind_to_here', 'rewind_assistant_consequence', 'edit_message_placeholder',
    'edit_notice_agent_single', 'edit_notice_agent_turns', 'edit_notice_assistant_single',
    'edit_notice_assistant_turns', 'edit_notice_hidden_turns', 'edit_updating', 'edit_retry_send',
    'edit_branch_changed_notice', 'edit_review_again', 'branch_viewing_banner', 'branch_return_current',
    'branch_return_current_short', 'branch_composer_readonly', 'branch_rewound_tail',
    'branch_version_a11y', 'branch_prev_version', 'branch_next_version', 'branch_partial_notice',
    'branch_unavailable', 'session_revision_before_compact', 'session_revision_retired_segment',
    'session_revision_switching', 'session_revision_queued', 'session_revision_images_unsupported',
    'rewind_block_archived', 'rewind_block_guest'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/string.json`, import.meta.url), 'utf8'));
    const byName = new Map(json.string.map((entry) => [entry.name, entry.value]));
    for (const key of requiredKeys) {
      const value = byName.get(key);
      assert.ok(typeof value === 'string' && value.trim().length > 0, `Missing or empty key ${key} in ${locale}`);
    }
  }
});

test('B06: a committed rewind survives a disconnected terminal settle delay and restarts only its replacement', async () => {
  const views = new Map();
  const options = { views, session: { assistant: false, source_kind: '' }, draft: 'separate composer' };
  const first = createHarness(options);
  await afterLocalIO();
  const edit = first.revision;
  assert.equal(edit.beginEdit('u1#0'), true);
  edit.updateEditText('new command');
  edit.setSettleDelayForTests(async () => {
    first.model.connected = false;
    edit.hide();
  });
  assert.equal(await edit.submitEdit(), false);
  assert.equal(first.calls.length, 1);
  assert.ok(first.calls[0].path.endsWith('/rewind'));
  const other = createHarness({ ...options, session: { ...options.session, machine_id: 'other' } });
  const resumed = createHarness({ ...options, history: 'hist-after-rewind', items: [] });
  await afterLocalIO();
  assert.equal(other.revision.editState, 'idle');
  assert.equal(resumed.revision.editState, 'send_failed');
  assert.equal(resumed.revision.editText, 'new command');
  assert.equal(resumed.calls.length, 0);
  assert.equal(await resumed.revision.retryEditSend(), true);
  assert.equal(resumed.calls.length, 1);
  assert.ok(resumed.calls[0].path.endsWith('/messages'));
  assert.equal(resumed.calls[0].body.clear_draft, 'Original prompt');
  assert.equal(resumed.calls[0].body.edit_group_id, 'bg_new_1');
  assert.equal(resumed.calls[0].body.text, 'new command');
  assert.equal(resumed.model.draft, 'separate composer');
  const reopened = createHarness(options);
  await afterLocalIO();
  assert.equal(reopened.revision.editState, 'idle');
});

test('B06: an uncommitted local edit intent blocks destructive rewind and stays editable', async () => {
  const { revision, calls } = createHarness({ beforeSave() { throw new Error('disk busy'); } });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0'), true);
  revision.updateEditText('must survive');
  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.length, 0);
  assert.equal(revision.editText, 'must survive');
  assert.equal(revision.editState, 'editing');
  assert.ok(revision.editError);
});

test('B06: replacement retry after remount uses the same operation, quote, image and branch', async () => {
  const views = new Map();
  const prefix = '<persona-context kind="quote">source</persona-context>\n\n';
  const first = createHarness({
    views,
    items: [
      { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: prefix + 'old' },
      { id: 'u1#1', seq: 1, role: 'user', kind: 'image' }
    ],
    handle({ path }) {
      if (path.endsWith('/messages')) throw new HttpFailure(503, 'offline');
    }
  });
  await afterLocalIO();
  assert.equal(first.revision.beginEdit('u1#0', 'old'), true);
  first.revision.updateEditText('retained');
  assert.equal(await first.revision.submitEdit(), false);
  const original = first.calls[1];
  first.revision.hide();
  const otherHistory = createHarness({ views, history: 'another-history' });
  await afterLocalIO();
  assert.equal(await otherHistory.revision.retryEditSend(), false);
  assert.equal(otherHistory.calls.length, 0);
  otherHistory.revision.hide();
  const second = createHarness({ views, history: 'hist-after-rewind', items: [] });
  await afterLocalIO();
  assert.equal(await second.revision.retryEditSend(), true);
  assert.deepEqual(second.calls, [original]);
  assert.equal(second.calls[0].body.reuse_images_from_item_id, 'u1#0');
  assert.equal(second.calls[0].body.text, prefix + 'retained');
});

test('B06: late rewind success is recorded for the captured target after navigation, without dispatch', async () => {
  const views = new Map();
  const late = Promise.withResolvers();
  const first = createHarness({ views, handle: () => late.promise });
  await afterLocalIO();
  first.revision.beginEdit('u1#0');
  first.revision.updateEditText('return after ack');
  const sending = first.revision.submitEdit();
  await afterLocalIO();
  assert.equal(first.calls.length, 1);
  first.revision.hide();
  late.resolve({ history: 'h2', branch_group_id: 'new-branch' });
  assert.equal(await sending, false);
  assert.equal(first.calls.length, 1);
  const second = createHarness({ views, history: 'h2', items: [] });
  await afterLocalIO();
  assert.equal(second.revision.editText, 'return after ack');
  assert.equal(await second.revision.retryEditSend(), true);
  assert.equal(second.calls.length, 1);
  assert.equal(second.calls[0].body.edit_group_id, 'new-branch');
});

test('B06: unknown receipts never cause a second POST, even after remount', async () => {
  for (const step of ['/rewind', '/messages']) {
    const views = new Map();
    const first = createHarness({
      views, handle({path}) { if (path.endsWith(step)) throw new HttpFailure(202, 'result_unknown', true); }
    });
    await afterLocalIO();
    first.revision.beginEdit('u1#0');
    first.revision.updateEditText('not safe to resend');
    assert.equal(await first.revision.submitEdit(), false);
    await first.revision.retryEditSend();
    await first.revision.submitEdit();
    assert.equal(first.calls.filter(c => c.path.endsWith(step)).length, 1);
    first.revision.hide();
    const second = createHarness({ views, history: step === '/rewind' ? 'hist-1' : 'hist-after-rewind' });
    await afterLocalIO();
    assert.equal(second.revision.editText, 'not safe to resend');
    await second.revision.retryEditSend();
    await second.revision.submitEdit();
    assert.deepEqual(second.calls.filter(c => c.method === 'POST'), []);
  }
});

test('B07: a slow full-item read must never allow submitting edited clipped text', async () => {
  const full = 'Line1 ' + 'x'.repeat(25000) + '\nSUFFIX';
  const clipped = full.slice(0, 24576) + '\n… (truncated)';
  const pending = Promise.withResolvers();
  const { revision, calls } = createHarness({
    items: [{id:'u1#0',seq:1,role:'user',kind:'text',text:clipped,full_size:full.length}],
    handle({path}) { if (path.endsWith('/full')) return pending.promise; }
  });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0', clipped), true);
  revision.updateEditText(clipped.replace('Line1', 'Line2'));
  assert.equal(revision.canSubmitEdit(), false);
  assert.equal(await revision.submitEdit(), false);
  assert.deepEqual(calls.map(c => c.method), ['GET']);
  pending.resolve({id:'u1#0',text:full});
  await afterLocalIO();
  assert.ok(revision.editText === full);
  revision.updateEditText(revision.editText.replace('Line1', 'Line2'));
  assert.equal(await revision.submitEdit(), true);
  assert.ok(calls.at(-1).body.text === full.replace('Line1', 'Line2'));
});

test('B07: hydrating a clipped quote re-splits the complete prefix exactly once', async () => {
  const envelope = text => '<persona-context kind="quote">' + text + '</persona-context>\n\n';
  const suffix = 'Line1 request';
  const full = envelope('x'.repeat(25000)) + suffix;
  const clipped = envelope('partial') + suffix;
  const { revision, calls } = createHarness({
    items: [{id:'u1#0',seq:1,role:'user',kind:'text',text:clipped,full_size:full.length}],
    handle({path}) { if (path.endsWith('/full')) return { id:'u1#0', text:full }; }
  });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0', suffix), true);
  await afterLocalIO();
  assert.equal(revision.editText.length, suffix.length);
  revision.updateEditText('new');
  assert.equal(await revision.submitEdit(), true);
  assert.ok(calls.at(-1).body.text === envelope('x'.repeat(25000)) + 'new');
});

test('B07: failed or unrelated hydration keeps the preview read-only and sends nothing', async () => {
  for (const result of [undefined, {id:'wrong#0', text:'wrong turn'}, {id:'u1#0', text:'cut', full_size:45}]) {
    const { revision, calls } = createHarness({
      items: [{id:'u1#0',seq:1,role:'user',kind:'text',text:'cut',full_size:45}],
      handle({path}) {
        if (path.endsWith('/full')) {
          if (!result) throw new HttpFailure(503, 'offline');
          return result;
        }
      }
    });
    await afterLocalIO();
    revision.beginEdit('u1#0');
    await afterLocalIO();
    revision.updateEditText('user edit');
    assert.equal(revision.canSubmitEdit(), false);
    assert.equal(await revision.submitEdit(), false);
    assert.ok(revision.editError);
    assert.deepEqual(calls.map(c => c.method), ['GET']);
  }
});

test('B06: concurrent windows cannot both rewind the same local edit slot', async () => {
  const views = new Map();
  const first = createHarness({ views });
  const second = createHarness({ views });
  await afterLocalIO();
  first.revision.beginEdit('u1#0');
  first.revision.updateEditText('window A');
  second.revision.beginEdit('u1#0');
  second.revision.updateEditText('window B');
  const outcomes = await Promise.all([first.revision.submitEdit(), second.revision.submitEdit()]);
  assert.equal(outcomes.filter(Boolean).length, 1);
  const requests = first.calls.concat(second.calls);
  assert.equal(requests.filter(c => c.path.endsWith('/rewind')).length, 1);
  assert.equal(requests.filter(c => c.path.endsWith('/messages')).length, 1);
  const loser = outcomes[0] ? second : first;
  assert.ok(loser.revision.editText.startsWith('window '));
});

test('B06: a changed transcript between rewind and its reply cannot redirect the replacement', async () => {
  const late = Promise.withResolvers();
  const { revision, calls } = createHarness({ handle: ({path}) => path.endsWith('/rewind') ? late.promise : undefined });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  revision.updateEditText('do not redirect');
  const submitted = revision.submitEdit();
  await afterLocalIO();
  revision.updateItems([], 'newer-history');
  late.resolve({history:'rewound-history',branch_group_id:'original-group'});
  assert.equal(await submitted, false);
  assert.equal(revision.history(), 'newer-history');
  assert.equal(revision.editText, 'do not redirect');
  assert.equal(await revision.retryEditSend(), false);
  assert.equal(calls.length, 1);
});

test('B06: checking a pending rewind restores its acknowledged branch before a separate explicit retry', async () => {
  let receipt;
  const views = new Map();
  const { revision, calls } = createHarness({
    views, features: ['client_ops'],
    handle(call) {
      if (call.path.endsWith('/rewind')) throw new HttpFailure(202, 'pending', true, true);
      if (call.path.includes('/ops/')) return receipt;
    }
  });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  revision.updateEditText('survive lost rewind result');
  assert.equal(await revision.submitEdit(), false);
  const rewind = calls[0];
  const body = Buffer.from(JSON.stringify({
    restore:'conversation',branch_group_id:'recovered',history:'h2'
  })).toString('base64');
  receipt = {id:rewind.op, kind:'rewind', state:'done', target:{path:rewind.path}, result:{status:200,body}};
  revision.updateItems([], 'h2');
  assert.equal(await revision.retryEditSend(), false);
  assert.equal(calls[1]?.path, '/api/v1/ops/' + rewind.op);
  assert.equal(calls.length, 2);
  assert.equal(await revision.retryEditSend(), true);
  assert.equal(calls.length, 3);
  assert.ok(calls[2].path.endsWith('/messages'));
  assert.equal(calls[2].body.edit_group_id, 'recovered');
});

test('B06: check a lost message receipt by immutable target, never post it twice', async () => {
  const views = new Map();
  let receipt;
  const { revision, calls } = createHarness({
    views, features: ['client_ops'],
    handle(call) {
      if (call.path.endsWith('/messages')) throw new HttpFailure(202, 'result_unknown', true);
      if (call.path.includes('/ops/')) return receipt;
    }
  });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  revision.updateEditText('awaiting ack');
  assert.equal(await revision.submitEdit(), false);
  const send = calls[1];
  receipt = {id:send.op, kind:'message', state:'done', target:{path:'/different'}};
  assert.equal(await revision.retryEditSend(), false);
  assert.equal(revision.editText, 'awaiting ack');
  receipt.target.path = send.path;
  assert.equal(await revision.retryEditSend(), true);
  assert.equal(revision.editState, 'idle');
  assert.equal(calls.filter(c => c.path.endsWith('/messages')).length, 1);
  assert.equal(views.size, 0);
});

test('B06: an indeterminate transport error is not proof that rewind failed', async () => {
  const { revision, calls } = createHarness({ handle() { throw new Error('transport ended'); } });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  revision.updateEditText('pending rewind');
  assert.equal(await revision.submitEdit(), false);
  await revision.submitEdit();
  await revision.retryEditSend();
  assert.equal(calls.length, 1);
  assert.equal(revision.editText, 'pending rewind');
});

test('B07: a shorter-than-advertised full response does not authorize replacement', async () => {
  const { revision, calls } = createHarness({
    items: [{id:'u1#0',seq:1,role:'user',kind:'text',text:'cut',full_size:101}],
    handle() { return {id:'u1#0',text:'no suffix'}; }
  });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  await afterLocalIO();
  revision.updateEditText('updated');
  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.length, 1);
  assert.ok(revision.editError);
});

test('B07: replacing a large Unicode message must fit the send budget before rewind', async () => {
  const { revision, calls } = createHarness();
  await afterLocalIO();
  revision.beginEdit('u1#0');
  revision.updateEditText('🌿'.repeat(25100));
  assert.equal(revision.canSubmitEdit(), false);
  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.length, 0);
  assert.equal(revision.editError, 'chat_attachment_text_too_large');
});

test('B06: a negative rewind receipt returns to review and cannot directly send a replacement', async () => {
  let receipt;
  const { revision, calls } = createHarness({
    features: ['client_ops'],
    handle(call) {
      if (call.path.endsWith('/rewind')) throw new HttpFailure(202, 'pending', true, true);
      if (call.path.includes('/ops/')) return receipt;
    }
  });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  revision.updateEditText('keep under review');
  assert.equal(await revision.submitEdit(), false);
  receipt = {id:calls[0].op, kind:'rewind', state:'failed', target:{path:calls[0].path}};
  assert.equal(await revision.retryEditSend(), false);
  assert.equal(revision.editState, 'editing');
  assert.equal(revision.editText, 'keep under review');
  assert.equal(revision.canSubmitEdit(), false);
  assert.equal(revision.acknowledgeEditBranchChange(), true);
  assert.equal(revision.canSubmitEdit(), true);
  assert.equal(calls.filter(c => c.method === 'POST').length, 1);
});

test('B06: a chat unable to accept its replacement cannot rewind first', async () => {
  let allowed = true;
  const {revision, calls} = createHarness({ canSend: () => allowed });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  revision.updateEditText('recover later');
  allowed = false;
  assert.equal(revision.canSubmitEdit(), false);
  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.length, 0);
  assert.equal(revision.editText, 'recover later');
  allowed = true;
  assert.equal(await revision.submitEdit(), true);
});

test('B07: a matching full-item transcript event updates the editor fingerprint without losing the full text', async () => {
  const fullText = 'This is a complete message.';
  const item = {id:'u1#0',seq:1,role:'user',kind:'text',text:fullText};
  const { revision, calls } = createHarness({
    items: [{...item,text:'This...',full_size:fullText.length}],
    handle({path}) {
      if (!path.endsWith('/full')) return;
      revision.updateItems([item], 'hist-1');
      return item;
    }
  });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  await afterLocalIO();
  assert.equal(revision.editBranchChanged, false);
  assert.equal(revision.editText, fullText);
  revision.updateEditText('updated complete message');
  assert.equal(await revision.submitEdit(), true);
  assert.equal(calls.at(-2).body.prompt, fullText);
  assert.equal(calls.at(-1).body.text, 'updated complete message');
});

test('B07: a different full source at confirmation does not rewind a same-sized clipped preview', async () => {
  let text = 'abcdef';
  const { revision, calls } = createHarness({
    items: [{id:'u1#0',seq:1,role:'user',kind:'text',text:'abc…',full_size:6}],
    handle({path}) { if (path.endsWith('/full')) return { id:'u1#0', text }; }
  });
  await afterLocalIO();
  revision.beginEdit('u1#0');
  await afterLocalIO();
  revision.updateEditText('new answer');
  text = 'abcxyz';
  assert.equal(await revision.submitEdit(), false);
  assert.equal(revision.editText, 'new answer');
  assert.equal(revision.editBranchChanged, true);
  assert.equal(calls.filter(c => c.method === 'POST').length, 0);
});

test('retry on a failed full read can only fetch the original and cannot acknowledge a changed branch', async () => {
  const full = 'original'.repeat(4000);
  let reads = 0;
  const { revision, calls } = createHarness({
    items: [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'original', full_size: full.length }],
    handle({ path }) {
      if (!path.endsWith('/full') || ++reads === 1) throw new Error('unavailable');
      return { id: 'u1#0', text: full };
    }
  });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0'), true);
  await afterLocalIO();
  assert.equal(revision.editSourceState, 'failed');
  assert.equal(revision.retry(), true);
  await afterLocalIO();
  assert.equal(revision.editText, full);
  revision.editBranchChanged = true;
  assert.equal(revision.retry(), false);
  assert.equal(revision.editBranchChanged, true);
  assert.deepEqual(calls.map(c => c.method), ['GET', 'GET']);
});

test('ma-review P1a: source hydration retry preserves editBranchChanged and original base until explicit Review Again', async () => {
  const full = 'original'.repeat(4000);
  const clipped = { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'original', full_size: full.length };
  let reads = 0;
  const { revision, calls } = createHarness({
    items: [clipped],
    history: 'hist-1',
    handle({ path }) {
      if (!path.endsWith('/full')) return;
      if (++reads === 1) throw new Error('unavailable');
      return { id: 'u1#0', text: full };
    }
  });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0'), true);
  await afterLocalIO();
  assert.equal(revision.editSourceState, 'failed');
  assert.equal(revision.editBranchChanged, false);

  // A later prompt arrives while source hydration is failed, requiring Review Again.
  revision.updateItems([
    clipped,
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'first reply' },
    { id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'later turn' }
  ], 'hist-2');
  assert.equal(revision.editBranchChanged, true);

  // Retrying source hydration must restore the full original text WITHOUT clearing editBranchChanged
  // or silently re-basing editFingerprint / editExpectedHistory / editTurnsAfter onto hist-2.
  assert.equal(revision.retry(), true);
  await afterLocalIO();
  assert.equal(revision.editSourceState, 'ready');
  assert.equal(revision.editText, full);
  assert.equal(revision.editBranchChanged, true);
  assert.equal(revision.editTurnsAfter, 0);
  assert.equal(revision.canSubmitEdit(), false);

  revision.updateEditText('edited after source retry');
  assert.equal(await revision.submitEdit(), false);
  assert.equal(revision.editError, 'session_revision_target_changed');
  assert.equal(revision.editBranchChanged, true);
  assert.equal(calls.filter(c => c.method === 'POST').length, 0);

  // Only explicit Review Again (acknowledgeEditBranchChange) updates the base and enables submit.
  assert.equal(revision.acknowledgeEditBranchChange(), true);
  assert.equal(revision.editBranchChanged, false);
  assert.equal(revision.editTurnsAfter, 1);
  assert.equal(revision.canSubmitEdit(), true);
  assert.equal(await revision.submitEdit(), true);
  const posts = calls.filter(c => c.method === 'POST');
  assert.equal(posts.length, 2);
  assert.equal(posts[0].body.expected_history, 'hist-2');
  assert.equal(posts[1].body.text, 'edited after source retry');
});

test('ma-review P1a: inline-unclipped source retry keeps editBranchChanged when a later turn arrived, clears when unchanged', async () => {
  const full = 'complete prompt text for inline unclip check';
  const clipped = { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'complete...', full_size: full.length };
  const unclipped = { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: full };

  // Case A: prompt arrived unclipped inline AND a later turn arrived -> Review Again still required.
  {
    const { revision, calls } = createHarness({
      items: [clipped],
      history: 'hist-1',
      handle({ path }) { if (path.endsWith('/full')) throw new Error('unavailable'); }
    });
    await afterLocalIO();
    assert.equal(revision.beginEdit('u1#0'), true);
    await afterLocalIO();
    assert.equal(revision.editSourceState, 'failed');
    revision.updateItems([
      unclipped,
      { id: 'u2#0', seq: 2, role: 'user', kind: 'text', text: 'new turn' }
    ], 'hist-2');
    assert.equal(revision.editBranchChanged, true);
    assert.equal(revision.retry(), true);
    assert.equal(revision.editSourceState, 'ready');
    assert.equal(revision.editText, full);
    assert.equal(revision.editBranchChanged, true);
    revision.updateEditText('edited inline');
    assert.equal(await revision.submitEdit(), false);
    assert.equal(calls.filter(c => c.method === 'POST').length, 0);
  }

  // Case B: ONLY the exact clipped prompt arrived unclipped inline (same history, no later turns) -> no spurious warning.
  {
    const { revision } = createHarness({
      items: [clipped],
      history: 'hist-1',
      handle({ path }) { if (path.endsWith('/full')) throw new Error('unavailable'); }
    });
    await afterLocalIO();
    assert.equal(revision.beginEdit('u1#0'), true);
    await afterLocalIO();
    assert.equal(revision.editSourceState, 'failed');
    revision.updateItems([unclipped], 'hist-1');
    assert.equal(revision.retry(), true);
    assert.equal(revision.editSourceState, 'ready');
    assert.equal(revision.editText, full);
    assert.equal(revision.editBranchChanged, false);
  }
});

test('ma-review P1b: canSend turning false during journal.save rolls back unposted rewind without receipt recovery', async () => {
  const views = new Map();
  let sendAllowed = true;
  const { revision, model, calls } = createHarness({
    views,
    canSend: () => sendAllowed,
    beforeSave: async (raw) => {
      const parsed = JSON.parse(raw);
      if (parsed.phase === 'rewinding') sendAllowed = false;
    }
  });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0'), true);
  revision.updateEditText('edited draft before decision');
  await afterLocalIO();

  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.filter(c => c.method === 'POST').length, 0);
  assert.equal(revision.editState, 'editing');
  assert.equal(revision.editCheckNeeded, false);
  assert.equal(revision.editError, 'request_updated');
  assert.equal(revision.editText, 'edited draft before decision');
  for (const raw of views.values()) {
    assert.notEqual(JSON.parse(raw).phase, 'rewinding', 'unposted rewind must never stay persisted as rewinding');
  }

  // Reopening a fresh controller must restore the editable draft, never a wedged rewinding receipt check.
  sendAllowed = true;
  const reopened = new SessionRevision();
  reopened.open(model, model.selected, [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original prompt' }], true, 'hist-1');
  await afterLocalIO();
  assert.equal(reopened.editState, 'editing');
  assert.equal(reopened.editCheckNeeded, false);
  assert.equal(reopened.editText, 'edited draft before decision');
});

test('ma-review P1b: canSend turning false immediately after journal.save settles unposted rewind as draft, never rewinding', async () => {
  const views = new Map();
  let sendAllowed = true;
  const { revision, model, calls } = createHarness({
    views,
    canSend: () => sendAllowed,
    beforeAdmit: (path, method) => {
      if (method === 'POST' && path.endsWith('/rewind')) sendAllowed = false;
    }
  });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0'), true);
  revision.updateEditText('post-save blocked draft');
  await afterLocalIO();

  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.filter(c => c.method === 'POST').length, 0);
  assert.equal(revision.editState, 'editing');
  assert.equal(revision.editCheckNeeded, false);
  assert.equal(revision.editText, 'post-save blocked draft');
  const saved = [...views.values()].map(raw => JSON.parse(raw));
  assert.equal(saved.length, 1);
  assert.equal(saved[0].phase, 'draft');

  // Reopen proves the persisted intent is draft, not wedged in rewinding.
  sendAllowed = true;
  const reopened = new SessionRevision();
  reopened.open(model, model.selected, [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original prompt' }], true, 'hist-1');
  await afterLocalIO();
  assert.equal(reopened.editState, 'editing');
  assert.equal(reopened.editCheckNeeded, false);
  assert.equal(reopened.editText, 'post-save blocked draft');
});

test('r2 P1#2: pre-dispatch admit rejection leaves outcome.posted false so failed rollback uses rollbackUnposted, never receipt recovery', async () => {
  const views = new Map();
  let sendAllowed = true;
  let failDraftRollback = true;
  const { revision, model, calls } = createHarness({
    views,
    canSend: () => sendAllowed,
    beforeAdmit: (path, method) => {
      if (method === 'POST' && path.endsWith('/rewind')) sendAllowed = false;
    },
    beforeSave: async (raw) => {
      const parsed = JSON.parse(raw);
      if (parsed.phase === 'draft' && failDraftRollback) throw new Error('disk_full');
    }
  });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0'), true);
  revision.updateEditText('edited before transient disk fault');
  await afterLocalIO();

  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.filter(c => c.method === 'POST').length, 0);
  assert.equal(revision.editState, 'editing');
  assert.equal(revision.editCheckNeeded, false);
  assert.equal(revision.editError, 'cache_unavailable');
  assert.equal(revision.editText, 'edited before transient disk fault');

  // Reopen while storage is STILL failing: must stay in editing with cache_unavailable, never receipt recovery.
  sendAllowed = true;
  const reopenedStillFailing = new SessionRevision();
  reopenedStillFailing.open(model, model.selected, [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original prompt' }], true, 'hist-1');
  await afterLocalIO();
  assert.equal(reopenedStillFailing.editState, 'editing');
  assert.equal(reopenedStillFailing.editCheckNeeded, false);
  assert.equal(reopenedStillFailing.editError, 'cache_unavailable');
  assert.equal(reopenedStillFailing.editText, 'edited before transient disk fault');

  // Reopen once storage recovers: must auto-heal disk from rewinding -> draft and allow subsequent checkpoints.
  failDraftRollback = false;
  const reopened = new SessionRevision();
  reopened.open(model, model.selected, [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original prompt' }], true, 'hist-1');
  await afterLocalIO();
  assert.equal(reopened.editState, 'editing');
  assert.equal(reopened.editCheckNeeded, false);
  assert.equal(reopened.editText, 'edited before transient disk fault');
  assert.equal([...views.values()].map(raw => JSON.parse(raw).phase)[0], 'draft');

  // Continuing to type on the editor must checkpoint cleanly (not rejected by stale rewinding).
  reopened.acknowledgeEditBranchChange();
  reopened.updateEditText('edited after disk recovery');
  await afterLocalIO();
  assert.equal(reopened.editError, '');
  assert.equal([...views.values()].map(raw => JSON.parse(raw).phase)[0], 'editing');
  assert.equal([...views.values()].map(raw => JSON.parse(raw).text)[0], 'edited after disk recovery');
});

test('r3 P1#1: rewinding is deferred past GET /full, rewindAdmitted, and mutations.begin so cold restart never sees unposted rewinding', async () => {
  // Case A: canSend turns false during GET /items/.../full -> ZERO rewinding persisted, cold restart stays in editing.
  {
    const full = 'clipped-full-'.repeat(400);
    const clipped = { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'clipped-full-', full_size: Buffer.byteLength(full, 'utf8') };
    const views = new Map();
    let sendAllowed = true;
    let fullGets = 0;
    const { revision, calls } = createHarness({
      views,
      storageOwner: { process: 'first' },
      items: [clipped],
      canSend: () => sendAllowed,
      handle({ path }) {
        if (!path.endsWith('/full')) return;
        fullGets++;
        if (fullGets === 2) sendAllowed = false;
        return { id: 'u1#0', text: full };
      }
    });
    await afterLocalIO();
    assert.equal(revision.beginEdit('u1#0'), true);
    await afterLocalIO();
    revision.updateEditText('edited clipped draft');
    await afterLocalIO();
    assert.equal(await revision.submitEdit(), false);
    assert.equal(calls.filter(c => c.method === 'POST').length, 0);
    assert.equal(revision.editState, 'editing');
    assert.equal([...views.values()].map(raw => JSON.parse(raw).phase)[0], 'editing', 'GET /full abort must never write rewinding');

    // Cold process restart with a BRAND-NEW storageOwner (zero shared in-memory failureStores).
    const cold = createHarness({ views, storageOwner: { process: 'cold-restart' }, items: [clipped], handle({ path }) { if (path.endsWith('/full')) return { id: 'u1#0', text: full }; } });
    await afterLocalIO();
    assert.equal(cold.revision.editState, 'editing');
    assert.equal(cold.revision.editCheckNeeded, false);
    assert.equal(cold.revision.editText, 'edited clipped draft');
  }

  // Case B: rewindAdmitted fails during GET /items/.../full -> ZERO rewinding persisted, cold restart stays in editing.
  {
    const full = 'branch-moved-'.repeat(400);
    const clipped = { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'branch-moved-', full_size: Buffer.byteLength(full, 'utf8') };
    const views = new Map();
    let fullGets = 0;
    const harness = createHarness({
      views,
      storageOwner: { process: 'first-b' },
      items: [clipped],
      handle({ path }) {
        if (!path.endsWith('/full')) return;
        fullGets++;
        if (fullGets === 2) {
          harness.revision.updateItems([clipped, { id: 'u2#0', seq: 2, role: 'user', kind: 'text', text: 'intervening' }], 'hist-2');
        }
        return { id: 'u1#0', text: full };
      }
    });
    await afterLocalIO();
    assert.equal(harness.revision.beginEdit('u1#0'), true);
    await afterLocalIO();
    harness.revision.updateEditText('draft before move');
    await afterLocalIO();
    assert.equal(await harness.revision.submitEdit(), false);
    assert.equal(harness.calls.filter(c => c.method === 'POST').length, 0);
    assert.equal(harness.revision.editState, 'editing');
    assert.equal([...views.values()].map(raw => JSON.parse(raw).phase)[0], 'editing');

    const cold = createHarness({ views, storageOwner: { process: 'cold-b' }, items: [clipped], handle({ path }) { if (path.endsWith('/full')) return { id: 'u1#0', text: full }; } });
    await afterLocalIO();
    assert.equal(cold.revision.editState, 'editing');
    assert.equal(cold.revision.editCheckNeeded, false);
    assert.equal(cold.revision.editText, 'draft before move');
  }

  // Case C: repo.mutations.begin() fails -> prepare (journal.save) never runs, ZERO rewinding on disk, cold restart stays in editing.
  {
    const views = new Map();
    const mutations = {
      async begin() { throw new HttpFailure(0, 'cache_unavailable'); },
      async finish() {}
    };
    const { revision, calls } = createHarness({
      views,
      storageOwner: { process: 'first-c' },
      mutations
    });
    await afterLocalIO();
    assert.equal(revision.beginEdit('u1#0'), true);
    revision.updateEditText('before mutations begin failure');
    await afterLocalIO();
    assert.equal(await revision.submitEdit(), false);
    assert.equal(calls.filter(c => c.method === 'POST').length, 0);
    assert.equal(revision.editState, 'editing');
    assert.equal([...views.values()].map(raw => JSON.parse(raw).phase)[0], 'editing', 'mutations.begin failure must never persist rewinding');

    const cold = createHarness({ views, storageOwner: { process: 'cold-c' } });
    await afterLocalIO();
    assert.equal(cold.revision.editState, 'editing');
    assert.equal(cold.revision.editCheckNeeded, false);
    assert.equal(cold.revision.editText, 'before mutations begin failure');
  }

  // Case D: repo.mutations.begin() succeeds, prepare (journal.save) fails -> mutations.finish('failed'), ZERO POST, ZERO rewinding on disk.
  {
    const views = new Map();
    const finished = [];
    const mutations = {
      async begin(_p, _m, _b, op) { return { id: op || 'op-1', state: 'pending' }; },
      async finish(record, state) { record.state = state; finished.push(state); }
    };
    const { revision, calls } = createHarness({
      views,
      storageOwner: { process: 'first-d' },
      mutations,
      beforeSave(raw) {
        if (JSON.parse(raw).phase === 'rewinding') throw new Error('disk busy');
      }
    });
    await afterLocalIO();
    assert.equal(revision.beginEdit('u1#0'), true);
    revision.updateEditText('before prepare journal failure');
    await afterLocalIO();
    assert.equal(await revision.submitEdit(), false);
    assert.equal(calls.filter(c => c.method === 'POST').length, 0);
    assert.equal(revision.editState, 'editing');
    assert.equal(revision.editError, 'cache_unavailable');
    assert.deepEqual(finished, ['failed']);
    assert.equal([...views.values()].map(raw => JSON.parse(raw).phase)[0], 'editing');

    const cold = createHarness({ views, storageOwner: { process: 'cold-d' } });
    await afterLocalIO();
    assert.equal(cold.revision.editState, 'editing');
    assert.equal(cold.revision.editCheckNeeded, false);
    assert.equal(cold.revision.editText, 'before prepare journal failure');
  }

  // Case E (Astra r3): 1-shot transient disk_busy during mid-save rollback auto-heals via healFailed() before submitEdit returns,
  // so a cold process restart (brand-new storageOwner, zero shared WeakMap) sees clean editing and ZERO rewinding.
  {
    const views = new Map();
    let sendAllowed = true;
    let rollbackFaultOnce = true;
    const { revision, calls } = createHarness({
      views,
      storageOwner: { process: 'first-e' },
      canSend: () => sendAllowed,
      beforeSave(raw) {
        const parsed = JSON.parse(raw);
        if (parsed.phase === 'rewinding') {
          sendAllowed = false;
        } else if (!sendAllowed && rollbackFaultOnce) {
          rollbackFaultOnce = false;
          throw new Error('disk_busy');
        }
      }
    });
    await afterLocalIO();
    assert.equal(revision.beginEdit('u1#0'), true);
    revision.updateEditText('survives transient rollback fault');
    await afterLocalIO();

    assert.equal(await revision.submitEdit(), false);
    assert.equal(calls.filter(c => c.method === 'POST').length, 0);
    assert.equal(revision.editState, 'editing');
    assert.equal(revision.editError, 'request_updated');
    assert.equal(revision.editText, 'survives transient rollback fault');
    assert.equal([...views.values()].map(raw => JSON.parse(raw).phase)[0], 'editing',
      '1-shot rollback fault must be healed on disk before submitEdit returns');

    // Cold process restart with brand-new storageOwner (no shared WeakMap) stays cleanly in editing.
    const cold = createHarness({ views, storageOwner: { process: 'cold-e' } });
    await afterLocalIO();
    assert.equal(cold.revision.editState, 'editing');
    assert.equal(cold.revision.editCheckNeeded, false);
    assert.equal(cold.revision.editText, 'survives transient rollback fault');
  }
});

test('r2 P1#3: inline unclipping with repeated preview substring never fabricates a synthetic editSourcePrefix', async () => {
  const full = 'original'.repeat(4000);
  const clipped = { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'original', full_size: Buffer.byteLength(full, 'utf8') };
  const unclipped = { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: full };

  const { revision, calls } = createHarness({
    items: [clipped],
    history: 'hist-1',
    handle({ path }) { if (path.endsWith('/full')) throw new Error('unavailable'); }
  });
  await afterLocalIO();
  assert.equal(revision.beginEdit('u1#0'), true);
  await afterLocalIO();
  assert.equal(revision.editSourceState, 'failed');

  // Full prompt arrives inline in transcript snapshot with 4,000 repetitions of the clipped preview.
  revision.updateItems([unclipped], 'hist-1');
  assert.equal(revision.retry(), true);
  assert.equal(revision.editSourceState, 'ready');
  assert.equal(revision.editOriginalText, full);
  assert.equal(revision.editText, full);
  assert.equal(revision.editBranchChanged, false);

  revision.updateEditText('fixed replacement');
  assert.equal(await revision.submitEdit(), true);
  const posts = calls.filter(c => c.method === 'POST');
  assert.equal(posts.length, 2);
  assert.equal(posts[0].body.prompt, full);
  assert.equal(posts[1].body.text, 'fixed replacement', 'must NOT prepend 3,999 repetitions as a synthetic prefix');

  // Also verify inline unclipping fails closed when the full payload disagrees with advertised full_size.
  const mismatched = createHarness({
    items: [clipped],
    history: 'hist-1',
    handle({ path }) { if (path.endsWith('/full')) throw new Error('unavailable'); }
  });
  await afterLocalIO();
  assert.equal(mismatched.revision.beginEdit('u1#0'), true);
  await afterLocalIO();
  mismatched.revision.updateItems([{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'wrong size payload' }], 'hist-1');
  assert.equal(mismatched.revision.retry(), false);
  assert.equal(mismatched.revision.editSourceState, 'failed');
  assert.equal(mismatched.revision.editError, 'session_revision_target_changed');
});
