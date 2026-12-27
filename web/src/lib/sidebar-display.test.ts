// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  DEFAULT_ROW_DISPLAY,
  ENABLED_NAV_PAGES_KEY,
  getHiddenNavPages,
  getLocalEnabledNavPages,
  getSidebarRowDisplay,
  HIDDEN_NAV_PAGES_KEY,
  isDefaultRowDisplay,
  isNavPageHidden,
  isProtectedNavPage,
  parseEnabledNavPages,
  parseHiddenNavPages,
  parseRowDisplay,
  resetHiddenNavPages,
  resetLocalEnabledNavPages,
  resetSidebarRowDisplay,
  restoreHiddenNavPages,
  restoreLocalEnabledNavPages,
  restoreSidebarRowDisplay,
  ROW_DISPLAY_KEY,
  setLocalEnabledNavPage,
  setNavPageHidden,
  setSidebarRowDisplayOption,
  toggleNavPageHidden,
  toggleSidebarRowDisplayOption,
} from "./sidebar-display";

beforeEach(() => {
  localStorage.clear();
  resetSidebarRowDisplay();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
});

afterEach(() => {
  localStorage.clear();
  resetSidebarRowDisplay();
  resetHiddenNavPages();
  resetLocalEnabledNavPages();
});

describe("sidebar row display preferences", () => {
  it("defaults to directionBadge enabled and machineBadge hidden without writing to localStorage", () => {
    expect(getSidebarRowDisplay()).toEqual(DEFAULT_ROW_DISPLAY);
    expect(getSidebarRowDisplay().directionBadge).toBe(true);
    expect(getSidebarRowDisplay().machineBadge).toBe(false);
    expect(isDefaultRowDisplay(getSidebarRowDisplay())).toBe(true);
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBeNull();
  });

  it("toggles each metadata option independently and cleans storage when back at defaults", () => {
    toggleSidebarRowDisplayOption("machineBadge");
    expect(getSidebarRowDisplay()).toEqual({
      todoTag: true,
      directionBadge: true,
      machineBadge: true,
      originMark: true,
      timestamp: true,
      secondaryHints: true,
    });
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBe('{"machineBadge":true}');

    toggleSidebarRowDisplayOption("directionBadge");
    expect(getSidebarRowDisplay().directionBadge).toBe(false);
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBe('{"directionBadge":false,"machineBadge":true}');

    setSidebarRowDisplayOption("originMark", false);
    setSidebarRowDisplayOption("timestamp", false);
    setSidebarRowDisplayOption("secondaryHints", false);
    expect(getSidebarRowDisplay()).toEqual({
      todoTag: true,
      directionBadge: false,
      machineBadge: true,
      originMark: false,
      timestamp: false,
      secondaryHints: false,
    });

    const before = resetSidebarRowDisplay();
    expect(before).toEqual({
      todoTag: true,
      directionBadge: false,
      machineBadge: true,
      originMark: false,
      timestamp: false,
      secondaryHints: false,
    });
    expect(getSidebarRowDisplay()).toEqual(DEFAULT_ROW_DISPLAY);
    expect(localStorage.getItem(ROW_DISPLAY_KEY)).toBeNull();

    restoreSidebarRowDisplay(before);
    expect(getSidebarRowDisplay()).toEqual(before);
  });

  it("recovers safely from corrupted storage values and syncs across tabs", () => {
    expect(parseRowDisplay("not-json")).toEqual(DEFAULT_ROW_DISPLAY);
    expect(parseRowDisplay("null")).toEqual(DEFAULT_ROW_DISPLAY);
    expect(parseRowDisplay('{"machineBadge":"nope","directionBadge":"nope","originMark":false}')).toEqual({
      todoTag: true,
      directionBadge: true,
      machineBadge: false,
      originMark: false,
      timestamp: true,
      secondaryHints: true,
    });
    expect(parseRowDisplay('{"directionBadge":false}').directionBadge).toBe(false);

    localStorage.setItem(ROW_DISPLAY_KEY, '{"timestamp":false}');
    window.dispatchEvent(new StorageEvent("storage", { key: ROW_DISPLAY_KEY }));
    expect(getSidebarRowDisplay().timestamp).toBe(false);
    expect(getSidebarRowDisplay().directionBadge).toBe(true);
    expect(getSidebarRowDisplay().machineBadge).toBe(false);

    localStorage.clear();
    window.dispatchEvent(new StorageEvent("storage", { key: null }));
    expect(getSidebarRowDisplay()).toEqual(DEFAULT_ROW_DISPLAY);
  });
});

