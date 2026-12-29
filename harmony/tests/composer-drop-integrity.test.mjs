import './support/client-model-host.mjs';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import assert from 'node:assert/strict';
import test from 'node:test';
import * as drop from '../entry/src/main/ets/core/DragDropPayload.ts';
import { utf8Bytes } from '../entry/src/main/ets/core/TranscriptCache.ts';
import { stopClientTimers } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const src = readFileSync(new URL('../entry/src/main/ets/components/ConversationControllers.ets', import.meta.url), 'utf8');
const controls = ['runConversationComposerDrop', 'stripConversationDroppedSnippet', 'conversationDropChipKey'];
const body = controls.map(name => {
  const start = src.indexOf('export function ' + name + '(');
  assert.ok(start >= 0, name);
  return src.slice(start + 'export '.length, src.indexOf('\n}', start) + 2);
}).join('\n');
const notices = [];
const env = {
  ...drop, utf8Bytes, Tokens: { maxMessage: 100000 },
  extractUnifiedDropRecords: records => records,
  DragResult: { DRAG_FAILED: 'refused', DRAG_SUCCESSFUL: 'accepted' },
  Haptics: { semantic() {}, tap() {} }, tr: key => key, toastCenter: { info() {}, error() { notices.push('error'); }, success() { notices.push('ok'); } }
};
const api = new Function(...Object.keys(env), stripTypeScriptTypes(body) +
  '\nreturn { ' + controls.join(',') + ' };')(...Object.values(env));
const ref = { kind: 'meeting_item', id: 'scheduled', title: 'Design' };
const snippet = drop.formatCrossPaneComposerSnippet(ref);
const structured = drop.serializeCrossPaneDrop(ref);

function fixture(t, text) {
  const model = new ClientModel();
  model.useDemo();
  t.after(() => stopClientTimers(model));
  model.draft = text;
  model.draftLoading = false;
  notices.length = 0;
  let chips = [], key = '';
  const host = {
    model, canAcceptDrop: true, droppedRefSnippets: new Map(),
    getDroppedChipsTargetKey: () => key, setDroppedChipsTargetKey: k => { key=k; },
    getDroppedRefChips: () => chips, setDroppedRefChips: v => { chips=v; },
    dropChipKey: api.conversationDropChipKey,
    selection: drop.ComposerDropSelection ? new drop.ComposerDropSelection() : undefined,
    publish: next => { host.selection = next; chips = next.chips; }
  };
  function apply(value) {
    let status;
    api.runConversationComposerDrop(host, {
      getData: () => Array.isArray(value) ? value : [{kind:'text', text:value}], setResult: s => {status=s;}
    });
    return status;
  }
  return { model, host, chips: () => chips, apply };
}

for (const [kind, text] of [['reference', structured], ['plain', '文字']]) {
  test('drop integrity rejects a UTF-8 overflow without claiming a ' + kind + ' was added', t => {
    const original = '字'.repeat(33333);
    const editor = fixture(t, original);
    assert.equal(editor.apply(text), 'refused');
    assert.deepEqual(editor.chips(), []);
    assert.equal(editor.model.draft, original);
  });
}

test('drop integrity removing a reference preserves identical user text and whitespace', t => {
  const previous = '  ' + snippet + '\n\n\nuser words  ';
  const editor = fixture(t, previous);
  assert.equal(editor.apply(structured), 'accepted');
  assert.equal(editor.chips().length, 1);
  const selection = editor.host.selection;
  const strip = api.stripConversationDroppedSnippet;
  const draft = editor.model.draft;
  const actual = selection ? selection.without(editor.chips()[0], draft, strip).text : strip(draft, snippet);
  assert.equal(actual, previous);
});

test('drop integrity a stale composer cannot announce an accepted edit', t => {
  const editor = fixture(t, 'existing');
  editor.model.draftLoading = true;
  assert.equal(editor.apply(structured), 'refused');
  assert.deepEqual(editor.chips(), []);
  assert.equal(editor.model.draft, 'existing');
});

test('drop integrity accepts an exact fit, including the inserted newline', t => {
  const original = '字'.repeat(33332);
  const editor = fixture(t, original);
  assert.equal(editor.apply('字'), 'accepted');
  assert.equal(editor.model.draft, original + '\n字');
});

