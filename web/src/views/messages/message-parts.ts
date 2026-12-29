// Pure block grouping for Messaging `parts`, mirroring the iOS `LarkRichNode` and Harmony `groupInboxMessageParts`
// semantics (docs/extensions/extension-messaging.md): consecutive inline parts sharing a `block_id` form one block
// (one paragraph, one list item, one quote), inline parts without a block join the surrounding block, and ordered
// lists advance per level so each item draws one marker.
import { MESSAGING_BLOCKS, type MessagingPart } from "../../lib/extension-wire";

const INLINE_KINDS = new Set(["text", "mention", "link", "emoji"]);
const BLOCK_SET = new Set<string>(MESSAGING_BLOCKS);
const MAX_LIST_LEVEL = 8;

export interface MessagingPartList {
  ordered: boolean;
  level: number;
  start?: number;
}

export interface MessagingPartGroup {
  /** Empty for a standalone part that uses the legacy per-part rendering. */
  block: string;
  /** Prefix drawn once before the block's parts: "• ", "1. ", "› ", or empty. */
  marker: string;
  level: number;
  parts: MessagingPart[];
}

interface BlockFields {
  block?: string;
  block_id?: string;
  list?: { ordered?: boolean; level?: number; start?: number };
}

interface Draft {
  block: string;
  blockId: string;
  itemId: string;
  list: MessagingPartList;
}

interface IndexedPart {
  index: number;
  part: MessagingPart;
}

interface Output {
  firstIndex: number;
  block: string;
  list: MessagingPartList | null;
  parts: MessagingPart[];
  insideListItem: boolean;
}

interface ListRun {
  ordered: boolean;
  start: number;
  count: number;
}

function fieldsOf(part: MessagingPart): BlockFields {
  return part as BlockFields;
}

function partBlock(part: MessagingPart): string {
  const block = fieldsOf(part).block;
  return typeof block === "string" && BLOCK_SET.has(block) ? block : "";
}

function partBlockId(part: MessagingPart): string {
  const id = fieldsOf(part).block_id;
  return typeof id === "string" ? id : "";
}

function partList(part: MessagingPart): MessagingPartList {
  const raw = fieldsOf(part).list;
  const ordered = raw?.ordered === true;
  const rawLevel = raw?.level;
  const level = typeof rawLevel === "number" && Number.isFinite(rawLevel)
    ? Math.max(0, Math.min(MAX_LIST_LEVEL, Math.floor(rawLevel)))
    : 0;
  const rawStart = raw?.start;
  if (typeof rawStart === "number" && Number.isFinite(rawStart) && rawStart >= 0) {
    return { ordered, level, start: Math.floor(rawStart) };
  }
  return { ordered, level };
}

export function groupMessageParts(parts: readonly MessagingPart[]): MessagingPartGroup[] {
  if (!parts.length) return [];
  const drafts: Draft[] = [];
  const draftOf: number[] = [];
  const pending: boolean[] = [];
  const itemDraftById = new Map<string, number>();
  let openDraft = -1;

  for (let index = 0; index < parts.length; index++) {
    const part = parts[index];
    const block = partBlock(part);
    if (INLINE_KINDS.has(part.kind) && !block) {
      draftOf.push(-1);
      pending.push(true);
      continue;
    }
    if (!INLINE_KINDS.has(part.kind) || !block) {
      draftOf.push(-1);
      pending.push(false);
      openDraft = -1;
      continue;
    }
    const blockId = partBlockId(part);
    let draftIndex = -1;
    if (block === "list_item") {
      // Consecutive spans of one item share its block_id; without one each part is its own item.
      const itemId = blockId || `auto:${index}`;
      if (openDraft >= 0 && drafts[openDraft].block === "list_item" && drafts[openDraft].itemId === itemId) {
        draftIndex = openDraft;
      } else if (blockId && itemDraftById.has(blockId)) {
        // A blockless part (such as an inline picture) may interrupt an item without starting a new one.
        draftIndex = itemDraftById.get(blockId)!;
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
        drafts.push({ block, blockId, itemId: "", list: partList(part) });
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
    if (target >= 0) draftOf[index] = target;
    pending[index] = false;
  }

  const entriesByDraft: IndexedPart[][] = drafts.map(() => []);
  for (let index = 0; index < parts.length; index++) {
    const target = draftOf[index];
    if (target >= 0) entriesByDraft[target].push({ index, part: parts[index] });
  }

  const listSpans: { first: number; last: number }[] = [];
  const outputs: Output[] = [];
  for (let draftIndex = 0; draftIndex < drafts.length; draftIndex++) {
    const entries = entriesByDraft[draftIndex];
    if (!entries.length) continue;
    entries.sort((a, b) => a.index - b.index);
    const draft = drafts[draftIndex];
    if (draft.block === "list_item" && entries.length > 1) {
      listSpans.push({ first: entries[0].index, last: entries[entries.length - 1].index });
    }
    outputs.push({
      firstIndex: entries[0].index,
      block: draft.block,
      list: draft.block === "list_item" ? draft.list : null,
      parts: entries.map((entry) => entry.part),
      insideListItem: false,
    });
  }
  for (let index = 0; index < parts.length; index++) {
    if (!pending[index] && draftOf[index] < 0) {
      const insideListItem = listSpans.some((span) => span.first < index && index < span.last);
      outputs.push({ firstIndex: index, block: "", list: null, parts: [parts[index]], insideListItem });
    }
  }
  outputs.sort((a, b) => a.firstIndex - b.firstIndex);

  const groups: MessagingPartGroup[] = [];
  const runs: ListRun[] = [];
  for (const output of outputs) {
    if (output.block !== "list_item" || !output.list) {
      if (!output.insideListItem) runs.length = 0;
      groups.push({
        block: output.block,
        marker: output.block === "quote" ? "› " : "",
        level: 0,
        parts: output.parts,
      });
      continue;
    }
    const info = output.list;
    while (runs.length > info.level + 1) runs.pop();
    while (runs.length <= info.level) runs.push({ ordered: info.ordered, start: 1, count: 0 });
    let run = runs[info.level];
    if (run.ordered !== info.ordered) {
      run = { ordered: info.ordered, start: 1, count: 0 };
      runs[info.level] = run;
    }
    if (run.count === 0 && info.start !== undefined) run.start = info.start;
    const marker = info.ordered ? `${run.start + run.count}. ` : "• ";
    run.count += 1;
    groups.push({ block: "list_item", marker, level: info.level, parts: output.parts });
  }
  return groups;
}
