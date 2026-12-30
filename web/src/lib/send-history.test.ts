// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  canRecall, composing, forgetSentHistory, HISTORY_MAX, HISTORY_PREFIX, historyScopePrefix, opensSearch, readHistory, recallIndexOf, recallStep, recordSent, withSent,
  type KeyLike, type SentEntry,
} from "./send-history";
import { moveActive, readAllHistory, searchAction, searchSent } from "./send-history-search";
import { setPairedToken, setToken } from "./api";
import { CREDENTIAL_EPOCH_KEY } from "./credential-epoch";
import { writeInlineDraft } from "./inline-mentions";
import { skillDraft } from "./skill-mentions";

function memory() {
  const m = new Map<string, string>();
  return {
    getItem: (k: string) => m.get(k) ?? null,
    setItem: (k: string, v: string) => void m.set(k, v),
    get length() {
      return m.size;
    },
    key: (i: number) => [...m.keys()][i] ?? null,
  };
}

const key = (k: string, extra: Partial<KeyLike> = {}): KeyLike => ({ key: k, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...extra });
const ctrl = (k: string, extra: Partial<KeyLike> = {}) => key(k, { ctrlKey: true, ...extra });

describe("the sent history store", () => {
  it("keeps the last 100 messages of a conversation, oldest first", () => {
    const store = memory();
    for (let i = 0; i < HISTORY_MAX + 20; i++) recordSent("m/s", `message ${i}`, store, i);
    const list = readHistory("m/s", store);
    expect(list).toHaveLength(HISTORY_MAX);
    expect(list[0].text).toBe("message 20");
    expect(list.at(-1)?.text).toBe(`message ${HISTORY_MAX + 19}`);
  });

  it("does not keep blank messages and moves a repeated one to the end", () => {
    const a: SentEntry = { text: "a", at: 1 };
    expect(withSent([a], "   ", 2)).toEqual([a]);
    expect(withSent([a, { text: "b", at: 2 }], "a", 3)).toEqual([{ text: "b", at: 2 }, { text: "a", at: 3 }]);
  });

  it("keeps each conversation apart", () => {
    const store = memory();
    recordSent("m/one", "hello", store, 1);
    recordSent("m/two", "world", store, 2);
    expect(readHistory("m/one", store).map((e) => e.text)).toEqual(["hello"]);
    expect(readHistory("m/two", store).map((e) => e.text)).toEqual(["world"]);
  });

  it("reads past damaged storage and survives a storage that refuses writes", () => {
    const store = memory();
    store.setItem(`${historyScopePrefix()}m/s`, "{not json");
    expect(readHistory("m/s", store)).toEqual([]);
    store.setItem(`${historyScopePrefix()}m/s`, JSON.stringify([{ text: 1, at: 1 }, { text: "ok", at: 2 }, null, { text: " ", at: 3 }]));
    expect(readHistory("m/s", store).map((e) => e.text)).toEqual(["ok"]);
    const full = { ...store, setItem: () => { throw new Error("quota"); } };
    expect(() => recordSent("m/s", "x", full, 5)).not.toThrow();
  });

  it("lists every conversation's messages for the search, newest first", () => {
    const store = memory();
    recordSent("m/one", "old one", store, 1);
    recordSent("m/two", "newer two", store, 5);
    recordSent("m/one", "newest one", store, 9);
    store.setItem("draft:m/one", "unrelated");
    expect(readAllHistory(store).map((e) => e.text)).toEqual(["newest one", "newer two", "old one"]);
  });
});

