// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { bytesBin, percent } from "../../lib/machine-detail";
import { whatIf, type OffloadInventory, type OffloadProvider, type UsageNode, type UsageReport } from "../../lib/usage-map";
import type { Machine } from "../../lib/types";
import { UsageMap } from "./UsageMap";
import { localMenu } from "./UsageMapMenu";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const GB = 1024 ** 3;
const NOW_S = Math.floor(Date.now() / 1000);
const DAYS = 86_400;

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;

const flush = async (n = 8) => {
  for (let i = 0; i < n; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 2));
    });
  }
};

const click = (el: Element | null | undefined) => {
  if (!el) throw new Error("expected an element to click");
  act(() => void el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true })));
};
const key = (el: Element | null | undefined, k: string, init: KeyboardEventInit = {}) => {
  if (!el) throw new Error("expected an element for the key");
  act(() => void el.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...init })));
};
const contextMenu = (el: Element | null | undefined) => {
  if (!el) throw new Error("expected an element for the menu");
  act(() => void el.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
};
const box = (id: string) => [...document.querySelectorAll<HTMLElement>("[data-box]")].find((b) => b.dataset.box === id);
const testId = (id: string) => document.querySelector<HTMLElement>(`[data-testid="${id}"]`);
const menuItem = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(label));

const mac: Machine = { id: "mac", name: "Studio", online: true, os: "darwin" };
const provider: OffloadProvider = { extension: "example", id: "cloud", name: "Example Cloud", kinds: ["file", "dir", "app"], restore: true };

const movies = (): UsageNode => ({
  id: "/Users/me/Movies",
  name: "Movies",
  path: "/Users/me/Movies",
  display: "~/Movies",
  kind: "dir",
  category: "personal",
  bytes: 60 * GB,
  used_at: NOW_S - 400 * DAYS,
  has_children: true,
  can_trash: true,
  can_offload: true,
  children: [
    { id: "/Users/me/Movies/old.mov", name: "old.mov", path: "/Users/me/Movies/old.mov", display: "~/Movies/old.mov", kind: "file", category: "personal", bytes: 50 * GB, used_at: NOW_S - 400 * DAYS, has_children: false, can_trash: true, can_offload: true },
    { id: "/Users/me/Movies/new.mov", name: "new.mov", path: "/Users/me/Movies/new.mov", display: "~/Movies/new.mov", kind: "file", category: "personal", bytes: 10 * GB, used_at: NOW_S - 2 * DAYS, has_children: false, can_trash: true, can_offload: true },
  ],
});

const overview = (state: "scanning" | "ready" = "ready"): UsageReport => ({
  machine_id: "mac",
  at: NOW_S,
  os: "darwin",
  path: "",
  state,
  partial: false,
  cached: false,
  home: "/Users/me",
  volume: { mount: "/", total_bytes: 245 * GB, used_bytes: 221 * GB, free_bytes: 24 * GB },
  node: {
    id: "group:root",
    name: "",
    kind: "root",
    category: "other",
    bytes: 245 * GB,
    has_children: true,
    children: [
      {
        id: "group:home",
        name: "",
        key: "home",
        kind: "group",
        category: "personal",
        bytes: 120 * GB,
        has_children: true,
        children: [
          movies(),
          { id: "/Users/me/Library/Caches/go-build", name: "go-build", path: "/Users/me/Library/Caches/go-build", display: "~/Library/Caches/go-build", kind: "dir", category: "cache", bytes: 6 * GB, has_children: true, can_trash: true, cache_id: "go-build", cache_in_use: false },
          { id: "/Users/me/Documents", name: "Documents", path: "/Users/me/Documents", display: "~/Documents", kind: "dir", category: "personal", bytes: 54 * GB, has_children: true, can_trash: false, can_offload: false, refusal: "standard_folder" },
        ],
      },
      ...(state === "ready"
        ? [
            {
              id: "group:apps",
              name: "",
              key: "apps",
              kind: "group",
              category: "apps",
              bytes: 101 * GB,
              has_children: true,
              children: [{ id: "/Applications/Example.app", name: "Example", path: "/Applications/Example.app", kind: "app", category: "apps", bytes: 101 * GB, has_children: true, can_trash: false, can_offload: true, refusal: "app_bundle" }],
            } as UsageNode,
          ]
        : []),
      { id: "group:free", name: "", key: "free", kind: "free", category: "free", bytes: 24 * GB, has_children: false },
    ],
  },
});

const inventory: OffloadInventory = {
  state: "ready",
  at: NOW_S,
  total_bytes: 30 * GB,
  items: [{ id: "i1", name: "Trip", kind: "dir", bytes: 30 * GB, origin_path: "/Users/me/Movies/Trip", restorable: true, offloaded_at: NOW_S - 30 * DAYS }],
};

type Call = { method: string; url: string; body?: Record<string, unknown> };
type Handler = (c: Call) => Response | undefined;

function hub(handlers: Handler[]) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      const c = { method, url, body };
      calls.push(c);
      for (const h of handlers) {
        const r = h(c);
        if (r) return Promise.resolve(r);
      }
      return Promise.resolve(new Response("not found", { status: 404 }));
    }),
  );
  return calls;
}

const usage = (reports: UsageReport[]): Handler => {
  const queue = [...reports];
  return (c) => (c.method === "GET" && /^\/api\/v1\/machines\/mac\/storage\/usage\?path=(&|$)/.test(c.url) ? json(queue.length > 1 ? queue.shift() : queue[0]) : undefined);
};
const providers = (list: OffloadProvider[] | null): Handler => (c) => (c.url.startsWith("/api/v1/extensions/-/offload") ? (list ? json({ providers: list }) : new Response("not found", { status: 404 })) : undefined);
const inv: Handler = (c) => (c.url.startsWith("/api/v1/extensions/example/-/offload/cloud/inventory") ? json(inventory) : undefined);
const folder: Handler = (c) => (c.url.startsWith("/api/v1/machines/mac/storage/usage?path=%2F") ? json({ ...overview(), path: "/Users/me/Movies", node: movies() }) : undefined);

function render(el: React.ReactElement) {
  act(() => root.render(el));
}

