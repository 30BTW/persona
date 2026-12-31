// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import html from "../../index.html?raw";

type BootWindow = Window & {
  __personaAppMounted?: boolean;
  __personaBootProgress?: (stage: string) => void;
  __personaRecovery?: () => void;
  __personaBootOk?: () => void;
  __personaBootReport?: (reason: string, message: string, assetPath?: string, reloadAttempted?: boolean) => void;
  __personaBootNavigate?: (url: string) => void;
};

const bootScript = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)]
  .map((m) => m[1]!)
  .find((s) => s.includes("__personaAppMounted"));

function installBootGuard(options: {
  href?: string;
  lang?: string;
  dark?: boolean;
  entrySrc?: string;
  controller?: boolean;
  /** What the server answers a HEAD for a file (the boot guard asks before it clears anything): a status, or "down" for
   *  a server out of reach. Unreachable unless a test says otherwise. */
  server?: number | "down";
} = {}) {
  expect(bootScript).toBeDefined();
  document.documentElement.classList.toggle("dark", Boolean(options.dark));
  document.head.innerHTML = `<base href="/" />`;
  document.body.innerHTML = `<div id="root"></div>`;
  if (options.entrySrc !== undefined) {
    const s = document.createElement("script");
    s.type = "module";
    s.setAttribute("src", options.entrySrc);
    document.head.appendChild(s);
  }
  if (options.href) {
    const u = new URL(options.href, "http://localhost:3000");
    history.replaceState(null, "", u.pathname + u.search + u.hash);
  }
  if (options.lang) {
    Object.defineProperty(navigator, "language", { value: options.lang, configurable: true });
  }
  const unregistered: string[] = [];
  const deletedCaches: string[] = [];
  const beacons: { url: string; payload: Record<string, unknown> }[] = [];
  const navigated: string[] = [];
  const asked: { url: string; method: string; cache: string; redirect: string }[] = [];

  Object.defineProperty(navigator, "serviceWorker", {
    configurable: true,
    value: {
      controller: options.controller ? {} : null,
      getRegistrations: async () => [
        {
          unregister: async () => {
            unregistered.push("sw-1");
            return true;
          },
        },
      ],
    },
  });
  Object.defineProperty(navigator, "sendBeacon", {
    configurable: true,
    value: vi.fn((url: string, data: Blob | string) => {
      if (data instanceof Blob) {
        const reader = new FileReader();
        reader.onload = () => beacons.push({ url, payload: JSON.parse(String(reader.result)) as Record<string, unknown> });
        reader.readAsText(data);
      } else {
        beacons.push({ url, payload: JSON.parse(String(data)) as Record<string, unknown> });
      }
      return true;
    }),
  });
  vi.stubGlobal("caches", {
    keys: async () => ["persona-shell-v2", "persona-assets-v1"],
    delete: async (name: string) => {
      deletedCaches.push(name);
      return true;
    },
  });

  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    asked.push({ url: String(input), method: init?.method ?? "GET", cache: init?.cache ?? "", redirect: init?.redirect ?? "follow" });
    const server = options.server ?? "down";
    if (server === "down") throw new TypeError("Failed to fetch");
    return new Response(null, { status: server });
  }));

  const w = window as BootWindow;
  w.__personaBootNavigate = (url: string) => {
    navigated.push(url);
  };

  new Function(bootScript!)();

  return { unregistered, deletedCaches, beacons, navigated, asked, w };
}

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  history.replaceState(null, "", "/");
});

