import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const read = name => readFileSync(new URL('../entry/src/main/ets/' + name, import.meta.url), 'utf8');
function part(source, first, last) {
  const start = source.indexOf(first), end = source.indexOf(last, start + first.length);
  assert.ok(start >= 0 && end > start, 'missing production boundary ' + first);
  return source.slice(start, end);
}
function compile(source, names) {
  const js = stripTypeScriptTypes(source.replace(/^export /gm, '').replace(/@(Local|Computed|Trace|ObservedV2)\s+|@Monitor\([^)]*\)\s*/g, ''));
  return new Function(js + '\nreturn {' + names.join(',') + '};')();
}

const side = read('components/Conversation.ets');
// Exercise the actual split monitor and native callbacks in either completion
// order. A two-way sheet binding also writes its old value on dismissal.
const sheet = part(side, 'this.sideSessionPageBuilder(), {', ' })');
const callbacks = sheet.slice(sheet.indexOf('onDisappear:'));
const twoWay = side.includes('.bindSheet($$this.sideSheetOpen, this.sideSessionPageBuilder()');
const sideLocals = side.split('\n').filter(line => line.includes('@Local') && /private sideSheet\w+[:?]/.test(line));
const { Side } = compile([
  part(read('core/SideFold.ts'), 'export function shouldUseSideSplitPane(', '\n}').concat('\n}'),
  'class Side {', ...sideLocals,
  part(side, '  @Computed get usesSideSplitPane()', '  private executeSlashCommand('),
  ' attach(){return {', callbacks, '};}', '}'
].join('\n'), ['Side']);

function openSide(live = false) {
  const page = Object.assign(new Side(), {
    environment: { foldPosture: 'dual_unfolded' }, dock: { availableWidth: 540 },
    activeSideTabId: live ? 'live:one' : 'draft:one', activeSideRow: live ? { id: 'one' } : undefined, wasUsingSideSplitPane: false
  });
  page.sideSheetOpen = true;
  const resize = width => { page.dock.availableWidth = width; page.sideSplitModeChanged(); };
  const close = () => { const handlers = page.attach(); return () => { if (twoWay) page.sideSheetOpen = false; handlers.onDisappear(); }; };
  return { page, resize, close };
}

for (const live of [false, true]) {
  test('R32 old ' + (live ? 'live' : 'draft') + ' sheet cannot dismiss its successor after 540 → 600 → 540', () => {
    const { page, resize, close } = openSide(live), old = close();
    const original = [page.activeSideTabId, page.activeSideRow];
    resize(600); assert.equal(page.usesSideSplitPane, true); assert.equal(page.sideSheetOpen, false);
    resize(540); assert.equal(page.sideSheetOpen, true);
    const current = close();
    old(); old();
    assert.deepEqual([page.sideSheetOpen, page.activeSideTabId, page.activeSideRow], [true, ...original]);
    current();
    assert.deepEqual([page.sideSheetOpen, page.activeSideTabId, page.activeSideRow], [false, '', undefined]);
  });
}

test('R32 normal inline disappearance preserves the active tab through repeated folds in reverse order', () => {
  const { page, resize, close } = openSide();
  const first = close();
  resize(600); first(); assert.equal(page.activeSideTabId, 'draft:one');
  resize(540);
  const pending = [];
  for (let i = 0; i < 4; i++) { pending.push(close()); resize(600); resize(540); }
  page.activeSideTabId = 'draft:second';
  pending.reverse().forEach(dismiss => dismiss());
  assert.deepEqual([page.sideSheetOpen, page.activeSideTabId], [true, 'draft:second']);
});

test('R32 dismissal from an earlier presentation cannot close a new tab at unchanged width', () => {
  const { page, close } = openSide(true), old = close();
  page.sideSheetOpen = false;
  page.activeSideTabId = 'draft:two'; page.activeSideRow = undefined;
  page.sideSheetOpen = true;
  old();
  assert.deepEqual([page.sideSheetOpen, page.activeSideTabId], [true, 'draft:two']);
});

test('review P2-17: replacing side-sheet content invalidates prior presentation against stale onDisappear', () => {
  const { page, close } = openSide(true), old = close();
  const replacement = { id: 'two' };
  page.presentSideTarget(replacement, 'live:two');
  old();
  assert.deepEqual([page.sideSheetOpen, page.activeSideTabId, page.activeSideRow], [true, 'live:two', replacement]);
});

test('review P2-17: interactive onWillDismiss racing a replacement preserves the replacement row and tab', () => {
  const { page } = openSide(true);
  const oldHandlers = page.attach();
  let dismissed = false;
  oldHandlers.onWillDismiss({ dismiss() { dismissed = true; } });
  assert.equal(dismissed, true);
  assert.deepEqual([page.sideSheetOpen, page.activeSideTabId, page.activeSideRow], [false, '', undefined]);
  const replacement = { id: 'next' };
  page.presentSideTarget(replacement, 'live:next');
  oldHandlers.onDisappear();
  assert.deepEqual([page.sideSheetOpen, page.activeSideTabId, page.activeSideRow], [true, 'live:next', replacement]);
});