test('drop integrity changing managers invalidates an earlier duplicate key', t => {
  const e = fixture(t, '');
  assert.equal(e.apply(structured), 'accepted');
  e.model.profile.manager = 'other';
  e.model.draft = 'next';
  assert.equal(e.apply(structured), 'accepted');
  assert.equal(e.model.draft, 'next\n' + snippet);
  assert.equal(e.chips().length, 1);
});

test('drop integrity refuses a busy attachment editor before accepting a file', t => {
  const e = fixture(t, 'original');
  e.model.demo = false;
  let requested = 0;
  e.host.attachments = { busy: true, addDroppedUris: async () => { requested++; return 0; } };
  assert.equal(e.apply([{kind: 'uri', uri: 'file:///data/photo.jpg'}]), 'refused');
  assert.equal(requested, 0);
});

test('drop integrity signals file import success only after the selection commits', async t => {
  const e = fixture(t, 'original');
  e.model.demo = false;
  const reply = Promise.withResolvers();
  e.host.attachments = { busy: false, addDroppedUris: () => reply.promise };
  assert.equal(e.apply([{kind: 'uri', uri: 'file:///data/photo.jpg'}]), 'accepted');
  const early = notices.slice();
  reply.resolve(0);
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(early, []);
  assert.deepEqual(notices, ['error']);
});

test('drop integrity relinquishes chip on ambiguous prefix-colliding paste instead of corrupting user text', t => {
  const codeRef = { kind: 'code_file', path: 'a', label: 'a' };
  const codeStructured = drop.serializeCrossPaneDrop(codeRef);
  const editor = fixture(t, 'go');
  assert.equal(editor.apply(codeStructured), 'accepted');
  assert.equal(editor.model.draft, 'go @a');
  assert.equal(editor.chips().length, 1);
  // Paste ' @abc' before ' @a' -> 'go @abc @a': greedy prefix matching would falsely pin the chip onto '@a' inside '@abc'.
  editor.model.draft = 'go @abc @a';
  const owner = JSON.stringify([editor.model.target(), editor.model.pairingRevision()]);
  const updated = editor.host.selection.current(owner, editor.model.draft);
  assert.deepEqual(updated.chips, [], 'ambiguous edit must relinquish chip instead of rebinding onto user text');
  const afterRemove = updated.without(editor.chips()[0], editor.model.draft, api.stripConversationDroppedSnippet);
  assert.equal(afterRemove.text, 'go @abc @a', 'removing relinquished chip must never corrupt user text into gobc @a');

  // Direct suffix fusion ('go @a' -> 'go @abc') must also relinquish instead of stripping '@a' into 'gobc'.
  const fused = fixture(t, 'go');
  assert.equal(fused.apply(codeStructured), 'accepted');
  fused.model.draft = 'go @abc';
  const fusedOwner = JSON.stringify([fused.model.target(), fused.model.pairingRevision()]);
  assert.deepEqual(fused.host.selection.current(fusedOwner, fused.model.draft).chips, []);

  // Ambiguous duplicate-token paste with a whitespace boundary ('go @a' -> 'go @a @a') cannot tell which '@a'
  // belongs to the chip, so editMinStart = Math.min(maxPrefix, minTail) must relinquish it cleanly too.
  const dup = fixture(t, 'go');
  assert.equal(dup.apply(codeStructured), 'accepted');
  dup.model.draft = 'go @a @a';
  const dupOwner = JSON.stringify([dup.model.target(), dup.model.pairingRevision()]);
  assert.deepEqual(dup.host.selection.current(dupOwner, dup.model.draft).chips, []);
});

test('drop integrity mixed text + URI drop while busy or queueRecoveryPending preserves error toast and fails drag', t => {
  for (const flag of ['busy', 'queueRecoveryPending']) {
    const editor = fixture(t, 'start');
    editor.model.demo = false;
    let requested = 0;
    editor.host.attachments = {
      busy: flag === 'busy',
      queueRecoveryPending: flag === 'queueRecoveryPending',
      addDroppedUris: async () => { requested++; return 0; }
    };
    const status = editor.apply([
      { kind: 'text', text: 'extra note' },
      { kind: 'uri', uri: 'file:///data/photo.jpg' }
    ]);
    assert.equal(requested, 0, flag + ' must block attachment import');
    assert.equal(status, 'refused', flag + ' mixed drop must report DRAG_FAILED');
    assert.deepEqual(notices, ['error'], flag + ' must preserve rejection toast without overwriting with success');
    assert.equal(editor.model.draft, 'start\nextra note');
  }
});
