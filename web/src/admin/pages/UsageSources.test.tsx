// @vitest-environment jsdom
// The usage sources page (#2595): the list never shows a key, adding / editing / switching / removing go to the hub's
// routes, and a changed address asks for the key again.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const toastMock = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: toastMock,
}));
import { createPrng } from "../../test/mbt-engine";
import { setCsrf, setTransport } from "../api";
import type { UsageSources } from "../types";
import { UsageSourcesPage } from "./UsageSources";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SECRET = "ag-secret-key-9f8e7d6c";
let host: HTMLDivElement;
let root: Root;
let calls: { method: string; path: string; body: Record<string, unknown> }[];
let view: UsageSources;
let testAnswer: unknown;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const text = () => host.textContent ?? "";
const dialog = () => document.body.querySelector<HTMLElement>('[role="dialog"]');
const byText = (root: ParentNode, label: string, tag = "button") => [...root.querySelectorAll<HTMLElement>(tag)].find((b) => b.textContent?.trim() === label);
const typeInto = async (el: HTMLInputElement | HTMLTextAreaElement, value: string) => {
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!;
    setter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};
// the buttons of the nth source's row: its "Edit" button and the box that also holds its switch and "Delete"
const rowActions = (n: number) => {
  const edit = [...host.querySelectorAll<HTMLElement>("button")].filter((b) => b.textContent?.trim() === "编辑")[n];
  return { edit, box: edit.parentElement! };
};
const input = (label: string) => [...dialog()!.querySelectorAll("label")].find((l) => l.textContent === label)!.control as HTMLInputElement;

const fresh = (): UsageSources => ({
  enabled: true,
  poll_minutes: 5,
  limit: 8,
  sources: [
    { id: "s1", name: "Relay", type: "relay", url: "https://gateway.example.com", has_key: true, enabled: true, status: { ok_at: new Date(Date.now() - 120_000).toISOString(), seen: { accounts: 12, windows: 31, listed: 14, providers: { codex: 12 } } } },
    { id: "s2", name: "Team pool", type: "generic", url: "https://pool.example.com/usage", has_key: false, enabled: false, status: {} },
  ],
});

