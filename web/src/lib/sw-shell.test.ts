import { afterEach, describe, expect, it, vi } from "vitest";
import { afterPaintIn, afterPaintTag, ASSET_LIMIT, assetsIn } from "./sw-routes";
import { broughtByPage, dropShellIfMissingAsset, ensureKeptShell, isShell, keepCompleteShell, mustFollow, onKeepShellMessage, pageFirst, putLiveShell, restoreShellIfCached, shellKeeper, shellResponse, trimAssetCache, verifiedCachedShell, type CacheLike, type ShellDeps } from "./sw-shell";

const html = (body = "<html>new</html>", status = 200) => new Response(body, { status, headers: { "Content-Type": "text/html; charset=utf-8" } });
// What a navigation fetch (redirect: "manual") returns for a redirect: status 0, type "opaqueredirect"; not constructible.
const opaqueRedirect = () => Object.defineProperty(new Response(null, { status: 200 }), "type", { value: "opaqueredirect" }) as Response;
const opaque = (r: Response) => Object.defineProperties(r, { ok: { value: false }, status: { value: 0 } }) as Response;
// A redirect the fetch followed: the login page, 200, `redirected` and its final URL.
const followed = (url: string, body = "<html>login</html>") => Object.defineProperties(html(body), { redirected: { value: true }, url: { value: url } }) as Response;

function run(net: () => Promise<Response>, cached: Response | undefined, timeoutMs = 3500) {
  const kept: Response[] = [];
  const waits: Promise<unknown>[] = [];
  const deps: ShellDeps = {
    fetch: net,
    cached: async () => cached,
    keep: async (r) => kept.push(r),
    waitUntil: (p) => waits.push(p),
    timeoutMs,
  };
  return { res: shellResponse(deps), kept, settle: () => Promise.all(waits) };
}

afterEach(() => vi.useRealTimers());

describe("service worker page loads", () => {
  it("serves the hub's fresh shell and keeps it", async () => {
    const { res, kept, settle } = run(async () => html(), html("<html>old</html>"));
    expect(await (await res).text()).toBe("<html>new</html>");
    await settle();
    expect(kept).toHaveLength(1);
    expect(await kept[0].text()).toBe("<html>new</html>");
  });

  it("hands a sign-in redirect to the browser instead of the cached shell", async () => {
    const redirect = opaque(opaqueRedirect());
    const { res, kept, settle } = run(async () => redirect, html("<html>old</html>"));
    expect(await res).toBe(redirect);
    await settle();
    expect(kept).toHaveLength(0);
  });

  it("hands a plain 3xx, 401 and 403 to the browser", async () => {
    for (const status of [302, 303, 307, 401, 403]) {
      const r = new Response(null, { status, headers: status < 400 ? { Location: "https://login.example.com/" } : {} });
      const { res, kept, settle } = run(async () => r, html("<html>old</html>"));
      expect((await res).status).toBe(status);
      await settle();
      expect(kept).toHaveLength(0);
    }
  });

  it("sends the browser where a followed redirect ended, and never keeps the login page as the shell", async () => {
    const { res, kept, settle } = run(async () => followed("https://login.example.com/?rd=x"), html("<html>old</html>"));
    const r = await res;
    expect(r.status).toBe(302);
    expect(r.headers.get("Location")).toBe("https://login.example.com/?rd=x");
    await settle();
    expect(kept).toHaveLength(0);
  });

  it("follows a redirect or 401 even without a cached shell", async () => {
    const redirect = opaque(opaqueRedirect());
    expect(await run(async () => redirect, undefined).res).toBe(redirect);
    expect((await run(async () => new Response(null, { status: 401 }), undefined).res).status).toBe(401);
  });

  it("starts from the cached shell offline", async () => {
    const saved = html("<html>old</html>");
    const { res, kept, settle } = run(() => Promise.reject(new TypeError("Failed to fetch")), saved);
    expect(await res).toBe(saved);
    await settle();
    expect(kept).toHaveLength(0);
  });

  it("starts from the cached shell when the hub fails or is slow", async () => {
    const saved = html("<html>old</html>");
    for (const status of [500, 502, 503, 404]) expect(await run(async () => html("err", status), saved).res).toBe(saved);

    vi.useFakeTimers();
    const slow = run(() => new Promise<Response>(() => {}), saved);
    await vi.advanceTimersByTimeAsync(3500);
    expect(await slow.res).toBe(saved);
  });

  it("without a cached shell offline, the error reaches the browser", async () => {
    await expect(run(() => Promise.reject(new TypeError("Failed to fetch")), undefined).res).rejects.toThrow("Failed to fetch");
  });

  it("decides what is a redirect or refusal and what is a shell", () => {
    expect(mustFollow(opaque(opaqueRedirect()))).toBe(true);
    expect(mustFollow(followed("https://login.example.com/"))).toBe(true);
    expect(mustFollow(new Response(null, { status: 401 }))).toBe(true);
    expect(mustFollow(new Response(null, { status: 403 }))).toBe(true);
    expect(mustFollow(new Response(null, { status: 500 }))).toBe(false);
    expect(mustFollow(html())).toBe(false);
    expect(isShell(html())).toBe(true);
    expect(isShell(new Response("<html>custom</html>", { status: 200, headers: { "Content-Type": "text/html", "X-Persona-Web-Shell": "ext/main" } }))).toBe(false);
    expect(isShell(followed("https://login.example.com/"))).toBe(false);
    expect(isShell(new Response("{}", { headers: { "Content-Type": "application/json" } }))).toBe(false);
  });

  it("hands any other answer of an intercepting layer (0, 407, 511) to the browser", async () => {
    for (const status of [407, 511]) {
      const r = html("<html>portal</html>", status);
      const { res } = run(async () => r, html("<html>old</html>"));
      expect(await res).toBe(r);
    }
    const zero = opaque(html("x"));
    expect(mustFollow(zero)).toBe(true);
  });

  it("a 200 sign-in page goes to the browser too, never the cached shell", async () => {
    const login = html("<html>sign in</html>");
    const { res } = run(async () => login, html("<html>old</html>"));
    expect(await res).toBe(login);
  });

  it("still starts from the cached shell when the network is really down", async () => {
    const saved = html("<html>old</html>");
    const { res } = run(async () => { throw new TypeError("Failed to fetch"); }, saved);
    expect(await res).toBe(saved);
  });

  it("hands custom web_shell responses straight to the browser without caching and triggers cache cleanup", async () => {
    const custom = new Response("<html>custom</html>", {
      status: 200,
      headers: { "Content-Type": "text/html", "X-Persona-Web-Shell": "ext/main" },
    });
    const kept: Response[] = [];
    const waits: Promise<unknown>[] = [];
    let dropped = 0;
    const res = shellResponse({
      fetch: async () => custom,
      cached: async () => html("<html>old</html>"),
      keep: async (r) => kept.push(r),
      onCustomShell: async () => {
        dropped += 1;
      },
      waitUntil: (p) => waits.push(p),
      timeoutMs: 3500,
    });
    expect(await res).toBe(custom);
    await Promise.all(waits);
    expect(kept).toHaveLength(0);
    expect(dropped).toBe(1);
  });
});

