// @vitest-environment jsdom
// Settings › Labs "Right-hand workspace" (#30419): a browser-local trial that starts off.
import { afterEach, expect, it, vi } from "vitest";
import { parseDocument } from "./configuration/contract";
import { WORKSPACE_LAB_EVENT, WORKSPACE_LAB_KEY, workspaceLabsSource } from "./labs-workspace";
import * as sidePanelReads from "./workspace";

const workspaceLab = sidePanelReads.workspaceLab;

afterEach(() => localStorage.clear());

it("writes the key and the event the side panel reads", () => {
  expect(WORKSPACE_LAB_KEY).toBe(sidePanelReads.WORKSPACE_LAB_KEY);
  expect(WORKSPACE_LAB_EVENT).toBe(sidePanelReads.WORKSPACE_LAB_EVENT);
});

it("offers a browser-local trial that starts off and can be saved and reset", async () => {
  const source = workspaceLabsSource();
  const { doc } = parseDocument(await source.read());
  expect(doc.values.enabled).toBe(false);
  expect(workspaceLab()).toBe(false);
  expect(doc.groups[0].fields[0]).toMatchObject({ default: false, kind: "toggle" });
  expect(doc.groups[0].fields[0].details).toHaveLength(3);
  const listener = vi.fn();
  const unsubscribe = source.subscribe?.(listener);
  try {
    const { doc: enabled } = parseDocument(await source.update({ ...doc, changes: { enabled: true } }));
    expect(enabled.values.enabled).toBe(true);
    expect(workspaceLab()).toBe(true);
    expect(localStorage.getItem(WORKSPACE_LAB_KEY)).toBe("1");
    expect(listener).toHaveBeenCalledTimes(1);
    window.dispatchEvent(new StorageEvent("storage", { key: WORKSPACE_LAB_KEY }));
    expect(listener).toHaveBeenCalledTimes(2);
    expect(parseDocument(await source.update({ ...enabled, reset: ["enabled"] })).doc.values.enabled).toBe(false);
    expect(localStorage.getItem(WORKSPACE_LAB_KEY)).toBeNull();
  } finally {
    unsubscribe?.();
  }
});
