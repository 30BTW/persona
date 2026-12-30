import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("./store", () => ({ reset: vi.fn() }));

import { storeCredentials } from "./compatibility";
import { signOutHere } from "./disconnect";
import { clearPrivateBrowserStorage } from "./private-storage-cleanup";
import { reset } from "./store";

interface FakeStorageOptions {
  failRemoveKeys?: ReadonlySet<string>;
  failKeyIndex?: number;
}

function makeFakeStorage(backing: Record<string, string>, options: FakeStorageOptions = {}): Storage {
  return {
    get length() {
      return Object.keys(backing).length;
    },
    clear() {
      for (const k of Object.keys(backing)) delete backing[k];
    },
    getItem(key: string) {
      return Object.prototype.hasOwnProperty.call(backing, key) ? backing[key] : null;
    },
    key(index: number) {
      if (options.failKeyIndex !== undefined && index === options.failKeyIndex) {
        throw new DOMException("key read blocked", "SecurityError");
      }
      return Object.keys(backing)[index] ?? null;
    },
    removeItem(key: string) {
      if (options.failRemoveKeys?.has(key)) {
        throw new DOMException("remove blocked", "SecurityError");
      }
      delete backing[key];
    },
    setItem(key: string, value: string) {
      backing[key] = value;
    },
  };
}

let localBacking: Record<string, string>;
let sessionBacking: Record<string, string>;