function memoryCache(initial: [string, Response][] = []): CacheLike & { store: Map<string, Response>; matchOpts: (CacheQueryOptions | undefined)[] } {
  const store = new Map<string, Response>(initial);
  const matchOpts: (CacheQueryOptions | undefined)[] = [];
  const keyOf = (req: RequestInfo | URL) => (typeof req === "string" ? req : req instanceof URL ? req.pathname : new URL(req.url, "http://x").pathname);
  return {
    store,
    matchOpts,
    async match(req, opts) {
      matchOpts.push(opts);
      const hit = store.get(keyOf(req));
      return hit ? hit.clone() : undefined;
    },
    async put(req, res) {
      store.set(keyOf(req), res.clone());
    },
    async delete(req) {
      return store.delete(keyOf(req));
    },
    async keys() {
      return [...store.keys()].map((k) => new Request(`https://hub.example.com${k}`));
    },
  };
}

const shellWithDynamicChunks = (tag: string) =>
  `<!doctype html><html><head><script type="module" src="./assets/main-${tag}.js"></script>` +
  `<script>var s={shared:["assets/client-${tag}.js"],app:["assets/App-${tag}.js","assets/back-close-${tag}.js"]};</script>` +
  `</head><body><div id="root"></div></body></html>`;

describe("service worker atomic shell cache and self-healing", () => {
  it("commits the shell only when every startup asset caches cleanly and queries with ignoreVary", async () => {
    const shells = memoryCache();
    const assets = memoryCache();
    const ok = await keepCompleteShell(
      html(shellWithDynamicChunks("a")),
      shells,
      assets,
      async () => new Response("export {};", { status: 200, headers: { "Content-Type": "text/javascript", Vary: "Cookie" } }),
      400,
      assetsIn,
    );
    expect(ok).toBe(true);
    expect(shells.store.has("/")).toBe(true);
    expect([...assets.store.keys()].sort()).toEqual([
      "/assets/App-a.js",
      "/assets/back-close-a.js",
      "/assets/client-a.js",
      "/assets/main-a.js",
    ]);
    expect(assets.matchOpts.every((o) => o?.ignoreVary === true)).toBe(true);
  });

  it("refuses to overwrite the cached shell when any dynamic startup chunk fails to fetch", async () => {
    const shells = memoryCache([["/", html(shellWithDynamicChunks("old"))]]);
    const assets = memoryCache();
    const ok = await keepCompleteShell(
      html(shellWithDynamicChunks("new")),
      shells,
      assets,
      async (u) => (u.includes("back-close") ? new Response("404", { status: 404 }) : new Response("export {};", { status: 200, headers: { "Content-Type": "text/javascript" } })),
      400,
      assetsIn,
    );
    expect(ok).toBe(false);
    expect(await shells.store.get("/")?.text()).toContain("main-old.js");
  });

  it("preserves the kept shell's startup chunks when an incomplete shell fetch trims ASSET_CACHE", async () => {
    const shells = memoryCache([["/", html(shellWithDynamicChunks("old"))]]);
    const assets = memoryCache([
      ["/assets/main-old.js", new Response("export {};")],
      ["/assets/client-old.js", new Response("export {};")],
      ["/assets/App-old.js", new Response("export {};")],
      ["/assets/back-close-old.js", new Response("export {};")],
      ["/assets/stale-v0.js", new Response("export {};")],
    ]);
    const ok = await keepCompleteShell(
      html(shellWithDynamicChunks("new")),
      shells,
      assets,
      async (u) => (u.includes("back-close") ? new Response("503", { status: 503 }) : new Response("export {};", { status: 200, headers: { "Content-Type": "text/javascript" } })),
      5,
      assetsIn,
    );
    expect(ok).toBe(false);
    expect(assets.store.size).toBeLessThanOrEqual(5);
    for (const kept of ["/assets/main-old.js", "/assets/client-old.js", "/assets/App-old.js", "/assets/back-close-old.js"]) {
      expect(assets.store.has(kept)).toBe(true);
    }
    const bootable = await verifiedCachedShell(shells, assets, assetsIn);
    expect(bootable).toBeDefined();
    expect(await bootable?.text()).toContain("main-old.js");
  });

  it("drops an incomplete cached shell so navigation never boots into missing startup chunks", async () => {
    const shells = memoryCache([["/", html(shellWithDynamicChunks("old"))]]);
    const assets = memoryCache([["/assets/main-old.js", new Response("export {};", { status: 200 })]]);
    expect(await verifiedCachedShell(shells, assets, assetsIn)).toBeUndefined();
    expect(shells.store.has("/")).toBe(false);

    // A cached non-app page with no extracted assets is also dropped instead of served as the shell.
    const poisoned = memoryCache([["/", html("<html><body>sign in</body></html>")]]);
    expect(await verifiedCachedShell(poisoned, assets, assetsIn)).toBeUndefined();
    expect(poisoned.store.has("/")).toBe(false);
  });

  it("returns the cached shell when every referenced startup asset is present in ASSET_CACHE", async () => {
    const shells = memoryCache([["/", html(shellWithDynamicChunks("ok"))]]);
    const assets = memoryCache([
      ["/assets/main-ok.js", new Response("export {};")],
      ["/assets/client-ok.js", new Response("export {};")],
      ["/assets/App-ok.js", new Response("export {};")],
      ["/assets/back-close-ok.js", new Response("export {};")],
    ]);
    const hit = await verifiedCachedShell(shells, assets, assetsIn);
    expect(hit).toBeDefined();
    expect(await hit?.text()).toContain("main-ok.js");
    expect(shells.matchOpts.every((o) => o?.ignoreVary === true)).toBe(true);
  });

  it("evicts only unreferenced older assets and never drops the active shell's startup chunks", async () => {
    const assets = memoryCache([
      ["/assets/main-cur.js", new Response("1")],
      ["/assets/old-1.js", new Response("2")],
      ["/assets/old-2.js", new Response("3")],
      ["/assets/App-cur.js", new Response("4")],
    ]);
    await trimAssetCache(assets, 2, new Set(["/assets/main-cur.js", "/assets/App-cur.js"]));
    expect([...assets.store.keys()].sort()).toEqual(["/assets/App-cur.js", "/assets/main-cur.js"]);
  });

  it("invalidates the cached shell when one of its hashed assets returns 404, leaving unrelated shells intact", async () => {
    const shells = memoryCache([["/", html(shellWithDynamicChunks("v1"))]]);
    expect(await dropShellIfMissingAsset(shells, "/assets/other-v0.js", assetsIn)).toBe(false);
    expect(shells.store.has("/")).toBe(true);
    expect(await dropShellIfMissingAsset(shells, "/assets/back-close-v1.js", assetsIn)).toBe(true);
    expect(shells.store.has("/")).toBe(false);
  });
});

