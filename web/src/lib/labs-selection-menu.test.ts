// @vitest-environment jsdom
// Settings › Labs "Menu for selected words" (#31799): browser fallback for older managers.
import { afterEach, expect, it, vi } from "vitest";
import { parseDocument } from "./configuration/contract";
import { SELECTION_MENU_LAB_KEY, selectionMenuLabsSource } from "./labs-selection-menu";

afterEach(() => localStorage.clear());

it("saves and resets locally when the manager does not support the trial", async () => {
  const source = selectionMenuLabsSource();
  const { doc } = parseDocument(await source.read());
  expect(doc.values.enabled).toBe(false);
  expect(doc.groups[0].fields[0]).toMatchObject({ default: false, kind: "toggle" });
  expect(doc.groups[0].fields[0].details).toHaveLength(3);
  const listener = vi.fn();
  const unsubscribe = source.subscribe?.(listener);
  try {
    const { doc: enabled } = parseDocument(await source.update({ ...doc, changes: { enabled: true } }));
    expect(enabled.values.enabled).toBe(true);
    expect(localStorage.getItem(SELECTION_MENU_LAB_KEY)).toBe("1");
    expect(listener).toHaveBeenCalledTimes(1);
    window.dispatchEvent(new StorageEvent("storage", { key: SELECTION_MENU_LAB_KEY }));
    expect(listener).toHaveBeenCalledTimes(2);
    expect(parseDocument(await source.update({ ...enabled, reset: ["enabled"] })).doc.values.enabled).toBe(false);
    expect(localStorage.getItem(SELECTION_MENU_LAB_KEY)).toBeNull();
  } finally {
    unsubscribe?.();
  }
});