beforeEach(() => {
  localBacking = {};
  sessionBacking = {};
  vi.stubGlobal("localStorage", makeFakeStorage(localBacking));
  vi.stubGlobal("sessionStorage", makeFakeStorage(sessionBacking));
  vi.stubGlobal("navigator", { userAgent: "" });
  vi.stubGlobal("location", { href: "/settings" });
  vi.mocked(reset).mockClear();
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("clearPrivateBrowserStorage", () => {
  it("removes draft and quote prefixes, ownSendsRestored, and sessionStorage ownSends while preserving preferences", () => {
    localBacking["draft:new-agent"] = "unsent prompt for space-a";
    localBacking["draft:other"] = "unsent note for peer-one";
    localBacking["draft:conv-2"] = "second adjacent draft item-1";
    localBacking["quote:conv-1"] = JSON.stringify([{ text: "quoted line from space-a" }]);
    localBacking["quote:conv-2"] = JSON.stringify([{ text: "second adjacent quote item-1" }]);
    localBacking["persona.ownSendsRestored"] = JSON.stringify(["space-a/conv-1\nmsg-1"]);
    localBacking["persona.theme"] = "dark";
    localBacking["persona.locale"] = "en";
    localBacking["persona.agents.prefs"] = JSON.stringify({ compact: true });
    localBacking["custom.draft:keep"] = "unrelated key without draft prefix";
    localBacking["custom.quote:keep"] = "unrelated key without quote prefix";
    sessionBacking["persona.ownSends"] = JSON.stringify([
      { chat: "space-a/conv-1", id: "msg-1", text: "recent sent text for peer-one", images: 0, at: 1 },
    ]);
    sessionBacking["persona.sessionPref"] = "keep-me";

    clearPrivateBrowserStorage();

    expect(localBacking["draft:new-agent"]).toBeUndefined();
    expect(localBacking["draft:other"]).toBeUndefined();
    expect(localBacking["draft:conv-2"]).toBeUndefined();
    expect(localBacking["quote:conv-1"]).toBeUndefined();
    expect(localBacking["quote:conv-2"]).toBeUndefined();
    expect(localBacking["persona.ownSendsRestored"]).toBeUndefined();
    expect(localBacking["persona.theme"]).toBe("dark");
    expect(localBacking["persona.locale"]).toBe("en");
    expect(localBacking["persona.agents.prefs"]).toBe(JSON.stringify({ compact: true }));
    expect(localBacking["custom.draft:keep"]).toBe("unrelated key without draft prefix");
    expect(localBacking["custom.quote:keep"]).toBe("unrelated key without quote prefix");

    expect(sessionBacking["persona.ownSends"]).toBeUndefined();
    expect(sessionBacking["persona.sessionPref"]).toBe("keep-me");
  });

  it("snapshots keys before deleting so adjacent draft and quote entries are never skipped", () => {
    for (let i = 1; i <= 10; i++) {
      localBacking[`draft:item-${i}`] = `draft payload ${i}`;
      localBacking[`quote:item-${i}`] = `quote payload ${i}`;
    }
    localBacking["persona.theme"] = "light";

    clearPrivateBrowserStorage();

    expect(Object.keys(localBacking)).toEqual(["persona.theme"]);
  });

  it("continues cleaning remaining keys when removing a single key throws", () => {
    localBacking["draft:new-agent"] = "blocked draft";
    localBacking["draft:other"] = "removable draft";
    localBacking["quote:conv-1"] = "removable quote";
    localBacking["persona.ownSendsRestored"] = "[\"conv-1\\nitem-1\"]";
    localBacking["persona.theme"] = "system";
    sessionBacking["persona.ownSends"] = "[{\"chat\":\"space-a/conv-1\",\"id\":\"item-1\",\"text\":\"sent\",\"images\":0,\"at\":1}]";

    vi.stubGlobal(
      "localStorage",
      makeFakeStorage(localBacking, { failRemoveKeys: new Set(["draft:new-agent"]) }),
    );

    expect(() => clearPrivateBrowserStorage()).not.toThrow();
    expect(localBacking["draft:new-agent"]).toBe("blocked draft");
    expect(localBacking["draft:other"]).toBeUndefined();
    expect(localBacking["quote:conv-1"]).toBeUndefined();
    expect(localBacking["persona.ownSendsRestored"]).toBeUndefined();
    expect(localBacking["persona.theme"]).toBe("system");
    expect(sessionBacking["persona.ownSends"]).toBeUndefined();
  });

  it("still cleans sessionStorage when localStorage getter throws and vice versa", () => {
    sessionBacking["persona.ownSends"] = "[{\"chat\":\"space-a/conv-1\",\"id\":\"item-1\",\"text\":\"sent\",\"images\":0,\"at\":1}]";
    const prevLocal = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
    Object.defineProperty(globalThis, "localStorage", {
      configurable: true,
      get() {
        throw new DOMException("Storage disabled", "SecurityError");
      },
    });
    try {
      expect(() => clearPrivateBrowserStorage()).not.toThrow();
      expect(sessionBacking["persona.ownSends"]).toBeUndefined();
    } finally {
      if (prevLocal) Object.defineProperty(globalThis, "localStorage", prevLocal);
      else delete (globalThis as Record<string, unknown>).localStorage;
    }

    localBacking["draft:new-agent"] = "unsent prompt";
    localBacking["quote:conv-1"] = "quoted line";
    localBacking["persona.ownSendsRestored"] = "[\"conv-1\\nitem-1\"]";
    vi.stubGlobal("localStorage", makeFakeStorage(localBacking));

    const prevSession = Object.getOwnPropertyDescriptor(globalThis, "sessionStorage");
    Object.defineProperty(globalThis, "sessionStorage", {
      configurable: true,
      get() {
        throw new DOMException("Session storage disabled", "SecurityError");
      },
    });
    try {
      expect(() => clearPrivateBrowserStorage()).not.toThrow();
      expect(localBacking["draft:new-agent"]).toBeUndefined();
      expect(localBacking["quote:conv-1"]).toBeUndefined();
      expect(localBacking["persona.ownSendsRestored"]).toBeUndefined();
    } finally {
      if (prevSession) Object.defineProperty(globalThis, "sessionStorage", prevSession);
      else delete (globalThis as Record<string, unknown>).sessionStorage;
    }
  });

  it("handles empty storage, missing storage globals, and key index errors safely", () => {
    expect(() => clearPrivateBrowserStorage()).not.toThrow();

    vi.stubGlobal("localStorage", undefined);
    vi.stubGlobal("sessionStorage", undefined);
    expect(() => clearPrivateBrowserStorage()).not.toThrow();

    localBacking["draft:first"] = "first";
    localBacking["draft:second"] = "second";
    localBacking["persona.ownSendsRestored"] = "[\"item-1\"]";
    vi.stubGlobal("localStorage", makeFakeStorage(localBacking, { failKeyIndex: 0 }));
    vi.stubGlobal("sessionStorage", makeFakeStorage(sessionBacking));
    expect(() => clearPrivateBrowserStorage()).not.toThrow();
    expect(localBacking["draft:second"]).toBeUndefined();
    expect(localBacking["persona.ownSendsRestored"]).toBeUndefined();
  });
});

describe("signOutHere private storage integration", () => {
  it("clears drafts, quotes, and own-send records before redirecting on sign-out", () => {
    storeCredentials("tok_account_a", "dev_account_a");
    localBacking["draft:new-agent"] = "private new-agent prompt for space-a";
    localBacking["draft:other"] = "private draft for peer-one";
    localBacking["quote:conv-1"] = JSON.stringify([{ text: "private quote item-1" }]);
    localBacking["persona.ownSendsRestored"] = JSON.stringify(["space-a/conv-1\nitem-1"]);
    localBacking["persona.theme"] = "dark";
    sessionBacking["persona.ownSends"] = JSON.stringify([
      { chat: "space-a/conv-1", id: "item-1", text: "private sent message", images: 0, at: 1 },
    ]);

    const removedAtHref: string[] = [];
    const baseLocal = makeFakeStorage(localBacking);
    vi.stubGlobal("localStorage", {
      ...baseLocal,
      get length() {
        return baseLocal.length;
      },
      key: (index: number) => baseLocal.key(index),
      getItem: (key: string) => baseLocal.getItem(key),
      setItem: (key: string, value: string) => baseLocal.setItem(key, value),
      removeItem: (key: string) => {
        if (key === "draft:new-agent" || key === "quote:conv-1" || key === "persona.ownSendsRestored") {
          removedAtHref.push(`${key}@${location.href}`);
        }
        baseLocal.removeItem(key);
      },
    });

    signOutHere();

    expect(localBacking["draft:new-agent"]).toBeUndefined();
    expect(localBacking["draft:other"]).toBeUndefined();
    expect(localBacking["quote:conv-1"]).toBeUndefined();
    expect(localBacking["persona.ownSendsRestored"]).toBeUndefined();
    expect(sessionBacking["persona.ownSends"]).toBeUndefined();
    expect(localBacking["persona.theme"]).toBe("dark");
    expect(localBacking["persona.lastSignOut"]).toBeDefined();
    expect(removedAtHref).toEqual(
      expect.arrayContaining([
        "draft:new-agent@/settings",
        "quote:conv-1@/settings",
        "persona.ownSendsRestored@/settings",
      ]),
    );
    expect(reset).toHaveBeenCalledOnce();
    expect(location.href).toBe("/");
  });

  it("still completes sign-out when private storage removal throws", () => {
    storeCredentials("tok_account_a", "dev_account_a");
    localBacking["draft:new-agent"] = "blocked draft";
    localBacking["draft:other"] = "clearable draft";
    sessionBacking["persona.ownSends"] = "[{\"chat\":\"space-a/conv-1\",\"id\":\"item-1\",\"text\":\"sent\",\"images\":0,\"at\":1}]";

    vi.stubGlobal(
      "localStorage",
      makeFakeStorage(localBacking, { failRemoveKeys: new Set(["draft:new-agent"]) }),
    );
    vi.stubGlobal(
      "sessionStorage",
      makeFakeStorage(sessionBacking, { failRemoveKeys: new Set(["persona.ownSends"]) }),
    );

    expect(() => signOutHere("dev_account_a")).not.toThrow();
    expect(localBacking["draft:other"]).toBeUndefined();
    expect(reset).toHaveBeenCalledOnce();
    expect(location.href).toBe("/");
  });
});