describe("searching sent messages", () => {
  const list: SentEntry[] = [
    { text: "Deploy the web build to staging", at: 5 },
    { text: "部署 web 到测试环境", at: 4 },
    { text: "fix the flaky test", at: 3 },
    { text: "deploy the hub", at: 2 },
    { text: "deploy the hub", at: 1 },
  ];

  it("needs every space-separated word, in any order, ignoring case", () => {
    expect(searchSent(list, "DEPLOY web")).toEqual(["Deploy the web build to staging"]);
    expect(searchSent(list, "web deploy")).toEqual(["Deploy the web build to staging"]);
    expect(searchSent(list, "部署 测试")).toEqual(["部署 web 到测试环境"]);
    expect(searchSent(list, "deploy nothing")).toEqual([]);
  });

  it("lists the newest first, one row per text, for an empty query too", () => {
    expect(searchSent(list, "")).toEqual(["Deploy the web build to staging", "部署 web 到测试环境", "fix the flaky test", "deploy the hub"]);
    expect(searchSent(list, "  ")).toHaveLength(4);
  });

  it("stops at 100 results", () => {
    const many = Array.from({ length: 250 }, (_, i): SentEntry => ({ text: `item ${i}`, at: 250 - i }));
    expect(searchSent(many, "item")).toHaveLength(100);
    expect(searchSent(many, "item", 5)).toEqual(["item 0", "item 1", "item 2", "item 3", "item 4"]);
  });

  it("matches visible inline mention and skill labels instead of raw JSON or XML metadata (#15797)", () => {
    const filePrompt = writeInlineDraft([
      "Check ",
      {
        id: "file:src/App.tsx",
        kind: "file",
        title: "App.tsx",
        url: "",
        text: "src/App.tsx",
        attrs: { path: "src/App.tsx", machine: "box-1", cwd: "/example/repo" },
      },
    ]);
    const skillPrompt = skillDraft(
      [{ id: "skill:rev", kind: "skill", title: "Code Audit", url: "", text: "Inspect diff\nsecond line detail", attrs: { ref: "opaque-audit-id" } }],
      "Ship cleanly",
    );
    const entries: SentEntry[] = [
      { text: filePrompt, at: 20 },
      { text: skillPrompt, at: 10 },
    ];

    // Literal visible @path matches and returns the original rich serialized entry for recall.
    expect(searchSent(entries, "@src/App")).toEqual([filePrompt]);
    expect(searchSent(entries, "check @src/app.tsx")).toEqual([filePrompt]);
    expect(searchSent(entries, "code audit ship")).toEqual([skillPrompt]);
    expect(searchSent(entries, "inspect diff")).toEqual([skillPrompt]);

    // Wire-format keys and unshown XML/JSON attributes must not produce false positives.
    for (const noise of ["persona-inline-v1", "attrs", "kind", "machine", "box-1", "cwd", "persona-context", "opaque-audit-id", "second line detail"]) {
      expect(searchSent(entries, noise), `unexpected match for ${noise}`).toEqual([]);
    }
  });

  it("deduplicates repeated inline-ref sends differing only by random ref id while keeping distinct targets (#15797)", () => {
    const first = writeInlineDraft([
      "Summarize ",
      { id: "uuid-new", kind: "workspace", title: "Release workspace", url: "/m1/w1", text: "summary" },
    ]);
    const duplicate = writeInlineDraft([
      "Summarize ",
      { id: "uuid-old", kind: "workspace", title: "Release workspace", url: "/m1/w1", text: "summary" },
    ]);
    const distinctTarget = writeInlineDraft([
      "Summarize ",
      { id: "uuid-other", kind: "workspace", title: "Release workspace", url: "/m1/w2", text: "summary" },
    ]);
    const entries: SentEntry[] = [
      { text: first, at: 30 },
      { text: duplicate, at: 20 },
      { text: distinctTarget, at: 10 },
    ];

    expect(searchSent(entries, "release workspace")).toEqual([first, distinctTarget]);

    // Plain text containing an embedded inline-draft marker retains its leading prefix in search.
    const embedded = `prefix: \0persona-inline-v1\n["hi"]`;
    expect(searchSent([{ text: embedded, at: 5 }], "prefix")).toEqual([embedded]);

    // Skill metadata differences on the same skill id are not collapsed by dedup.
    const skillV1 = skillDraft(
      [{ id: "skill:rev", kind: "skill", title: "Audit v1", url: "", text: "Old desc", attrs: { ref: "rev" } }],
      first,
    );
    const skillV2 = skillDraft(
      [{ id: "skill:rev", kind: "skill", title: "Audit v2", url: "", text: "New desc", attrs: { ref: "rev" } }],
      duplicate,
    );
    expect(searchSent([{ text: skillV2, at: 2 }, { text: skillV1, at: 1 }], "")).toEqual([skillV2, skillV1]);
  });
});

