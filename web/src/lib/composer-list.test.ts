// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { applyComposerListContinuation, listContinuation, type ListEditableField } from "./composer-list";
import { INLINE_TOKEN } from "./inline-mentions";

function apply(text: string, selection: [number, number] = [text.length, text.length]) {
  const edit = listContinuation(text, selection);
  if (!edit) return null;
  return {
    text: text.slice(0, edit.from) + edit.insert + text.slice(edit.to),
    caret: edit.from + edit.insert.length,
    edit,
  };
}

describe("listContinuation", () => {
  it("continues unordered lists with `- ` and `* `, preserving leading spaces and tabs", () => {
    expect(apply("- first")).toEqual({
      text: "- first\n- ",
      caret: 10,
      edit: { from: 7, to: 7, insert: "\n- " },
    });
    expect(apply("* first")).toEqual({
      text: "* first\n* ",
      caret: 10,
      edit: { from: 7, to: 7, insert: "\n* " },
    });
    expect(apply("  - nested")).toEqual({
      text: "  - nested\n  - ",
      caret: 15,
      edit: { from: 10, to: 10, insert: "\n  - " },
    });
    expect(apply("\t* tabbed")).toEqual({
      text: "\t* tabbed\n\t* ",
      caret: 13,
      edit: { from: 9, to: 9, insert: "\n\t* " },
    });
  });

  it("continues ordered lists and increments the item number across digit widths", () => {
    expect(apply("1. first")).toEqual({
      text: "1. first\n2. ",
      caret: 12,
      edit: { from: 8, to: 8, insert: "\n2. " },
    });
    expect(apply("  9. ninth")).toEqual({
      text: "  9. ninth\n  10. ",
      caret: 17,
      edit: { from: 10, to: 10, insert: "\n  10. " },
    });
    expect(apply("0. zero")).toEqual({
      text: "0. zero\n1. ",
      caret: 11,
      edit: { from: 7, to: 7, insert: "\n1. " },
    });
  });

  it("clears empty list prefixes at line end to exit the list", () => {
    expect(apply("- ")).toEqual({ text: "", caret: 0, edit: { from: 0, to: 2, insert: "" } });
    expect(apply("* ")).toEqual({ text: "", caret: 0, edit: { from: 0, to: 2, insert: "" } });
    expect(apply("1. ")).toEqual({ text: "", caret: 0, edit: { from: 0, to: 3, insert: "" } });
    expect(apply("- first\n- ")).toEqual({
      text: "- first\n",
      caret: 8,
      edit: { from: 8, to: 10, insert: "" },
    });
    expect(apply("1. first\n  2. ")).toEqual({
      text: "1. first\n",
      caret: 9,
      edit: { from: 9, to: 14, insert: "" },
    });
    expect(apply("- first\n-   ")).toEqual({
      text: "- first\n",
      caret: 8,
      edit: { from: 8, to: 12, insert: "" },
    });
    // Empty item followed by another line removes only the empty item's prefix.
    expect(apply("- \nnext", [2, 2])).toEqual({
      text: "\nnext",
      caret: 0,
      edit: { from: 0, to: 2, insert: "" },
    });
  });

  it("splits non-empty list items at mid-line carets and replaces active selections", () => {
    expect(apply("- hello world", [7, 7])).toEqual({
      text: "- hello\n-  world",
      caret: 10,
      edit: { from: 7, to: 7, insert: "\n- " },
    });
    expect(apply("1. hello world", [8, 14])).toEqual({
      text: "1. hello\n2. ",
      caret: 12,
      edit: { from: 8, to: 14, insert: "\n2. " },
    });
    expect(apply("- hello", [2, 2])).toEqual({
      text: "- \n- hello",
      caret: 5,
      edit: { from: 2, to: 2, insert: "\n- " },
    });
  });

  it("treats an inline reference token after a list marker as non-empty content", () => {
    const text = `- ${INLINE_TOKEN}`;
    expect(apply(text)).toEqual({
      text: `- ${INLINE_TOKEN}\n- `,
      caret: 6,
      edit: { from: 3, to: 3, insert: "\n- " },
    });
  });

  it("returns null for carets before the list content, non-list lines, and unsafe numbers", () => {
    expect(listContinuation("- hello", [0, 0])).toBeNull();
    expect(listContinuation("- hello", [1, 1])).toBeNull();
    expect(listContinuation("  1. hello", [3, 3])).toBeNull();
    for (const text of ["", "plain text", "-", "*", "-item", "*bold*", "---", "***", "1.", "1.5", "99999999999999999999. huge"]) {
      expect(listContinuation(text, [text.length, text.length]), text).toBeNull();
    }
  });
});

describe("applyComposerListContinuation", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    Reflect.deleteProperty(document, "execCommand");
  });

  it("uses native execCommand when available on a plain textarea to preserve undo, without double-applying", () => {
    const ta = document.createElement("textarea");
    ta.value = "- first";
    ta.setSelectionRange(7, 7);
    const replaceRange = vi.fn();
    const exec = vi.fn((cmd: string, _ui?: boolean, val?: string) => {
      if (cmd === "insertText" && val !== undefined) {
        const s = ta.selectionStart, e = ta.selectionEnd;
        ta.value = ta.value.slice(0, s) + val + ta.value.slice(e);
        ta.setSelectionRange(s + val.length, s + val.length);
        return true;
      }
      if (cmd === "delete") {
        const s = ta.selectionStart, e = ta.selectionEnd;
        ta.value = ta.value.slice(0, s) + ta.value.slice(e);
        ta.setSelectionRange(s, s);
        return true;
      }
      return false;
    });
    Object.defineProperty(document, "execCommand", { configurable: true, value: exec });

    const field: ListEditableField = {
      element: ta,
      selection: () => [ta.selectionStart, ta.selectionEnd],
      replaceRange,
    };

    expect(applyComposerListContinuation(field, ta.value)).toBe(true);
    expect(ta.value).toBe("- first\n- ");
    expect(exec).toHaveBeenCalledWith("insertText", false, "\n- ");
    expect(replaceRange).not.toHaveBeenCalled();

    // Pressing again on the empty trailing item selects the prefix and deletes it via execCommand.
    expect(applyComposerListContinuation(field, ta.value)).toBe(true);
    expect(ta.value).toBe("- first\n");
    expect(exec).toHaveBeenCalledWith("delete", false);
    expect(replaceRange).not.toHaveBeenCalled();
  });

  it("falls back to field.replaceRange when execCommand is unavailable or returns false", () => {
    const ta = document.createElement("textarea");
    ta.value = "1. one";
    ta.setSelectionRange(6, 6);
    const replaceRange = vi.fn();
    const field: ListEditableField = {
      element: ta,
      selection: () => [ta.selectionStart, ta.selectionEnd],
      replaceRange,
    };

    expect(applyComposerListContinuation(field, ta.value)).toBe(true);
    expect(replaceRange).toHaveBeenCalledExactlyOnceWith([6, 6], ["\n2. "]);
  });
});
