// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTemporaryViewToken, credentialOwner, setPairedToken, setTemporaryViewToken, setToken } from "./api";
import {
  getMessagePins,
  isMessagePinned,
  makePinExcerpt,
  MAX_PINS_PER_CHAT,
  MESSAGE_PINS_STORAGE_KEY,
  MESSAGE_PINS_STORAGE_PREFIX,
  messagePinsStorageKey,
  PIN_EXCERPT_MAX,
  PIN_TEXT_MAX,
  pinCredentialOwner,
  pinMessage,
  relinkMessagePins,
  resetMessagePinsForTests,
  toggleMessagePin,
  unpinMessage,
  updatePinnedMessageText,
  useIsMessagePinned,
  useMessagePins,
} from "./message-pins";
import { overlayPinnedTicks, type NavRailTick } from "./nav-rail";
import { chatLines } from "./turns";
import type { Item } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  setToken("");
  resetMessagePinsForTests();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  localStorage.clear();
  setToken("");
  resetMessagePinsForTests();
});

describe("message-pins store", () => {
  it("keeps an earlier generation after reload, a late text read and a reused address", () => {
    const pin = { mid: "desk", sid: "trip", id: "8#0", role: "user" as const, generation: "a".repeat(32) };
    const replacement = { ...pin, generation: "b".repeat(32) };
    pinMessage(pin, "Train");
    window.dispatchEvent(new StorageEvent("storage", { key: messagePinsStorageKey() }));
    updatePinnedMessageText(pin.mid, pin.sid, pin.id, "Bus", replacement);
    expect(toggleMessagePin(replacement, "Train")).toMatchObject({ action: "other", pin: { generation: pin.generation } });
    const lines = chatLines([{ id: pin.id, seq: 8, role: "user", kind: "text", text: "Train", input_generation: replacement.generation }]);
    const ticks: NavRailTick[] = [{ id: "seg:8#0", lineId: lines[0].id, seq: 8, ordinal: 1, preview: "Train" }];
    expect(overlayPinnedTicks(ticks, getMessagePins(pin.mid, pin.sid), lines)).toBe(ticks);
    expect(getMessagePins(pin.mid, pin.sid)).toMatchObject([{ generation: pin.generation, text: "Train" }]);
    expect(toggleMessagePin(pin, "Train").action).toBe("unpinned");
  });

  it("keeps the saved snapshot through an address change, replay, a move and unpin", () => {
    const old = { mid: "desk", sid: "trip", id: "8#0", role: "user" as const, ts: "2026-12-10T01:00:00Z" };
    const id = "orca-msg-YW5zd2Vy#0";
    const item: Item = { id, previous_item_id: old.id, seq: 8, role: "user", kind: "text", ts: old.ts, text: "Train" };
    pinMessage(old, "Saved words", 42);
    pinMessage({ ...old, sid: "other" }, "Train");
    pinMessage({ ...old, mid: "other" }, "Train");
    relinkMessagePins(old.mid, old.sid, [{ ...item, ts: "2026-12-10T01:00:01Z" }, { ...item, previous_item_id: "8#1" }]);
    expect(isMessagePinned(old.mid, old.sid, id)).toBe(false);
    relinkMessagePins(old.mid, old.sid, [item]);
    window.dispatchEvent(new StorageEvent("storage", { key: messagePinsStorageKey() }));
    relinkMessagePins(old.mid, old.sid, [item]);
    relinkMessagePins(old.mid, old.sid, [{ ...item, seq: 9, previous_item_id: "9#0" }]);
    expect(getMessagePins(old.mid, old.sid)).toMatchObject([{ id, lineId: `seg:${id}`, text: "Saved words", pinnedAt: 42 }]);
    expect(isMessagePinned("desk", "other", "8#0")).toBe(true);
    expect(isMessagePinned("other", "trip", "8#0")).toBe(true);
    const current = { ...old, id };
    expect(pinMessage(current, "Train")).toMatchObject({ replaced: true });
    pinMessage({ ...old, id: "orca-msg-b3RoZXI#0" }, "Train");
    expect(getMessagePins(old.mid, old.sid)).toHaveLength(2);
    expect(toggleMessagePin(current, "Train").action).toBe("unpinned");
    relinkMessagePins(old.mid, old.sid, [item]);
    expect(getMessagePins(old.mid, old.sid).map((p) => p.id)).toEqual(["orca-msg-b3RoZXI#0"]);
  });

  it("persists pins per mid/sid, deduplicates updates, and enforces max 3 pins per chat", () => {
    const r1 = pinMessage({ mid: "m1", sid: "s1", id: "a1#0", lineId: "seg:u1#0", role: "assistant", ts: "2026-12-07T10:00:00Z" }, "# Architecture\n\nDetailed breakdown.", 100);
    expect(r1.ok).toBe(true);
    expect(getMessagePins("m1", "s1")).toHaveLength(1);
    expect(getMessagePins("m1", "s1")[0]?.excerpt).toBe("Architecture Detailed breakdown.");
    expect(getMessagePins("m1", "s2")).toHaveLength(0);

    // Updating an existing pin replaces in place without consuming another slot.
    const dup = pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Updated summary text", 200);
    expect(dup).toMatchObject({ ok: true, replaced: true });
    expect(getMessagePins("m1", "s1")).toHaveLength(1);
    expect(getMessagePins("m1", "s1")[0]).toMatchObject({
      id: "a1#0",
      lineId: "seg:u1#0",
      excerpt: "Updated summary text",
      pinnedAt: 100,
    });

    expect(pinMessage({ mid: "m1", sid: "s1", id: "u2#0", role: "user" }, "User prompt 2", 300).ok).toBe(true);
    expect(pinMessage({ mid: "m1", sid: "s1", id: "a3#0", role: "assistant" }, "Third pin", 400).ok).toBe(true);
    expect(getMessagePins("m1", "s1")).toHaveLength(MAX_PINS_PER_CHAT);

    // 4th pin is rejected with explicit limit result and leaves the 3 existing pins untouched.
    const fourth = pinMessage({ mid: "m1", sid: "s1", id: "a4#0", role: "assistant" }, "Fourth pin", 500);
    expect(fourth).toEqual({ ok: false, reason: "limit", max: MAX_PINS_PER_CHAT });
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["a1#0", "u2#0", "a3#0"]);

    // Another conversation still has its own independent 3-pin budget.
    expect(pinMessage({ mid: "m1", sid: "s2", id: "b1#0", role: "assistant" }, "Other chat pin", 600).ok).toBe(true);
    expect(getMessagePins("m1", "s2")).toHaveLength(1);

    // Toggle unpins and frees a slot.
    const unpinned = toggleMessagePin({ mid: "m1", sid: "s1", id: "u2#0", role: "user" }, "User prompt 2");
    expect(unpinned.action).toBe("unpinned");
    expect(isMessagePinned("m1", "s1", "u2#0")).toBe(false);
    expect(pinMessage({ mid: "m1", sid: "s1", id: "a4#0", role: "assistant" }, "Fourth pin now fits", 700).ok).toBe(true);
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["a1#0", "a3#0", "a4#0"]);
  });

  it("refreshes stored text via updatePinnedMessageText and ignores unpinned ids", () => {
    pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Short prefix");
    updatePinnedMessageText("m1", "s1", "a1#0", "Full loaded markdown **details** with [link](https://example.com).");
    expect(getMessagePins("m1", "s1")[0]?.excerpt).toBe("Full loaded markdown details with link.");
    expect(getMessagePins("m1", "s1")[0]?.text).toContain("**details**");

    // Ignored for non-pinned id
    updatePinnedMessageText("m1", "s1", "missing#0", "Ignored");
    expect(getMessagePins("m1", "s1")).toHaveLength(1);
  });

  it("truncates excerpts cleanly and caps stored text length", () => {
    const emoji = "🧭";
    const longLine = `${emoji.repeat(100)}`;
    const excerpt = makePinExcerpt(longLine);
    expect(excerpt.length).toBeLessThanOrEqual(PIN_EXCERPT_MAX);
    expect(excerpt.endsWith("…")).toBe(true);
    // Must not end with an unpaired surrogate before ellipsis.
    const beforeEllipsis = excerpt.charCodeAt(excerpt.length - 2);
    expect(beforeEllipsis < 0xd800 || beforeEllipsis > 0xdbff).toBe(true);

    const huge = "x".repeat(PIN_TEXT_MAX + 5000);
    const res = pinMessage({ mid: "m1", sid: "s1", id: "huge#0", role: "assistant" }, huge);
    expect(res.ok).toBe(true);
    expect(getMessagePins("m1", "s1")[0]?.text.length).toBe(PIN_TEXT_MAX);
  });

  it("survives corrupt localStorage data and QuotaExceededError gracefully", () => {
    const activeKey = messagePinsStorageKey();
    localStorage.setItem(activeKey, "{not-valid-json");
    window.dispatchEvent(new StorageEvent("storage", { key: activeKey }));
    expect(getMessagePins("m1", "s1")).toEqual([]);

    localStorage.setItem(
      activeKey,
      JSON.stringify({
        "m1/s1": [
          null,
          { id: "", role: "assistant", text: "bad" },
          { id: "bad-role", role: "system", text: "bad" },
          { id: "good#0", role: "assistant", excerpt: "Valid", text: "Valid", pinnedAt: 10 },
        ],
      }),
    );
    window.dispatchEvent(new StorageEvent("storage", { key: activeKey }));
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["good#0"]);

    // Simulate storage quota failure on setItem: store still updates in memory without throwing.
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("QuotaExceededError", "QuotaExceededError");
    });
    expect(() => pinMessage({ mid: "m1", sid: "s1", id: "mem#0", role: "user" }, "Kept in memory")).not.toThrow();
    expect(isMessagePinned("m1", "s1", "mem#0")).toBe(true);
  });

  it("updates React subscribers reactively via useMessagePins and useIsMessagePinned", () => {
    function Probe() {
      const pins = useMessagePins("m1", "s1");
      const hasFirst = useIsMessagePinned("m1", "s1", "a1#0");
      return <div data-count={pins.length} data-has-first={String(hasFirst)} />;
    }

    act(() => root.render(<Probe />));
    const el = () => host.firstElementChild as HTMLElement;
    expect(el().dataset.count).toBe("0");
    expect(el().dataset.hasFirst).toBe("false");

    act(() => {
      pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Hello pin");
    });
    expect(el().dataset.count).toBe("1");
    expect(el().dataset.hasFirst).toBe("true");

    act(() => {
      unpinMessage("m1", "s1", "a1#0");
    });
    expect(el().dataset.count).toBe("0");
    expect(el().dataset.hasFirst).toBe("false");
  });
});