function keepMessage(run: () => Promise<boolean>, data: unknown = { type: "persona.keep-shell" }) {
  const postMessage = vi.fn();
  const port = { postMessage } as unknown as MessagePort;
  const waits: Promise<unknown>[] = [];
  onKeepShellMessage({ data, ports: [port], waitUntil: (p) => waits.push(p) }, run);
  return { postMessage, waits, settle: () => Promise.all(waits) };
}

function shellCacheFixture(
  fetchShell: () => Promise<Response>,
  fetchAsset = vi.fn(async (_url: string) => new Response("export {};")),
) {
  const old = shellWithDynamicChunks("old");
  const shells = memoryCache([["/", html(old)]]);
  const assets = memoryCache();
  const run = shellKeeper(fetchShell, (r) => keepCompleteShell(r, shells, assets, fetchAsset, ASSET_LIMIT, assetsIn));
  return { old, shells, assets, fetchAsset, run };
}

describe("service worker keep-shell messages", () => {
  it("keeps the new shell with every startup asset and replies true", async () => {
    const fresh = shellWithDynamicChunks("new");
    const fetchShell = vi.fn(async () => html(fresh));
    const { run, shells, assets } = shellCacheFixture(fetchShell);
    const message = keepMessage(run);
    await message.settle();

    expect(fetchShell).toHaveBeenCalledTimes(1);
    expect(message.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: true });
    expect(await shells.match("/").then((r) => r?.text())).toBe(fresh);
    expect([...assets.store.keys()].sort()).toEqual([
      "/assets/App-new.js",
      "/assets/back-close-new.js",
      "/assets/client-new.js",
      "/assets/main-new.js",
    ]);
  });

  // Both responses reference cacheable assets, so only the shell check can reject them.
  it.each([
    { name: "a followed sign-in redirect", response: () => followed("https://login.example.com/", shellWithDynamicChunks("login")) },
    { name: "a custom web_shell", response: () => new Response(shellWithDynamicChunks("custom"), {
      headers: { "Content-Type": "text/html", "X-Persona-Web-Shell": "ext/main" },
    }) },
  ])("keeps the old shell and replies false for $name", async ({ response }) => {
    const { run, old, shells, assets, fetchAsset } = shellCacheFixture(async () => response());
    const message = keepMessage(run);
    await message.settle();

    expect(message.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: false });
    expect(fetchAsset).not.toHaveBeenCalled();
    expect(assets.store.size).toBe(0);
    expect(await shells.match("/").then((r) => r?.text())).toBe(old);
  });

  it("keeps the old shell and replies false when a startup asset returns 500", async () => {
    const fetchAsset = vi.fn(async (url: string) =>
      url.includes("back-close") ? new Response(null, { status: 500 }) : new Response("export {};"),
    );
    const { run, old, shells } = shellCacheFixture(async () => html(shellWithDynamicChunks("new")), fetchAsset);
    const message = keepMessage(run);
    await message.settle();

    expect(message.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: false });
    expect(await shells.match("/").then((r) => r?.text())).toBe(old);
  });

  it("replies false when fetching the shell throws", async () => {
    const { run, fetchAsset } = shellCacheFixture(() => { throw new TypeError("Failed to fetch"); });
    const message = keepMessage(run);
    await message.settle();

    expect(message.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: false });
    expect(fetchAsset).not.toHaveBeenCalled();
  });

  it("fetches the shell again on the next message after a failed fetch", async () => {
    const fetchShell = vi.fn(async () => html(shellWithDynamicChunks("new")))
      .mockRejectedValueOnce(new TypeError("Failed to fetch"));
    const { run } = shellCacheFixture(fetchShell);
    const first = keepMessage(run);
    await first.settle();
    expect(first.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: false });

    const second = keepMessage(run);
    await second.settle();
    expect(fetchShell).toHaveBeenCalledTimes(2);
    expect(second.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: true });
  });

  it("completes the work without a reply port", async () => {
    const run = vi.fn(async () => true);
    const waitUntil = vi.fn<(p: Promise<unknown>) => void>();
    onKeepShellMessage({ data: { type: "persona.keep-shell" }, ports: [], waitUntil }, run);

    expect(run).toHaveBeenCalledTimes(1);
    expect(waitUntil).toHaveBeenCalledTimes(1);
    await expect(waitUntil.mock.calls[0][0]).resolves.toBeUndefined();
  });

  it("shares one fetch across concurrent messages and fetches again after settling", async () => {
    const fetchShell = vi.fn(async () => html(shellWithDynamicChunks("new")));
    const { run } = shellCacheFixture(fetchShell);
    const first = keepMessage(run);
    const second = keepMessage(run);
    await Promise.all([first.settle(), second.settle()]);

    expect(fetchShell).toHaveBeenCalledTimes(1);
    expect(first.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: true });
    expect(second.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: true });

    const later = keepMessage(run);
    await later.settle();
    expect(fetchShell).toHaveBeenCalledTimes(2);
    expect(later.postMessage).toHaveBeenCalledExactlyOnceWith({ ok: true });
  });

  it("ignores messages with an unrelated type", async () => {
    const fetchShell = vi.fn(async () => html(shellWithDynamicChunks("new")));
    const { run } = shellCacheFixture(fetchShell);
    const message = keepMessage(run, { type: "persona.notification" });
    await message.settle();

    expect(message.waits).toHaveLength(0);
    expect(fetchShell).not.toHaveBeenCalled();
    expect(message.postMessage).not.toHaveBeenCalled();
  });

  it("ignores messages with null or string data", () => {
    const run = vi.fn(async () => true);
    for (const data of [null, "persona.keep-shell"]) {
      const message = keepMessage(run, data);
      expect(message.waits).toHaveLength(0);
      expect(message.postMessage).not.toHaveBeenCalled();
    }
    expect(run).not.toHaveBeenCalled();
  });
});