describe("walking the history with the arrows", () => {
  it("walks only from an empty box or from the message it put there", () => {
    const base = { shown: null, firstLine: true, lastLine: true };
    expect(canRecall({ ...base, draft: "", dir: "up" })).toBe(true);
    expect(canRecall({ ...base, draft: "half typed", dir: "up" })).toBe(false);
    expect(canRecall({ draft: "sent before", shown: "sent before", dir: "up", firstLine: true, lastLine: true })).toBe(true);
    // edited after recalling: it is a draft again
    expect(canRecall({ draft: "sent before!", shown: "sent before", dir: "up", firstLine: true, lastLine: true })).toBe(false);
  });

  it("leaves the arrows to a multi-line message until the caret is on its first or last line", () => {
    const o = { draft: "a\nb", shown: "a\nb" };
    expect(canRecall({ ...o, dir: "up", firstLine: false, lastLine: true })).toBe(false);
    expect(canRecall({ ...o, dir: "up", firstLine: true, lastLine: false })).toBe(true);
    expect(canRecall({ ...o, dir: "down", firstLine: true, lastLine: false })).toBe(false);
    expect(canRecall({ ...o, dir: "down", firstLine: false, lastLine: true })).toBe(true);
  });

  it("steps older with up (stopping at the oldest) and newer with down (ending in an empty box)", () => {
    expect(recallStep(3, -1, "up")).toBe(2);
    expect(recallStep(3, 2, "up")).toBe(1);
    expect(recallStep(3, 0, "up")).toBe(0);
    expect(recallStep(3, 0, "down")).toBe(1);
    expect(recallStep(3, 2, "down")).toBe(-1);
    expect(recallStep(3, -1, "down")).toBe(-1);
    expect(recallStep(0, -1, "up")).toBe(-1);
  });

  it("goes on from the last message being edited (#4503): ↑ to the one before it, ↓ to an empty box", () => {
    const list: SentEntry[] = [{ text: "first", at: 1 }, { text: "second", at: 2 }, { text: "last", at: 3 }];
    // sent from here: the walk stands on it, as if ↑ had recalled it
    expect(recallIndexOf(list, "last")).toBe(2);
    expect(recallStep(list.length, recallIndexOf(list, "last"), "up")).toBe(1);
    expect(recallStep(list.length, recallIndexOf(list, "last"), "down")).toBe(-1);
    // sent from another device: just past the newest, so ↑ still shows the newest sent from here
    expect(recallIndexOf(list, "from the phone")).toBe(3);
    expect(recallStep(list.length, recallIndexOf(list, "from the phone"), "up")).toBe(2);
    expect(recallStep(list.length, recallIndexOf(list, "from the phone"), "down")).toBe(-1);
    // nothing sent from here
    expect(recallIndexOf([], "last")).toBe(0);
    expect(recallStep(0, 0, "down")).toBe(-1);
  });
});

describe("the search keys", () => {
  it("opens with Ctrl+R alone", () => {
    expect(opensSearch(ctrl("r"))).toBe(true);
    expect(opensSearch(ctrl("R"))).toBe(true);
    expect(opensSearch(key("r"))).toBe(false);
    expect(opensSearch(key("r", { metaKey: true }))).toBe(false); // ⌘R is the browser's reload
    expect(opensSearch(ctrl("r", { shiftKey: true }))).toBe(false); // the hard reload
    expect(opensSearch(ctrl("r", { altKey: true }))).toBe(false);
  });

  it("moves, picks and cancels like Moshi's panel", () => {
    expect(searchAction(key("ArrowUp"))).toBe("up");
    expect(searchAction(ctrl("r"))).toBe("up");
    expect(searchAction(ctrl("p"))).toBe("up");
    expect(searchAction(key("ArrowDown"))).toBe("down");
    expect(searchAction(ctrl("s"))).toBe("down");
    expect(searchAction(ctrl("n"))).toBe("down");
    expect(searchAction(key("Enter"))).toBe("pick");
    expect(searchAction(key("Tab"))).toBe("pick");
    expect(searchAction(key("Escape"))).toBe("cancel");
    expect(searchAction(ctrl("g"))).toBe("cancel");
  });

  it("leaves typing, Shift+Enter and other chords to the search box", () => {
    expect(searchAction(key("a"))).toBeNull();
    expect(searchAction(key("Enter", { shiftKey: true }))).toBeNull();
    expect(searchAction(key("Tab", { shiftKey: true }))).toBeNull();
    expect(searchAction(ctrl("a"))).toBeNull();
    expect(searchAction(key("p", { metaKey: true }))).toBeNull();
  });

  it("ignores every key while an input method composes", () => {
    expect(composing({ isComposing: true })).toBe(true);
    expect(composing({ keyCode: 229 })).toBe(true);
    expect(composing({ isComposing: false, keyCode: 13 })).toBe(false);
    expect(searchAction(key("Enter", { isComposing: true }))).toBeNull();
    expect(searchAction(key("ArrowDown", { keyCode: 229 }))).toBeNull();
    expect(opensSearch(ctrl("r", { isComposing: true }))).toBe(false);
  });

  it("wraps the highlighted row", () => {
    expect(moveActive(0, 3, "up")).toBe(2);
    expect(moveActive(2, 3, "down")).toBe(0);
    expect(moveActive(1, 3, "down")).toBe(2);
    expect(moveActive(0, 0, "down")).toBe(0);
  });
});

