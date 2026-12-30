import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { accountTitle, larkPath, LarkAccountsStore, olAccount, type LarkAccount, type LarkAccountList } from "./lark-accounts";

const account = (id: number, name: string, signed_in = true): LarkAccount => ({ id, name, signed_in, unread: id });

function store(answer: () => Promise<LarkAccountList>, saved?: number) {
  let kept = saved;
  const s = new LarkAccountsStore({ list: answer, load: () => kept, save: (id) => (kept = id) });
  return { s, kept: () => kept };
}

describe("larkPath", () => {
  it("names another account, never the hub's own, and keeps one already named", () => {
    expect(larkPath("/lark/conversations/f/messages", 2)).toBe("/lark/conversations/f/messages?ol_account=2");
    expect(larkPath("/lark/conversations/f/messages?limit=30", 2)).toBe("/lark/conversations/f/messages?limit=30&ol_account=2");
    expect(larkPath("/lark/conversations/f/messages?limit=30", undefined)).toBe("/lark/conversations/f/messages?limit=30");
    expect(larkPath("/lark/media/k?ol_account=3", 2)).toBe("/lark/media/k?ol_account=3");
  });

  it("reads ol_account and titles", () => {
    expect([olAccount(2), olAccount(0), olAccount(-1), olAccount("2"), olAccount(1.5), olAccount(undefined)]).toEqual([2, undefined, undefined, undefined, undefined, undefined]);
    expect(accountTitle({ id: 3, name: " " })).toBe("账号 3");
  });
});

describe("LarkAccountsStore", () => {
  it("chooses another account, keeps the choice, and falls back when it signs out", async () => {
    let list: LarkAccountList = { accounts: [account(1, "一号"), account(2, "二号"), account(3, "三号", false)], default: 1 };
    const { s, kept } = store(async () => list);
    await s.refresh();
    expect(s.state.accounts.map((a) => a.id)).toEqual([1, 2]); // signed out: no chip
    expect(s.state).toMatchObject({ selected: 1, request: undefined, selectedName: "一号" });
    s.select(2);
    expect(s.state).toMatchObject({ selected: 2, request: 2, selectedName: "二号" });
    expect(kept()).toBe(2);
    // the next tab starts on the kept choice
    const again = store(async () => list, kept()).s;
    await again.refresh();
    expect(again.state.request).toBe(2);
    // the chosen one signed out, one account left: the hub's own, no name
    list = { accounts: [account(1, "一号"), account(2, "二号", false)], default: 1 };
    await again.refresh();
    expect(again.state).toMatchObject({ selected: 1, request: undefined, selectedName: undefined });
  });

  it("the hub's own account is never named, whichever it is", async () => {
    const { s } = store(async () => ({ accounts: [account(1, "一号"), account(2, "二号")], default: 2 }));
    await s.refresh();
    expect(s.state).toMatchObject({ selected: 2, request: undefined });
    s.select(1);
    expect(s.state.request).toBe(1);
  });

  it("an older hub (404) has no accounts; another failure keeps the last list", async () => {
    let fail: Error = new ApiError(503, "busy", {});
    let first = true;
    const { s } = store(async () => {
      if (first) {
        first = false;
        return { accounts: [account(1, "一号"), account(2, "二号")], default: 1 };
      }
      throw fail;
    }, 2);
    await s.refresh();
    expect(s.state.request).toBe(2);
    await s.refresh();
    expect(s.state.accounts.length).toBe(2);
    fail = new ApiError(404, "not found", {});
    await s.refresh();
    expect(s.state).toMatchObject({ accounts: [], request: undefined, selected: undefined });
  });

  it("an older read that lands after a newer one does not put back its unread counts (#4136)", async () => {
    const turns: ((list: LarkAccountList) => void)[] = [];
    const { s } = store(() => new Promise<LarkAccountList>((r) => turns.push(r)));
    const older = s.refresh();
    const newer = s.refresh();
    turns[1]({ accounts: [{ ...account(1, "一号"), unread: 5 }], default: 1 });
    await newer;
    turns[0]({ accounts: [{ ...account(1, "一号"), unread: 0 }], default: 1 });
    await older;
    expect(s.state.accounts.map((a) => a.unread)).toEqual([5]);
  });

  it("an older 404 that lands after a newer list does not take the accounts away", async () => {
    const turns: { ok: (list: LarkAccountList) => void; fail: (e: unknown) => void }[] = [];
    const { s } = store(() => new Promise<LarkAccountList>((ok, fail) => turns.push({ ok, fail })));
    const older = s.refresh();
    const newer = s.refresh();
    turns[1].ok({ accounts: [account(1, "一号"), account(2, "二号")], default: 1 });
    await newer;
    turns[0].fail(new ApiError(404, "not found", {}));
    await older;
    expect(s.state.accounts.map((a) => a.id)).toEqual([1, 2]);
  });
});

