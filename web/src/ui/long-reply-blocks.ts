// Top-level block split for an oversized finished reply: the streaming splitter's blocks (fences, lists, quotes,
// tables, HTML, math and definitions stay whole), reused so the long-reply reader virtualizes at the same boundaries
// as Android's long-reply reader. Pure text work: no virtualizer import here.
import type { VirtualBlock } from "../views/chat/virtual/VirtualBlockList";
import { longMarkdownBlocks } from "./stream/chunks";

/** A finished reply at least this large (64 KiB, matching Android's long-reply reader) splits into top-level
 *  `stream/chunks.ts` blocks and mounts only the blocks near the viewport. */
export const LONG_REPLY_BLOCK_VIRTUALIZE_CHARS = 64 * 1024;

export function estimateVirtualBlock(content: string): number {
  // Rough first-pass height: prose wraps about 70 characters per line at the chat's body size; code is a little denser.
  const lines = Math.max(1, Math.ceil(content.length / 70));
  const fenced = content.includes("```") || content.includes("~~~");
  return Math.max(28, Math.ceil((fenced ? lines * 20 : lines * 25) + 16));
}

export function splitVirtualMarkdownBlocks(text: string): { blocks: VirtualBlock[]; contents: string[] } | null {
  // Top-level blocks from the shared streaming splitter (fences, lists, quotes, tables, HTML, math and definitions stay
  // whole). A single top-level block stays on the normal rich path below.
  const { blocks: scanned, definitions, hasFootnotes } = longMarkdownBlocks(text, 32_768);
  // Footnote numbering, backlinks and the single notes section belong to one document.
  // Copying a definition into each referencing block would duplicate its DOM ids.
  if (hasFootnotes || scanned.length < 2) return null;
  const prefix = definitions.length ? definitions.join("\n") + "\n\n" : "";
  const blocks: VirtualBlock[] = [];
  const contents: string[] = [];
  for (const block of scanned) {
    const raw = text.slice(block.start, block.end);
    if (!raw.trim()) continue;
    // Reference definitions are collected in document order by longMarkdownBlocks; a block that uses them gets the
    // definitions prefixed so it renders the same as it did inside the whole document.
    const content = prefix && raw.includes("[") && !raw.startsWith(prefix) ? prefix + raw : raw;
    blocks.push({ key: String(block.start), start: block.start, estimate: estimateVirtualBlock(content) });
    contents.push(content);
  }
  return blocks.length >= 2 ? { blocks, contents } : null;
}