describe("a file the page asks for later", () => {
  const cacheOf = (kept: Map<string, Response>) => ({ match: async (url: RequestInfo | URL) => kept.get(String(url)) }) as unknown as CacheLike;

  it("is taken from what the page brought, not fetched beside its first files", async () => {
    vi.useFakeTimers();
    const kept = new Map<string, Response>();
    const got = broughtByPage(cacheOf(kept), "/assets/all.css", 15_000);
    await vi.advanceTimersByTimeAsync(4_200);
    const file = new Response("css");
    kept.set("/assets/all.css", file);
    await vi.advanceTimersByTimeAsync(500);
    await expect(got).resolves.toBe(file);
    vi.useRealTimers();
  });

  it("takes the page's own copies while it brings them, and fetches the rest once it has gone quiet", async () => {
    vi.useFakeTimers();
    const kept = new Map<string, Response>();
    const fetched: string[] = [];
    const get = pageFirst(cacheOf(kept), 15_000, async (u) => (fetched.push(u), new Response(u)), ["/assets/all.css"]);
    // the page brings its own first files (app-first, 2 MB); another language's catalog it never asks for
    const own = get("/assets/app-first-1.js");
    const other = get("/assets/client-early-ja-2.js");
    const sheet = get("/assets/all.css");
    await vi.advanceTimersByTimeAsync(1_200);
    const file = new Response("app");
    kept.set("/assets/app-first-1.js", file);
    await vi.advanceTimersByTimeAsync(500);
    await expect(own).resolves.toBe(file);
    expect(fetched).toEqual([]); // nothing beside the page's first files
    // 2 s without another file: the rest is fetched, long before 15 s, so a short visit keeps the shell
    await vi.advanceTimersByTimeAsync(2_000);
    await other;
    expect(fetched).toEqual(["/assets/client-early-ja-2.js"]);
    // the whole stylesheet, which the page asks for after its first messages, still gets the full wait
    await vi.advanceTimersByTimeAsync(5_000);
    const whole = new Response("css");
    kept.set("/assets/all.css", whole);
    await vi.advanceTimersByTimeAsync(500);
    await expect(sheet).resolves.toBe(whole);
    expect(fetched).toEqual(["/assets/client-early-ja-2.js"]);
    // installing, or a page asking to keep the shell: at once
    await pageFirst(cacheOf(new Map()), 0, async (u) => (fetched.push(u), new Response(u)))("/assets/main-3.js");
    expect(fetched).toEqual(["/assets/client-early-ja-2.js", "/assets/main-3.js"]);
    vi.useRealTimers();
  });

  it("waits on a file the page is still downloading, however slow, and counts its requests as activity", async () => {
    vi.useFakeTimers();
    const kept = new Map<string, Response>();
    const fetched: string[] = [];
    let asked = Date.now();
    let finish: () => void = () => {};
    const downloads = new Map<string, Promise<unknown>>([["/assets/app-first-1.js", new Promise<void>((resolve) => (finish = resolve))]]);
    const page = { pending: (u: string) => downloads.get(u), lastAsked: () => asked };
    const get = pageFirst(cacheOf(kept), 15_000, async (u) => (fetched.push(u), new Response(u)), [], page);
    // a slow phone network: app-first (2 MB) takes 6 s, nothing else arrives meanwhile
    const own = get("/assets/app-first-1.js");
    const font = get("/assets/client-3.js");
    await vi.advanceTimersByTimeAsync(1_500);
    asked = Date.now(); // the page asks for client-3 at 1.5 s, also slow
    downloads.set("/assets/client-3.js", new Promise(() => {}));
    await vi.advanceTimersByTimeAsync(4_500);
    expect(fetched).toEqual([]); // neither is fetched beside the page
    const file = new Response("app");
    kept.set("/assets/app-first-1.js", file);
    finish();
    await vi.advanceTimersByTimeAsync(500);
    await expect(own).resolves.toBe(file);
    // a download that never ends is waited for no longer than the patience
    await vi.advanceTimersByTimeAsync(10_000);
    await font;
    expect(fetched).toEqual(["/assets/client-3.js"]);
    vi.useRealTimers();
  });

  it("fetches a file the page never brings after 2 s even when the page brought nothing", async () => {
    vi.useFakeTimers();
    const fetched: string[] = [];
    const got = pageFirst(cacheOf(new Map()), 15_000, async (u) => (fetched.push(u), new Response(u)))("/assets/standalone-4.js");
    await vi.advanceTimersByTimeAsync(1_500);
    expect(fetched).toEqual([]);
    await vi.advanceTimersByTimeAsync(1_000);
    await got;
    expect(fetched).toEqual(["/assets/standalone-4.js"]);
    vi.useRealTimers();
  });

  it("is left to the worker when the page never asks", async () => {
    vi.useFakeTimers();
    const got = broughtByPage(cacheOf(new Map()), "/assets/all.css", 1_000);
    await vi.advanceTimersByTimeAsync(1_000);
    await expect(got).resolves.toBeUndefined();
    vi.useRealTimers();
  });
});