describe("message-pins credential isolation", () => {
  it("isolates pins across logout and account switches, notifies subscribers, and scrubs departed and legacy storage", () => {
    const tokenA = "jd_secret_pin_token_alpha_9102";
    const tokenB = "jd_secret_pin_token_beta_3847";
    const tokenIdA = "tok_id_alpha_5511";
    const tokenIdB = "tok_id_beta_8822";

    // Seed legacy unpartitioned v1 key: must NEVER be exposed to any credential.
    localStorage.setItem(
      MESSAGE_PINS_STORAGE_KEY,
      JSON.stringify({
        "m1/s1": [{ id: "legacy#0", role: "assistant", excerpt: "Legacy leak", text: "Legacy secret body", pinnedAt: 1 }],
      }),
    );

    setToken(tokenA, tokenIdA);
    expect(getMessagePins("m1", "s1")).toEqual([]);

    function Probe() {
      const pins = useMessagePins("m1", "s1");
      const hasPin = useIsMessagePinned("m1", "s1", "a1#0");
      return <div data-count={pins.length} data-has={String(hasPin)} data-text={pins.map((p) => p.text).join("|")} />;
    }

    act(() => root.render(<Probe />));
    const el = () => host.firstElementChild as HTMLElement;
    expect(el().dataset.count).toBe("0");

    act(() => {
      pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Account A confidential pin body", 100);
    });
    expect(el().dataset.count).toBe("1");
    expect(el().dataset.has).toBe("true");
    expect(el().dataset.text).toContain("Account A confidential pin body");

    const keyA = messagePinsStorageKey();
    expect(keyA.startsWith(MESSAGE_PINS_STORAGE_PREFIX)).toBe(true);
    expect(localStorage.getItem(keyA)).toContain("Account A confidential pin body");
    // No pin storage key or payload may contain raw token or tokenId material.
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i) ?? "";
      if (!k.startsWith("persona.chat-message-pins.")) continue;
      const v = localStorage.getItem(k) ?? "";
      expect(k).not.toContain(tokenA);
      expect(k).not.toContain(tokenIdA);
      expect(v).not.toContain(tokenA);
      expect(v).not.toContain(tokenIdA);
    }

    // Switch directly to Account B while mounted: cache resets, subscribers refresh, A's key and legacy v1 are purged.
    act(() => {
      setToken(tokenB, tokenIdB);
    });
    expect(el().dataset.count).toBe("0");
    expect(el().dataset.has).toBe("false");
    expect(el().dataset.text).toBe("");
    expect(getMessagePins("m1", "s1")).toEqual([]);
    expect(localStorage.getItem(keyA)).toBeNull();
    expect(localStorage.getItem(MESSAGE_PINS_STORAGE_KEY)).toBeNull();

    // Account B writes its own pin without exposing raw tokens.
    const keyB = messagePinsStorageKey();
    expect(keyB).not.toBe(keyA);
    act(() => {
      pinMessage({ mid: "m1", sid: "s1", id: "b1#0", role: "user" }, "Account B private note", 200);
    });
    expect(el().dataset.count).toBe("1");
    expect(el().dataset.text).toBe("Account B private note");
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i) ?? "";
      if (!k.startsWith("persona.chat-message-pins.")) continue;
      const v = localStorage.getItem(k) ?? "";
      expect(k).not.toContain(tokenB);
      expect(k).not.toContain(tokenIdB);
      expect(v).not.toContain(tokenB);
      expect(v).not.toContain(tokenIdB);
    }

    // Logout clears B's cache, notifies subscribers, and scrubs B's persisted pins.
    act(() => {
      setToken("");
    });
    expect(el().dataset.count).toBe("0");
    expect(el().dataset.text).toBe("");
    expect(getMessagePins("m1", "s1")).toEqual([]);
    expect(localStorage.getItem(keyB)).toBeNull();
  });

  it("isolates old pins on same-token re-pair when persona.credentialEpoch write fails (live and sign-out/re-pair)", () => {
    const tokenSame = "jd_same_token_pin_epoch_fail_4411";
    setToken(tokenSame, "tok_same_1");

    function Probe() {
      const pins = useMessagePins("m1", "s1");
      return <div data-count={pins.length} data-text={pins.map((p) => p.text).join("|")} />;
    }

    act(() => root.render(<Probe />));
    const el = () => host.firstElementChild as HTMLElement;

    act(() => {
      pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Before failed-epoch re-pair", 100);
    });
    const oldKey = messagePinsStorageKey();
    expect(localStorage.getItem(oldKey)).not.toBeNull();
    expect(el().dataset.count).toBe("1");

    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      // 1) Live same-token re-pair with epoch persistence failing.
      act(() => {
        setPairedToken(tokenSame, "tok_same_1");
      });
      expect(el().dataset.count).toBe("0");
      expect(el().dataset.text).toBe("");
      expect(getMessagePins("m1", "s1")).toEqual([]);
      expect(localStorage.getItem(oldKey)).toBeNull();
      expect(messagePinsStorageKey()).not.toBe(oldKey);

      // 2) Pin under the re-paired session, sign out, and re-pair with the same token while epoch write still fails.
      act(() => {
        pinMessage({ mid: "m1", sid: "s1", id: "a2#0", role: "assistant" }, "Before sign-out re-pair", 200);
      });
      const keyBeforeLogout = messagePinsStorageKey();
      expect(localStorage.getItem(keyBeforeLogout)).not.toBeNull();

      act(() => {
        setToken("");
      });
      expect(localStorage.getItem(keyBeforeLogout)).toBeNull();
      expect(el().dataset.count).toBe("0");

      act(() => {
        setPairedToken(tokenSame, "tok_same_1");
      });
      expect(getMessagePins("m1", "s1")).toEqual([]);
      expect(el().dataset.count).toBe("0");
    } finally {
      setItemSpy.mockRestore();
    }
  });

  it("isolates old pins when same-token re-pair with failed epoch write occurs before module lazy-load", async () => {
    const tokenSame = "jd_lazy_repair_token_8833";
    setToken(tokenSame, "tok_lazy_1");
    pinMessage({ mid: "m1", sid: "s1", id: "secret#0", role: "assistant" }, "Pre-repair secret pin", 100);
    const oldKey = messagePinsStorageKey();
    expect(localStorage.getItem(oldKey)).toContain("Pre-repair secret pin");

    // Simulate a fresh page where api.ts runs a failed-epoch same-token re-pair BEFORE message-pin-store loads.
    vi.resetModules();
    const freshApi = await import("./api");
    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      freshApi.setPairedToken(tokenSame, "tok_lazy_1");
      expect(freshApi.credentialOwner()).not.toBe("credential-1");
    } finally {
      setItemSpy.mockRestore();
    }

    const freshPins = await import("./message-pins");
    expect(freshPins.getMessagePins("m1", "s1")).toEqual([]);
    expect(localStorage.getItem(oldKey)).toBeNull();

    // Even if removeItem also throws (read-only storage), lazy-load retirement still isolates the old pins.
    localStorage.setItem(
      oldKey,
      JSON.stringify({ "m1/s1": [{ id: "stuck#0", role: "assistant", excerpt: "Stuck", text: "Stuck secret", pinnedAt: 1 }] }),
    );
    vi.resetModules();
    const freshApi2 = await import("./api");
    const setItemSpy2 = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    const removeSpy = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
      throw new DOMException("SecurityError", "SecurityError");
    });
    try {
      freshApi2.setPairedToken(tokenSame, "tok_lazy_1");
      expect(freshApi2.credentialOwner()).not.toBe("credential-1");
      const freshPins2 = await import("./message-pins");
      expect(freshPins2.getMessagePins("m1", "s1")).toEqual([]);
    } finally {
      removeSpy.mockRestore();
      setItemSpy2.mockRestore();
    }

    // Even if sign-out happened before lazy-load and the module loaded while signed out, a subsequent
    // failed-epoch same-token re-pair still retires and purges the pre-logout pins.
    localStorage.setItem(
      oldKey,
      JSON.stringify({ "m1/s1": [{ id: "pre-logout#0", role: "assistant", excerpt: "Old", text: "Pre-logout secret", pinnedAt: 1 }] }),
    );
    vi.resetModules();
    const freshApi3 = await import("./api");
    freshApi3.setToken("");
    const freshPins3 = await import("./message-pins");
    expect(freshPins3.getMessagePins("m1", "s1")).toEqual([]);
    const setItemSpy3 = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      freshApi3.setPairedToken(tokenSame, "tok_lazy_1");
      expect(freshPins3.getMessagePins("m1", "s1")).toEqual([]);
      expect(localStorage.getItem(oldKey)).toBeNull();
    } finally {
      setItemSpy3.mockRestore();
    }
  });

  it("preserves legitimate pins across normal cold start (credential-1) and after normal sign-in reload", async () => {
    const tokenA = "jd_cold_start_token_5512";
    setPairedToken(tokenA, "tok_cold_1");
    pinMessage({ mid: "m1", sid: "s1", id: "keep#0", role: "assistant" }, "Legitimate persistent pin", 321);
    const savedKey = messagePinsStorageKey();
    expect(localStorage.getItem(savedKey)).toContain("Legitimate persistent pin");

    // Normal cold start / page reload: fresh module graph starts at credential-1 with the same token & epoch.
    vi.resetModules();
    const freshApi = await import("./api");
    const freshPins = await import("./message-pins");
    expect(freshApi.credentialOwner()).toBe("credential-1");
    expect(freshPins.getMessagePins("m1", "s1")).toMatchObject([
      { id: "keep#0", text: "Legitimate persistent pin", pinnedAt: 321 },
    ]);

    // Normal sign-in from signed-out screen before lazy-loading message-pins still persists new pins across reload.
    localStorage.clear();
    vi.resetModules();
    const loginApi = await import("./api");
    expect(loginApi.credentialOwner()).toBe("credential-1");
    loginApi.setPairedToken("jd_fresh_login_token_7711", "tok_fresh_1");
    expect(loginApi.credentialOwner()).not.toBe("credential-1");
    const loginPins = await import("./message-pins");
    expect(loginPins.getMessagePins("m1", "s1")).toEqual([]);
    loginPins.pinMessage({ mid: "m1", sid: "s1", id: "after-login#0", role: "user" }, "Pinned after login", 456);

    vi.resetModules();
    const reloadedPins = await import("./message-pins");
    expect(reloadedPins.getMessagePins("m1", "s1")).toMatchObject([
      { id: "after-login#0", text: "Pinned after login", pinnedAt: 456 },
    ]);
  });

  it("fences stale callbacks, stale storage events, and handles blocked/full localStorage without throwing", () => {
    const tokenA = "jd_stale_writer_alpha_1122";
    const tokenB = "jd_stale_writer_beta_3344";
    setToken(tokenA);
    const ownerA = pinCredentialOwner();
    expect(ownerA).toBe(credentialOwner());
    const keyA = messagePinsStorageKey();

    pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Account A pin", 10);
    pinMessage({ mid: "m1", sid: "s1", id: "8#0", role: "user", ts: "2026-12-10T01:00:00Z" }, "Account A user pin", 20);

    // Switch to Account B and create B's own pin at the same chat/id.
    setToken(tokenB);
    const ownerB = pinCredentialOwner();
    expect(ownerB).not.toBe(ownerA);
    pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Account B original pin", 30);
    pinMessage({ mid: "m1", sid: "s1", id: "8#0", role: "user", ts: "2026-12-10T01:00:00Z" }, "Account B user pin", 40);
    const keyB = messagePinsStorageKey();
    const snapshotB = localStorage.getItem(keyB);

    // Stale callbacks carrying ownerA must never mutate Account B's memory cache or storage.
    expect(pinMessage({ mid: "m1", sid: "s1", id: "stale#0", role: "assistant" }, "Stale insert", 50, ownerA)).toEqual({
      ok: false,
      reason: "empty",
    });
    updatePinnedMessageText("m1", "s1", "a1#0", "Account A late full text overwrite", undefined, ownerA);
    relinkMessagePins(
      "m1",
      "s1",
      [{ id: "orca-msg-stale#0", previous_item_id: "8#0", seq: 8, role: "user", kind: "text", ts: "2026-12-10T01:00:00Z", text: "X" }],
      ownerA,
    );
    expect(unpinMessage("m1", "s1", "a1#0", ownerA)).toBeNull();
    expect(toggleMessagePin({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "Stale toggle", 60, ownerA)).toEqual({
      action: "empty",
    });
    expect(getMessagePins("m1", "s1").map((p) => [p.id, p.text])).toEqual([
      ["a1#0", "Account B original pin"],
      ["8#0", "Account B user pin"],
    ]);
    expect(localStorage.getItem(keyB)).toBe(snapshotB);

    // Late storage events targeting Account A's old key or legacy v1 key must be ignored under Account B.
    localStorage.setItem(
      keyA,
      JSON.stringify({ "m1/s1": [{ id: "from-tab-a#0", role: "assistant", excerpt: "Tab A", text: "Tab A", pinnedAt: 1 }] }),
    );
    window.dispatchEvent(new StorageEvent("storage", { key: keyA }));
    localStorage.setItem(
      MESSAGE_PINS_STORAGE_KEY,
      JSON.stringify({ "m1/s1": [{ id: "legacy#0", role: "assistant", excerpt: "Legacy", text: "Legacy", pinnedAt: 1 }] }),
    );
    window.dispatchEvent(new StorageEvent("storage", { key: MESSAGE_PINS_STORAGE_KEY }));
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["a1#0", "8#0"]);

    // Cross-tab token switch in localStorage + storage event immediately clears Account B's pins.
    localStorage.setItem("persona.token", "jd_cross_tab_gamma_5566");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token" }));
    expect(getMessagePins("m1", "s1")).toEqual([]);
    expect(localStorage.getItem(keyB)).toBeNull();

    // Full storage (setItem throwing QuotaExceededError) degrades cleanly in memory and clears on logout.
    const setItemQuotaSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("QuotaExceededError", "QuotaExceededError");
    });
    expect(() => pinMessage({ mid: "m1", sid: "s1", id: "quota-mem#0", role: "assistant" }, "Quota fallback")).not.toThrow();
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["quota-mem#0"]);
    expect(() => setToken("")).not.toThrow();
    expect(getMessagePins("m1", "s1")).toEqual([]);
    setItemQuotaSpy.mockRestore();

    // Completely blocked storage (getItem/setItem/removeItem all throwing SecurityError) degrades cleanly without throwing.
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("SecurityError", "SecurityError");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("QuotaExceededError", "QuotaExceededError");
    });
    vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
      throw new DOMException("SecurityError", "SecurityError");
    });
    expect(() => getMessagePins("m1", "s1")).not.toThrow();
    expect(() => pinMessage({ mid: "m1", sid: "s1", id: "mem-only#0", role: "assistant" }, "In-memory fallback")).not.toThrow();
    expect(getMessagePins("m1", "s1").map((p) => p.id)).toEqual(["mem-only#0"]);
    expect(() => updatePinnedMessageText("m1", "s1", "mem-only#0", "Updated in memory")).not.toThrow();
    expect(getMessagePins("m1", "s1")[0]?.text).toBe("Updated in memory");
    expect(() => window.dispatchEvent(new StorageEvent("storage", { key: messagePinsStorageKey() }))).not.toThrow();
    expect(() => setTemporaryViewToken("jv_blocked_storage_view")).not.toThrow();
    expect(getMessagePins("m1", "s1")).toEqual([]);
    clearTemporaryViewToken();
  });
});