interface MockStorageEnv {
  stored: Map<string, string>;
  win: EventTarget;
  origin: string;
  setOrigin: (next: string) => void;
  setFailRule: (rule?: (op: "get" | "set" | "remove" | "key", key?: string) => boolean) => void;
}

function installStorageEnv(initial: Record<string, string> = {}, initialOrigin = "https://hub-alpha.example"): MockStorageEnv {
  const stored = new Map<string, string>(Object.entries(initial));
  const win = new EventTarget();
  let origin = initialOrigin;
  let failRule: ((op: "get" | "set" | "remove" | "key", key?: string) => boolean) | undefined;

  vi.stubGlobal("window", win);
  vi.stubGlobal("location", {
    get origin() { return origin; },
  });
  vi.stubGlobal("localStorage", {
    get length() { return stored.size; },
    key(index: number) {
      if (failRule?.("key")) throw new Error("storage key blocked");
      return [...stored.keys()][index] ?? null;
    },
    getItem(key: string) {
      if (failRule?.("get", key)) throw new Error("storage read blocked");
      return stored.get(key) ?? null;
    },
    setItem(key: string, value: string) {
      if (failRule?.("set", key)) throw new Error("storage write blocked");
      stored.set(key, value);
    },
    removeItem(key: string) {
      if (failRule?.("remove", key)) throw new Error("storage remove blocked");
      stored.delete(key);
    },
  });

  return {
    stored,
    win,
    get origin() { return origin; },
    setOrigin: (next: string) => { origin = next; },
    setFailRule: (rule) => { failRule = rule; },
  };
}

const twoAccounts = (labelA = "Account Alpha", labelB = "Account Beta"): LarkAccountList => ({
  accounts: [account(1, labelA), account(2, labelB)],
  default: 1,
});

