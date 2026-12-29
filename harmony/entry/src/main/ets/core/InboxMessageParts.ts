/**
 * Pure grouping and numbering helpers for Inbox message parts (`MessagePart`).
 *
 * Consecutive inline parts sharing a `block_id` form one block (one paragraph, one list item, one quote), as
 * `docs/extensions/extension-messaging.md` describes and iOS renders (`LarkMessagingBridge` / `LarkRichNode`).
 * Ordered list items number from the item run's `start` per nesting level, so grouped parts draw one marker
 * instead of repeating bullets, quote markers or "1." labels. Parts without block fields stay standalone so
 * older payloads render exactly as before.
 *
 * Zero ArkUI or platform dependencies so host `node --test` suites can import directly.
 */

const INBOX_PART_BLOCKS: readonly string[] = [
  'paragraph', 'heading1', 'heading2', 'heading3', 'quote', 'code', 'list_item'
];
const INBOX_INLINE_PART_KINDS: readonly string[] = ['text', 'mention', 'link', 'emoji'];
const INBOX_MAX_LIST_LEVEL: number = 8;

export interface InboxMessagePartGroup {
  /** Empty for a standalone part that uses the legacy per-part rendering. */
  readonly block: string;
  /** Prefix drawn once before the block's parts: '• ', '1. ', '› ', or empty. */
  readonly marker: string;
  readonly level: number;
  readonly parts: Record<string, Object>[];
}

export interface InboxInlineMarkStyle {
  readonly bold: boolean;
  readonly italic: boolean;
  readonly underline: boolean;
  readonly strike: boolean;
  readonly code: boolean;
}

/** Nesting steps for a list item's indentation, clamped to the parser's supported level. */
export function inboxListIndentSteps(level: number): number {
  if (!Number.isFinite(level) || level <= 0) return 0;
  return Math.min(INBOX_MAX_LIST_LEVEL, Math.floor(level));
}

/** The five documented inline marks of a messaging Part (docs/extensions/extension-messaging.md). */
export function inboxInlineMarkStyle(part: Record<string, Object>): InboxInlineMarkStyle {
  const raw = part['marks'];
  const marks: string[] = Array.isArray(raw)
    ? (raw as Object[]).filter((mark: Object): boolean => typeof mark === 'string').map((mark: Object): string => mark as string)
    : [];
  return {
    bold: marks.includes('bold'),
    italic: marks.includes('italic'),
    underline: marks.includes('underline'),
    strike: marks.includes('strike'),
    code: marks.includes('code')
  };
}

interface InboxPartListInfo {
  readonly ordered: boolean;
  readonly level: number;
  readonly start?: number;
}

interface IndexedPart {
  readonly index: number;
  readonly part: Record<string, Object>;
}

interface InboxPartDraft {
  readonly block: string;
  readonly blockId: string;
  readonly itemId: string;
  readonly list: InboxPartListInfo;
}

interface InboxListRun {
  readonly ordered: boolean;
  start: number;
  count: number;
}

interface InboxOutputEntry {
  readonly firstIndex: number;
  readonly block: string;
  readonly list: InboxPartListInfo | null;
  readonly parts: Record<string, Object>[];
  /** A blockless part drawn between parts of one list item does not break that item's list numbering. */
  readonly insideListItem: boolean;
}

function wireText(value: Record<string, Object>, key: string, fallback: string = ''): string {
  const item = value[key];
  return typeof item === 'string' ? item as string : fallback;
}