describe("sidebar hidden navigation page preferences", () => {
  it("hides and restores optional built-in and extension pages including the sidebar settings row", () => {
    expect(getHiddenNavPages().size).toBe(0);
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toBeNull();

    toggleNavPageHidden("review-center");
    toggleNavPageHidden("p:demo/panel");
    expect(isNavPageHidden("review-center")).toBe(true);
    expect(isNavPageHidden("p:demo/panel")).toBe(true);
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toBe('["p:demo/panel","review-center"]');

    // Settings sidebar row is no longer locked in the sidebar list (#44362)
    expect(isProtectedNavPage("settings")).toBe(false);
    setNavPageHidden("settings", true);
    expect(isNavPageHidden("settings")).toBe(true);
    expect(parseHiddenNavPages('["settings","review-center"]').has("settings")).toBe(true);
    expect(parseHiddenNavPages('["settings","review-center"]').has("review-center")).toBe(true);
    toggleNavPageHidden("settings");
    expect(isNavPageHidden("settings")).toBe(false);

    const before = resetHiddenNavPages();
    expect(before.sort()).toEqual(["p:demo/panel", "review-center"]);
    expect(getHiddenNavPages().size).toBe(0);
    expect(localStorage.getItem(HIDDEN_NAV_PAGES_KEY)).toBeNull();

    restoreHiddenNavPages([...before, "settings"]);
    expect([...getHiddenNavPages()].sort()).toEqual(["p:demo/panel", "review-center", "settings"]);
  });

  it("stores local opt-in built-in page visibility and syncs across tabs", () => {
    expect(getLocalEnabledNavPages().size).toBe(0);
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toBeNull();

    setLocalEnabledNavPage("home", true);
    setLocalEnabledNavPage("settings", true);
    expect([...getLocalEnabledNavPages()].sort()).toEqual(["home", "settings"]);
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toBe('["home","settings"]');
    expect(parseEnabledNavPages('["home","settings"]').has("settings")).toBe(true);

    const before = resetLocalEnabledNavPages();
    expect(before.sort()).toEqual(["home", "settings"]);
    expect(getLocalEnabledNavPages().size).toBe(0);
    expect(localStorage.getItem(ENABLED_NAV_PAGES_KEY)).toBeNull();

    restoreLocalEnabledNavPages(before);
    expect([...getLocalEnabledNavPages()].sort()).toEqual(["home", "settings"]);

    localStorage.setItem(ENABLED_NAV_PAGES_KEY, '["inbox"]');
    window.dispatchEvent(new StorageEvent("storage", { key: ENABLED_NAV_PAGES_KEY }));
    expect([...getLocalEnabledNavPages()]).toEqual(["inbox"]);
  });

  it("syncs hidden navigation pages across tabs via storage events", () => {
    localStorage.setItem(HIDDEN_NAV_PAGES_KEY, '["kb","p:ext/tool"]');
    window.dispatchEvent(new StorageEvent("storage", { key: HIDDEN_NAV_PAGES_KEY }));
    expect(isNavPageHidden("kb")).toBe(true);
    expect(isNavPageHidden("p:ext/tool")).toBe(true);

    localStorage.removeItem(HIDDEN_NAV_PAGES_KEY);
    window.dispatchEvent(new StorageEvent("storage", { key: HIDDEN_NAV_PAGES_KEY }));
    expect(getHiddenNavPages().size).toBe(0);
  });
});
