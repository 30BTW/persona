import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

// Execute the page's fields, lifecycle and action handlers without declarative ArkUI builders.
export async function sideSessionPage(Wire) {
  const source = readFileSync(new URL('../../entry/src/main/ets/components/SideSessionsViews.ets', import.meta.url), 'utf8');
  const start = source.indexOf('export struct SideSessionPage {');
  const end = source.indexOf('@Builder switcherMenu()', start);
  assert.ok(start > 0 && end > start, 'the side session page handlers must be present');
  const declarations = source.match(/^const sideSessionDrafts[\s\S]*?const MAX_RETAINED_SIDE_DRAFTS\s*=\s*\d+;/m)?.[0] || '';
  const helper = source.includes("from '../core/SideReplyDrafts'")
    ? await import('../../entry/src/main/ets/core/SideReplyDrafts.ts') : undefined;
  assert.ok(declarations || helper?.sideReplyDrafts, 'load the production side draft owner');
  const page = source.slice(start, end).replace('export struct SideSessionPage', 'class SideSessionPage')
    .replace(/@Monitor\([^\n]*\)/g, '').replace(/@(Require|Local|Param|Event)\s+/g, '') + '}';
  const body = stripTypeScriptTypes(declarations + '\n' + page);
  return new Function('Wire', 'sideReplyDrafts', 'Haptics', 'toastCenter', 'tr', body + '\nreturn SideSessionPage;')(
    Wire, helper?.sideReplyDrafts, { tap() {}, success() {} }, { error() {} }, key => key);
}
