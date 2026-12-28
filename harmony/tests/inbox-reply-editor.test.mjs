import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import test from 'node:test';

const { InboxReplyEditor } = await import('../entry/src/main/ets/models/InboxReplyEditor.ets');
const preview = (draft, current = () => true) => ({ draft, changes: [{ key: draft }], current });

test('an AI sheet cannot transfer a proposal into a new item or a closed sheet', async () => {
  const editor = new InboxReplyEditor();
  const blocked = Promise.withResolvers();
  const inbox = { savedReplyPreview: id => preview(id), fetchDraftReply: () => blocked.promise };
  editor.open(inbox, 'first');
  const rewriting = editor.generate('summarise');
  editor.open(inbox, 'second');
  blocked.resolve(preview('late'));
  await rewriting;
  assert.equal(editor.generating, false);
  assert.equal(editor.draftText, 'second');
  assert.deepEqual(editor.draftReplyChanges, [{ key: 'second' }]);
  editor.close();
  assert.equal(editor.apply(true, assert.fail), false);
  assert.deepEqual(editor.draftReplyChanges, []);
});

test('a proposal keeps local editing independent of generation and invalidates related field changes together', async () => {
  let valid = true;
  const inbox = { savedReplyPreview: () => preview('first', () => valid), fetchDraftReply: async () => preview('generated') };
  const editor = new InboxReplyEditor();
  editor.open(inbox, 'one');
  const generating = editor.generate('rewrite');
  editor.edit('own reply');
  await generating;
  assert.equal(editor.draftText, 'own reply');
  let calls = 0;
  assert.equal(editor.apply(false, (text, changes) => {
    calls++;
    assert.equal(text, 'own reply');
    assert.deepEqual(changes, []);
    return true;
  }), true);
  assert.equal(calls, 1);
  valid = false;
  assert.deepEqual(editor.draftReplyChanges, []);
  assert.equal(editor.apply(true, assert.fail), false);
  assert.equal(editor.generationError, 'request_updated');
});
