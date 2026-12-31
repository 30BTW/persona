// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { isChunkError, reloadClearingShell, reloadForStaleChunk, reloadIfStaleBuild, setBuildWaiting, SHELL_CACHE_NAME, trackReloads } from "./chunk-recovery";
import { isStartupLoadError, recoverStartup, renderStartupFallback } from "./startup-recovery";
import { SHELL_CACHE } from "./sw-routes";

afterEach(() => {
  sessionStorage.clear();
  document.body.innerHTML = "";
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("startup and stale-chunk recovery", () => {
  it("keeps the page's shell cache name identical to the service worker's without importing sw-routes", () => {
    expect(SHELL_CACHE_NAME).toBe(SHELL_CACHE);
  });

  it("recognizes Chromium, Firefox, and Apple WebKit/Safari module import failures", () => {
    expect(isChunkError(new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/App-abc.js"))).toBe(true);
    expect(isChunkError(new TypeError("Importing a module script failed."))).toBe(true);
    expect(isChunkError(new TypeError("'text/html' is not a valid JavaScript MIME type for module script 'https://hub.example.com/assets/App-abc.js'."))).toBe(true);
    expect(isStartupLoadError(new TypeError("Load failed"))).toBe(true);
    expect(isStartupLoadError(new TypeError("Failed to fetch"))).toBe(true);
    expect(isStartupLoadError(new RangeError("unrelated bug"))).toBe(false);
  });

  it("clears the cached shell and reloads once on the first startup chunk failure, then renders a recovery UI instead of looping", async () => {
    const deleted: string[] = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 404 }))); // a redeploy: the old build is gone
    // WebKit names no file: what is asked is the page's entry script
    const entry = Object.assign(document.createElement("script"), { type: "module", src: "/assets/main-old.js" });
    document.body.appendChild(entry);
    const consoleErr = vi.spyOn(console, "error").mockImplementation(() => {});
    const reload = vi.fn();
    const mount = document.createElement("div");
    mount.id = "root";
    document.body.appendChild(mount);

    const err = new TypeError("Importing a module script failed.");
    expect(recoverStartup(mount, err, reload)).toBe(true);
    await vi.waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
    expect(deleted).toEqual([SHELL_CACHE]);
    expect(vi.mocked(fetch).mock.calls[0]?.[0]).toEqual(new URL("http://localhost:3000/assets/main-old.js"));

    // Second failure inside the 60s reload window must not loop; it renders an interactive recovery UI.
    expect(recoverStartup(mount, err, reload)).toBe(false);
    expect(reload).toHaveBeenCalledTimes(1);
    const alert = mount.querySelector('[role="alert"][data-startup-fallback="1"]');
    expect(alert).not.toBeNull();
    const btn = alert?.querySelector("button");
    expect(btn).not.toBeNull();
    btn?.click();
    await vi.waitFor(() => expect(reload).toHaveBeenCalledTimes(2));
    expect(deleted).toEqual([SHELL_CACHE, SHELL_CACHE]);
    expect(consoleErr).toHaveBeenCalled();
  });

  it("asks the server before it drops the cached shell, and reloads either way", async () => {
    const deleted: string[] = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    const err = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/App-abc.js");
    // the server out of reach while the browser reports itself online, the file there, a server error: the reload goes
    // ahead and finds the service worker's cached shell, which stays
    for (const answer of [() => Promise.reject(new TypeError("Failed to fetch")), async () => new Response(null), async () => new Response(null, { status: 502 })]) {
      sessionStorage.clear();
      const fetcher = vi.fn<typeof fetch>(answer);
      vi.stubGlobal("fetch", fetcher);
      const reload = vi.fn();
      expect(reloadForStaleChunk(err, reload)).toBe(true);
      await vi.waitFor(() => expect(reload).toHaveBeenCalledOnce());
      expect(fetcher.mock.calls[0]?.[0]).toEqual(new URL("https://hub.example.com/assets/App-abc.js"));
      expect(fetcher.mock.calls[0]?.[1]).toMatchObject({ method: "HEAD", cache: "no-store", credentials: "same-origin" });
    }
    expect(deleted).toEqual([]);
    // a new build (the file is gone): drops the cached shell, then reloads, as before
    sessionStorage.clear();
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 410 })));
    const reload = vi.fn();
    expect(reloadForStaleChunk(err, reload)).toBe(true);
    await vi.waitFor(() => expect(reload).toHaveBeenCalledOnce());
    expect(deleted).toEqual([SHELL_CACHE]);
  });

  it("still reloads a startup that failed with the server out of reach, keeping the cached shell", async () => {
    const deleted: string[] = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    vi.stubGlobal("fetch", vi.fn(() => Promise.reject(new TypeError("Failed to fetch"))));
    vi.spyOn(console, "error").mockImplementation(() => {});
    const reload = vi.fn();
    const mount = document.createElement("div");
    document.body.appendChild(mount);
    expect(recoverStartup(mount, new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/App-abc.js"), reload)).toBe(true);
    await vi.waitFor(() => expect(reload).toHaveBeenCalledOnce()); // never left on an empty page
    expect(deleted).toEqual([]);
  });

  it("reloads once the server has answered, whatever the app did to the address meanwhile", async () => {
    let answer: (r: Response) => void = () => {};
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))));
    vi.stubGlobal("caches", { delete: async () => true });
    history.replaceState(null, "", "/inbox?scope=s1&session=abc");
    try {
      const reload = vi.fn();
      expect(reloadForStaleChunk(new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/Inbox-1.js"), reload)).toBe(true);
      history.replaceState(null, "", "/inbox?scope=s1"); // the inbox takes ?session= off once it has picked the conversation
      answer(new Response(null, { status: 404 }));
      await vi.waitFor(() => expect(reload).toHaveBeenCalledOnce());
      expect(sessionStorage.getItem("persona.chunkReload")).not.toBeNull(); // the reload is spent: no loop
    } finally {
      history.replaceState(null, "", "/");
    }
  });

  it("waits at most 4 s for the server, also where AbortSignal.timeout does not exist (Safari before 16)", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const timeout = AbortSignal.timeout;
    Object.defineProperty(AbortSignal, "timeout", { value: undefined, configurable: true, writable: true });
    const deleted: string[] = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {}))); // a request that never settles
    try {
      const reload = vi.fn();
      expect(reloadForStaleChunk(new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/App-1.js"), reload)).toBe(true);
      await vi.advanceTimersByTimeAsync(3_900);
      expect(reload).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(200);
      expect(reload).toHaveBeenCalledOnce(); // no answer: reload, keeping the cached shell
      expect(deleted).toEqual([]);
    } finally {
      Object.defineProperty(AbortSignal, "timeout", { value: timeout, configurable: true, writable: true });
      vi.useRealTimers();
    }
  });

  it("reloads when the error names an address that cannot be read", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 404 })));
    vi.stubGlobal("caches", { delete: async () => true });
    const reload = vi.fn();
    expect(reloadForStaleChunk(new TypeError("Failed to fetch dynamically imported module: http://[bad/assets/App-1.js"), reload)).toBe(true);
    await vi.waitFor(() => expect(reload).toHaveBeenCalledOnce());
    expect(fetch).not.toHaveBeenCalled();
  });

  it("records a stale-chunk reason only for a reload that happens, not one given back to a new build", async () => {
    const err = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/Page-1.js");
    const deleted: string[] = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    const reasons: Array<string | undefined> = [];
    trackReloads((_entry, detail) => void reasons.push(detail));
    // Fails a chunk, lets `meanwhile` happen while the server is being asked, then answers that the file is gone.
    const run = async (meanwhile: () => void) => {
      let answer: (r: Response) => void = () => {};
      vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))));
      const reload = vi.fn();
      expect(reloadForStaleChunk(err, reload)).toBe(true);
      expect(reasons).toEqual([]); // still asking: nothing has reloaded yet
      meanwhile();
      answer(new Response(null, { status: 404 }));
      await new Promise((r) => setTimeout(r, 20));
      return reload;
    };
    try {
      // a new build found while asking: its own reload is coming, the shell it cached stays, and the slot is given back
      expect(await run(() => setBuildWaiting(true))).not.toHaveBeenCalled();
      expect(reasons).toEqual([]);
      expect(deleted).toEqual([]);
      expect(sessionStorage.getItem("persona.chunkReload")).toBeNull();
      // that build went away again: the next failure takes the slot that was given back
      setBuildWaiting(false);
      expect(await run(() => {})).toHaveBeenCalledOnce();
      expect(reasons).toEqual(["stale-chunk"]);
      expect(deleted).toEqual([SHELL_CACHE]);
    } finally {
      setBuildWaiting(false);
      trackReloads(() => {});
    }
  });

  it("does not loop-reload when sessionStorage is blocked and the current navigation is already a reload", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new DOMException("Blocked", "SecurityError"); });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new DOMException("Blocked", "SecurityError"); });
    vi.spyOn(performance, "getEntriesByType").mockReturnValue([{ type: "reload" } as PerformanceNavigationTiming]);
    const reload = vi.fn();
    expect(reloadForStaleChunk(new TypeError("Importing a module script failed."), reload)).toBe(false);
    expect(reload).not.toHaveBeenCalled();
  });

  it("renders a non-empty recovery screen on fatal startup errors without reloading", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const reload = vi.fn();
    const mount = document.createElement("div");
    document.body.appendChild(mount);

    expect(recoverStartup(mount, new Error("fatal init error"), reload)).toBe(false);
    expect(reload).not.toHaveBeenCalled();
    expect(mount.querySelector('[role="alert"]')?.textContent?.trim().length).toBeGreaterThan(0);
    expect(mount.querySelector("button")).not.toBeNull();
  });

  it("renders cleanly when invoked directly with a WebKit MIME error", () => {
    const mount = document.createElement("div");
    renderStartupFallback(mount, new TypeError("'text/plain' is not a valid JavaScript MIME type"));
    expect(mount.childElementCount).toBe(1);
    expect(mount.querySelector("button")).not.toBeNull();
  });

  it("never clears the cached shell or auto-reloads while offline", () => {
    const deleted: string[] = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    vi.spyOn(console, "error").mockImplementation(() => {});
    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    try {
      const reload = vi.fn();
      const err = new TypeError("Importing a module script failed.");
      expect(reloadForStaleChunk(err, reload)).toBe(false);
      const mount = document.createElement("div");
      document.body.appendChild(mount);
      expect(recoverStartup(mount, err, reload)).toBe(false);
      expect(reload).not.toHaveBeenCalled();
      expect(deleted).toEqual([]);
      expect(mount.querySelector('[role="alert"][data-startup-fallback="1"]')).not.toBeNull();
    } finally {
      Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    }
  });

  it("reloadIfStaleBuild skips reloading and keeps the shell cache when offline, non-404, or timed out (#48603)", async () => {
    const deleted: string[] = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    const err = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/coding-agent-avatar-parts-1.js");

    for (const answer of [
      () => Promise.reject(new TypeError("Failed to fetch")),
      async () => new Response(null, { status: 200 }),
      async () => new Response(null, { status: 502 }),
    ]) {
      sessionStorage.clear();
      const fetcher = vi.fn<typeof fetch>(answer);
      vi.stubGlobal("fetch", fetcher);
      const reload = vi.fn();
      const onSkip = vi.fn();
      expect(reloadIfStaleBuild(err, reload, undefined, onSkip)).toBe(true);
      await vi.waitFor(() => expect(onSkip).toHaveBeenCalledOnce());
      expect(reload).not.toHaveBeenCalled();
      expect(sessionStorage.getItem("persona.chunkReload")).toBeNull();
    }
    expect(deleted).toEqual([]);

    // Timed-out probe (4 s ASK_MS) also leaves the mounted page untouched without reloading.
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    try {
      const reload = vi.fn();
      const onSkip = vi.fn();
      expect(reloadIfStaleBuild(err, reload, undefined, onSkip)).toBe(true);
      await vi.advanceTimersByTimeAsync(4_100);
      expect(onSkip).toHaveBeenCalledOnce();
      expect(reload).not.toHaveBeenCalled();
      expect(deleted).toEqual([]);
      expect(sessionStorage.getItem("persona.chunkReload")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("reloadIfStaleBuild shares one in-flight probe across concurrent failures and recovers once on 404/410", async () => {
    const deleted: string[] = [];
    const reasons: Array<string | undefined> = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    trackReloads((_entry, detail) => void reasons.push(detail));
    let resolveProbe!: (r: Response) => void;
    const fetcher = vi.fn(() => new Promise<Response>((resolve) => { resolveProbe = resolve; }));
    vi.stubGlobal("fetch", fetcher);
    try {
      const err1 = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/error-reports-start-old.js");
      const err2 = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/coding-agent-avatar-parts-old.js");
      const reload1 = vi.fn();
      const reload2 = vi.fn();
      const skip1 = vi.fn();
      const skip2 = vi.fn();

      expect(reloadIfStaleBuild(err1, reload1, undefined, skip1)).toBe(true);
      expect(reloadIfStaleBuild(err2, reload2, undefined, skip2)).toBe(true);
      expect(fetcher).toHaveBeenCalledTimes(1);

      resolveProbe(new Response(null, { status: 404 }));
      await vi.waitFor(() => expect(reload1).toHaveBeenCalledOnce());
      expect(reload2).not.toHaveBeenCalled();
      expect(skip1).not.toHaveBeenCalled();
      expect(skip2).not.toHaveBeenCalled();
      expect(deleted).toEqual([SHELL_CACHE]);
      expect(reasons).toEqual(["stale-chunk"]);
      expect(sessionStorage.getItem("persona.chunkReload")).not.toBeNull();

      // Within the 60 s reload window, another failure does not probe or reload again.
      expect(reloadIfStaleBuild(err2, reload2, undefined, skip2)).toBe(false);
      expect(fetcher).toHaveBeenCalledTimes(1);
    } finally {
      trackReloads(() => {});
    }

    // 410 Gone also clears the shell cache and reloads once; updating=true cancels it cleanly.
    sessionStorage.clear();
    deleted.length = 0;
    let resolveGone!: (r: Response) => void;
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => { resolveGone = resolve; })));
    try {
      const err = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/App-old.js");
      const reload = vi.fn();
      const onSkip = vi.fn();
      expect(reloadIfStaleBuild(err, reload, undefined, onSkip)).toBe(true);
      setBuildWaiting(true);
      resolveGone(new Response(null, { status: 410 }));
      await vi.waitFor(() => expect(onSkip).toHaveBeenCalledOnce());
      expect(reload).not.toHaveBeenCalled();
      expect(deleted).toEqual([]);
      expect(sessionStorage.getItem("persona.chunkReload")).toBeNull();

      setBuildWaiting(false);
      vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 410 })));
      expect(reloadIfStaleBuild(err, reload)).toBe(true);
      await vi.waitFor(() => expect(reload).toHaveBeenCalledOnce());
      expect(deleted).toEqual([SHELL_CACHE]);
    } finally {
      setBuildWaiting(false);
    }
  });

  it("treats concurrent chunk errors while a reload is in flight as already recovering", async () => {
    let resolveProbe!: (r: Response) => void;
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => { resolveProbe = resolve; })));
    vi.stubGlobal("caches", { delete: async () => true });
    const reload1 = vi.fn();
    const reload2 = vi.fn();
    const err1 = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/PageA-old.js");
    const err2 = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/PageB-old.js");

    expect(reloadForStaleChunk(err1, reload1)).toBe(true);
    // While reload1 is still clearing/waiting for probe, a concurrent chunk error from another boundary returns true without starting a second reload.
    expect(reloadForStaleChunk(err2, reload2)).toBe(true);
    expect(reloadIfStaleBuild(err2, reload2)).toBe(true);
    expect(reloadForStaleChunk(new Error("non-chunk"), reload2)).toBe(false);

    resolveProbe(new Response(null, { status: 404 }));
    await vi.waitFor(() => expect(reload1).toHaveBeenCalledOnce());
    expect(reload2).not.toHaveBeenCalled();
  });

  it("allows another automatic reload within 60s when the page switched to a newer entry script, while blocking loops on the same entry", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 404 })));
    vi.stubGlobal("caches", { delete: async () => true });
    const entry = Object.assign(document.createElement("script"), { type: "module", src: "/assets/main-v1.js" });
    document.head.appendChild(entry);
    try {
      const err1 = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/Route-v1.js");
      const reload1 = vi.fn();
      expect(reloadForStaleChunk(err1, reload1)).toBe(true);
      await vi.waitFor(() => expect(reload1).toHaveBeenCalledOnce());

      // Still on the same entry within 60s: reload did not advance the build, so block looping.
      const reloadSame = vi.fn();
      expect(reloadForStaleChunk(err1, reloadSame)).toBe(false);
      expect(reloadSame).not.toHaveBeenCalled();

      // After the reload actually booted a new entry script, a subsequent deploy within 60s recovers automatically.
      entry.src = "/assets/main-v2.js";
      const err2 = new TypeError("Failed to fetch dynamically imported module: https://hub.example.com/assets/Route-v2.js");
      const reload2 = vi.fn();
      expect(reloadForStaleChunk(err2, reload2)).toBe(true);
      await vi.waitFor(() => expect(reload2).toHaveBeenCalledOnce());
    } finally {
      entry.remove();
    }
  });

  it("reloadClearingShell triggers a bounded Service Worker update check alongside clearing the stale shell", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const deleted: string[] = [];
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    const update = vi.fn(() => new Promise<void>(() => {})); // stalled SW update must not block reload
    vi.stubGlobal("navigator", {
      onLine: true,
      serviceWorker: { getRegistration: vi.fn(async () => ({ update })) },
    });
    try {
      const reload = vi.fn();
      reloadClearingShell(reload, "test-reason");
      await vi.advanceTimersByTimeAsync(1_900);
      expect(update).toHaveBeenCalledOnce();
      expect(deleted).toEqual([SHELL_CACHE]);
      expect(reload).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(200);
      expect(reload).toHaveBeenCalledOnce();
    } finally {
      vi.useRealTimers();
    }
  });
});