beforeEach(() => {
  view = fresh();
  calls = [];
  toastMock.mockClear();
  testAnswer = { ok: true, accounts: 12, windows: 31, listed: 14, providers: { codex: 8, claude: 4 } };
  setCsrf("tok");
  setTransport(async (url, init) => {
    const path = url.replace("/api/v1/admin", "");
    const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : {};
    calls.push({ method: String(init.method), path, body });
    const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
    if (path === "/usage-sources" && init.method === "GET") return reply(view);
    if (path === "/usage-sources" && init.method === "PUT") return reply({ ...view, ...body });
    if (path === "/usage-sources" && init.method === "POST") return reply({ source: { id: "s3", name: body.name || "Relay", type: body.type, url: body.url, has_key: Boolean(body.key), enabled: true, status: {} } });
    if (path === "/usage-sources/test") return reply(await testAnswer);
    if (path === "/usage-sources/s1" && init.method === "PUT" && body.url === "https://other.example.com" && !body.key) return reply({ error: "要填这个来源的 Key", code: "key_required" }, 400);
    if (path.startsWith("/usage-sources/")) return reply({ source: view.sources[0], ok: true });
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
});

const open = async () => {
  act(() => root.render(<UsageSourcesPage />));
  await flush();
};

describe("the usage sources page", () => {
  it("lists the sources with how they are doing and never a key", async () => {
    await open();
    expect(text()).toContain("Relay");
    expect(text()).toContain("Team pool");
    expect(text()).toContain("12 个账号");
    expect(text()).toContain("31 个窗口");
    expect(text()).toContain("已停用");
    expect(document.body.innerHTML).not.toContain(SECRET);
    expect(host.querySelectorAll('[role="switch"]').length).toBe(3); // the master switch and one per source
  });

  it("switches reading off and sets the interval through the settings route", async () => {
    await open();
    await act(async () => host.querySelector<HTMLElement>('[role="switch"]')!.click());
    await flush();
    expect(calls.find((c) => c.method === "PUT" && c.path === "/usage-sources")?.body).toEqual({ enabled: false });
    await act(async () => byText(host, "15 分钟", "button")!.click());
    await flush();
    expect(calls.filter((c) => c.method === "PUT" && c.path === "/usage-sources").at(-1)?.body).toEqual({ poll_minutes: 15 });
  });

  it("switches one source", async () => {
    await open();
    await act(async () => host.querySelector<HTMLElement>('[role="switch"][aria-label="启用 Team pool"]')!.click());
    await flush();
    expect(calls.find((c) => c.path === "/usage-sources/s2")).toMatchObject({ method: "PUT", body: { enabled: true } });
  });

  it("adds a source: the key goes in the request, the test reads once and saves nothing", async () => {
    await open();
    await act(async () => byText(host, "添加来源")!.click());
    await flush();
    const save = byText(dialog()!, "保存") as HTMLButtonElement;
    expect(save.disabled).toBe(true); // no address, no key
    await typeInto(input("地址"), "https://gateway.example.com/");
    await typeInto(input("Key"), SECRET);
    expect(input("Key").type).toBe("password");
    await act(async () => byText(dialog()!, "测试连接")!.click());
    await flush();
    expect(dialog()!.textContent).toContain("连接成功：12 个账号，31 个窗口 (codex 8 · claude 4)");
    expect(calls.find((c) => c.path === "/usage-sources/test")?.body).toMatchObject({ type: "relay", url: "https://gateway.example.com/", key: SECRET });
    expect(calls.some((c) => c.method === "POST" && c.path === "/usage-sources")).toBe(false);
    await act(async () => (byText(dialog()!, "保存") as HTMLButtonElement).click());
    await flush();
    expect(calls.find((c) => c.method === "POST" && c.path === "/usage-sources")?.body).toMatchObject({ type: "relay", url: "https://gateway.example.com/", key: SECRET });
    expect(dialog()).toBeNull();
  });

  it("adds a relay read with an API key (#12311): its key is required, and a test says when the key shares no allowances", async () => {
    testAnswer = { ok: true, accounts: 0, windows: 0, listed: 0, providers: {}, quota_hidden: true };
    await open();
    await act(async () => byText(host, "添加来源")!.click());
    await flush();
    const relayKey = [...dialog()!.querySelectorAll<HTMLElement>('[role="radio"]')].find((b) => b.textContent === "中转（API Key）")!;
    await act(async () => relayKey.click());
    await flush();
    expect(relayKey.getAttribute("aria-checked")).toBe("true");
    expect(dialog()!.textContent).toContain("启动器使用的 Base URL");
    expect(dialog()!.textContent).toContain("无需管理 Key");
    await typeInto(input("地址"), "https://relay.example.com/v1");
    const test = byText(dialog()!, "测试连接") as HTMLButtonElement;
    const save = byText(dialog()!, "保存") as HTMLButtonElement;
    expect(test.disabled).toBe(true); // no key yet
    expect(save.disabled).toBe(true);
    await typeInto(input("Key"), SECRET);
    expect(test.disabled).toBe(false);
    await act(async () => test.click());
    await flush();
    expect(dialog()!.textContent).toContain("中转尚未对此 Key 开放账号额度");
    expect(calls.find((c) => c.path === "/usage-sources/test")?.body).toMatchObject({ type: "relay_key", url: "https://relay.example.com/v1", key: SECRET });
    await act(async () => save.click());
    await flush();
    expect(calls.find((c) => c.method === "POST" && c.path === "/usage-sources")?.body).toMatchObject({ type: "relay_key", key: SECRET });
  });

  it("says why a test failed", async () => {
    testAnswer = { ok: false, code: "unauthorized" };
    await open();
    await act(async () => byText(host, "添加来源")!.click());
    await flush();
    await typeInto(input("地址"), "https://gateway.example.com");
    await typeInto(input("Key"), "wrong");
    await act(async () => byText(dialog()!, "测试连接")!.click());
    await flush();
    expect(dialog()!.textContent).toContain("连接失败：Key 错误或已过期");
  });

  it("does not take an address with a password in it", async () => {
    await open();
    await act(async () => byText(host, "添加来源")!.click());
    await flush();
    await typeInto(input("地址"), "https://me:pw@gateway.example.com");
    expect(dialog()!.textContent).toContain("不能包含用户名和密码");
    await typeInto(input("Key"), SECRET);
    expect((byText(dialog()!, "保存") as HTMLButtonElement).disabled).toBe(true);
  });

  it("edits a source without showing its key, and asks for it again when the address moves", async () => {
    await open();
    await act(async () => rowActions(0).edit.click());
    await flush();
    expect(input("地址").value).toBe("https://gateway.example.com");
    expect(input("Key").value).toBe("");
    expect(input("Key").placeholder).toContain("已保存");
    expect((byText(dialog()!, "保存") as HTMLButtonElement).disabled).toBe(false); // the saved key stands
    await typeInto(input("地址"), "https://other.example.com");
    expect(dialog()!.textContent).toContain("请重新输入 Key");
    expect((byText(dialog()!, "保存") as HTMLButtonElement).disabled).toBe(true);
    await typeInto(input("Key"), SECRET);
    expect((byText(dialog()!, "保存") as HTMLButtonElement).disabled).toBe(false);
    await act(async () => (byText(dialog()!, "保存") as HTMLButtonElement).click());
    await flush();
    expect(calls.find((c) => c.method === "PUT" && c.path === "/usage-sources/s1")?.body).toMatchObject({ url: "https://other.example.com", key: SECRET });
  });

  it("tests the same clear-key choice that it saves", async () => {
    view.sources[1].has_key = true;
    await open();
    await act(async () => rowActions(1).edit.click());
    await flush();
    await typeInto(input("Key"), SECRET);
    await act(async () => dialog()!.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
    expect(input("Key").disabled).toBe(true);
    await act(async () => byText(dialog()!, "测试连接")!.click());
    await flush();
    const tested = calls.find((c) => c.path === "/usage-sources/test")!.body;
    expect(tested).toEqual({ id: "s2", type: "generic", url: "https://pool.example.com/usage", key: SECRET, clear_key: true });
    expect(calls.some((c) => c.method === "PUT" || c.method === "POST" && c.path !== "/usage-sources/test")).toBe(false);
    await act(async () => byText(dialog()!, "保存")!.click());
    await flush();
    expect(calls.find((c) => c.method === "PUT" && c.path === "/usage-sources/s2")!.body).toEqual({ name: "Team pool", type: tested.type, url: tested.url, key: tested.key, clear_key: tested.clear_key });
  });

  it.each([false, true])("clears the previous verdict when clear-key changes from %s", async (checked) => {
    view.sources[1].has_key = true;
    await open();
    await act(async () => rowActions(1).edit.click());
    await flush();
    const checkbox = dialog()!.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    if (checked) await act(async () => checkbox.click());
    await act(async () => byText(dialog()!, "测试连接")!.click());
    await flush();
    expect(dialog()!.querySelector('[role="status"]')).not.toBeNull();
    await act(async () => checkbox.click());
    expect(checkbox.checked).toBe(!checked);
    expect(dialog()!.querySelector('[role="status"]')).toBeNull();
    await act(async () => byText(dialog()!, "测试连接")!.click());
    await flush();
    const tested = calls.filter((c) => c.path === "/usage-sources/test").at(-1)!.body;
    expect(tested.clear_key).toBe(checked ? undefined : true);
    expect(tested.key).toBeUndefined();
    expect(dialog()!.querySelector('[role="status"]')).not.toBeNull();
  });

  it.each(["success", "failure"])("ignores a late test %s after clear-key changes", async (outcome) => {
    view.sources[1].has_key = true;
    let resolve!: (value: unknown) => void;
    let reject!: (reason: Error) => void;
    testAnswer = new Promise((done, fail) => { resolve = done; reject = fail; });
    await open();
    await act(async () => rowActions(1).edit.click());
    await flush();
    await act(async () => byText(dialog()!, "测试连接")!.click());
    await flush();
    expect(calls.some((c) => c.path === "/usage-sources/test")).toBe(true);
    await act(async () => dialog()!.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
    await act(async () => {
      if (outcome === "success") resolve({ ok: true, accounts: 12, windows: 31, listed: 14, providers: { codex: 12 } });
      else reject(new Error("outdated test failed"));
    });
    await flush();
    expect(dialog()!.querySelector('[role="status"]')).toBeNull();
    expect(dialog()!.querySelector('[role="alert"]')).toBeNull();
    expect((byText(dialog()!, "测试连接") as HTMLButtonElement).disabled).toBe(false);
  });

  it.each(["toggle", "reopen"])("keeps testing occupied through %s until the pending request settles", async (change) => {
    view.sources[1].has_key = true;
    let resolve!: (value: unknown) => void;
    testAnswer = new Promise((done) => { resolve = done; });
    await open();
    await act(async () => rowActions(1).edit.click());
    await flush();
    await act(async () => byText(dialog()!, "测试连接")!.click());
    await flush();
    expect((byText(dialog()!, "测试连接") as HTMLButtonElement).disabled).toBe(true);
    if (change === "toggle") {
      await act(async () => dialog()!.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
    } else {
      await act(async () => byText(dialog()!, "取消")!.click());
      await act(async () => rowActions(0).edit.click());
      await flush();
    }
    const testButton = byText(dialog()!, "测试连接") as HTMLButtonElement;
    expect(testButton.disabled).toBe(true);
    await act(async () => testButton.click());
    expect(calls.filter((c) => c.path === "/usage-sources/test")).toHaveLength(1);
    await act(async () => resolve({ ok: true, accounts: 12, windows: 31, listed: 14, providers: { codex: 12 } }));
    await flush();
    expect(dialog()!.querySelector('[role="status"]')).toBeNull();
    expect(dialog()!.querySelector('[role="alert"]')).toBeNull();
    expect(testButton.disabled).toBe(false);
    testAnswer = { ok: true, accounts: 12, windows: 31, listed: 14, providers: { codex: 12 } };
    await act(async () => testButton.click());
    await flush();
    const tests = calls.filter((c) => c.path === "/usage-sources/test");
    expect(tests).toHaveLength(2);
    expect(tests[1].body.id).toBe(change === "toggle" ? "s2" : "s1");
    expect(tests[1].body.clear_key).toBe(change === "toggle" ? true : undefined);
    expect(dialog()!.querySelector('[role="status"]')).not.toBeNull();
  });

  it("removes a source after asking again in place", async () => {
    await open();
    const row = rowActions(0).box;
    await act(async () => row.querySelector<HTMLElement>('button[aria-label="删除"]')!.click()); // an icon first
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    await act(async () => byText(row, "删除")!.click()); // then the confirmation, in words
    await flush();
    expect(calls.find((c) => c.method === "DELETE")?.path).toBe("/usage-sources/s1");
  });

  it("invites adding one when there are none", async () => {
    view.sources = [];
    await open();
    expect(text()).toContain("暂无用量来源");
  });

  it("writes usage.hidden_providers from one switch per provider (#13173)", async () => {
    view = { ...fresh(), providers: ["claude", "codex", "xai"], hidden_providers: ["codex"] };
    await open();
    const switches = () => [...host.querySelectorAll<HTMLElement>('[role="switch"]')];
    // the master switch, then one per provider in order (claude, codex, xai), then one per source
    expect(switches().slice(1, 4).map((s) => s.getAttribute("aria-checked"))).toEqual(["true", "false", "true"]);
    await act(async () => switches()[3].click()); // hide xai
    await flush();
    expect(calls.filter((c) => c.method === "PUT" && c.path === "/usage-sources").at(-1)?.body).toEqual({ hidden_providers: ["codex", "xai"] });
    await act(async () => switches()[2].click()); // show codex again
    await flush();
    expect(calls.filter((c) => c.method === "PUT" && c.path === "/usage-sources").at(-1)?.body).toEqual({ hidden_providers: ["xai"] });
  });
});

describe("usage sources concurrency fencing", () => {
  const deferred = <T,>() => {
    let resolve!: (value: T) => void;
    let reject!: (reason: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  };

  const clickSync = (el: HTMLElement) => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };

  it("deduplicates synchronous settings, row, test, and save submissions and suppresses post-unmount side effects", async () => {
    view = { ...fresh(), providers: ["claude", "codex"] };
    const settingsGate = deferred<Response>();
    const rowGate = deferred<Response>();
    const testGate = deferred<Response>();
    const saveGate = deferred<Response>();
    let settingsWrites = 0;
    let rowWrites = 0;
    let testWrites = 0;
    let saveWrites = 0;

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "");
      const method = String(init.method);
      const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
      if (path === "/usage-sources" && method === "GET") return reply(view);
      if (path === "/usage-sources" && method === "PUT") {
        settingsWrites++;
        return settingsGate.promise;
      }
      if (path === "/usage-sources/s2" && method === "PUT") {
        rowWrites++;
        return rowGate.promise;
      }
      if (path === "/usage-sources/test" && method === "POST") {
        testWrites++;
        return testGate.promise;
      }
      if (path === "/usage-sources/s1" && method === "PUT") {
        saveWrites++;
        return saveGate.promise;
      }
      return reply({ ok: true });
    });

    await open();

    // 1. Synchronous clicks on two provider switches / master switch must issue only one settings PUT.
    const switches = [...host.querySelectorAll<HTMLElement>('[role="switch"]')];
    await act(async () => {
      clickSync(switches[1]!);
      clickSync(switches[2]!);
      clickSync(switches[0]!);
    });
    expect(settingsWrites).toBe(1);
    await act(async () => settingsGate.resolve(new Response(JSON.stringify({ ...view, hidden_providers: ["claude"] }), { status: 200 })));
    await flush();

    // 2. Synchronous double-click on a source row switch must issue only one row PUT.
    const rowSwitch = host.querySelector<HTMLElement>('[role="switch"][aria-label="启用 Team pool"]')!;
    await act(async () => {
      clickSync(rowSwitch);
      clickSync(rowSwitch);
    });
    expect(rowWrites).toBe(1);
    await act(async () => rowGate.resolve(new Response(JSON.stringify({ source: view.sources[1], ok: true }), { status: 200 })));
    await flush();

    // 3. Synchronous double-click on Test and Save in SourceDialog must issue only one request each.
    await act(async () => rowActions(0).edit.click());
    await flush();
    const testBtn = byText(dialog()!, "测试连接")!;
    const saveBtn = byText(dialog()!, "保存")!;
    await act(async () => {
      clickSync(testBtn);
      clickSync(testBtn);
      clickSync(saveBtn);
      clickSync(saveBtn);
    });
    expect(testWrites).toBe(1);
    expect(saveWrites).toBe(1);

    // 4. Unmounting while requests are pending suppresses late toasts on settlement.
    toastMock.mockClear();
    act(() => root.unmount());
    await act(async () => {
      testGate.reject(new Error("late test error"));
      saveGate.resolve(new Response(JSON.stringify({ source: view.sources[0] }), { status: 200 }));
    });
    await flush();
    expect(toastMock).not.toHaveBeenCalled();
  });

  it("fences stale SourceDialog save settlements across close and target switch", async () => {
    const saveAGate = deferred<Response>();
    const saveBGate = deferred<Response>();
    let saveCalls = 0;

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "");
      const method = String(init.method);
      const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
      if (path === "/usage-sources" && method === "GET") return reply(view);
      if (path === "/usage-sources/s1" && method === "PUT") {
        saveCalls++;
        return saveAGate.promise;
      }
      if (path === "/usage-sources/s2" && method === "PUT") {
        saveCalls++;
        return saveBGate.promise;
      }
      return reply({ ok: true });
    });

    await open();

    // Open s1, start saving, then close and open s2 before s1 settles.
    await act(async () => rowActions(0).edit.click());
    await flush();
    await act(async () => clickSync(byText(dialog()!, "保存")!));
    await act(async () => byText(dialog()!, "取消")!.click());
    await act(async () => rowActions(1).edit.click());
    await flush();
    expect(input("地址").value).toBe("https://pool.example.com/usage");

    // Late resolution of s1 must NOT close s2's open dialog or emit s1's stale toast.
    toastMock.mockClear();
    await act(async () => saveAGate.resolve(new Response(JSON.stringify({ source: view.sources[0] }), { status: 200 })));
    await flush();
    expect(dialog()).not.toBeNull();
    expect(input("地址").value).toBe("https://pool.example.com/usage");
    expect(toastMock).not.toHaveBeenCalled();

    // Start saving s2, close and reopen s1, then reject s2: must NOT leak s2's error into s1's dialog.
    await act(async () => clickSync(byText(dialog()!, "保存")!));
    await act(async () => byText(dialog()!, "取消")!.click());
    await act(async () => rowActions(0).edit.click());
    await flush();
    await act(async () => saveBGate.reject(new Error("late s2 failure")));
    await flush();
    expect(dialog()).not.toBeNull();
    expect(input("地址").value).toBe("https://gateway.example.com");
    expect(dialog()!.querySelector('[role="alert"]')).toBeNull();
    expect(saveCalls).toBe(2);
  });

  it("preserves single-flight mutations and dialog epoch/unmount fencing across seeded interleavings", async () => {
    const hits = {
      duplicateSettingsBlocked: 0,
      duplicateRowBlocked: 0,
      duplicateDialogSaveBlocked: 0,
      duplicateDialogTestBlocked: 0,
      dialogSwitchDuringSave: 0,
      abaReopen: 0,
      staleSaveBlocked: 0,
      currentSaveSucceeded: 0,
      unmountSettledSafely: 0,
    };

    const sourceUrls: Record<string, string> = {
      s1: "https://gateway.example.com",
      s2: "https://pool.example.com/usage",
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 7919);
      view = { ...fresh(), providers: ["claude", "codex"] };

      interface PendingReq {
        kind: "settings" | "row" | "test" | "save";
        sourceId: string;
        dialogEpoch: number;
        resolve: (r: Response) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingReq[] = [];
      let mounted = true;
      let openSource: "s1" | "s2" | null = null;
      let prevSource: "s1" | "s2" | null = null;
      let dialogEpoch = 0;
      let settingsCount = 0;
      let rowCounts: Record<string, number> = { s1: 0, s2: 0 };
      let testCount = 0;
      let saveCountInEpoch = 0;

      setTransport(async (url, init) => {
        const path = url.replace("/api/v1/admin", "");
        const method = String(init.method);
        const reply = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });
        if (path === "/usage-sources" && method === "GET") return reply(view);
        if (path === "/usage-sources" && method === "PUT") {
          settingsCount++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "settings", sourceId: "", dialogEpoch: 0, resolve, reject });
          });
        }
        if (path === "/usage-sources/test" && method === "POST") {
          testCount++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "test", sourceId: openSource ?? "", dialogEpoch, resolve, reject });
          });
        }
        if ((path === "/usage-sources/s1" || path === "/usage-sources/s2") && method === "PUT") {
          const id = path.endsWith("/s1") ? "s1" : "s2";
          const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : {};
          if ("url" in body) {
            saveCountInEpoch++;
            return new Promise<Response>((resolve, reject) => {
              pending.push({ kind: "save", sourceId: id, dialogEpoch, resolve, reject });
            });
          }
          rowCounts[id] = (rowCounts[id] ?? 0) + 1;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "row", sourceId: id, dialogEpoch: 0, resolve, reject });
          });
        }
        return reply({ ok: true });
      });

      await open();

      const settle = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const fail = rng.bool(0.35);
        toastMock.mockClear();

        if (item.kind === "settings") {
          await act(async () => {
            if (fail) item.reject(new Error("settings fail"));
            else item.resolve(new Response(JSON.stringify(view), { status: 200 }));
          });
          await flush();
          if (!mounted) {
            expect(toastMock, `seed=${seed}: unmounted settings emitted toast`).not.toHaveBeenCalled();
            hits.unmountSettledSafely++;
          }
        } else if (item.kind === "row") {
          await act(async () => {
            if (fail) item.reject(new Error("row fail"));
            else item.resolve(new Response(JSON.stringify({ source: view.sources[0], ok: true }), { status: 200 }));
          });
          await flush();
          if (!mounted) {
            expect(toastMock, `seed=${seed}: unmounted row emitted toast`).not.toHaveBeenCalled();
            hits.unmountSettledSafely++;
          }
        } else if (item.kind === "test") {
          await act(async () => {
            if (fail) item.reject(new Error("test fail"));
            else item.resolve(new Response(JSON.stringify({ ok: true, accounts: 2, windows: 4, listed: 2, providers: {} }), { status: 200 }));
          });
          await flush();
          if (!mounted) {
            hits.unmountSettledSafely++;
          } else if (openSource !== null && item.dialogEpoch !== dialogEpoch) {
            expect(dialog()!.querySelector('[role="status"]'), `seed=${seed}: stale test rendered status`).toBeNull();
            expect(dialog()!.querySelector('[role="alert"]'), `seed=${seed}: stale test rendered alert`).toBeNull();
          }
        } else {
          const stale = !mounted || openSource === null || item.dialogEpoch !== dialogEpoch;
          await act(async () => {
            if (fail) item.reject(new Error("save fail"));
            else item.resolve(new Response(JSON.stringify({ source: view.sources.find((s) => s.id === item.sourceId) }), { status: 200 }));
          });
          await flush();
          if (stale) {
            expect(toastMock, `seed=${seed}: stale save emitted toast`).not.toHaveBeenCalled();
            if (mounted && openSource !== null) {
              expect(dialog(), `seed=${seed}: stale save closed active dialog`).not.toBeNull();
              expect(input("地址").value).toBe(sourceUrls[openSource]);
              expect(dialog()!.querySelector('[role="alert"]'), `seed=${seed}: stale save error leaked`).toBeNull();
            }
            if (!mounted) hits.unmountSettledSafely++;
            else hits.staleSaveBlocked++;
          } else if (!fail) {
            expect(dialog()).toBeNull();
            expect(toastMock).toHaveBeenCalledTimes(1);
            openSource = null;
            hits.currentSaveSucceeded++;
          }
        }
      };

      for (let step = 0; step < 14; step++) {
        const roll = rng.next();
        const hasSettingsPending = pending.some((p) => p.kind === "settings");
        const hasTestPending = pending.some((p) => p.kind === "test");
        const hasCurrentSavePending = openSource !== null && pending.some((p) => p.kind === "save" && p.dialogEpoch === dialogEpoch);

        if (roll < 0.25 && !hasSettingsPending && openSource === null) {
          const switches = [...host.querySelectorAll<HTMLElement>('[role="switch"]')];
          const before = settingsCount;
          await act(async () => {
            clickSync(switches[1]!);
            clickSync(switches[2]!);
          });
          expect(settingsCount).toBe(before + 1);
          hits.duplicateSettingsBlocked++;
        } else if (roll < 0.42 && openSource === null) {
          const pickId = rng.pick(["s1", "s2"] as const);
          const hasRowPending = pending.some((p) => p.kind === "row" && p.sourceId === pickId);
          if (!hasRowPending) {
            const label = pickId === "s1" ? "启用 Relay" : "启用 Team pool";
            const sw = host.querySelector<HTMLElement>(`[role="switch"][aria-label="${label}"]`)!;
            const before = rowCounts[pickId]!;
            await act(async () => {
              clickSync(sw);
              clickSync(sw);
            });
            expect(rowCounts[pickId]).toBe(before + 1);
            hits.duplicateRowBlocked++;
          }
        } else if (roll < 0.72) {
          if (openSource === null) {
            const pickId = rng.pick(["s1", "s2"] as const);
            await act(async () => rowActions(pickId === "s1" ? 0 : 1).edit.click());
            await flush();
            openSource = pickId;
            dialogEpoch++;
            saveCountInEpoch = 0;
          } else if (!hasTestPending && rng.bool(0.35)) {
            const btn = byText(dialog()!, "测试连接")!;
            const before = testCount;
            await act(async () => {
              clickSync(btn);
              clickSync(btn);
            });
            expect(testCount).toBe(before + 1);
            hits.duplicateDialogTestBlocked++;
          } else if (!hasCurrentSavePending && rng.bool(0.55)) {
            const btn = byText(dialog()!, "保存")!;
            const before = saveCountInEpoch;
            await act(async () => {
              clickSync(btn);
              clickSync(btn);
            });
            expect(saveCountInEpoch).toBe(before + 1);
            hits.duplicateDialogSaveBlocked++;
          } else {
            if (hasCurrentSavePending) hits.dialogSwitchDuringSave++;
            const nextId: "s1" | "s2" = prevSource === openSource || rng.bool(0.4)
              ? openSource
              : (openSource === "s1" ? "s2" : "s1");
            if (nextId === openSource) hits.abaReopen++;
            prevSource = openSource;
            await act(async () => byText(dialog()!, "取消")!.click());
            await act(async () => rowActions(nextId === "s1" ? 0 : 1).edit.click());
            await flush();
            openSource = nextId;
            dialogEpoch++;
            saveCountInEpoch = 0;
            expect(input("地址").value).toBe(sourceUrls[nextId]);
          }
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.kind === "save" && (openSource === null || p.dialogEpoch !== dialogEpoch));
          const idx = staleIdx >= 0 && rng.bool(0.7) ? staleIdx : rng.int(pending.length);
          await settle(idx);
        }
      }

      if (seed % 3 === 0 && pending.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (pending.length > 0) await settle(0);
      } else {
        while (pending.length > 0) await settle(0);
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateSettingsBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateRowBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateDialogSaveBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateDialogTestBlocked).toBeGreaterThanOrEqual(3);
    expect(hits.dialogSwitchDuringSave).toBeGreaterThanOrEqual(2);
    expect(hits.abaReopen).toBeGreaterThanOrEqual(2);
    expect(hits.staleSaveBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.currentSaveSucceeded).toBeGreaterThanOrEqual(2);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(2);
  });
});