async function mapReady(handlers: Handler[], focus?: { mode: "reclaim"; seq: number }) {
  const calls = hub(handlers);
  render(<UsageMap machine={mac} pollMs={1} focus={focus} />);
  if (!focus) click(testId("usage-start"));
  await flush();
  return calls;
}

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("UsageMap", () => {
  it("asks for nothing until asked, then polls while the computer scans and fills in", async () => {
    const calls = hub([usage([overview("scanning"), overview("scanning"), overview("ready")]), providers([]), folder]);
    render(<UsageMap machine={mac} pollMs={1} />);
    await flush(2);
    expect(calls).toEqual([]);
    click(testId("usage-start"));
    await flush();
    const asked = calls.filter((c) => /\/storage\/usage\?path=(&|$)/.test(c.url));
    expect(asked.length).toBe(3);
    expect(box("group:apps")).toBeTruthy();
    expect(box("group:free")).toBeTruthy();
  });

  it("zooms into a box, names the trail, and goes up one level on Escape", async () => {
    await mapReady([usage([overview()]), providers([]), folder]);
    click(box("group:home"));
    await flush();
    const crumbs = testId("usage-crumbs")!;
    expect(crumbs.textContent).toContain(t("machines-usagemap.kind_home"));
    expect(box("/Users/me/Movies")).toBeTruthy();
    expect(box("group:apps")).toBeUndefined();
    key(box("/Users/me/Movies"), "Escape");
    await flush(2);
    expect(box("group:apps")).toBeTruthy();
    expect(testId("usage-crumbs")!.textContent).not.toContain(t("machines-usagemap.kind_home"));
  });

  it("opens a folder not measured yet and fills it in", async () => {
    const calls = await mapReady([usage([overview()]), providers([]), folder]);
    click(box("group:home"));
    click(box("/Users/me/Movies"));
    await flush();
    expect(calls.some((c) => c.url.includes("path=%2FUsers%2Fme%2FMovies"))).toBe(true);
    expect(box("/Users/me/Movies/old.mov")).toBeTruthy();
  });

  it("moves between boxes with the arrow keys, one tab stop at a time", async () => {
    await mapReady([usage([overview()]), providers([]), folder]);
    const tabbable = [...document.querySelectorAll<HTMLElement>('[data-usage-side="local"] [data-box]')].filter((b) => b.tabIndex === 0);
    expect(tabbable.length).toBe(1);
    const first = tabbable[0];
    act(() => first.focus());
    key(first, "ArrowRight");
    expect(document.activeElement).not.toBe(first);
    expect((document.activeElement as HTMLElement).dataset.box).toBeTruthy();
  });

  it("selects with Space and shows the what-if numbers in the tray", async () => {
    await mapReady([usage([overview()]), providers([]), folder]);
    const freeBefore = parseFloat(box("group:free")!.style.width);
    key(box("/Users/me/Movies"), " ");
    // the free strip grows by what the selection would return
    expect(parseFloat(box("group:free")!.style.width)).toBeGreaterThan(freeBefore);
    const w = whatIf(overview().volume, [movies()]);
    expect(testId("usage-whatif")!.textContent).toBe(
      t("machines-usagemap.tray_free_after", { free: bytesBin(w.freeAfter), gain: bytesBin(w.freed), before: percent(w.pctBefore), after: percent(w.pctAfter) }),
    );
    expect(testId("usage-selection-rows")!.textContent).toContain("Movies");
    expect(box("/Users/me/Movies")!.dataset.ghost).toBeDefined();
    click(testId("usage-tray-clear"));
    expect(testId("usage-selection")).toBeNull();
  });

  it("moves to the trash, puts it back, then deletes permanently with its own confirmation", async () => {
    const trashResult = { dry_run: false, freed_bytes: 0, pending_bytes: 60 * GB, items: [{ path: "/Users/me/Movies", display: "~/Movies", bytes: 60 * GB, status: "trashed", trash_id: "t1" }] };
    // the node takes a trashed item out of its cached answers itself
    let gone = false;
    const without = (): UsageReport => {
      const r = overview();
      const home = r.node.children![0];
      home.children = home.children!.filter((c) => c.id !== "/Users/me/Movies");
      home.bytes -= 60 * GB;
      return r;
    };
    const calls = await mapReady([
      (c) => (/\/storage\/usage\?path=(&|$)/.test(c.url) ? json(gone ? without() : overview()) : undefined),
      providers([]),
      folder,
      (c) => {
        if (c.method !== "POST" || c.url !== "/api/v1/machines/mac/storage/trash") return undefined;
        gone = true;
        return json(trashResult);
      },
      (c) => {
        if (c.method !== "POST" || c.url !== "/api/v1/machines/mac/storage/trash/undo") return undefined;
        gone = false;
        return json({ restored: [{ path: "/Users/me/Movies" }] });
      },
      (c) => (c.method === "POST" && c.url === "/api/v1/machines/mac/storage/trash/purge" ? json({ freed_bytes: 60 * GB, available_after: 84 * GB, items: [{ trash_id: "t1", status: "purged" }] }) : undefined),
    ]);
    key(box("/Users/me/Movies"), "Delete");
    expect(testId("usage-trash-list")!.textContent).toContain("~/Movies");
    expect(document.body.textContent).toContain(t("machines-usagemap.trash_confirm_note", { size: bytesBin(60 * GB) }));
    click(testId("usage-trash-confirm"));
    await flush();
    expect(calls.find((c) => c.url.endsWith("/storage/trash"))!.body).toEqual({ paths: ["/Users/me/Movies"], confirm: true });
    expect(testId("usage-notice")!.textContent).toContain(t("machines-usagemap.trash_pending", { size: bytesBin(60 * GB) }));
    expect(box("/Users/me/Movies")).toBeUndefined();

    click(testId("usage-undo"));
    await flush();
    expect(calls.find((c) => c.url.endsWith("/trash/undo"))!.body).toEqual({ trash_ids: ["t1"] });
    expect(testId("usage-notice")!.textContent).toContain(t("machines-usagemap.trash_undone", { count: 1 }));

    key(box("/Users/me/Movies"), "Delete");
    click(testId("usage-trash-confirm"));
    await flush();
    click(testId("usage-purge"));
    expect(document.body.textContent).toContain(t("machines-usagemap.trash_purge_title"));
    click(testId("usage-purge-confirm"));
    await flush();
    expect(calls.find((c) => c.url.endsWith("/trash/purge"))!.body).toEqual({ trash_ids: ["t1"], confirm: true });
    expect(testId("usage-notice")!.textContent).toContain(t("machines-usagemap.trash_purged", { size: bytesBin(60 * GB) }));
  });

  it("offers Clean cache, not Trash, for a catalog cache, and cleans it with the existing call", async () => {
    const calls = await mapReady([usage([overview()]), providers([]), folder, (c) => (c.url === "/api/v1/machines/mac/cleanup" ? json({ freed_bytes: 6 * GB, items: [{ id: "go-build", bytes: 6 * GB, status: "in_use" }] }) : undefined)]);
    contextMenu(box("/Users/me/Library/Caches/go-build"));
    expect(menuItem(t("machines-usagemap.menu_trash"))).toBeUndefined();
    click(menuItem(t("machines-usagemap.menu_clean")));
    expect(document.body.textContent).toContain(t("machines-alerts.clean_confirm_title"));
    expect(calls.filter(c => c.url.endsWith("/cleanup"))).toHaveLength(0);
    click(testId("usage-clean-confirm"));
    await flush();
    expect(testId("usage-notice")!.textContent).toContain(t("machines-alerts.status_in_use"));
    expect(calls.find((c) => c.url.endsWith("/cleanup"))!.body).toEqual({ ids: ["go-build"] });
  });

  it("offloads after one confirmation when the tool is there", async () => {
    const calls = await mapReady([
      usage([overview()]),
      providers([provider]),
      inv,
      folder,
      (c) => (c.method === "POST" && c.url.endsWith("/offload/cloud/run") ? json({ job: "j1" }, 202) : undefined),
      (c) => (c.url.startsWith("/api/v1/extensions/example/-/offload/cloud/jobs/j1") ? json({ state: "done", done_bytes: 60 * GB, total_bytes: 60 * GB, freed_bytes: 60 * GB, items: [] }) : undefined),
    ]);
    key(box("/Users/me/Movies"), " ");
    click(testId("usage-tray-offload"));
    expect(document.body.textContent).toContain(t("machines-usagemap.offload_confirm_title", { provider: "Example Cloud" }));
    click(testId("usage-offload-confirm"));
    await flush();
    const runs = calls.filter((c) => c.url.endsWith("/run"));
    expect(runs.map((r) => r.body)).toEqual([{ machine: "mac", action: "offload", paths: ["/Users/me/Movies"], confirm: true }]);
    expect(testId("usage-job")!.dataset.state).toBe("done");
    expect(testId("usage-job")!.textContent).toContain(t("machines-usagemap.offload_job_done", { size: bytesBin(60 * GB) }));
  });

  it("asks a second time to install the tool, naming it, the computer and where it comes from", async () => {
    let installed = false;
    const calls = await mapReady([
      usage([overview()]),
      providers([provider]),
      inv,
      folder,
      (c) => {
        if (c.method !== "POST" || !c.url.endsWith("/offload/cloud/run")) return undefined;
        if (c.body?.install) {
          installed = true;
          return json({ job: "j2" }, 202);
        }
        return json({ error: "needs its tool", code: "tool_install_required", tool: { name: "example-cli", title: "Example CLI", installed: false, source: "Downloaded from the provider, installed in ~/.local/bin." } }, 409);
      },
      (c) => (c.url.includes("/jobs/j2") ? json({ state: "running", phase: "install", done_bytes: 0, total_bytes: 60 * GB, items: [] }) : undefined),
    ]);
    contextMenu(box("/Users/me/Movies"));
    click(menuItem(t("machines-usagemap.menu_offload", { provider: "Example Cloud" })));
    click(testId("usage-offload-confirm"));
    await flush();
    expect(installed).toBe(false);
    expect(document.body.textContent).toContain(t("machines-usagemap.offload_install_confirm_title", { tool: "Example CLI" }));
    expect(document.body.textContent).toContain(t("machines-usagemap.offload_install_confirm_body", { provider: "Example Cloud", tool: "Example CLI", machine: "Studio" }));
    expect(testId("usage-install-source")!.textContent).toBe("Downloaded from the provider, installed in ~/.local/bin.");
    click(testId("usage-install-confirm"));
    await flush();
    const runs = calls.filter((c) => c.url.endsWith("/run")).map((r) => r.body);
    expect(runs[1]).toEqual({ machine: "mac", action: "offload", paths: ["/Users/me/Movies"], install: true, confirm: true });
    expect(testId("usage-job")!.textContent).toContain(t("machines-usagemap.offload_phase_install"));
  });

  it("draws what is offloaded on the other side, links it to its origin and restores it", async () => {
    const calls = await mapReady([
      usage([overview()]),
      providers([provider]),
      inv,
      folder,
      (c) => (c.method === "POST" && c.url.endsWith("/offload/cloud/run") ? json({ job: "r1" }, 202) : undefined),
      (c) => (c.url.includes("/jobs/r1") ? json({ state: "done", done_bytes: 30 * GB, total_bytes: 30 * GB, items: [] }) : undefined),
    ]);
    const cloudBox = [...document.querySelectorAll<HTMLElement>('[data-usage-side="cloud"] [data-box]')].find((b) => b.dataset.box?.endsWith("i1"));
    expect(cloudBox).toBeTruthy();
    // the badge on the folder the item came from
    expect(box("/Users/me/Movies")!.getAttribute("aria-label")).toContain(t("machines-usagemap.cloud_badge", { count: 1 }));
    act(() => void cloudBox!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    act(() => cloudBox!.focus());
    expect(testId("usage-ribbons")).toBeTruthy();
    contextMenu(cloudBox);
    click(menuItem(t("machines-usagemap.menu_restore")));
    expect(testId("usage-restore-list")!.textContent).toContain("Trip");
    click(testId("usage-restore-confirm"));
    await flush();
    expect(calls.find((c) => c.url.endsWith("/run"))!.body).toEqual({ machine: "mac", action: "restore", items: ["i1"], confirm: true });
    expect(testId("usage-job")!.textContent).toContain(t("machines-usagemap.offload_job_restored"));
  });

  it("shows the quiet empty state and no Offload without a provider", async () => {
    await mapReady([usage([overview()]), providers(null), folder]);
    expect(testId("usage-cloud-empty")!.textContent).toContain(t("machines-usagemap.cloud_empty"));
    expect(testId("usage-cloud-settings")).toBeTruthy();
    contextMenu(box("/Users/me/Movies"));
    expect(document.querySelectorAll('[role="menuitem"]').length).toBeGreaterThan(0);
    const offloadWords = t("machines-usagemap.menu_offload", { provider: "§" }).split("§")[0].trim();
    expect([...document.querySelectorAll('[role="menuitem"]')].some((b) => b.textContent?.includes(offloadWords))).toBe(false);
  });

  it("says when the computer or the hub is too old", async () => {
    hub([(c) => (c.url.includes("/storage/usage") ? json({ error: "old", code: "node_outdated" }, 409) : undefined), providers([])]);
    render(<UsageMap machine={mac} pollMs={1} />);
    click(testId("usage-start"));
    await flush();
    expect(testId("usage-error")!.dataset.kind).toBe("node_outdated");
  });

  it("starts at once in reclaim mode, marks the suggestions and selects one from its chip", async () => {
    const calls = await mapReady([usage([overview()]), providers([provider]), inv, folder], { mode: "reclaim", seq: 1 });
    expect(calls.some((c) => c.url.includes("/storage/usage"))).toBe(true);
    const reclaim = testId("usage-reclaim")!;
    expect(reclaim.textContent).toContain(bytesBin(24 * GB));
    const chips = [...reclaim.querySelectorAll<HTMLElement>("[data-suggestion]")];
    expect(chips.map((c) => c.dataset.suggestion)).toEqual(["/Users/me/Movies", "/Users/me/Library/Caches/go-build"]);
    expect(box("/Users/me/Movies")!.dataset.suggested).toBeDefined();
    click(chips[0]);
    expect(testId("usage-selection-rows")!.textContent).toContain("Movies");
  });

  it("drops late trash settlement from a previous machine and keeps the new machine clean", async () => {
    const mac2: Machine = { id: "mac2", name: "Mini", online: true, os: "darwin" };
    let resolveTrash!: (resp: Response) => void;
    const mac2Overview = (): UsageReport => ({ ...overview(), machine_id: "mac2" });
    const calls: Call[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = (init?.method ?? "GET").toUpperCase();
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        calls.push({ method, url, body });
        if (method === "GET" && /^\/api\/v1\/machines\/mac\/storage\/usage\?path=(&|$)/.test(url)) return Promise.resolve(json(overview()));
        if (method === "GET" && /^\/api\/v1\/machines\/mac2\/storage\/usage\?path=(&|$)/.test(url)) return Promise.resolve(json(mac2Overview()));
        if (url.startsWith("/api/v1/extensions/-/offload")) return Promise.resolve(json({ providers: [] }));
        if (method === "POST" && url === "/api/v1/machines/mac/storage/trash") {
          return new Promise<Response>((resolve) => {
            resolveTrash = resolve;
          });
        }
        return Promise.resolve(new Response("not found", { status: 404 }));
      }),
    );

    render(<UsageMap machine={mac} pollMs={1} />);
    click(testId("usage-start"));
    await flush();

    key(box("/Users/me/Movies"), "Delete");
    click(testId("usage-trash-confirm"));
    await flush(2);
    expect(resolveTrash).toBeTypeOf("function");

    // Switch to mac2 while mac's trash POST is still in flight.
    render(<UsageMap machine={mac2} pollMs={1} />);
    click(testId("usage-start"));
    await flush();
    expect(box("/Users/me/Movies")).toBeTruthy();

    // Late trash response from mac must not attach mac's trash banner or remove mac2's files.
    act(() => {
      resolveTrash(
        json({
          dry_run: false,
          freed_bytes: 0,
          pending_bytes: 60 * GB,
          items: [{ path: "/Users/me/Movies", display: "~/Movies", bytes: 60 * GB, status: "trashed", trash_id: "t-mac1" }],
        }),
      );
    });
    await flush();

    expect(testId("usage-notice")).toBeNull();
    expect(box("/Users/me/Movies")).toBeTruthy();
    expect(calls.some((c) => c.url.includes("/machines/mac2/storage/trash"))).toBe(false);
  });

  it("drops late offload run responses after switching machines and never polls the old job on the new machine", async () => {
    const mac2: Machine = { id: "mac2", name: "Mini", online: true, os: "darwin" };
    let resolveRun!: (resp: Response) => void;
    const calls: Call[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = (init?.method ?? "GET").toUpperCase();
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        calls.push({ method, url, body });
        if (method === "GET" && /^\/api\/v1\/machines\/mac\/storage\/usage\?path=(&|$)/.test(url)) return Promise.resolve(json(overview()));
        if (method === "GET" && /^\/api\/v1\/machines\/mac2\/storage\/usage\?path=(&|$)/.test(url)) return Promise.resolve(json({ ...overview(), machine_id: "mac2" }));
        if (url.startsWith("/api/v1/extensions/-/offload")) return Promise.resolve(json({ providers: [provider] }));
        if (url.startsWith("/api/v1/extensions/example/-/offload/cloud/inventory")) return Promise.resolve(json(inventory));
        if (method === "POST" && url.endsWith("/offload/cloud/run")) {
          return new Promise<Response>((resolve) => {
            resolveRun = resolve;
          });
        }
        return Promise.resolve(new Response("not found", { status: 404 }));
      }),
    );

    render(<UsageMap machine={mac} pollMs={1} />);
    click(testId("usage-start"));
    await flush();

    key(box("/Users/me/Movies"), " ");
    click(testId("usage-tray-offload"));
    click(testId("usage-offload-confirm"));
    await flush(2);
    expect(resolveRun).toBeTypeOf("function");

    render(<UsageMap machine={mac2} pollMs={1} />);
    click(testId("usage-start"));
    await flush();

    act(() => resolveRun(json({ job: "j-mac1" }, 202)));
    await flush();

    expect(testId("usage-job")).toBeNull();
    expect(calls.some((c) => c.url.includes("/jobs/j-mac1"))).toBe(false);
  });

  it("closes open context menus when switching machines", async () => {
    const mac2: Machine = { id: "mac2", name: "Mini", online: true, os: "darwin" };
    await mapReady([usage([overview()]), providers([]), folder]);
    contextMenu(box("/Users/me/Movies"));
    expect(document.querySelectorAll('[role="menuitem"]').length).toBeGreaterThan(0);

    render(<UsageMap machine={mac2} pollMs={1} />);
    await flush(2);
    expect(document.querySelectorAll('[role="menuitem"]')).toHaveLength(0);
  });

  it("prevents duplicate destructive trash and purge requests on rapid double-click before re-render", async () => {
    let resolveTrash!: (resp: Response) => void;
    let resolvePurge!: (resp: Response) => void;
    let trashCount = 0;
    let purgeCount = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = (init?.method ?? "GET").toUpperCase();
        if (method === "GET" && /^\/api\/v1\/machines\/mac\/storage\/usage\?path=(&|$)/.test(url)) return Promise.resolve(json(overview()));
        if (url.startsWith("/api/v1/extensions/-/offload")) return Promise.resolve(json({ providers: [] }));
        if (method === "POST" && url === "/api/v1/machines/mac/storage/trash") {
          trashCount++;
          return new Promise<Response>((resolve) => {
            resolveTrash = resolve;
          });
        }
        if (method === "POST" && url === "/api/v1/machines/mac/storage/trash/purge") {
          purgeCount++;
          return new Promise<Response>((resolve) => {
            resolvePurge = resolve;
          });
        }
        return Promise.resolve(new Response("not found", { status: 404 }));
      }),
    );

    render(<UsageMap machine={mac} pollMs={1} />);
    click(testId("usage-start"));
    await flush();

    key(box("/Users/me/Movies"), "Delete");
    const trashBtn = testId("usage-trash-confirm") as HTMLButtonElement;
    act(() => {
      trashBtn.click();
      trashBtn.click();
    });
    expect(trashCount).toBe(1);

    act(() => {
      resolveTrash(
        json({
          dry_run: false,
          freed_bytes: 0,
          pending_bytes: 60 * GB,
          items: [{ path: "/Users/me/Movies", display: "~/Movies", bytes: 60 * GB, status: "trashed", trash_id: "t1" }],
        }),
      );
    });
    await flush();

    click(testId("usage-purge"));
    const purgeBtn = testId("usage-purge-confirm") as HTMLButtonElement;
    act(() => {
      purgeBtn.click();
      purgeBtn.click();
    });
    expect(purgeCount).toBe(1);

    act(() => {
      resolvePurge(json({ freed_bytes: 60 * GB, available_after: 84 * GB, items: [{ trash_id: "t1", status: "purged" }] }));
    });
    await flush();
  });

  it("preserves scope, sequence, and busy invariants across seeded machine switches, overlapping polls, duplicate submits, and late settlements", { timeout: 20_000 }, async () => {
    const mulberry32 = (seed: number) => {
      let state = seed >>> 0;
      return () => {
        state = (state + 0x6d2b79f5) >>> 0;
        let value = state;
        value = Math.imul(value ^ (value >>> 15), value | 1);
        value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
        return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
      };
    };

    const tick = async (n = 2) => {
      for (let i = 0; i < n; i++) {
        await act(async () => {
          await new Promise((r) => setTimeout(r, 0));
        });
      }
    };

    const machines: Machine[] = [
      { id: "mac-a", name: "Alpha", online: true, os: "darwin" },
      { id: "mac-b", name: "Beta", online: true, os: "darwin" },
      { id: "mac-c", name: "Gamma", online: true, os: "darwin" },
    ];
    const machineMap = new Map(machines.map((m) => [m.id, m]));

    const makeReport = (mid: string, version: number): UsageReport => ({
      machine_id: mid,
      at: NOW_S + version,
      os: "darwin",
      path: "",
      state: "ready",
      partial: false,
      cached: false,
      home: `/Users/${mid}`,
      volume: { mount: "/", total_bytes: 245 * GB, used_bytes: 221 * GB, free_bytes: 24 * GB },
      node: {
        id: "group:root",
        name: "",
        kind: "root",
        category: "other",
        bytes: 245 * GB,
        has_children: true,
        children: [
          {
            id: "group:home",
            name: "",
            key: "home",
            kind: "group",
            category: "personal",
            bytes: 120 * GB,
            has_children: true,
            children: [
              {
                id: `/Users/${mid}/Movies-v${version}`,
                name: `Movies-${mid}-v${version}`,
                path: `/Users/${mid}/Movies-v${version}`,
                display: `~/Movies-${mid}-v${version}`,
                kind: "dir",
                category: "personal",
                bytes: 60 * GB,
                used_at: NOW_S - 400 * DAYS,
                has_children: false,
                can_trash: true,
                can_offload: true,
              },
              {
                id: `/Users/${mid}/Caches/go-build`,
                name: `go-build-${mid}`,
                path: `/Users/${mid}/Caches/go-build`,
                display: `~/Caches/go-build`,
                kind: "dir",
                category: "cache",
                bytes: 6 * GB,
                has_children: false,
                can_trash: true,
                cache_id: "go-build",
                cache_in_use: false,
              },
            ],
          },
          { id: "group:free", name: "", key: "free", kind: "free", category: "free", bytes: 24 * GB, has_children: false },
        ],
      },
    });

    const makeInventory = (mid: string, version: number): OffloadInventory => ({
      state: "ready",
      at: NOW_S + version,
      total_bytes: 30 * GB,
      items: [
        {
          id: `${mid}-inv-v${version}`,
          name: `Trip-${mid}-v${version}`,
          kind: "dir",
          bytes: 30 * GB,
          origin_path: `/Users/${mid}/Movies-v1/Trip`,
          restorable: true,
          offloaded_at: NOW_S - 30 * DAYS,
        },
      ],
    });

    type PendingKind = "overview" | "providers" | "inventory" | "trash" | "offload" | "job";
    interface PendingReq {
      id: number;
      kind: PendingKind;
      machineId: string;
      epoch: number;
      version: number;
      path?: string;
      jobId?: string;
      resolve: (resp: Response) => void;
      reject: (err: unknown) => void;
    }

    const hits = {
      machineSwitchWhileMutationPending: 0,
      abaMachineSwitch: 0,
      lateStaleEpochMutationSettle: 0,
      staleFinallyWhileNewEpochBusy: 0,
      duplicateSubmitBlocked: 0,
      overlappingOverviewOutOfOrder: 0,
      overlappingInventoryOutOfOrder: 0,
      lateStaleJobSettle: 0,
      menuClosedOnSwitch: 0,
    };

    for (let seed = 1; seed <= 24; seed++) {
      const rng = mulberry32(seed * 2654435761);
      const pending: PendingReq[] = [];
      let nextReqId = 1;
      let currentMid = machines[seed % machines.length]!.id;
      let prevMid = "";
      let currentEpoch = 1;
      let overviewSeqByEpoch = 0;
      let inventorySeqByEpoch = 0;
      let highestAppliedOverviewVer = 0;
      let highestAppliedInventoryVer = 0;
      let currentEpochMutationInFlight: PendingReq | null = null;
      let trashPostCountInEpoch = 0;
      let offloadPostCountInEpoch = 0;
      let activeJobId: string | null = null;

      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input);
          const method = (init?.method ?? "GET").toUpperCase();
          const body = typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : undefined;

          const enqueue = (req: Omit<PendingReq, "id" | "resolve" | "reject">) =>
            new Promise<Response>((resolve, reject) => {
              pending.push({ ...req, id: nextReqId++, resolve, reject });
            });

          const usageMatch = url.match(/^\/api\/v1\/machines\/([^/]+)\/storage\/usage\?path=(.*)$/);
          if (method === "GET" && usageMatch) {
            const reqMid = decodeURIComponent(usageMatch[1]!);
            const ver = reqMid === currentMid ? ++overviewSeqByEpoch : 99;
            return enqueue({ kind: "overview", machineId: reqMid, epoch: currentEpoch, version: ver });
          }

          const provMatch = url.match(/^\/api\/v1\/extensions\/-\/offload\?machine=([^&]+)/);
          if (method === "GET" && provMatch) {
            const reqMid = decodeURIComponent(provMatch[1]!);
            return enqueue({ kind: "providers", machineId: reqMid, epoch: currentEpoch, version: 1 });
          }

          const invMatch = url.match(/^\/api\/v1\/extensions\/example\/-\/offload\/cloud\/inventory\?machine=([^&]+)/);
          if (method === "GET" && invMatch) {
            const reqMid = decodeURIComponent(invMatch[1]!);
            const ver = reqMid === currentMid ? ++inventorySeqByEpoch : 99;
            return enqueue({ kind: "inventory", machineId: reqMid, epoch: currentEpoch, version: ver });
          }

          const trashMatch = url.match(/^\/api\/v1\/machines\/([^/]+)\/storage\/trash$/);
          if (method === "POST" && trashMatch) {
            const reqMid = decodeURIComponent(trashMatch[1]!);
            const paths = Array.isArray(body?.paths) ? (body.paths as string[]) : [];
            if (reqMid === currentMid) trashPostCountInEpoch++;
            return enqueue({ kind: "trash", machineId: reqMid, epoch: currentEpoch, version: trashPostCountInEpoch, path: paths[0] });
          }

          if (method === "POST" && url.endsWith("/offload/cloud/run")) {
            const reqMid = String(body?.machine ?? "");
            if (reqMid === currentMid) offloadPostCountInEpoch++;
            return enqueue({
              kind: "offload",
              machineId: reqMid,
              epoch: currentEpoch,
              version: offloadPostCountInEpoch,
              jobId: `job-${reqMid}-e${currentEpoch}-${offloadPostCountInEpoch}`,
            });
          }

          const jobMatch = url.match(/^\/api\/v1\/extensions\/example\/-\/offload\/cloud\/jobs\/([^?]+)\?machine=([^&]+)/);
          if (method === "GET" && jobMatch) {
            const reqJobId = decodeURIComponent(jobMatch[1]!);
            const reqMid = decodeURIComponent(jobMatch[2]!);
            return enqueue({ kind: "job", machineId: reqMid, epoch: currentEpoch, version: 1, jobId: reqJobId });
          }

          return Promise.resolve(new Response("not found", { status: 404 }));
        }),
      );

      const assertInvariants = (stepLabel: string) => {
        const localBoxes = [...document.querySelectorAll<HTMLElement>('[data-usage-side="local"] [data-box]')].map((el) => el.dataset.box ?? "");
        const cloudBoxes = [...document.querySelectorAll<HTMLElement>('[data-usage-side="cloud"] [data-box]')].map((el) => el.dataset.box ?? "");

        for (const id of localBoxes) {
          if (id.startsWith("/Users/")) {
            expect(id, `seed=${seed} ${stepLabel}: stale local box ${id} on ${currentMid}`).toContain(`/Users/${currentMid}/`);
            const m = id.match(/Movies-v(\d+)$/);
            if (m) {
              const ver = Number(m[1]);
              expect(ver, `seed=${seed} ${stepLabel}: overview regressed from v${highestAppliedOverviewVer} to v${ver}`).toBeGreaterThanOrEqual(
                highestAppliedOverviewVer,
              );
              highestAppliedOverviewVer = Math.max(highestAppliedOverviewVer, ver);
            }
          }
        }

        for (const id of cloudBoxes) {
          const m = id.match(/^(?:cloud:)?example\/cloud\u0001(.+)-inv-v(\d+)$/);
          if (m) {
            expect(m[1], `seed=${seed} ${stepLabel}: stale cloud item ${id} on ${currentMid}`).toBe(currentMid);
            const ver = Number(m[2]);
            expect(ver, `seed=${seed} ${stepLabel}: inventory regressed from v${highestAppliedInventoryVer} to v${ver}`).toBeGreaterThanOrEqual(
              highestAppliedInventoryVer,
            );
            highestAppliedInventoryVer = Math.max(highestAppliedInventoryVer, ver);
          }
        }

        const noticeText = testId("usage-notice")?.textContent ?? "";
        for (const other of machines) {
          if (other.id !== currentMid) {
            expect(noticeText, `seed=${seed} ${stepLabel}: foreign machine notice leaked`).not.toContain(other.name);
          }
        }

        const jobEl = testId("usage-job");
        if (!activeJobId) {
          expect(jobEl, `seed=${seed} ${stepLabel}: unexpected stale job banner`).toBeNull();
        }
      };

      const settleReq = async (idx: number, fail: boolean) => {
        const [req] = pending.splice(idx, 1);
        if (!req) return;
        const staleEpoch = req.epoch !== currentEpoch;
        const isCurrentLatestOverview =
          !staleEpoch && req.kind === "overview" && req.version === overviewSeqByEpoch;
        const isCurrentLatestInventory =
          !staleEpoch && req.kind === "inventory" && req.version === inventorySeqByEpoch;

        if (staleEpoch && (req.kind === "trash" || req.kind === "offload")) {
          hits.lateStaleEpochMutationSettle++;
          if (currentEpochMutationInFlight) hits.staleFinallyWhileNewEpochBusy++;
        }
        if (staleEpoch && req.kind === "job") {
          hits.lateStaleJobSettle++;
        }
        if (!staleEpoch && req.kind === "overview" && req.version < highestAppliedOverviewVer) {
          hits.overlappingOverviewOutOfOrder++;
        }
        if (!staleEpoch && req.kind === "inventory" && req.version < highestAppliedInventoryVer) {
          hits.overlappingInventoryOutOfOrder++;
        }

        act(() => {
          if (fail) {
            req.resolve(json({ error: `boom-${req.machineId}-e${req.epoch}` }, 500));
            return;
          }
          if (req.kind === "overview") {
            req.resolve(json(makeReport(req.machineId, req.version)));
          } else if (req.kind === "providers") {
            req.resolve(json({ providers: [provider] }));
          } else if (req.kind === "inventory") {
            req.resolve(json(makeInventory(req.machineId, req.version)));
          } else if (req.kind === "trash") {
            req.resolve(
              json({
                dry_run: false,
                freed_bytes: 0,
                pending_bytes: 60 * GB,
                items: [
                  {
                    path: req.path ?? `/Users/${req.machineId}/Movies-v1`,
                    display: `~/Movies-${req.machineId}`,
                    bytes: 60 * GB,
                    status: "trashed",
                    trash_id: `t-${req.machineId}-e${req.epoch}`,
                  },
                ],
              }),
            );
          } else if (req.kind === "offload") {
            req.resolve(json({ job: req.jobId! }, 202));
          } else if (req.kind === "job") {
            req.resolve(json({ state: "done", done_bytes: 60 * GB, total_bytes: 60 * GB, freed_bytes: 60 * GB, items: [] }));
          }
        });
        await tick(3);

        if (!staleEpoch && req === currentEpochMutationInFlight) {
          if (!fail && req.kind === "offload") {
            activeJobId = req.jobId ?? null;
          }
          currentEpochMutationInFlight = null;
        }
        if (!fail && isCurrentLatestOverview) {
          highestAppliedOverviewVer = Math.max(highestAppliedOverviewVer, req.version);
        }
        if (!fail && isCurrentLatestInventory) {
          highestAppliedInventoryVer = Math.max(highestAppliedInventoryVer, req.version);
        }

        // If a stale mutation just settled while a current-epoch mutation is STILL pending,
        // verify the current-epoch busy guard was NOT cleared by the stale finally block.
        if (staleEpoch && (req.kind === "trash" || req.kind === "offload") && currentEpochMutationInFlight) {
          const confirmBtn =
            (testId("usage-trash-confirm") as HTMLButtonElement | null) ??
            (testId("usage-offload-confirm") as HTMLButtonElement | null);
          if (confirmBtn) {
            const beforeTrash = trashPostCountInEpoch;
            const beforeOffload = offloadPostCountInEpoch;
            act(() => {
              confirmBtn.click();
            });
            await tick(1);
            expect(trashPostCountInEpoch).toBe(beforeTrash);
            expect(offloadPostCountInEpoch).toBe(beforeOffload);
            hits.duplicateSubmitBlocked++;
          }
        }

        assertInvariants(`after-settle-${req.kind}-id${req.id}`);
      };

      const switchMachine = async (targetId: string) => {
        const hadMenu = document.querySelectorAll('[role="menuitem"]').length > 0;
        if (currentEpochMutationInFlight) hits.machineSwitchWhileMutationPending++;
        if (targetId === prevMid) hits.abaMachineSwitch++;
        prevMid = currentMid;
        currentMid = targetId;
        currentEpoch++;
        overviewSeqByEpoch = 0;
        inventorySeqByEpoch = 0;
        highestAppliedOverviewVer = 0;
        highestAppliedInventoryVer = 0;
        currentEpochMutationInFlight = null;
        trashPostCountInEpoch = 0;
        offloadPostCountInEpoch = 0;
        activeJobId = null;

        render(<UsageMap machine={machineMap.get(currentMid)!} pollMs={1} />);
        await tick(2);

        if (hadMenu) {
          expect(document.querySelectorAll('[role="menuitem"]')).toHaveLength(0);
          hits.menuClosedOnSwitch++;
        }
        expect(testId("usage-notice")).toBeNull();
        expect(testId("usage-job")).toBeNull();
        assertInvariants(`after-switch-${currentMid}`);
      };

      const ensureLoadedCurrent = async () => {
        if (testId("usage-start")) {
          click(testId("usage-start"));
          await tick(2);
        }
        // Resolve latest providers & overview for current epoch if no movies box yet
        const ovIdx = pending.findIndex((p) => p.epoch === currentEpoch && p.kind === "overview");
        if (ovIdx >= 0 && ![...document.querySelectorAll<HTMLElement>("[data-box]")].some((b) => b.dataset.box?.includes("Movies-v"))) {
          await settleReq(ovIdx, false);
        }
        const prIdx = pending.findIndex((p) => p.epoch === currentEpoch && p.kind === "providers");
        if (prIdx >= 0) {
          await settleReq(prIdx, false);
        }
      };

      // Mount initial machine and start
      render(<UsageMap machine={machineMap.get(currentMid)!} pollMs={1} />);
      await ensureLoadedCurrent();

      // Run 16 bounded randomized interleaving steps per seed
      for (let step = 0; step < 16; step++) {
        const roll = rng();

        const hasCurrentPendingOverview = pending.some((r) => r.epoch === currentEpoch && r.kind === "overview");
        const hasCurrentPendingInventory = pending.some((r) => r.epoch === currentEpoch && r.kind === "inventory");
        const hasCurrentPendingJob = pending.some((r) => r.epoch === currentEpoch && r.kind === "job");

        if (hasCurrentPendingJob && rng() < 0.6) {
          // Switch machines while a job poll is pending so late stale job settlement is exercised.
          const others = machines.map((m) => m.id).filter((id) => id !== currentMid);
          await switchMachine(others[Math.floor(rng() * others.length)]!);
        } else if (
          ((hasCurrentPendingOverview && rng() < 0.85) || (hasCurrentPendingInventory && roll < 0.55)) &&
          testId("usage-rescan") &&
          !(testId("usage-rescan") as HTMLButtonElement).disabled
        ) {
          // Overlapping poll: a refreshAfter overview or initial inventory is in flight while Rescan is enabled.
          // Click Rescan to start a newer overlapping request, then settle NEWER before OLDER.
          click(testId("usage-rescan"));
          await tick(2);
          const curOverviews = pending
            .map((req, idx) => ({ req, idx }))
            .filter((x) => x.req.epoch === currentEpoch && x.req.kind === "overview")
            .sort((a, b) => b.req.version - a.req.version);
          if (curOverviews.length >= 2) {
            await settleReq(curOverviews[0]!.idx, false);
            const olderIdx = pending.findIndex(
              (r) => r.epoch === currentEpoch && r.kind === "overview" && r.version < highestAppliedOverviewVer,
            );
            if (olderIdx >= 0) await settleReq(olderIdx, false);
          }
          const curInvs = pending
            .map((req, idx) => ({ req, idx }))
            .filter((x) => x.req.epoch === currentEpoch && x.req.kind === "inventory")
            .sort((a, b) => b.req.version - a.req.version);
          if (curInvs.length >= 2) {
            await settleReq(curInvs[0]!.idx, false);
            const olderInvIdx = pending.findIndex(
              (r) => r.epoch === currentEpoch && r.kind === "inventory" && r.version < highestAppliedInventoryVer,
            );
            if (olderInvIdx >= 0) await settleReq(olderInvIdx, false);
          }
        } else if (roll < 0.45) {
          // Trigger trash or offload mutation with synchronous duplicate click
          await ensureLoadedCurrent();
          const movieBox = [...document.querySelectorAll<HTMLElement>('[data-usage-side="local"] [data-box]')].find((b) =>
            b.dataset.box?.includes(`/Users/${currentMid}/Movies-v`),
          );
          if (movieBox && !currentEpochMutationInFlight) {
            if (rng() < 0.55) {
              key(movieBox, "Delete");
              await tick(1);
              const btn = testId("usage-trash-confirm") as HTMLButtonElement | null;
              if (btn) {
                const before = trashPostCountInEpoch;
                act(() => {
                  btn.click();
                  btn.click();
                });
                await tick(1);
                expect(trashPostCountInEpoch).toBe(before + 1);
                hits.duplicateSubmitBlocked++;
                currentEpochMutationInFlight =
                  [...pending].reverse().find((r) => r.epoch === currentEpoch && r.kind === "trash") ?? null;
              }
            } else {
              contextMenu(movieBox);
              await tick(1);
              const offloadItem = menuItem(t("machines-usagemap.menu_offload", { provider: "Example Cloud" }));
              if (offloadItem && !offloadItem.disabled) {
                click(offloadItem);
                await tick(1);
                const btn = testId("usage-offload-confirm") as HTMLButtonElement | null;
                if (btn) {
                  const before = offloadPostCountInEpoch;
                  act(() => {
                    btn.click();
                    btn.click();
                  });
                  await tick(1);
                  expect(offloadPostCountInEpoch).toBe(before + 1);
                  hits.duplicateSubmitBlocked++;
                  currentEpochMutationInFlight =
                    [...pending].reverse().find((r) => r.epoch === currentEpoch && r.kind === "offload") ?? null;
                }
              }
            }
          }
        } else if (roll < 0.68) {
          // Open context menu occasionally before switching machines
          const movieBox = [...document.querySelectorAll<HTMLElement>('[data-usage-side="local"] [data-box]')].find((b) =>
            b.dataset.box?.includes(`/Users/${currentMid}/Movies-v`),
          );
          if (movieBox && !testId("usage-trash-confirm") && !testId("usage-offload-confirm") && rng() < 0.5) {
            contextMenu(movieBox);
            await tick(1);
          }
          // Switch to another machine (bias toward ABA back to prevMid half the time)
          const others = machines.map((m) => m.id).filter((id) => id !== currentMid);
          const nextId = prevMid && prevMid !== currentMid && rng() < 0.5 ? prevMid : others[Math.floor(rng() * others.length)]!;
          await switchMachine(nextId);
        } else if (pending.length > 0) {
          // Settle a random pending request (favoring stale-epoch requests when present so late settlements are thoroughly explored)
          const staleIndices = pending.map((r, i) => (r.epoch !== currentEpoch ? i : -1)).filter((i) => i >= 0);
          const pickIdx =
            staleIndices.length > 0 && rng() < 0.65
              ? staleIndices[Math.floor(rng() * staleIndices.length)]!
              : Math.floor(rng() * pending.length);
          await settleReq(pickIdx, rng() < 0.2);
        } else {
          await ensureLoadedCurrent();
        }
      }

      // Drain remaining pending settlements in random order and verify no corruption on the active machine
      while (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        await settleReq(idx, rng() < 0.25);
      }

      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(hits.machineSwitchWhileMutationPending).toBeGreaterThanOrEqual(5);
    expect(hits.abaMachineSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.lateStaleEpochMutationSettle).toBeGreaterThanOrEqual(5);
    expect(hits.staleFinallyWhileNewEpochBusy).toBeGreaterThanOrEqual(2);
    expect(hits.duplicateSubmitBlocked).toBeGreaterThanOrEqual(5);
    expect(hits.overlappingOverviewOutOfOrder).toBeGreaterThanOrEqual(4);
    expect(hits.overlappingInventoryOutOfOrder).toBeGreaterThanOrEqual(4);
    expect(hits.lateStaleJobSettle).toBeGreaterThanOrEqual(1);
    expect(hits.menuClosedOnSwitch).toBeGreaterThanOrEqual(3);
  });
});

