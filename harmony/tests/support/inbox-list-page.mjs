import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { Wire } from '../../entry/src/main/ets/models/Wire.ets';
import { reconcileBoundRows } from '../../entry/src/main/ets/models/RowBinding.ets';
import { InboxWorkspace, inboxLineKey, inboxSourceLabelFilter, inboxTier, inboxTierLabel } from '../../entry/src/main/ets/models/InboxWorkspace.ets';
import { canMergeCount, normalizeInboxBulkTier } from '../../entry/src/main/ets/core/InboxActions.ts';
import { formatInboxRetryToast, needsInboxRetryConfirm } from '../../entry/src/main/ets/core/InboxBulkRetry.ts';
import { itemFolderBy, itemFolderPath, validateInboxFolderPath } from '../../entry/src/main/ets/core/InboxFolders.ts';
import { computeBatchEligibility, selectAllBatchItems, toggleBatchItem } from '../../entry/src/main/ets/core/BatchSelection.ts';

// Exercise the page's own handlers without a renderer. Keep contiguous method
// groups so a change to a production helper is visible in the host tests.
const copy = JSON.parse(readFileSync(new URL('../../entry/src/main/resources/base/element/files_worktree_kb_inbox.json', import.meta.url), 'utf8')).string;
const source = readFileSync(new URL('../../entry/src/main/ets/components/InboxWorkspacePage.ets', import.meta.url), 'utf8');
function block(from, to) {
  const begin = source.indexOf(from), end = source.indexOf(to, begin + 1);
  assert.ok(begin >= 0 && end > begin, 'Inbox page entry point: ' + from);
  return source.slice(begin, end);
}
const pageClass = stripTypeScriptTypes([
  block('class BoundInboxSection', '@ComponentV2').replaceAll('@Trace ', ''),
  'class Page {',
  block('  private scheduleBackgroundRefresh(', '  private setInboxSearchFocused('),
  block("  @Monitor('model.profile') profileChanged(", '  private consumeHandoff(').replace("@Monitor('model.profile') ", ''),
  block('  private syncItemRows(', "  @Monitor('sheetOpen')"),
  block('  private confirmReply(', '  private confirmConversationSend('),
  block('  private visibleInboxRows(', '  private clearInboxSelection('),
  block('  private retryFailedTargets(', '  private inboxSectionKey('),
  block('  private openDraftReplyFor(', '  private async mergeSelected('),
  block('  private async retryFailedSelected(', '  private async runDoneBatchForRow('),
  block('  private resolvedClearTier(', '  @Builder rowContextMenu('),
  block('  private groupOpen(', '  private isSectionTappable('),
  block('  private makeDraftApplyHandler(', '  @Builder sheetContent(').replace('@Builder ', ''),
  block('  private closeMoveFolder(', '  private async submitFolderSettings('),
  '}'
].join('\n'));

export function createInboxListPage(model, workspace) {
  const timers = new Map(), dialogs = [], signals = [];
  let timer = 0, sheet, onPush;
  const dependencies = {
    Wire, InboxWorkspace, inboxTierLabel, inboxLineKey, inboxSourceLabelFilter, inboxTier, canMergeCount, normalizeInboxBulkTier, reconcileBoundRows,
    formatInboxRetryToast, needsInboxRetryConfirm,
    itemFolderBy, itemFolderPath, validateInboxFolderPath,
    computeBatchEligibility, selectAllBatchItems, toggleBatchItem,
    formatCrossPaneComposerSnippet: () => '',
    Symbols: { check: 'symbol.check' },
    $r: id => id,
    Haptics: { tap() {}, success() { signals.push('success'); }, error() { signals.push('error'); } }, Motion: { state() {}, run: (_, __, apply) => apply() },
    tr: key => copy.find(item => item.name === key)?.value || key, trError: key => key,
    toastCenter: {
      success(text, label, undo) { signals.push({ kind: 'success', text, label, undo }); },
      error(text, label, undo) { signals.push({ kind: 'error', text, label, undo }); },
      info(text) { signals.push({ kind: 'info', info: text }); }
    }, defaultInboxTab: () => 'inbox',
    setTimeout: callback => { timers.set(++timer, callback); return timer; },
    clearTimeout: key => timers.delete(key),
    InboxDraftReplySheet: binding => { sheet = binding; }
  };
  const Page = Function(...Object.keys(dependencies), pageClass + '\nreturn Page;')(...Object.values(dependencies));
  model.observeEvents = listener => { onPush = listener; return () => { onPush = undefined; }; };
  const page = Object.assign(new Page(), {
    workspace, model, active: true, visible: true, list: true,
    itemRowBindings: [], cachedVisibleInboxRows: [], sections: [], expandedTiers: [], collapsedSources: [], foldRevision: 0,
    focusedRowIndex: -1, draftReplyRequest: 0, retryConfirmSeq: 0, retryProjectionScanCount: 0,
    retryableCachePickRev: -1, retryableCacheHasSelected: false, retryableCacheProfileId: '', cachedRetryTargets: [],
    bgRefreshTimer: -1, refreshRevision: 0,
    inboxListPlacement: { visibility: new Map([['core/inbox.selection-actions', 'pinned']]) },
    environment: { reduceMotion: true }, grouping: { byTime: false, load() {} }, onTabChanged() {}, onChanged() {},
    uiContext: () => ({}), getUIContext: () => ({ showAlertDialog: dialog => dialogs.push(dialog) }),
    requestLabel: row => row.title, consumeHandoff() {}
  });
  return {
    page, dialogs, signals,
    draftBinding() {
      page.draftReplySheetBuilder();
      return sheet;
    },
    closeDraft() {
      page.draftReplySheetBuilder();
      sheet.onClose();
    },
    push() {
      onPush(JSON.stringify({ type: 'inbox' }));
      const callbacks = [...timers.values()];
      timers.clear();
      for (const callback of callbacks) callback();
    }
  };
}
