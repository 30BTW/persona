// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { parseDocument } from "./configuration/contract";
import { uiLabStorageKey } from "./labs-catalog";
import { mainTrayExcludeDirectionsLabsSource } from "./labs-main-tray-exclude-directions";

afterEach(() => localStorage.clear());

it("starts off by default and persists and resets locally when no manager is passed", async () => {
  const key = uiLabStorageKey("main_tray_exclude_directions");
  const source = mainTrayExcludeDirectionsLabsSource();
  const { doc } = parseDocument(await source.read());
  expect(doc.values.main_tray_exclude_directions).toBe(false);
  expect(doc.groups[0].fields[0]).toMatchObject({ default: false, kind: "toggle" });
  expect(doc.groups[0].fields[0].details).toHaveLength(3);

  const listener = vi.fn();
  const unsubscribe = source.subscribe?.(listener);
  try {
    const { doc: enabled } = parseDocument(await source.update({ ...doc, changes: { main_tray_exclude_directions: true } }));
    expect(enabled.values.main_tray_exclude_directions).toBe(true);
    expect(localStorage.getItem(key)).toBe("1");
    expect(listener).toHaveBeenCalledTimes(1);

    const { doc: resetDoc } = parseDocument(await source.update({ ...enabled, reset: ["main_tray_exclude_directions"] }));
    expect(resetDoc.values.main_tray_exclude_directions).toBe(false);
    expect(localStorage.getItem(key)).toBeNull();
  } finally {
    unsubscribe?.();
  }
});