describe("the map's menu rules", () => {
  const h = { zoom() {}, toggle() {}, trash() {}, offload() {}, clean() {}, copy() {}, restore() {}, showOffloaded() {} };
  const node = (extra: Partial<UsageNode>): UsageNode => ({ id: "/u/x", name: "x", path: "/u/x", kind: "dir", category: "personal", bytes: GB, has_children: false, ...extra });

  it("disables Trash with the refusal's reason", () => {
    const items = localMenu(node({ can_trash: false, refusal: "credentials" }), { selected: false, providers: [], offloadedCount: 0 }, h);
    const trash = items.find((i) => i.key === "trash")!;
    expect(trash.disabled).toBe(true);
    expect(trash.detail).toBe(t("machines-usagemap.refusal_credentials"));
  });
  it("offers Offload per provider only when one is there, and only for kinds it takes", () => {
    expect(localMenu(node({ can_offload: true }), { selected: false, providers: [], offloadedCount: 0 }, h).some((i) => i.key.startsWith("offload"))).toBe(false);
    const files = { ...provider, kinds: ["file"] };
    const off = localMenu(node({ can_offload: true }), { selected: false, providers: [files], offloadedCount: 0 }, h).find((i) => i.key.startsWith("offload"))!;
    expect(off.disabled).toBe(true);
    expect(off.detail).toBe(t("machines-usagemap.menu_not_taken", { provider: "Example Cloud" }));
  });
  it("cleans a catalog cache instead of trashing it, unless a tool uses it", () => {
    const items = localMenu(node({ cache_id: "npm-cache", can_trash: true, cache_in_use: true }), { selected: false, providers: [provider], offloadedCount: 0 }, h);
    expect(items.some((i) => i.key === "trash")).toBe(false);
    expect(items.find((i) => i.key === "clean")!.disabled).toBe(true);
    expect(items.find((i) => i.key.startsWith("offload"))!.disabled).toBe(true);
  });
});