describe("LarkAccountsStore credential scoping", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    vi.resetModules();
  });

  it("ignores legacy global lark.account and refuses storage reads/writes when logged out", async () => {
    vi.resetModules();
    const env = installStorageEnv({ "lark.account": "2" });
    const mod = await import("./lark-accounts");

    expect(mod.liveAccountsDeps.load()).toBeUndefined();
    mod.liveAccountsDeps.save(2);
    expect([...env.stored.keys()]).toEqual(["lark.account"]);
    expect(env.stored.get("lark.account")).toBe("2");

    // Even after signing in, legacy global key is ignored until a scoped choice is saved.
    const apiMod = await import("./api");
    apiMod.setToken("token-alpha", "device-alpha");
    expect(mod.liveAccountsDeps.load()).toBeUndefined();
  });

  it("partitions persisted selection by hub and credential without exposing secrets, and preserves same-account cold start", async () => {
    vi.resetModules();
    const env = installStorageEnv({
      "persona.token": "token-alpha",
      "persona.tokenId": "device-alpha",
      "lark.account": "2",
    });

    const firstMod = await import("./lark-accounts");
    const firstFeed = await import("./feed-cache");
    const firstKey = firstFeed.scopedKey(firstFeed.feedCacheScope(), "lark.account");
    expect(firstKey).toBeTruthy();
    expect(firstKey).not.toBe("lark.account");
    expect(firstKey).not.toContain("token-alpha");
    expect(firstKey).not.toContain("device-alpha");

    // Legacy key is ignored on load.
    expect(firstMod.liveAccountsDeps.load()).toBeUndefined();

    const s1 = new firstMod.LarkAccountsStore({
      ...firstMod.liveAccountsDeps,
      list: async () => twoAccounts(),
    });
    await s1.refresh();
    expect(s1.state).toMatchObject({ selected: 1, request: undefined });
    s1.select(2);
    expect(env.stored.get(firstKey!)).toBe("2");
    expect(s1.state).toMatchObject({ selected: 2, request: 2 });

    // Cold start (fresh module load) with the same hub and credential preserves the valid choice.
    vi.resetModules();
    const coldMod = await import("./lark-accounts");
    const sCold = new coldMod.LarkAccountsStore({
      ...coldMod.liveAccountsDeps,
      list: async () => twoAccounts(),
    });
    await sCold.refresh();
    expect(sCold.state).toMatchObject({ selected: 2, request: 2, selectedName: "Account Beta" });

    // Switching to another hub origin isolates the key and does not inherit the old choice.
    env.setOrigin("https://hub-beta.example");
    vi.resetModules();
    const hubBetaMod = await import("./lark-accounts");
    const hubBetaFeed = await import("./feed-cache");
    const hubBetaKey = hubBetaFeed.scopedKey(hubBetaFeed.feedCacheScope(), "lark.account");
    expect(hubBetaKey).toBeTruthy();
    expect(hubBetaKey).not.toBe(firstKey);
    expect(hubBetaMod.liveAccountsDeps.load()).toBeUndefined();
  });

  it("resets in-memory state, notifies subscribers, and clears legacy global key on logout and account switch", async () => {
    vi.resetModules();
    const env = installStorageEnv({
      "persona.token": "token-alpha",
      "persona.tokenId": "device-alpha",
      "lark.account": "2",
    });
    const apiMod = await import("./api");
    const mod = await import("./lark-accounts");

    let currentList = twoAccounts("Alpha Primary", "Alpha Secondary");
    const s = new mod.LarkAccountsStore({
      ...mod.liveAccountsDeps,
      list: async () => currentList,
    });
    const updates = vi.fn();
    s.subscribe(updates);

    await s.refresh();
    s.select(2);
    expect(s.state).toMatchObject({ selected: 2, request: 2, selectedName: "Alpha Secondary" });
    updates.mockClear();

    // Switching credentials resets chosen/list/def/state, notifies listeners, and cleans legacy key.
    apiMod.setToken("token-beta", "device-beta");
    expect(updates).toHaveBeenCalledTimes(1);
    expect(s.state).toEqual({
      accounts: [],
      default: undefined,
      selected: undefined,
      request: undefined,
      selectedName: undefined,
    });
    expect(env.stored.has("lark.account")).toBe(false);

    // Refreshing for the new account uses its default (1), never the previous account's choice (2).
    currentList = twoAccounts("Beta Primary", "Beta Secondary");
    await s.refresh();
    expect(s.state).toMatchObject({ selected: 1, request: undefined, selectedName: "Beta Primary" });

    // Select 2 on Beta, re-plant a legacy key, and verify logout resets everything and removes legacy key.
    s.select(2);
    env.stored.set("lark.account", "2");
    updates.mockClear();
    apiMod.setToken("");
    expect(updates).toHaveBeenCalledTimes(1);
    expect(s.state).toEqual({
      accounts: [],
      default: undefined,
      selected: undefined,
      request: undefined,
      selectedName: undefined,
    });
    expect(env.stored.has("lark.account")).toBe(false);
    expect(mod.liveAccountsDeps.load()).toBeUndefined();
  });

  it("resets on cross-tab storage credential changes and ignores unrelated storage keys", async () => {
    vi.resetModules();
    const env = installStorageEnv({
      "persona.token": "token-alpha",
      "persona.tokenId": "device-alpha",
      "lark.account": "2",
    });
    const mod = await import("./lark-accounts");

    const s = new mod.LarkAccountsStore({
      ...mod.liveAccountsDeps,
      list: async () => twoAccounts(),
    });
    const updates = vi.fn();
    s.subscribe(updates);

    await s.refresh();
    s.select(2);
    updates.mockClear();

    // Unrelated storage key must not reset active state.
    env.stored.set("persona.theme", "dark");
    env.win.dispatchEvent(new Event("storage"));
    expect(updates).not.toHaveBeenCalled();
    expect(s.state).toMatchObject({ selected: 2, request: 2 });

    // Another tab replaces persona.token and fires storage event.
    env.stored.set("persona.token", "token-gamma");
    env.stored.set("persona.tokenId", "device-gamma");
    env.win.dispatchEvent(new Event("storage"));
    expect(updates).toHaveBeenCalledTimes(1);
    expect(s.state).toEqual({
      accounts: [],
      default: undefined,
      selected: undefined,
      request: undefined,
      selectedName: undefined,
    });
    expect(env.stored.has("lark.account")).toBe(false);

    // Refresh under gamma, select 2, then simulate another tab rotating only persona.tokenId.
    await s.refresh();
    s.select(2);
    updates.mockClear();
    env.stored.set("persona.tokenId", "device-delta");
    env.win.dispatchEvent(new Event("storage"));
    expect(updates).toHaveBeenCalledTimes(1);
    expect(s.state.accounts).toEqual([]);
    expect(s.state.selected).toBeUndefined();
    expect(s.state.request).toBeUndefined();
  });

  it("resets state and purges persisted choice on same-token forced re-pair even when writing credentialEpoch fails", async () => {
    vi.resetModules();
    const env = installStorageEnv({
      "persona.token": "token-alpha",
      "persona.tokenId": "device-alpha",
      "persona.credentialEpoch": "epoch-1",
      "lark.account": "2",
    });
    const apiMod = await import("./api");
    const feedMod = await import("./feed-cache");
    const mod = await import("./lark-accounts");

    const scoped = feedMod.scopedKey(feedMod.feedCacheScope(), "lark.account")!;
    const s = new mod.LarkAccountsStore({
      ...mod.liveAccountsDeps,
      list: async () => twoAccounts(),
    });
    const updates = vi.fn();
    s.subscribe(updates);

    await s.refresh();
    s.select(2);
    expect(env.stored.get(scoped)).toBe("2");
    expect(s.state).toMatchObject({ selected: 2, request: 2 });
    updates.mockClear();

    // Fail writes to persona.credentialEpoch AND fail localStorage.key enumeration during clearFeedCache.
    env.setFailRule((op, key) => (op === "set" && key === "persona.credentialEpoch") || op === "key");
    apiMod.setPairedToken("token-alpha", "device-alpha");
    env.setFailRule(undefined);

    expect(env.stored.get("persona.credentialEpoch")).toBe("epoch-1");
    expect(updates).toHaveBeenCalledTimes(1);
    expect(s.state).toEqual({
      accounts: [],
      default: undefined,
      selected: undefined,
      request: undefined,
      selectedName: undefined,
    });
    expect(env.stored.has("lark.account")).toBe(false);
    expect(env.stored.has(scoped)).toBe(false);

    // Refreshing after same-token forced re-pair uses hub default (1), never stale 2.
    await s.refresh();
    expect(s.state).toMatchObject({ selected: 1, request: undefined });
    expect(mod.liveAccountsDeps.load()).toBeUndefined();
  });

  it("fences in-flight refresh responses and stale select writes across credential changes", async () => {
    vi.resetModules();
    const env = installStorageEnv({
      "persona.token": "token-alpha",
      "persona.tokenId": "device-alpha",
    });
    const apiMod = await import("./api");
    const feedMod = await import("./feed-cache");
    const mod = await import("./lark-accounts");

    let resolveAlpha!: (v: LarkAccountList) => void;
    const s = new mod.LarkAccountsStore({
      ...mod.liveAccountsDeps,
      list: () => new Promise<LarkAccountList>((resolve) => { resolveAlpha = resolve; }),
    });

    const pending = s.refresh();
    apiMod.setToken("token-beta", "device-beta");
    resolveAlpha(twoAccounts("Alpha Primary", "Alpha Secondary"));
    await pending;

    expect(s.state.accounts).toEqual([]);
    expect(s.state.selected).toBeUndefined();
    expect(s.state.request).toBeUndefined();

    // If another tab swaps credentials before the storage event fires, a stale select() must not
    // persist the old account's choice into the new credential's scoped storage key.
    const s2 = new mod.LarkAccountsStore({
      ...mod.liveAccountsDeps,
      list: async () => twoAccounts("Beta Primary", "Beta Secondary"),
    });
    await s2.refresh();
    expect(s2.state).toMatchObject({ selected: 1, request: undefined });

    env.stored.set("persona.token", "token-gamma");
    env.stored.set("persona.tokenId", "device-gamma");
    s2.select(2);

    const gammaKey = feedMod.scopedKey(feedMod.feedCacheScope(), "lark.account")!;
    expect(env.stored.has(gammaKey)).toBe(false);
    expect(s2.state.accounts).toEqual([]);
    expect(s2.state.selected).toBeUndefined();
    s.dispose();
    s2.dispose();
  });

  it("survives storage errors without throwing and supports injected credential subscriptions", async () => {
    vi.resetModules();
    const env = installStorageEnv({
      "persona.token": "token-alpha",
      "persona.tokenId": "device-alpha",
    });
    const apiMod = await import("./api");
    const mod = await import("./lark-accounts");

    // All storage operations throw; store must still operate in memory and reset safely.
    env.setFailRule(() => true);
    expect(() => mod.liveAccountsDeps.load()).not.toThrow();
    expect(mod.liveAccountsDeps.load()).toBeUndefined();
    expect(() => mod.liveAccountsDeps.save(2)).not.toThrow();

    const s = new mod.LarkAccountsStore({
      ...mod.liveAccountsDeps,
      list: async () => twoAccounts(),
    });
    await s.refresh();
    expect(() => s.select(2)).not.toThrow();
    expect(s.state).toMatchObject({ selected: 2, request: 2 });

    // Even if removeItem throws during credential transition, reset succeeds cleanly.
    env.setFailRule((op) => op === "remove");
    expect(() => apiMod.setToken("token-beta", "device-beta")).not.toThrow();
    expect(s.state.accounts).toEqual([]);
    expect(s.state.selected).toBeUndefined();
    env.setFailRule(undefined);

    // Pure DI credential subscription without touching globals.
    let triggerChange: (() => void) | undefined;
    let kept: number | undefined = 2;
    const diStore = new mod.LarkAccountsStore({
      list: async () => twoAccounts(),
      load: () => kept,
      save: (id) => { kept = id; },
      subscribeCredentials: (onChange) => {
        triggerChange = onChange;
        return () => { triggerChange = undefined; };
      },
    });
    await diStore.refresh();
    expect(diStore.state).toMatchObject({ selected: 2, request: 2 });
    const diListener = vi.fn();
    diStore.subscribe(diListener);

    triggerChange?.();
    expect(diListener).toHaveBeenCalledTimes(1);
    expect(diStore.state).toEqual({
      accounts: [],
      default: undefined,
      selected: undefined,
      request: undefined,
      selectedName: undefined,
    });
  });
});
