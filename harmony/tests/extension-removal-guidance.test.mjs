import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, existsSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

import {
  extensionOperationErrorKey,
  formatExtensionRemoveMessage,
} from '../entry/src/main/ets/core/LarkBotTokenSource.ts';

const here = fileURLToPath(new URL('.', import.meta.url));
const resources = [
  'base',
  'en_US',
  'zh_CN',
  'ja_JP',
];
const REQUIRED_KEYS = ['ext_remove_data_kept_body', 'ext_storage_choice_required'];

test('storage_choice_required maps to the admin guidance key and nothing else', () => {
  assert.equal(extensionOperationErrorKey('storage_choice_required'), 'ext_storage_choice_required');
  assert.equal(extensionOperationErrorKey('restore_changed'), '');
  assert.equal(extensionOperationErrorKey(''), '');
  assert.equal(extensionOperationErrorKey('has_dependents'), '');
});

test('remove confirmation states fixed retention, the keep reason and warnings', () => {
  const message = formatExtensionRemoveMessage(
    'Health',
    'always kept body',
    'claimed reason',
    ['token warning'],
  );
  assert.match(message, /^Health\n\n/);
  assert.match(message, /always kept body/);
  assert.match(message, /claimed reason/);
  assert.match(message, /token warning/);
  // No empty paragraphs when the server has no reason and there are no warnings.
  const plain = formatExtensionRemoveMessage('Notes', 'body', '', []);
  assert.equal(plain, 'Notes\n\nbody');
});

test('uninstall and admin-guidance keys ship in all four Harmony resources', () => {
  for (const locale of resources) {
    const path = `${here}../entry/src/main/resources/${locale}/element/extension_uninstall.json`;
    assert.ok(existsSync(path), `${locale} string.json exists`);
    const doc = JSON.parse(readFileSync(path, 'utf8'));
    const values = new Map(doc.string.map((item) => [item.name, item.value]));
    for (const key of REQUIRED_KEYS) {
      const value = values.get(key);
      assert.equal(typeof value, 'string', `${locale} has ${key}`);
      assert.ok(value.trim().length > 0, `${locale} ${key} is non-empty`);
    }
    const body = values.get('ext_remove_data_kept_body');
    assert.ok(body.includes('/admin'), `${locale} body points to /admin`);
    // Harmony has no delete switch, so its copy must not instruct unchecking one.
    assert.doesNotMatch(body, /uncheck|取消勾选|チェックを外す/, `${locale} offers no uncheck option`);
    assert.ok(/always keeps|始终保留|常に保持/.test(body), `${locale} states retention is fixed`);
    const choice = values.get('ext_storage_choice_required');
    assert.ok(choice.includes('/admin'), `${locale} choice guidance points to /admin`);
  }
});