function wireRecord(value: Object | undefined | null): Record<string, Object> {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function partKind(part: Record<string, Object>): string {
  return wireText(part, 'kind');
}

function partBlock(part: Record<string, Object>): string {
  const block = wireText(part, 'block');
  return INBOX_PART_BLOCKS.includes(block) ? block : '';
}

function partBlockId(part: Record<string, Object>): string {
  return wireText(part, 'block_id');
}

function isInlinePart(part: Record<string, Object>): boolean {
  return INBOX_INLINE_PART_KINDS.includes(partKind(part));
}

function partList(part: Record<string, Object>): InboxPartListInfo {
  const raw = wireRecord(part['list']);
  const ordered = raw['ordered'] === true;
  const rawLevel = raw['level'];
  const level = typeof rawLevel === 'number' && Number.isFinite(rawLevel as number)
    ? Math.max(0, Math.min(INBOX_MAX_LIST_LEVEL, Math.floor(rawLevel as number))) : 0;
  const rawStart = raw['start'];
  if (typeof rawStart === 'number' && Number.isFinite(rawStart as number) && (rawStart as number) >= 0) {
    return { ordered, level, start: Math.floor(rawStart as number) };
  }
  return { ordered, level };
}

export function groupInboxMessageParts(parts: readonly Record<string, Object>[]): InboxMessagePartGroup[] {
  if (!parts.length) return [];
  const drafts: InboxPartDraft[] = [];
  const draftOf: number[] = [];
  const pending: boolean[] = [];
  const itemDraftById: Map<string, number> = new Map<string, number>();
  let openDraft: number = -1;

  for (let index = 0; index < parts.length; index++) {
    const part = parts[index];
    const block = partBlock(part);
    if (isInlinePart(part) && !block) {
      draftOf.push(-1);
      pending.push(true);
      continue;
    }
    if (!isInlinePart(part) || !block) {
      draftOf.push(-1);
      pending.push(false);
      openDraft = -1;
      continue;
    }
    const blockId = partBlockId(part);
    let draftIndex = -1;
    if (block === 'list_item') {
      // Consecutive spans of one item share its block_id; without one each part is its own item.
      const itemId = blockId || ('auto:' + String(index));
      if (openDraft >= 0 && drafts[openDraft].block === 'list_item' && drafts[openDraft].itemId === itemId) {
        draftIndex = openDraft;
      } else if (blockId && itemDraftById.has(blockId)) {
        // A blockless part (such as an inline picture) may interrupt an item without starting a new one.
        draftIndex = itemDraftById.get(blockId) as number;
      } else {
        draftIndex = drafts.length;
        drafts.push({ block, blockId, itemId, list: partList(part) });
        if (blockId) itemDraftById.set(blockId, draftIndex);
      }
    } else {
      if (openDraft >= 0 && drafts[openDraft].block === block) {
        if (blockId) {
          if (drafts[openDraft].blockId === blockId) draftIndex = openDraft;
        } else {
          // Without a block_id, consecutive blocks of the same kind merge into one.
          draftIndex = openDraft;
        }
      }
      if (draftIndex < 0) {
        draftIndex = drafts.length;
        drafts.push({ block, blockId, itemId: '', list: partList(part) });
      }
    }
    draftOf.push(draftIndex);
    pending.push(false);
    openDraft = draftIndex;
  }

  // An @, link, emoji or text without a block joins the block around it: the one before it, or the one after
  // when nothing before it is in a block (it starts the message, or follows a picture).
  for (let index = 0; index < parts.length; index++) {
    if (!pending[index]) continue;
    let target = -1;
    for (let j = index - 1; j >= 0; j--) {
      if (pending[j]) continue;
      if (draftOf[j] >= 0) target = draftOf[j];
      break;
    }
    if (target < 0) {
      for (let k = index + 1; k < parts.length; k++) {
        if (pending[k]) continue;
        if (draftOf[k] >= 0) target = draftOf[k];
        break;
      }
    }
    if (target >= 0) {
      draftOf[index] = target;
    }
    pending[index] = false;
  }

  const entriesByDraft: IndexedPart[][] = [];
  for (let draftIndex = 0; draftIndex < drafts.length; draftIndex++) {
    entriesByDraft.push([]);
  }
  for (let index = 0; index < parts.length; index++) {
    const target = draftOf[index];
    if (target >= 0) entriesByDraft[target].push({ index, part: parts[index] });
  }

  const listSpans: { first: number; last: number }[] = [];
  const outputs: InboxOutputEntry[] = [];
  for (let draftIndex = 0; draftIndex < drafts.length; draftIndex++) {
    const entries = entriesByDraft[draftIndex];
    if (!entries.length) continue;
    entries.sort((a: IndexedPart, b: IndexedPart) => a.index - b.index);
    const draft = drafts[draftIndex];
    if (draft.block === 'list_item' && entries.length > 1) {
      listSpans.push({ first: entries[0].index, last: entries[entries.length - 1].index });
    }
    outputs.push({
      firstIndex: entries[0].index,
      block: draft.block,
      list: draft.block === 'list_item' ? draft.list : null,
      parts: entries.map((entry: IndexedPart) => entry.part),
      insideListItem: false
    });
  }
  for (let index = 0; index < parts.length; index++) {
    if (!pending[index] && draftOf[index] < 0) {
      let insideListItem = false;
      for (const span of listSpans) {
        if (span.first < index && index < span.last) insideListItem = true;
      }
      outputs.push({ firstIndex: index, block: '', list: null, parts: [parts[index]], insideListItem });
    }
  }
  outputs.sort((a: InboxOutputEntry, b: InboxOutputEntry) => a.firstIndex - b.firstIndex);

  const groups: InboxMessagePartGroup[] = [];
  const runs: InboxListRun[] = [];
  for (const output of outputs) {
    if (output.block !== 'list_item' || !output.list) {
      if (!output.insideListItem) runs.length = 0;
      groups.push({
        block: output.block,
        marker: output.block === 'quote' ? '› ' : '',
        level: 0,
        parts: output.parts
      });
      continue;
    }
    const info = output.list;
    while (runs.length > info.level + 1) runs.pop();
    while (runs.length <= info.level) {
      runs.push({ ordered: info.ordered, start: 1, count: 0 });
    }
    let run = runs[info.level];
    if (run.ordered !== info.ordered) {
      run = { ordered: info.ordered, start: 1, count: 0 };
      runs[info.level] = run;
    }
    if (run.count === 0 && info.start !== undefined) run.start = info.start;
    const marker = info.ordered ? String(run.start + run.count) + '. ' : '• ';
    run.count += 1;
    groups.push({ block: 'list_item', marker, level: info.level, parts: output.parts });
  }
  return groups;
}