// A shell whose page asks for the chunk of views/after-paint.tsx right after its first render, named as the build names it.
const shellWithAfterPaint = (tag: string) =>
  shellWithDynamicChunks(tag).replace("</head>", `${afterPaintTag([`assets/after-paint-${tag}.js`])}</head>`);
const js = () => new Response("export {};", { status: 200, headers: { "Content-Type": "text/javascript" } });

describe("the chunk the page asks for right after its first render (afterPaintIn)", () => {
  it("is named in the shell's head but is not a file the shell needs to start", () => {
    const page = shellWithAfterPaint("a");
    expect(afterPaintIn(page)).toEqual(["/assets/after-paint-a.js"]);
    expect(assetsIn(page)).not.toContain("/assets/after-paint-a.js");
    expect(afterPaintIn(shellWithDynamicChunks("a"))).toEqual([]);
  });

  it("keeps the shell, which then opens offline, when the chunk cannot be fetched", async () => {
    const shells = memoryCache();
    const assets = memoryCache();
    const ok = await keepCompleteShell(
      html(shellWithAfterPaint("a")),
      shells,
      assets,
      async (u) => {
        if (u.includes("after-paint")) throw new TypeError("Failed to fetch");
        return js();
      },
      ASSET_LIMIT,
      assetsIn,
      afterPaintIn,
    );
    expect(ok).toBe(true);
    expect(assets.store.has("/assets/after-paint-a.js")).toBe(false);
    // offline: the page load is answered from the kept shell, which has every file it needs to start
    const offline = await verifiedCachedShell(shells, assets, assetsIn);
    expect(await offline?.text()).toContain("main-a.js");
  });

  it("is in the cache with a shell kept after a deploy, before a page of the new version ever ran", async () => {
    const shells = memoryCache([["/", html(shellWithAfterPaint("old"))]]);
    const assets = memoryCache([["/assets/after-paint-old.js", js()]]);
    const fetched: string[] = [];
    // the hub's keep-shell message after a deploy: only the service worker fetches, no page asks for anything
    const ok = await keepCompleteShell(html(shellWithAfterPaint("new")), shells, assets, async (u) => (fetched.push(u), js()), ASSET_LIMIT, assetsIn, afterPaintIn);
    expect(ok).toBe(true);
    expect(fetched).toContain("/assets/after-paint-new.js");
    expect(assets.store.has("/assets/after-paint-new.js")).toBe(true);
  });

  it("is not fetched again when the cache has it", async () => {
    const shells = memoryCache();
    const assets = memoryCache([["/assets/after-paint-a.js", js()]]);
    const fetched: string[] = [];
    await keepCompleteShell(html(shellWithAfterPaint("a")), shells, assets, async (u) => (fetched.push(u), js()), ASSET_LIMIT, assetsIn, afterPaintIn);
    expect(fetched).not.toContain("/assets/after-paint-a.js");
  });

  it("is not evicted with 400 files in the cache, while its shell is kept", async () => {
    const shells = memoryCache();
    // the chunk first in the cache, so the oldest, then 400 others the pages fetched since
    const assets = memoryCache([["/assets/after-paint-a.js", js()], ...Array.from({ length: ASSET_LIMIT }, (_, i): [string, Response] => [`/assets/page-${i}.js`, js()])]);
    const ok = await keepCompleteShell(html(shellWithAfterPaint("a")), shells, assets, async () => js(), ASSET_LIMIT, assetsIn, afterPaintIn);
    expect(ok).toBe(true);
    expect(assets.store.size).toBeLessThanOrEqual(ASSET_LIMIT);
    expect(assets.store.has("/assets/after-paint-a.js")).toBe(true);
    for (const needed of assetsIn(shellWithAfterPaint("a"))) expect(assets.store.has(needed)).toBe(true);
  });

  it("stays with the kept shell when a newer shell could not be kept and the cache is trimmed", async () => {
    const shells = memoryCache([["/", html(shellWithAfterPaint("old"))]]);
    const assets = memoryCache([
      ["/assets/after-paint-old.js", js()],
      ...assetsIn(shellWithDynamicChunks("old")).map((u): [string, Response] => [u, js()]),
      ["/assets/stale-v0.js", js()],
    ]);
    const ok = await keepCompleteShell(
      html(shellWithAfterPaint("new")),
      shells,
      assets,
      async (u) => (u.includes("back-close") ? new Response("503", { status: 503 }) : js()),
      5,
      assetsIn,
      afterPaintIn,
    );
    expect(ok).toBe(false);
    expect(assets.store.has("/assets/after-paint-old.js")).toBe(true);
    expect(assets.store.has("/assets/after-paint-new.js")).toBe(false);
  });

  it("caches every `/` startup lazy chunk (SidebarSpaces, urgent-calls, voice slots) on keep-shell and survives partial failure (#48635)", async () => {
    const startupChunks = [
      "assets/SidebarSpaces-new.js",
      "assets/tracks-new.js",
      "assets/urgent-calls-new.js",
      "assets/chat-early-new.js",
      "assets/slots-new.js",
      "assets/module-code-new.js",
      "assets/_meta.json-voice-en.js",
      "assets/MainRuntimeBadge-new.js",
      "assets/CommentMarks-new.js",
      "assets/ItemsLoadErrorNotice-new.js",
    ];
    const deployed = shellWithDynamicChunks("new").replace("</head>", `${afterPaintTag(startupChunks)}</head>`);
    expect(afterPaintIn(deployed)).toEqual(startupChunks.map((f) => `/${f}`));
    for (const f of startupChunks) expect(assetsIn(deployed)).not.toContain(`/${f}`);

    // Full keep-shell after a deploy: all startup chunks are fetched (bounded concurrency) and cached before any new page runs.
    const shells = memoryCache();
    const assets = memoryCache();
    let inFlight = 0;
    let peak = 0;
    const ok = await keepCompleteShell(
      html(deployed),
      shells,
      assets,
      async (u) => {
        if (startupChunks.some((f) => u === `/${f}`)) {
          peak = Math.max(peak, ++inFlight);
          await Promise.resolve();
          inFlight--;
        }
        return js();
      },
      ASSET_LIMIT,
      assetsIn,
      afterPaintIn,
    );
    expect(ok).toBe(true);
    expect(peak).toBeLessThanOrEqual(6);
    for (const f of startupChunks) expect(assets.store.has(`/${f}`), f).toBe(true);

    // Partial failure in one after-paint chunk still caches all remaining startup chunks and keeps the shell bootable offline.
    const shells2 = memoryCache();
    const assets2 = memoryCache();
    const ok2 = await keepCompleteShell(
      html(deployed),
      shells2,
      assets2,
      async (u) => {
        if (u === "/assets/CommentMarks-new.js") throw new TypeError("Failed to fetch");
        return js();
      },
      ASSET_LIMIT,
      assetsIn,
      afterPaintIn,
    );
    expect(ok2).toBe(true);
    expect(assets2.store.has("/assets/CommentMarks-new.js")).toBe(false);
    expect(assets2.store.has("/assets/SidebarSpaces-new.js")).toBe(true);
    expect(assets2.store.has("/assets/urgent-calls-new.js")).toBe(true);
    expect(assets2.store.has("/assets/slots-new.js")).toBe(true);
    expect(await verifiedCachedShell(shells2, assets2, assetsIn)).toBeDefined();
  });
});

