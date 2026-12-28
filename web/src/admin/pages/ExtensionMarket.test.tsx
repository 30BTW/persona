// @vitest-environment jsdom
// The admin page's markets (#4481): the official market out of reach is grey, not a red "fill in a token", and the
// catalog does not say "no extensions" when it could not be read; another market's error stays red.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { resetExtensionRoot, setCsrf, setTransport } from "../api";
import type { Market } from "../../lib/extension-market";
import { ExtensionMarkets } from "./ExtensionMarket";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const LIMITED = "读不到 github:nwverse/persona-extensions：被限流了（HTTP 403）：约 45 分钟后再试；常用这个市场就填一个 token，额度更高";
let host: HTMLDivElement;
let root: Root;
let markets: Market[];
let calls: { path: string; method: string; body: unknown }[] = [];

const flush = async () => {
  // the catalog loads after a timer (its search debounce)
  for (let i = 0; i < 8; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const text = () => host.textContent ?? "";

beforeEach(() => {
  resetExtensionRoot();
  setCsrf("tok");
  calls = [];
  setTransport(async (url, init) => {
    const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
    const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
    const method = init?.method ?? "GET";
    if (path.startsWith("/extensions/-/markets/") && path.includes("/keys")) {
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ path, method, body });
      const m = markets[0];
      const keys = { ...(m.trusted_keys ?? {}) };
      if (method === "POST") keys["2222222222222222"] = body.key;
      else delete keys[path.split("/").pop()!];
      markets = [{ ...m, trusted_keys: keys }];
      return reply(markets[0]);
    }
    if (path === "/extensions") return reply({ extensions: [] });
    if (path === "/extensions/-/markets") return reply({ markets });
    if (path === "/extensions/-/catalog") return reply({ extensions: [] });
    return reply({}, 404);
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  setTransport((url, init) => fetch(url, init));
  setCsrf("");
  resetExtensionRoot();
});

const open = async () => {
  act(() => root.render(<ExtensionMarkets onChanged={() => {}} />));
  await flush();
};

const official = (error?: string): Market => ({ id: "official", name: "github:nwverse/persona-extensions", spec: "github:nwverse/persona-extensions", official: true, extensions: 0, error } as Market);
const github = (id: string, error?: string): Market => ({ id, name: id, spec: "github:example/extensions", extensions: 0, error } as Market);
const button = (label: string) => [...document.querySelectorAll("button")].find((b) => b.textContent?.includes(label));

describe("the admin page's markets", () => {
  it("shows the official market out of reach in grey, with the reason on hover", async () => {
    markets = [official(LIMITED)];
    await open();
    expect(text()).toContain("暂时无法获取官方扩展，请稍后重试。");
    expect(text()).not.toContain("填一个 token");
    const line = [...host.querySelectorAll("p")].find((p) => p.textContent === "暂时无法获取官方扩展，请稍后重试。")!;
    expect(line.className).toContain("text-ink-3");
    expect(line.getAttribute("title")).toBe(LIMITED);
    expect(host.querySelector(".bg-red-tint")).toBeNull();
    expect(host.querySelector(".text-red")).toBeNull();
    expect(text()).toContain("暂时无法读取该市场，恢复后其扩展会显示在此处。");
    expect(text()).not.toContain("暂无可用扩展");
    // the official market is the GitHub one most likely to hit the shared rate limit: its error still offers a token
    expect(text()).toContain("未配置 token 时，GitHub 每小时仅允许读取 60 次");
    expect(button("添加 token")).toBeTruthy();
  });

  it("keeps another market's error red", async () => {
    markets = [official(), { id: "m2", name: "team", spec: "https://market.example.com/persona-extensions.json", extensions: 0, error: "HTTP 404" } as Market];
    await open();
    expect(text()).toContain("读取失败：HTTP 404");
    expect(host.querySelector(".text-red")).not.toBeNull();
    expect(text()).not.toContain("未配置 token 时，GitHub 每小时仅允许读取 60 次");
  });

  it("offers a token under a GitHub market's error, and opens its dialog", async () => {
    markets = [github("team", "HTTP 403")];
    await open();
    expect(text()).toContain("未配置 token 时，GitHub 每小时仅允许读取 60 次");
    const fix = button("添加 token");
    expect(fix).toBeTruthy();
    act(() => fix!.click());
    await flush();
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("「team」的 token");
  });

  it("does not offer a token when the GitHub market has one", async () => {
    markets = [{ ...github("team", "HTTP 403"), has_token: true }];
    await open();
    expect(text()).not.toContain("未配置 token 时，GitHub 每小时仅允许读取 60 次");
  });

  it("shows a private market's signing keys and edits them", async () => {
    const key = { key: "ed25519:" + "A".repeat(43) + "=", key_id: "1111111111111111" };
    markets = [{ ...github("private"), signature: { state: "signed", key_id: key.key_id }, trusted_keys: { [key.key_id]: key.key } }];
    await open();
    expect(text()).toContain("1 把公钥");
    act(() => button("签名公钥")!.click());
    await flush();
    const dialog = () => document.querySelector('[role="dialog"]')?.textContent ?? "";
    expect(dialog()).toContain("签名公钥 · private");
    expect(dialog()).toContain(key.key_id);
    expect(dialog()).toContain("用于签署当前索引");
    expect(dialog()).toContain("仅官方市场的公钥可豁免沙箱隔离");
    const input = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    act(() => {
      setter.call(input, "ed25519:" + "B".repeat(43) + "=");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const add = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent === "添加") as HTMLButtonElement;
    act(() => add.click());
    await flush();
    expect(calls).toEqual([{ path: "/extensions/-/markets/private/keys", method: "POST", body: { key: "ed25519:" + "B".repeat(43) + "=" } }]);
    expect(dialog()).toContain("2222222222222222");
  });

  it("offers no signing keys for the official market", async () => {
    markets = [official()];
    await open();
    expect(button("签名公钥")).toBeUndefined();
  });

  it("says there are no extensions when every market was read", async () => {
    markets = [official()];
    await open();
    expect(text()).toContain("暂无可用扩展");
    expect(text()).not.toContain("暂时无法");
  });

  it("ignores a stale market preview after switching extensions so the wrong extension cannot be installed", async () => {
    const deferred = <T,>() => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => { resolve = r; });
      return { promise, resolve };
    };
    const previewA = deferred<Response>();
    const previewB = deferred<Response>();
    const installedBodies: unknown[] = [];
    const catalog = [
      { id: "ext-a", name: "Alpha Ext", version: "1.0.0", market: "official", market_name: "Official", installed: false },
      { id: "ext-b", name: "Beta Ext", version: "2.0.0", market: "official", market_name: "Official", installed: false },
    ];
    const makePreview = (id: string, name: string, digest: string, title: string) => ({
      preview_id: `pv-${id}`,
      manifest: { id, name, version: "1.0.0" },
      permissions: [{ key: `perm-${id}`, title }],
      permissions_digest: digest,
      expires_at: "2099-01-01T00:00:00Z",
    });

    markets = [official()];
    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
      if (path === "/extensions") {
        if (new Headers(init?.headers).get("X-Persona-Manager") === "!") return reply({ code: "invalid_manager" }, 400);
        return reply({ extensions: [] });
      }
      if (path === "/extensions/-/markets") return reply({ markets });
      if (path === "/extensions/-/catalog") return reply({ extensions: catalog });
      if (path === "/extensions/-/catalog/preview") {
        if (body.extension === "ext-a") return previewA.promise;
        if (body.extension === "ext-b") return previewB.promise;
      }
      if (path === "/extensions/install") {
        installedBodies.push(body);
        return reply({ id: "ext-b", name: "Beta Ext", version: "2.0.0" });
      }
      return reply({}, 404);
    });

    await open();
    const installButtons = [...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "安装");
    expect(installButtons).toHaveLength(2);

    // Click Install on ext-a, cancel while its preview is still in flight, then open ext-b.
    act(() => installButtons[0].click());
    await flush();
    const cancelBtn = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "取消") as HTMLButtonElement;
    act(() => cancelBtn.click());
    await flush();
    act(() => installButtons[1].click());
    await flush();

    // ext-a's late preview resolves while ext-b is still loading: must be ignored.
    act(() => previewA.resolve(new Response(JSON.stringify(makePreview("ext-a", "Alpha Ext", "digest-a", "Run shell commands")), { status: 200 })));
    await flush();
    const dialogText = () => document.querySelector('[role="dialog"]')?.textContent ?? "";
    expect(dialogText()).not.toContain("Run shell commands");
    expect(dialogText()).toContain("正在下载并检查所需权限");

    // ext-b's preview resolves and agrees: must install ext-b's preview_id & digest.
    act(() => previewB.resolve(new Response(JSON.stringify(makePreview("ext-b", "Beta Ext", "digest-b", "Read calendar")), { status: 200 })));
    await flush();
    expect(dialogText()).toContain("Read calendar");
    expect(dialogText()).not.toContain("Run shell commands");

    const agreeBtn = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.includes("同意并安装")) as HTMLButtonElement;
    expect(agreeBtn).toBeTruthy();
    act(() => agreeBtn.click());
    await flush();
    expect(installedBodies).toEqual([{ preview_id: "pv-ext-b", permissions_digest: "digest-b" }]);
  });

  it("ignores a stale getMarkets response that finishes after a newer reload", async () => {
    const deferred = <T,>() => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => { resolve = r; });
      return { promise, resolve };
    };
    const first = deferred<Response>();
    const second = deferred<Response>();
    let count = 0;

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      const headers = new Headers(init?.headers);
      const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
      if (path === "/extensions") {
        if (headers.get("X-Persona-Manager") === "!") return reply({ code: "invalid_manager" }, 400);
        return reply({ extensions: [] });
      }
      if (path === "/extensions/-/markets") {
        count++;
        if (count === 1) return first.promise;
        return second.promise;
      }
      if (path === "/extensions/-/catalog") return reply({ extensions: [] });
      return reply({}, 404);
    });

    const { AdminExtensionAssistant } = await import("../extension-scope");
    act(() =>
      root.render(
        <AdminExtensionAssistant.Provider value="assistant-a">
          <ExtensionMarkets onChanged={() => {}} />
        </AdminExtensionAssistant.Provider>,
      ),
    );
    await flush();
    expect(count).toBe(1);
    act(() =>
      root.render(
        <AdminExtensionAssistant.Provider value="assistant-b">
          <ExtensionMarkets onChanged={() => {}} />
        </AdminExtensionAssistant.Provider>,
      ),
    );
    await flush();
    expect(count).toBe(2);

    // Newer response arrives first, stale response arrives second.
    act(() => second.resolve(new Response(JSON.stringify({ markets: [github("fresh-market")] }), { status: 200 })));
    await flush();
    expect(text()).toContain("fresh-market");

    act(() => first.resolve(new Response(JSON.stringify({ markets: [github("stale-market")] }), { status: 200 })));
    await flush();
    expect(text()).toContain("fresh-market");
    expect(text()).not.toContain("stale-market");
  });

  it("ignores stale refreshMarket failure after switching assistant so old markets do not overwrite the new assistant", async () => {
    const deferred = <T,>() => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => { resolve = r; });
      return { promise, resolve };
    };
    const refreshA = deferred<Response>();
    const marketGetManagers: (string | null)[] = [];
    const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      const mgr = new Headers(init?.headers).get("X-Persona-Manager");
      if (path === "/extensions") {
        if (new Headers(init?.headers).get("X-Persona-Manager") === "!") return reply({ code: "invalid_manager" }, 400);
        return reply({ extensions: [] });
      }
      if (path === "/extensions/-/markets") {
        marketGetManagers.push(mgr);
        return reply({ markets: [github(mgr === "assistant-b" ? "market-b" : "market-a")] });
      }
      if (path === "/extensions/-/catalog") return reply({ extensions: [] });
      if (path === "/extensions/-/markets/market-a/refresh" && init?.method === "POST") {
        return refreshA.promise;
      }
      return reply({}, 404);
    });

    const settle = async () => {
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
    };
    const { AdminExtensionAssistant } = await import("../extension-scope");
    act(() =>
      root.render(
        <AdminExtensionAssistant.Provider value="assistant-a">
          <ExtensionMarkets onChanged={() => {}} />
        </AdminExtensionAssistant.Provider>,
      ),
    );
    await settle();
    expect(text()).toContain("market-a");

    // Trigger refresh on assistant-a while leaving the request in flight.
    const refreshBtn = host.querySelector<HTMLButtonElement>('button[aria-label*="market-a"]')!;
    expect(refreshBtn).toBeTruthy();
    act(() => refreshBtn.click());
    await settle();

    // Switch to assistant-b.
    act(() =>
      root.render(
        <AdminExtensionAssistant.Provider value="assistant-b">
          <ExtensionMarkets onChanged={() => {}} />
        </AdminExtensionAssistant.Provider>,
      ),
    );
    await settle();
    expect(text()).toContain("market-b");
    expect(text()).not.toContain("market-a");
    expect(marketGetManagers).toEqual(["assistant-a", "assistant-b"]);

    // Stale refresh for assistant-a fails: must not re-fetch assistant-a or overwrite assistant-b's markets.
    act(() => refreshA.resolve(reply({ error: "boom-a" }, 500)));
    await settle();
    expect(text()).toContain("market-b");
    expect(text()).not.toContain("market-a");
    expect(marketGetManagers).toEqual(["assistant-a", "assistant-b"]);
  });

  it("closes TokenDialog and ignores stale token saves across assistant switches", async () => {
    const deferred = <T,>() => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => { resolve = r; });
      return { promise, resolve };
    };
    const tokenSaveA = deferred<Response>();
    const marketGetManagers: (string | null)[] = [];
    const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      const mgr = new Headers(init?.headers).get("X-Persona-Manager");
      if (path === "/extensions") {
        if (new Headers(init?.headers).get("X-Persona-Manager") === "!") return reply({ code: "invalid_manager" }, 400);
        return reply({ extensions: [] });
      }
      if (path === "/extensions/-/markets") {
        marketGetManagers.push(mgr);
        return reply({ markets: [github(mgr === "assistant-b" ? "team-b" : "team-a")] });
      }
      if (path === "/extensions/-/catalog") return reply({ extensions: [] });
      if (path === "/extensions/-/markets/team-a/token" && init?.method === "PUT") {
        return tokenSaveA.promise;
      }
      return reply({}, 404);
    });

    const settle = async () => {
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
    };
    const { AdminExtensionAssistant } = await import("../extension-scope");
    act(() =>
      root.render(
        <AdminExtensionAssistant.Provider value="assistant-a">
          <ExtensionMarkets onChanged={() => {}} />
        </AdminExtensionAssistant.Provider>,
      ),
    );
    await settle();

    // Open TokenDialog on assistant-a and start saving a token.
    act(() => button("添加 token")!.click());
    await settle();
    const input = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    act(() => {
      setter.call(input, "ghp_old_assistant");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "保存") as HTMLButtonElement;
    act(() => saveBtn.click());
    await settle();

    // Switch to assistant-b while token save for assistant-a is still in flight.
    act(() =>
      root.render(
        <AdminExtensionAssistant.Provider value="assistant-b">
          <ExtensionMarkets onChanged={() => {}} />
        </AdminExtensionAssistant.Provider>,
      ),
    );
    await settle();
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(text()).toContain("team-b");

    // Late token save completion from assistant-a must not overwrite assistant-b's markets.
    act(() => tokenSaveA.resolve(reply({ ...github("team-a"), has_token: true })));
    await settle();
    expect(text()).toContain("team-b");
    expect(text()).not.toContain("team-a");
    expect(marketGetManagers).toEqual(["assistant-a", "assistant-b"]);
  });

  it("fences KeysDialog mutations across closing and reopening on another market", async () => {
    const deferred = <T,>() => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => { resolve = r; });
      return { promise, resolve };
    };
    const addKeyM1 = deferred<Response>();
    const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
    const m1 = github("private-one");
    const m2 = github("private-two");

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      if (path === "/extensions") {
        if (new Headers(init?.headers).get("X-Persona-Manager") === "!") return reply({ code: "invalid_manager" }, 400);
        return reply({ extensions: [] });
      }
      if (path === "/extensions/-/markets") return reply({ markets: [m1, m2] });
      if (path === "/extensions/-/catalog") return reply({ extensions: [] });
      if (path === "/extensions/-/markets/private-one/keys" && init?.method === "POST") {
        return addKeyM1.promise;
      }
      return reply({}, 404);
    });

    const settle = async () => {
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
    };
    act(() => root.render(<ExtensionMarkets onChanged={() => {}} />));
    await settle();

    const keyButtons = [...host.querySelectorAll("button")].filter((b) => b.textContent?.includes("签名公钥"));
    expect(keyButtons).toHaveLength(2);

    // Open KeysDialog for private-one and start adding a key.
    act(() => keyButtons[0].click());
    await settle();
    const input1 = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    act(() => {
      setter.call(input1, "ed25519:" + "C".repeat(43) + "=");
      input1.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const addBtn1 = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "添加") as HTMLButtonElement;
    act(() => addBtn1.click());
    await settle();

    // Close dialog and open KeysDialog for private-two while private-one's request is still pending.
    const doneBtn = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "完成") as HTMLButtonElement;
    act(() => doneBtn.click());
    await settle();
    act(() => keyButtons[1].click());
    await settle();
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("签名公钥 · private-two");

    // Typing a key for private-two must enable the Add button (not stuck busy from private-one).
    const input2 = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    act(() => {
      setter.call(input2, "ed25519:" + "D".repeat(43) + "=");
      input2.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const addBtn2 = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "添加") as HTMLButtonElement;
    expect(addBtn2.disabled).toBe(false);

    // Late failure from private-one must not leak into private-two's dialog.
    act(() => addKeyM1.resolve(reply({ error: "m1-key-boom" }, 500)));
    await settle();
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("签名公钥 · private-two");
    expect(document.querySelector('[role="dialog"]')?.textContent).not.toContain("m1-key-boom");
  });

  it("reconciles parent markets when AddMarketDialog, TokenDialog, or KeysDialog closes before a same-scope mutation succeeds", async () => {
    const deferred = <T,>() => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => { resolve = r; });
      return { promise, resolve };
    };
    const addMarketGate = deferred<Response>();
    const tokenSaveGate = deferred<Response>();
    const addKeyGate = deferred<Response>();
    const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });

    let serverMarkets: Market[] = [github("team-a"), github("team-b")];
    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      if (path === "/extensions") {
        if (new Headers(init?.headers).get("X-Persona-Manager") === "!") return reply({ code: "invalid_manager" }, 400);
        return reply({ extensions: [] });
      }
      if (path === "/extensions/-/markets" && (init?.method ?? "GET") === "GET") {
        return reply({ markets: serverMarkets });
      }
      if (path === "/extensions/-/markets" && init?.method === "POST") {
        return addMarketGate.promise;
      }
      if (path === "/extensions/-/markets/team-a/token" && init?.method === "PUT") {
        return tokenSaveGate.promise;
      }
      if (path === "/extensions/-/markets/team-a/keys" && init?.method === "POST") {
        return addKeyGate.promise;
      }
      if (path === "/extensions/-/catalog") return reply({ extensions: [] });
      return reply({}, 404);
    });

    const settle = async () => {
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
    };
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;

    act(() => root.render(<ExtensionMarkets onChanged={() => {}} />));
    await settle();
    expect(text()).toContain("team-a");
    expect(text()).not.toContain("team-new");

    // 1. AddMarketDialog: submit then close before response arrives on same assistant.
    act(() => button("添加市场")!.click());
    await settle();
    const specInput = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    act(() => {
      setter.call(specInput, "github:example/team-new");
      specInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const addSubmit = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "添加") as HTMLButtonElement;
    act(() => addSubmit.click());
    await settle();
    const cancelAdd = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "取消") as HTMLButtonElement;
    act(() => cancelAdd.click());
    await settle();

    const addedMarket = github("team-new");
    serverMarkets = [...serverMarkets, addedMarket];
    act(() => addMarketGate.resolve(reply(addedMarket)));
    await settle();
    expect(text()).toContain("team-new");

    // 2. TokenDialog: submit for team-a, then switch dialog to team-b before team-a resolves.
    const tokenBtns = [...host.querySelectorAll("button")].filter((b) => b.textContent?.includes("添加 token"));
    act(() => tokenBtns[0].click());
    await settle();
    const tokInput = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    act(() => {
      setter.call(tokInput, "ghp_team_a");
      tokInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveTokBtn = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "保存") as HTMLButtonElement;
    act(() => saveTokBtn.click());
    await settle();
    const cancelTokBtn = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "取消") as HTMLButtonElement;
    act(() => cancelTokBtn.click());
    await settle();
    act(() => tokenBtns[1].click());
    await settle();
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("「team-b」的 token");

    const updatedTokenA = { ...serverMarkets[0], has_token: true };
    serverMarkets = [updatedTokenA, ...serverMarkets.slice(1)];
    act(() => tokenSaveGate.resolve(reply(updatedTokenA)));
    await settle();
    expect(text()).toContain("token");
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("「team-b」的 token");
    const closeTokB = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "取消") as HTMLButtonElement;
    act(() => closeTokB.click());
    await settle();

    // 3. KeysDialog: submit for team-a, close and open team-b's KeysDialog before team-a resolves.
    const keyBtns = [...host.querySelectorAll("button")].filter((b) => b.textContent?.includes("签名公钥"));
    act(() => keyBtns[0].click());
    await settle();
    const keyInput = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    act(() => {
      setter.call(keyInput, "ed25519:" + "E".repeat(43) + "=");
      keyInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const addKeyBtn = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "添加") as HTMLButtonElement;
    act(() => addKeyBtn.click());
    await settle();
    const doneKeyBtn = [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent?.trim() === "完成") as HTMLButtonElement;
    act(() => doneKeyBtn.click());
    await settle();
    act(() => keyBtns[1].click());
    await settle();
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("签名公钥 · team-b");

    const updatedKeysA = { ...serverMarkets[0], trusted_keys: { "3333333333333333": "ed25519:" + "E".repeat(43) + "=" } };
    serverMarkets = [updatedKeysA, ...serverMarkets.slice(1)];
    act(() => addKeyGate.resolve(reply(updatedKeysA)));
    await settle();
    expect(text()).toContain("1 把公钥");
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("签名公钥 · team-b");
  });
});
