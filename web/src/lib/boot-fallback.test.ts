// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import html from "../../index.html?raw";

type BootWindow = Window & {
  __personaAppMounted?: boolean;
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

  const w = window as BootWindow;
  w.__personaBootNavigate = (url: string) => {
    navigated.push(url);
  };

  new Function(bootScript!)();

  return { unregistered, deletedCaches, beacons, navigated, w };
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
  it("auto-recovers once when an entry /assets/ module script fails to load, then shows fallback instead of looping", async () => {
    const first = installBootGuard({
      href: "/persona/c1?token=jd_secret123456#token=should_stay_out",
      lang: "zh-CN",
      entrySrc: "./assets/index-old123.js",
      controller: true,
    });

    const script = document.createElement("script");
    script.type = "module";
    script.src = "http://localhost:3000/assets/index-old123.js?token=jd_secret123456";
    document.head.appendChild(script);
    script.dispatchEvent(new Event("error", { bubbles: false }));

    await vi.waitFor(() => expect(first.navigated).toHaveLength(1));
    await vi.waitFor(() => expect(first.beacons).toHaveLength(1));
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
});
