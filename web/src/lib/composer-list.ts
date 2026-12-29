// Minimal Markdown list continuation for composer newline shortcuts: continues `- `, `* `, and `1. ` items (preserving
// leading indentation and incrementing ordered numbers), and clears an empty list prefix at line end to exit the list.
import type { InlineDocument, InlineSelection } from "./inline-mentions";

export interface ListEdit {
  readonly from: number;
  readonly to: number;
  readonly insert: string;
}

export interface ListEditableField {
  readonly element: HTMLElement | null;
  selection: () => InlineSelection;
  replaceRange: (range: InlineSelection, insert: InlineDocument) => void;
}

const UNORDERED_LIST = /^([ \t]*)([-*])([ \t])/;
const ORDERED_LIST = /^([ \t]*)(\d+)\.([ \t])/;

function matchListPrefix(line: string): { prefixLength: number; nextPrefix: string } | null {
  const unordered = UNORDERED_LIST.exec(line);
  if (unordered) {
    const [, indent, marker, space] = unordered;
    return { prefixLength: unordered[0].length, nextPrefix: `${indent}${marker}${space}` };
  }
  const ordered = ORDERED_LIST.exec(line);
  if (ordered) {
    const [, indent, digits, space] = ordered;
    const next = Number(digits) + 1;
    if (!Number.isSafeInteger(next)) return null;
    return { prefixLength: ordered[0].length, nextPrefix: `${indent}${next}.${space}` };
  }
  return null;
}

/** Computes the range replacement for a newline inside a Markdown list line, or null to keep native newline behavior. */
export function listContinuation(text: string, [start, end]: readonly [number, number]): ListEdit | null {
  const lineStart = start === 0 ? 0 : text.lastIndexOf("\n", start - 1) + 1;
  const lineBreak = text.indexOf("\n", lineStart);
  const lineEnd = lineBreak === -1 ? text.length : lineBreak;
  const line = text.slice(lineStart, lineEnd);
  const match = matchListPrefix(line);
  if (!match) return null;

  const contentStart = lineStart + match.prefixLength;
  if (start < contentStart) return null;

  // Empty list item with collapsed caret at line end: clear the prefix so the user exits the list cleanly.
  if (start === end && start === lineEnd && line.slice(match.prefixLength).trim() === "") {
    return { from: lineStart, to: lineEnd, insert: "" };
  }
  return { from: start, to: end, insert: `\n${match.nextPrefix}` };
}

/** Applies list continuation to a composer field, preferring native textarea commands to preserve the browser undo stack. */
export function applyComposerListContinuation(field: ListEditableField | null, text: string): boolean {
  if (!field) return false;
  const edit = listContinuation(text, field.selection());
  if (!edit) return false;

  const el = field.element;
  if (el instanceof HTMLTextAreaElement && !el.readOnly && !el.disabled && el.value === text) {
    const expected = text.slice(0, edit.from) + edit.insert + text.slice(edit.to);
    if (el.selectionStart !== edit.from || el.selectionEnd !== edit.to) {
      el.setSelectionRange(edit.from, edit.to);
    }
    const applied = typeof document !== "undefined" && typeof document.execCommand === "function"
      ? (edit.insert ? document.execCommand("insertText", false, edit.insert) : document.execCommand("delete", false))
      : false;
    if (applied && el.value === expected) return true;
  }

  field.replaceRange([edit.from, edit.to], edit.insert ? [edit.insert] : []);
  return true;
}