describe("overlayPinnedTicks", () => {
  it("maps assistant and user pins onto their owning ticks and prefers newest pin in a turn", () => {
    const items: Item[] = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "First question" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "First answer with plan" },
      { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Second question" },
      { id: "a2#0", seq: 4, role: "assistant", kind: "text", text: "Second answer" },
    ];
    const lines = chatLines(items);
    const ticks: NavRailTick[] = [
      { id: "seg:u1#0", lineId: lines[0]!.id, seq: 1, ordinal: 1, preview: "First question", answerExcerpt: "First answer with plan" },
      { id: "seg:u2#0", lineId: lines[1]!.id, seq: 3, ordinal: 2, preview: "Second question", answerExcerpt: "Second answer" },
    ];

    // No pins: returns the exact same array reference.
    expect(overlayPinnedTicks(ticks, [], lines)).toBe(ticks);

    pinMessage({ mid: "m1", sid: "s1", id: "u1#0", role: "user" }, "First question", 10);
    pinMessage({ mid: "m1", sid: "s1", id: "a1#0", role: "assistant" }, "First answer with plan", 20);
    const pins = getMessagePins("m1", "s1");

    const overlaid = overlayPinnedTicks(ticks, pins, lines);
    expect(overlaid[0]?.pin).toEqual({
      id: "a1#0",
      role: "assistant",
      excerpt: "First answer with plan",
      count: 2,
    });
    expect(overlaid[1]?.pin).toBeUndefined();
  });
});