// Simulates browser CacheStorage semantics: deleting the named cache unlinks it while already-opened handles stay
// writable as detached instances whose puts never appear in subsequent caches.open() calls (#48590).
function cacheStorageSlot(initial: [string, Response][] = []) {
  let live = memoryCache(initial);
  let opens = 0;
  return {
    open: async () => {
      opens++;
      return live;
    },
    deleteBucket: () => {
      live = memoryCache();
    },
    current: () => live,
    opens: () => opens,
  };
}

describe("surviving concurrent CacheStorage.delete during deploy (#48590)", () => {
  it("putLiveShell re-opens and rewrites `/` when the first handle is detached mid-put", async () => {
    const slot = cacheStorageSlot([["/", html(shellWithDynamicChunks("old"))]]);
    let detachedOnce = false;
    const openShell = async (): Promise<CacheLike> => {
      const handle = await slot.open();
      if (!detachedOnce) {
        detachedOnce = true;
        return {
          ...handle,
          async put(req, res) {
            // Another tab deletes the bucket while this handle is writing.
            slot.deleteBucket();
            await handle.put(req, res);
            // The detached handle itself still reports "/" in keys(), hiding the loss unless re-opened.
            expect((await handle.keys()).map((k) => new URL(k.url).pathname)).toContain("/");
          },
        };
      }
      return handle;
    };

    await putLiveShell(openShell, html(shellWithDynamicChunks("new")));
    const liveSaved = await slot.current().match("/", { ignoreVary: true });
    expect(await liveSaved?.text()).toContain("main-new.js");
  });

  it("keepCompleteShell defers opening SHELL_CACHE until assets finish and heals deletions during after-paint fetches", async () => {
    const slot = cacheStorageSlot([["/", html(shellWithAfterPaint("old"))]]);
    const assets = memoryCache();
    const deployed = shellWithAfterPaint("new");
    let sawStartupDelete = false;
    let sawAfterPaintDelete = false;

    const ok = await keepCompleteShell(
      html(deployed),
      slot.open,
      assets,
      async (u) => {
        if (!sawStartupDelete && u.includes("main-new.js")) {
          sawStartupDelete = true;
          // No shell handle should have been opened yet during startup asset downloads.
          expect(slot.opens()).toBe(0);
          slot.deleteBucket();
        }
        if (!sawAfterPaintDelete && u.includes("after-paint-new.js")) {
          sawAfterPaintDelete = true;
          // Even if a stale tab wipes the bucket after `/` was put, after-paint completion heals it.
          slot.deleteBucket();
        }
        return js();
      },
      ASSET_LIMIT,
      assetsIn,
      afterPaintIn,
    );

    expect(ok).toBe(true);
    expect(sawStartupDelete).toBe(true);
    expect(sawAfterPaintDelete).toBe(true);
    const liveSaved = await slot.current().match("/", { ignoreVary: true });
    expect(await liveSaved?.text()).toContain("main-new.js");
  });

  it("keepCompleteShell restores the new shell if an older worker overwrites `/` during after-paint fetches", async () => {
    const slot = cacheStorageSlot([["/", html(shellWithAfterPaint("old"))]]);
    const assets = memoryCache();
    const ok = await keepCompleteShell(
      html(shellWithAfterPaint("new")),
      slot.open,
      assets,
      async (u) => {
        if (u.includes("after-paint-new.js")) {
          await slot.current().put("/", html(shellWithAfterPaint("old")));
        }
        return js();
      },
      ASSET_LIMIT,
      assetsIn,
      afterPaintIn,
    );
    expect(ok).toBe(true);
    expect(await (await slot.current().match("/", { ignoreVary: true }))?.text()).toContain("main-new.js");
  });

  it("ensureKeptShell restores a shell wiped or overwritten between install and activate without refetching", async () => {
    const slot = cacheStorageSlot();
    const kept = html(shellWithDynamicChunks("new"));
    const fallback = vi.fn(async () => true);

    // Deleted between install and activate: restored directly from `kept`.
    await ensureKeptShell(slot.open, kept, fallback);
    expect(fallback).not.toHaveBeenCalled();
    expect(await (await slot.current().match("/", { ignoreVary: true }))?.text()).toContain("main-new.js");

    // Overwritten by an older worker: restored directly from `kept`.
    await slot.current().put("/", html(shellWithDynamicChunks("old")));
    await ensureKeptShell(slot.open, kept, fallback);
    expect(fallback).not.toHaveBeenCalled();
    expect(await (await slot.current().match("/", { ignoreVary: true }))?.text()).toContain("main-new.js");

    // No `kept` response and empty cache: invokes fallback once.
    slot.deleteBucket();
    await ensureKeptShell(slot.open, undefined, fallback);
    expect(fallback).toHaveBeenCalledTimes(1);
  });

  it("restoreShellIfCached writes `/` immediately only when the shell cache is empty and all startup assets are cached", async () => {
    const newHtml = shellWithDynamicChunks("new");
    const slot = cacheStorageSlot();
    const assets = memoryCache();

    // Missing startup assets: does not cache an incomplete shell.
    expect(await restoreShellIfCached(slot.open, assets, html(newHtml), assetsIn)).toBe(false);
    expect(slot.current().store.has("/")).toBe(false);

    // All startup assets already in ASSET_CACHE: restores `/` with zero network fetches.
    for (const u of assetsIn(newHtml)) assets.store.set(u, js());
    expect(await restoreShellIfCached(slot.open, assets, html(newHtml), assetsIn)).toBe(true);
    expect(await (await slot.current().match("/", { ignoreVary: true }))?.text()).toContain("main-new.js");

    // Already populated: leaves existing entry untouched.
    expect(await restoreShellIfCached(slot.open, assets, html(shellWithDynamicChunks("other")), assetsIn)).toBe(false);
    expect(await (await slot.current().match("/", { ignoreVary: true }))?.text()).toContain("main-new.js");
  });
});