afterEach(() => {
  const w = window as BootWindow;
  w.__personaBootOk?.();
  delete w.__personaAppMounted;
  delete w.__personaBootProgress;
  delete w.__personaRecovery;
  delete w.__personaBootOk;
  delete w.__personaBootReport;
  delete w.__personaBootNavigate;
  document.head.innerHTML = "";
  document.body.innerHTML = "";
  document.documentElement.classList.remove("dark");
  localStorage.clear();
  sessionStorage.clear();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("index.html zero-dependency boot guard", () => {
  it("keeps optional chaining, arrow functions and for-of out of the classic boot guard", () => {
    expect(bootScript).toBeDefined();
    expect(bootScript).not.toMatch(/\?\.|=>|\bfor\s*\([^)]*\bof\b/);
  });

  it("auto-recovers once when an entry /assets/ module script fails to load, then shows fallback instead of looping", async () => {
    const first = installBootGuard({
      href: "/persona/c1?token=jd_secret123456#token=should_stay_out",
      lang: "zh-CN",
      entrySrc: "./assets/index-old123.js",
      controller: true,
      server: 404, // a redeploy: the old build's files are gone
    });

    const script = document.createElement("script");
    script.type = "module";
    script.src = "http://localhost:3000/assets/index-old123.js?token=jd_secret123456";
    document.head.appendChild(script);
    script.dispatchEvent(new Event("error", { bubbles: false }));

    await vi.waitFor(() => expect(first.navigated).toHaveLength(1));
    await vi.waitFor(() => expect(first.beacons).toHaveLength(1));
    expect(first.asked).toEqual([{ url: "http://localhost:3000/assets/index-old123.js?token=jd_secret123456", method: "HEAD", cache: "no-store", redirect: "manual" }]);
    expect(first.unregistered).toEqual(["sw-1"]);
    expect(first.deletedCaches).toEqual(["persona-shell-v2", "persona-assets-v1"]);
    expect(first.navigated[0]).toContain("_boot_r=");
    expect(first.beacons[0]!.url).toBe("http://localhost:3000/api/v1/web-boot-errors");
    expect(first.beacons[0]!.payload).toMatchObject({
      reason: "chunk_error",
      asset_path: "/assets/index-old123.js",
      page_path: "/persona/c1",
      sw_state: "controlled",
      app_version: "index-old123.js",
      reload_attempted: true,
    });
    expect(JSON.stringify(first.beacons[0]!.payload)).not.toContain("jd_secret123456");
    expect(JSON.stringify(first.beacons[0]!.payload)).not.toContain("should_stay_out");

    // Clean up first instance listeners without clearing sessionStorage reload guard.
    first.w.__personaBootOk?.();

    // Second failure within 60s must NOT reload again; it shows the native fallback immediately.
    const second = installBootGuard({
      href: "/persona/c1",
      lang: "zh-CN",
      entrySrc: "./assets/index-old123.js",
      controller: false,
      server: 404,
    });
    const script2 = document.createElement("script");
    script2.type = "module";
    script2.src = "http://localhost:3000/assets/index-old123.js";
    document.head.appendChild(script2);
    script2.dispatchEvent(new Event("error", { bubbles: false }));

    await vi.waitFor(() => expect(second.beacons).toHaveLength(1));
    expect(second.navigated).toHaveLength(0);
    expect(second.beacons[0]!.payload).toMatchObject({
      reason: "chunk_error",
      reload_attempted: false,
      sw_state: "uncontrolled",
    });

    const panel = document.getElementById("persona-boot-fallback");
    expect(panel).not.toBeNull();
    expect(panel?.textContent).toContain("页面未能正常加载");
    expect(panel?.querySelector('[data-boot-action="reload"]')).not.toBeNull();
    expect(panel?.querySelector('[data-boot-action="reset"]')).not.toBeNull();
  });

  it("keeps the caches and the service worker when an optional preload fails with the server out of reach", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    // the browser reports itself online, the server cannot be reached: what a hub restart or a lost VPN looks like
    const env = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-1.js", controller: true, server: "down" });
    for (const file of ["error-reports-start-2.js", "freeze-watch-3.js"]) {
      const link = document.createElement("link");
      link.rel = "modulepreload";
      link.href = `http://localhost:3000/assets/${file}`;
      document.head.appendChild(link);
      link.dispatchEvent(new Event("error", { bubbles: false }));
    }
    await vi.waitFor(() => expect(env.asked).toHaveLength(1));
    expect(env.asked[0]).toMatchObject({ url: "http://localhost:3000/assets/error-reports-start-2.js", method: "HEAD", cache: "no-store" });
    await vi.advanceTimersByTimeAsync(3000);
    expect({ unregistered: env.unregistered, deleted: env.deletedCaches, navigated: env.navigated }).toEqual({ unregistered: [], deleted: [], navigated: [] });
    expect(document.getElementById("persona-boot-fallback")).toBeNull();
    expect(sessionStorage.getItem("persona.chunkReload")).toBeNull(); // the one reload a minute is still free

    // the app mounts from the cache: nothing was taken away
    env.w.__personaBootOk?.();
    await vi.advanceTimersByTimeAsync(15_000);
    expect(document.getElementById("persona-boot-fallback")).toBeNull();
    expect({ unregistered: env.unregistered, deleted: env.deletedCaches, navigated: env.navigated }).toEqual({ unregistered: [], deleted: [], navigated: [] });
  });

  it("leaves a failure the server does not confirm as a new build to the watchdog", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    // the file is there (200) or the server errs (502): not a redeploy
    for (const server of [200, 502]) {
      const env = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-1.js", controller: true, server });
      const script = document.createElement("script");
      script.type = "module";
      script.src = "http://localhost:3000/assets/main-1.js";
      document.head.appendChild(script);
      script.dispatchEvent(new Event("error", { bubbles: false }));
      await vi.waitFor(() => expect(env.asked).toHaveLength(1));
      await vi.advanceTimersByTimeAsync(3000);
      expect({ unregistered: env.unregistered, deleted: env.deletedCaches, navigated: env.navigated }).toEqual({ unregistered: [], deleted: [], navigated: [] });
      expect(document.getElementById("persona-boot-fallback")).toBeNull();
      await vi.advanceTimersByTimeAsync(10_000);
      expect(document.getElementById("persona-boot-fallback")).not.toBeNull(); // the watchdog's
      env.w.__personaBootOk?.();
      document.getElementById("persona-boot-fallback")?.remove();
    }
  });

  it("reloads once without clearing anything when a sign-in layer answers, and not again within a minute", async () => {
    for (const status of [401, 403]) {
      sessionStorage.clear();
      // an expired sign-in in front of the hub: the reload takes the browser to the sign-in page, the offline copy stays
      const first = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-1.js", controller: true, server: status });
      const script = document.createElement("script");
      script.type = "module";
      script.src = "http://localhost:3000/assets/main-1.js";
      document.head.appendChild(script);
      script.dispatchEvent(new Event("error", { bubbles: false }));
      await vi.waitFor(() => expect(first.navigated).toHaveLength(1));
      expect(first.navigated[0]).toContain("_boot_r=");
      await new Promise((r) => setTimeout(r, 50));
      expect({ unregistered: first.unregistered, deleted: first.deletedCaches }).toEqual({ unregistered: [], deleted: [] });
      first.w.__personaBootOk?.();

      // the same answer again within the minute: no second reload, nothing cleared, the fallback instead
      const second = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-1.js", controller: true, server: status });
      const again = document.createElement("script");
      again.type = "module";
      again.src = "http://localhost:3000/assets/main-1.js";
      document.head.appendChild(again);
      again.dispatchEvent(new Event("error", { bubbles: false }));
      await vi.waitFor(() => expect(document.getElementById("persona-boot-fallback")).not.toBeNull());
      await new Promise((r) => setTimeout(r, 50));
      expect({ navigated: second.navigated, unregistered: second.unregistered, deleted: second.deletedCaches }).toEqual({ navigated: [], unregistered: [], deleted: [] });
      second.w.__personaBootOk?.();
    }
  });

  it("reads every form of a sign-in layer's answer as one: a challenge, a portal, an HTML page in place of the file", async () => {
    const answers: [string, () => Response][] = [
      ["407", () => new Response(null, { status: 407, headers: { "Proxy-Authenticate": "Basic" } })],
      ["511", () => new Response(null, { status: 511 })],
      // a redirect to a sign-in page on another origin, read with redirect: "manual"
      ["opaqueredirect", () => Object.defineProperty(new Response(null, { status: 200 }), "type", { value: "opaqueredirect" })],
      ["200 html", () => new Response("<html>sign in</html>", { status: 200, headers: { "Content-Type": "text/html; charset=utf-8" } })],
    ];
    for (const [name, answer] of answers) {
      sessionStorage.clear();
      const env = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-1.js", controller: true });
      vi.stubGlobal("fetch", vi.fn(async () => answer()));
      const script = document.createElement("script");
      script.type = "module";
      script.src = "http://localhost:3000/assets/main-1.js";
      document.head.appendChild(script);
      script.dispatchEvent(new Event("error", { bubbles: false }));
      await vi.waitFor(() => expect(env.navigated, name).toHaveLength(1));
      await new Promise((r) => setTimeout(r, 50));
      expect({ name, unregistered: env.unregistered, deleted: env.deletedCaches }).toEqual({ name, unregistered: [], deleted: [] });
      env.w.__personaBootOk?.();
    }
  });

  it("does not leave a page that mounted while the server was asked, even for a new build", async () => {
    let answer: (r: Response) => void = () => {};
    const env = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-1.js", controller: true });
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))));
    const link = document.createElement("link");
    link.rel = "modulepreload";
    link.href = "http://localhost:3000/assets/app-after-render-2.js";
    document.head.appendChild(link);
    link.dispatchEvent(new Event("error", { bubbles: false }));
    env.w.__personaBootOk?.(); // the app drew before the answer came
    answer(new Response(null, { status: 404 }));
    await new Promise((r) => setTimeout(r, 1800));
    expect({ unregistered: env.unregistered, deleted: env.deletedCaches, navigated: env.navigated }).toEqual({ unregistered: [], deleted: [], navigated: [] });
  });

  it("does not leave a page that mounts while the caches are being cleared", async () => {
    const env = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-1.js", controller: true, server: 404 });
    let listed: (names: string[]) => void = () => {};
    vi.stubGlobal("caches", { keys: () => new Promise<string[]>((resolve) => (listed = resolve)), delete: async () => true });
    const script = document.createElement("script");
    script.type = "module";
    script.src = "http://localhost:3000/assets/main-1.js";
    document.head.appendChild(script);
    script.dispatchEvent(new Event("error", { bubbles: false }));
    await vi.waitFor(() => expect(env.beacons).toHaveLength(1)); // the clearing has started
    env.w.__personaBootOk?.();
    listed(["persona-shell-v2"]);
    await new Promise((r) => setTimeout(r, 1800));
    expect(env.navigated).toEqual([]);
    // no reload happened, so the one a minute is given back for a later failure
    expect(sessionStorage.getItem("persona.chunkReload")).toBeNull();
  });

  it("ignores non-critical icon link failures", async () => {
    const env = installBootGuard({ lang: "en-US" });
    const icon = document.createElement("link");
    icon.rel = "icon";
    icon.href = "/app-icon-64.png";
    document.head.appendChild(icon);
    icon.dispatchEvent(new Event("error", { bubbles: false }));

    expect(env.navigated).toHaveLength(0);
    expect(document.getElementById("persona-boot-fallback")).toBeNull();
    expect(navigator.sendBeacon).not.toHaveBeenCalled();
  });

  it("shows fallback and reports scrubbed diagnostics on non-chunk fatal error and preserves auth on clear-cache reset", async () => {
    localStorage.setItem("persona.token", "jd_keep_me_auth");
    localStorage.setItem("persona.tokenId", "dev_keep");
    localStorage.setItem("jarvis.token", "jd_keep_legacy");
    localStorage.setItem("draft:main", "keep my draft");
    localStorage.setItem("persona.uiPreset", "bad-preset");
    localStorage.setItem("persona.edge-reload-lock", "123");

    const env = installBootGuard({ href: "/overview?safe_ui=1", lang: "en-US", dark: true });
    window.dispatchEvent(new ErrorEvent("error", { message: "SyntaxError at https://hub.example/a?token=jd_leakme123456 Bearer jd_leak2" }));

    await vi.waitFor(() => expect(env.beacons).toHaveLength(1));
    expect(env.beacons[0]!.payload).toMatchObject({
      reason: "boot_error",
      safe_ui: true,
      reload_attempted: false,
    });
    const msg = String(env.beacons[0]!.payload.message);
    expect(msg).not.toContain("jd_leakme123456");
    expect(msg).not.toContain("jd_leak2");

    const panel = document.getElementById("persona-boot-fallback");
    expect(panel).not.toBeNull();
    expect(panel?.textContent).toContain("Page failed to load");

    const resetBtn = panel!.querySelector<HTMLButtonElement>('[data-boot-action="reset"]')!;
    resetBtn.click();

    await vi.waitFor(() => expect(env.navigated).toHaveLength(1));
    expect(env.unregistered).toEqual(["sw-1"]);
    expect(env.deletedCaches).toEqual(["persona-shell-v2", "persona-assets-v1"]);
    expect(localStorage.getItem("persona.token")).toBe("jd_keep_me_auth");
    expect(localStorage.getItem("persona.tokenId")).toBe("dev_keep");
    expect(localStorage.getItem("jarvis.token")).toBe("jd_keep_legacy");
    expect(localStorage.getItem("draft:main")).toBe("keep my draft");
    expect(localStorage.getItem("persona.uiPreset")).toBeNull();
    expect(localStorage.getItem("persona.edge-reload-lock")).toBeNull();
  });

  it("triggers 10s watchdog when app does not mount and disarms cleanly on __personaBootOk", async () => {
    vi.useFakeTimers();
    const env = installBootGuard({ href: "/?_boot_r=1700000000000", lang: "ja-JP" });

    vi.advanceTimersByTime(9999);
    expect(document.getElementById("persona-boot-fallback")).toBeNull();

    vi.advanceTimersByTime(1);
    expect(document.getElementById("persona-boot-fallback")).not.toBeNull();
    expect(document.getElementById("persona-boot-fallback")?.textContent).toContain("ページを読み込めませんでした");
    expect(navigator.sendBeacon).toHaveBeenCalledTimes(1);

    // Calling __personaBootOk removes the fallback, sets __personaAppMounted, and cleans _boot_r.
    env.w.__personaBootOk?.();
    expect(env.w.__personaAppMounted).toBe(true);
    expect(document.getElementById("persona-boot-fallback")).toBeNull();
    expect(location.search).toBe("");
  });

  it("handles vite:preloadError by auto-reloading once and avoids looping when sessionStorage is blocked on _boot_r", async () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("Blocked", "SecurityError");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("Blocked", "SecurityError");
    });

    const env = installBootGuard({ href: "/?_boot_r=1700000000000", lang: "en-US" });
    const ev = Object.assign(new Event("vite:preloadError", { cancelable: true }), {
      payload: new TypeError("Failed to fetch dynamically imported module: https://hub.example/assets/App-xyz.js"),
    });
    window.dispatchEvent(ev);

    expect(ev.defaultPrevented).toBe(true);
    expect(env.navigated).toHaveLength(0);
    expect(document.getElementById("persona-boot-fallback")).not.toBeNull();
  });

  it("defers non-chunk pre-mount unhandled rejections to the 10s watchdog instead of immediately covering the page", () => {
    vi.useFakeTimers();
    const env = installBootGuard({ lang: "en-US" });

    const ev = Object.assign(new Event("unhandledrejection"), {
      reason: new TypeError("Failed to fetch"),
    });
    window.dispatchEvent(ev);

    expect(document.getElementById("persona-boot-fallback")).toBeNull();
    expect(env.unregistered).toHaveLength(0);
    expect(env.deletedCaches).toHaveLength(0);
    expect(env.navigated).toHaveLength(0);

    // Late mount after a non-fatal rejection disarms cleanly without ever showing an overlay.
    env.w.__personaBootOk?.();
    vi.advanceTimersByTime(15_000);
    expect(document.getElementById("persona-boot-fallback")).toBeNull();
  });

  it("does not clear SW or CacheStorage on generic network errors or while offline, and honors ?no_boot_reload=1", async () => {
    // 1. Generic "Load failed" without /assets/ is treated as boot_error, not a chunk reload.
    const genericEnv = installBootGuard({ lang: "en-US" });
    window.dispatchEvent(new ErrorEvent("error", { message: "Load failed" }));
    await vi.waitFor(() => expect(genericEnv.beacons).toHaveLength(1));
    expect(genericEnv.beacons[0]!.payload).toMatchObject({ reason: "boot_error", reload_attempted: false });
    expect(genericEnv.unregistered).toHaveLength(0);
    expect(genericEnv.deletedCaches).toHaveLength(0);
    expect(genericEnv.navigated).toHaveLength(0);
    genericEnv.w.__personaBootOk?.();

    // 2. Offline chunk error does not wipe SW/CacheStorage.
    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    const offlineEnv = installBootGuard({ lang: "en-US", entrySrc: "./assets/index-old.js" });
    const script = document.createElement("script");
    script.type = "module";
    script.src = "http://localhost:3000/assets/index-old.js";
    document.head.appendChild(script);
    script.dispatchEvent(new Event("error", { bubbles: false }));
    await vi.waitFor(() => expect(offlineEnv.beacons).toHaveLength(1));
    expect(offlineEnv.unregistered).toHaveLength(0);
    expect(offlineEnv.deletedCaches).toHaveLength(0);
    expect(offlineEnv.navigated).toHaveLength(0);
    offlineEnv.w.__personaBootOk?.();
    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });

    // 3. ?no_boot_reload=1 escape switch skips auto-reload and renders fallback directly.
    const noReloadEnv = installBootGuard({ href: "/?no_boot_reload=1", lang: "en-US", entrySrc: "./assets/index-old.js" });
    const script2 = document.createElement("script");
    script2.type = "module";
    script2.src = "http://localhost:3000/assets/index-old.js";
    document.head.appendChild(script2);
    script2.dispatchEvent(new Event("error", { bubbles: false }));
    await vi.waitFor(() => expect(noReloadEnv.beacons).toHaveLength(1));
    expect(noReloadEnv.beacons[0]!.payload).toMatchObject({ reason: "chunk_error", reload_attempted: false });
    expect(noReloadEnv.unregistered).toHaveLength(0);
    expect(noReloadEnv.deletedCaches).toHaveLength(0);
    expect(noReloadEnv.navigated).toHaveLength(0);
    expect(document.getElementById("persona-boot-fallback")).not.toBeNull();
  });

  it("runs before external scripts and keeps recovery interactive without starting the app", async () => {
    expect(html.indexOf("function sendReport")).toBeLessThan(html.indexOf("<script src="));
    vi.useFakeTimers();
    const env = installBootGuard({ href: "/?safe_ui=0&safe_ui=1&keep=1#item" });
    env.w.__personaRecovery!();
    window.dispatchEvent(new Event("vite:preloadError"));
    await vi.advanceTimersByTimeAsync(30_000);
    expect(env.navigated).toEqual([]);
    expect(navigator.sendBeacon).not.toHaveBeenCalled();
    document.querySelector<HTMLButtonElement>('[data-boot-action="reload"]')!.click();
    const url = new URL(env.navigated[0]!);
    expect(url.searchParams.has("safe_ui")).toBe(false);
    expect(url.searchParams.get("keep")).toBe("1");
    expect(url.hash).toBe("#item");
  });

  it("tracks only startup assets and foreground time, even when root already has children", async () => {
    vi.useFakeTimers();
    let deliver!: (entries: { getEntries: () => { name: string; duration: number }[] }) => void;
    const disconnect = vi.fn();
    vi.stubGlobal("PerformanceObserver", class {
      constructor(callback: typeof deliver) { deliver = callback; }
      observe() {}
      disconnect = disconnect;
    });
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    const env = installBootGuard();
    document.getElementById("root")!.append(document.createElement("div"));
    vi.advanceTimersByTime(8000);
    env.w.__personaBootProgress!("react-shell");
    vi.advanceTimersByTime(8000);
    const entry = (path: string) => deliver({ getEntries: () => [{ name: location.origin + path, duration: 1500 }] });
    entry("/assets/app-first-123.js?private=value");
    vi.advanceTimersByTime(6000);
    hidden.mockReturnValue(true);
    document.dispatchEvent(new Event("visibilitychange"));
    vi.advanceTimersByTime(60_000);
    hidden.mockReturnValue(false);
    document.dispatchEvent(new Event("visibilitychange"));
    entry("/api/v1/assistant");
    vi.advanceTimersByTime(3999);
    expect(navigator.sendBeacon).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(disconnect).toHaveBeenCalled();
    await vi.waitFor(() => expect(env.beacons).toHaveLength(1));
    expect(env.beacons[0]!.payload).toMatchObject({
      stage: "react-shell", rootChildren: 1, resources: ["app-first:1500"],
      visibilityState: document.visibilityState, reason: "boot_timeout_10s",
    });
    expect(JSON.stringify(env.beacons)).not.toContain("private");
  });

  it("does not rearm the watchdog on late progress after startup recovery takes over", () => {
    vi.useFakeTimers();
    const { w } = installBootGuard();
    w.__personaBootReport!("boot_error", "Startup catalog unavailable");
    w.__personaBootProgress!("react-shell");
    vi.advanceTimersByTime(10_001);
    expect(navigator.sendBeacon).toHaveBeenCalledOnce();
    expect(document.getElementById("persona-boot-fallback")).toBeNull();
  });

  it("retries a scrubbed offline report until acknowledged", async () => {
    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    const env = installBootGuard({ href: "/?token=private", server: 204 });
    env.w.__personaBootReport!("boot_error", "failed /assets/a.js?token=private");
    const queued = localStorage.getItem("persona.pendingBootReport");
    expect(queued).toContain("boot_error");
    expect(queued).not.toContain("private");
    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    window.dispatchEvent(new Event("online"));
    await vi.waitFor(() => expect(localStorage.getItem("persona.pendingBootReport")).toBeNull());
    expect(env.asked.some((request) => request.method === "POST")).toBe(true);
  });

  it("records the running entry in persona.chunkReload so a subsequent deploy onto a new entry can still auto-reload within 60s", async () => {
    const first = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-v1.js", controller: true, server: 404 });
    const script1 = document.createElement("script");
    script1.type = "module";
    script1.src = "http://localhost:3000/assets/main-v1.js";
    document.head.appendChild(script1);
    script1.dispatchEvent(new Event("error", { bubbles: false }));
    await vi.waitFor(() => expect(first.navigated).toHaveLength(1));
    expect(sessionStorage.getItem("persona.chunkReload")).toMatch(/^\d+\|\/assets\/main-v1\.js$/);

    // Same entry failing again inside 60s must show fallback instead of looping.
    const same = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-v1.js", controller: true, server: 404 });
    const scriptSame = document.createElement("script");
    scriptSame.type = "module";
    scriptSame.src = "http://localhost:3000/assets/main-v1.js";
    document.head.appendChild(scriptSame);
    scriptSame.dispatchEvent(new Event("error", { bubbles: false }));
    await vi.waitFor(() => expect(document.getElementById("persona-boot-fallback")).not.toBeNull());
    expect(same.navigated).toHaveLength(0);

    // After booting a newer entry script, another deploy within 60s still triggers automatic recovery.
    const next = installBootGuard({ lang: "en-US", entrySrc: "./assets/main-v2.js", controller: true, server: 404 });
    const script2 = document.createElement("script");
    script2.type = "module";
    script2.src = "http://localhost:3000/assets/main-v2.js";
    document.head.appendChild(script2);
    script2.dispatchEvent(new Event("error", { bubbles: false }));
    await vi.waitFor(() => expect(next.navigated).toHaveLength(1));
    expect(sessionStorage.getItem("persona.chunkReload")).toMatch(/^\d+\|\/assets\/main-v2\.js$/);
  });
});