describe("credential-scoped send history isolation", () => {
  beforeEach(() => {
    localStorage.clear();
    setToken("");
  });

  afterEach(() => {
    vi.restoreAllMocks();
    setToken("");
    localStorage.clear();
  });

  function historyEntries(): [string, string][] {
    const out: [string, string][] = [];
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i);
      if (k?.startsWith(HISTORY_PREFIX)) out.push([k, localStorage.getItem(k) ?? ""]);
    }
    return out;
  }

  it("isolates readAllHistory and readHistory across account switch and logout, and purges departed and legacy keys", () => {
    const tokenA = "alpha-bearer-secret-901";
    const deviceA = "alpha-device-id-901";
    const tokenB = "beta-bearer-secret-902";
    const deviceB = "beta-device-id-902";

    localStorage.setItem(`${HISTORY_PREFIX}node-a/legacy`, JSON.stringify([{ text: "unscoped legacy text", at: 1 }]));
    setToken(tokenA, deviceA);
    recordSent("node-a/chat-1", "account alpha confidential prompt", localStorage, 10);
    recordSent("node-a/chat-2", "account alpha second prompt", localStorage, 20);

    // Account A sees its own history and strictly ignores the legacy unscoped key.
    expect(readHistory("node-a/chat-1").map((e) => e.text)).toEqual(["account alpha confidential prompt"]);
    expect(readAllHistory().map((e) => e.text)).toEqual(["account alpha second prompt", "account alpha confidential prompt"]);
    expect(readHistory("node-a/legacy")).toEqual([]);

    // Neither keys nor stored values contain raw credentials.
    const storedA = historyEntries().filter(([k]) => k !== `${HISTORY_PREFIX}node-a/legacy`);
    expect(storedA.length).toBe(2);
    for (const [k, v] of storedA) {
      expect(k).not.toContain(tokenA);
      expect(k).not.toContain(deviceA);
      expect(v).not.toContain(tokenA);
      expect(v).not.toContain(deviceA);
    }

    // Switching to Account B hides Account A's history and purges departed + legacy keys.
    setToken(tokenB, deviceB);
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(readHistory("node-a/chat-2")).toEqual([]);
    expect(readAllHistory()).toEqual([]);
    expect(historyEntries()).toEqual([]);

    // Account B records its own history, then signs out.
    recordSent("node-a/chat-1", "account beta prompt", localStorage, 30);
    expect(readAllHistory().map((e) => e.text)).toEqual(["account beta prompt"]);
    setToken("");
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(readAllHistory()).toEqual([]);
    expect(historyEntries()).toEqual([]);
  });

  it("strictly ignores legacy unscoped keys even when signed out or in cookie-only mode", () => {
    localStorage.setItem(`${HISTORY_PREFIX}node-a/chat-1`, JSON.stringify([{ text: "legacy secret", at: 5 }]));
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(readAllHistory()).toEqual([]);
  });

  it("retires same-token re-pair when persisting credentialEpoch fails, even when removeItem also throws", () => {
    const token = "repeat-bearer-secret-903";
    const device = "repeat-device-id-903";
    setPairedToken(token, device);
    recordSent("node-a/chat-1", "before same-token re-pair", localStorage, 10);
    expect(readAllHistory().map((e) => e.text)).toEqual(["before same-token re-pair"]);

    const origSet = Storage.prototype.setItem;
    const setSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === CREDENTIAL_EPOCH_KEY) throw new Error("quota");
      return origSet.call(this, k, v);
    });
    const removeSpy = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
      throw new Error("blocked");
    });

    setPairedToken(token, device);
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(readAllHistory()).toEqual([]);

    setSpy.mockRestore();
    removeSpy.mockRestore();

    recordSent("node-a/chat-1", "after same-token re-pair", localStorage, 20);
    expect(readHistory("node-a/chat-1").map((e) => e.text)).toEqual(["after same-token re-pair"]);
    expect(readAllHistory().map((e) => e.text)).toEqual(["after same-token re-pair"]);
  });

  it("retires same-token re-pair with failed epoch write even before send-history is lazily imported", async () => {
    const token = "lazy-bearer-secret-904";
    const device = "lazy-device-id-904";
    vi.resetModules();
    {
      const api = await import("./api");
      const sh = await import("./send-history");
      api.setPairedToken(token, device);
      sh.recordSent("node-a/chat-1", "prior session secret", localStorage, 10);
      expect(sh.readHistory("node-a/chat-1").map((e) => e.text)).toEqual(["prior session secret"]);
    }

    // Simulate a fresh page where api.ts runs a same-token re-pair whose epoch write fails before send-history loads.
    vi.resetModules();
    const api = await import("./api");
    expect(api.credentialOwner()).toBe("credential-1");
    const origSet = Storage.prototype.setItem;
    const setSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === CREDENTIAL_EPOCH_KEY) throw new Error("quota");
      return origSet.call(this, k, v);
    });
    api.setPairedToken(token, device);
    expect(api.credentialOwner()).toBe("credential-2");
    setSpy.mockRestore();

    const sh = await import("./send-history");
    const search = await import("./send-history-search");
    expect(sh.readHistory("node-a/chat-1")).toEqual([]);
    expect(search.readAllHistory()).toEqual([]);
    expect(historyEntries()).toEqual([]);
  });

  it("preserves current account send history across a normal cold start (credential-1)", async () => {
    const token = "cold-bearer-secret-905";
    const device = "cold-device-id-905";
    vi.resetModules();
    {
      const api = await import("./api");
      const sh = await import("./send-history");
      api.setPairedToken(token, device);
      sh.recordSent("node-a/chat-1", "persisted prompt one", localStorage, 10);
      sh.recordSent("node-a/chat-2", "persisted prompt two", localStorage, 20);
      localStorage.setItem(`${HISTORY_PREFIX}node-a/legacy`, JSON.stringify([{ text: "unscoped legacy", at: 99 }]));
    }

    // Cold reload with the same persisted credentials and epoch.
    vi.resetModules();
    const api = await import("./api");
    const sh = await import("./send-history");
    const search = await import("./send-history-search");
    expect(api.credentialOwner()).toBe("credential-1");
    expect(sh.readHistory("node-a/chat-1").map((e) => e.text)).toEqual(["persisted prompt one"]);
    expect(search.readAllHistory().map((e) => e.text)).toEqual(["persisted prompt two", "persisted prompt one"]);
  });

  it("cleans departed and legacy keys on cross-tab storage credential changes", () => {
    setToken("tab-alpha-secret-906", "tab-device-alpha");
    recordSent("node-a/chat-1", "tab alpha message", localStorage, 10);
    localStorage.setItem(`${HISTORY_PREFIX}node-a/legacy`, JSON.stringify([{ text: "legacy tab text", at: 5 }]));

    // Another tab switches the stored token and dispatches a storage event.
    localStorage.setItem("persona.token", "tab-beta-secret-907");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "tab-beta-secret-907", storageArea: localStorage }));
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(readAllHistory()).toEqual([]);
    expect(historyEntries()).toEqual([]);

    // Another tab changes tokenId alone (same token): still isolates and cleans.
    recordSent("node-a/chat-1", "tab beta message", localStorage, 20);
    localStorage.setItem("persona.tokenId", "tab-device-gamma");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.tokenId", newValue: "tab-device-gamma", storageArea: localStorage }));
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(readAllHistory()).toEqual([]);
    expect(historyEntries()).toEqual([]);
  });

  it("forgets scoped and legacy history for a deleted conversation and survives storage errors", () => {
    setToken("err-bearer-secret-908", "err-device-id-908");
    recordSent("node-a/chat-1", "to be forgotten", localStorage, 10);
    localStorage.setItem(`${HISTORY_PREFIX}node-a/chat-1`, JSON.stringify([{ text: "legacy copy", at: 1 }]));
    forgetSentHistory("node-a/chat-1");
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(localStorage.getItem(`${HISTORY_PREFIX}node-a/chat-1`)).toBeNull();

    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("blocked"); });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("quota"); });
    vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => { throw new Error("blocked"); });
    expect(() => readHistory("node-a/chat-1")).not.toThrow();
    expect(() => recordSent("node-a/chat-1", "quota write")).not.toThrow();
    expect(() => readAllHistory()).not.toThrow();
    expect(() => forgetSentHistory("node-a/chat-1")).not.toThrow();
  });

  it("defers credential subscription safely when api.ts is still initializing in a circular import", async () => {
    vi.resetModules();
    let listeners: ((owner: string) => void)[] = [];
    let failFirst = true;
    let owner = "credential-1";
    vi.doMock("./api", () => ({
      credentialOwner: () => owner,
      getToken: () => localStorage.getItem("persona.token") ?? "",
      onCredentialChange: (fn: (o: string) => void) => {
        if (failFirst) {
          failFirst = false;
          throw new ReferenceError("Cannot access 'credentialListeners' before initialization");
        }
        listeners.push(fn);
        return () => { listeners = listeners.filter((l) => l !== fn); };
      },
    }));
    try {
      localStorage.setItem("persona.token", "circular-alpha-secret");
      const sh = await import("./send-history");
      const search = await import("./send-history-search");
      await Promise.resolve();
      expect(listeners).toHaveLength(1);
      sh.recordSent("node-a/chat-1", "circular alpha prompt", localStorage, 10);
      expect(search.readAllHistory().map((e) => e.text)).toEqual(["circular alpha prompt"]);

      localStorage.setItem("persona.token", "circular-beta-secret");
      owner = "credential-2";
      listeners.forEach((fn) => fn(owner));
      expect(sh.readHistory("node-a/chat-1")).toEqual([]);
      expect(search.readAllHistory()).toEqual([]);
      expect(historyEntries()).toEqual([]);
    } finally {
      vi.doUnmock("./api");
      vi.resetModules();
    }
  });

  it("retires a departed scope if the same token returns in-tab after switching accounts or logout even when removeItem failed", () => {
    const tokenA = "aba-bearer-secret-909";
    const deviceA = "aba-device-id-909";
    const tokenB = "aba-bearer-secret-910";
    const deviceB = "aba-device-id-910";
    setToken(tokenA, deviceA);
    recordSent("node-a/chat-1", "before account switch", localStorage, 10);

    const origRemove = Storage.prototype.removeItem;
    const spy = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(function (this: Storage, k: string) {
      if (k.startsWith(HISTORY_PREFIX)) throw new Error("blocked");
      return origRemove.call(this, k);
    });
    // Direct A -> B -> A switch with blocked removeItem must still retire A's departed scope.
    setToken(tokenB, deviceB);
    expect(readHistory("node-a/chat-1")).toEqual([]);
    setToken(tokenA, deviceA);
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(readAllHistory()).toEqual([]);

    // Logout -> same-token re-entry with blocked removeItem also stays isolated.
    recordSent("node-a/chat-1", "before logout", localStorage, 20);
    setToken("");
    expect(readHistory("node-a/chat-1")).toEqual([]);
    setToken(tokenA, deviceA);
    expect(readHistory("node-a/chat-1")).toEqual([]);
    expect(readAllHistory()).toEqual([]);
    spy.mockRestore();
  });
});
