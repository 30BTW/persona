// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { resetAgentsDisplay } from "../../lib/agents-display";
import { createPrng } from "../../test/mbt-engine";
import { AgentsDisplayRow } from "./AgentsDisplayRow";
import { BotmuxOwnerField, validBotmuxOwnerUnionID } from "./BotmuxOwnerField";
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let show: boolean;
let owner: string | undefined;
let candidates: { union_id: string; bots: number; sole: number; machines: number }[];
let requests: { method: string; path: string; body?: Record<string, unknown> }[];
let host: HTMLDivElement;
let root: Root;
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

beforeEach(() => {
  localStorage.clear(); resetAgentsDisplay();
  show = true; owner = ""; requests = [];
  candidates = [{ union_id: "on_found1", bots: 3, sole: 3, machines: 1 }, { union_id: "on_other", bots: 1, sole: 0, machines: 1 }];
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const path = new URL(url, "http://hub").pathname;
    const body = init?.body ? JSON.parse(init.body as string) : undefined;
    requests.push({ method, path, body });
    if (path.endsWith("/agents/botmux-owner-candidates")) return json({ candidates });
    if (typeof body?.show_botmux === "boolean") show = body.show_botmux;
    if (typeof body?.botmux_owner_union_id === "string") owner = body.botmux_owner_union_id;
    return json({ show_botmux: show, configured: true, use_herdr_tab_name: false, ...(owner === undefined ? {} : { botmux_owner_union_id: owner }) });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); });

const settle = () => act(async () => { await import("./BotmuxOwnerField"); for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0)); });
const input = () => host.querySelector<HTMLInputElement>('[data-testid="botmux-owner-input"]');
const button = (id: string) => host.querySelector<HTMLButtonElement>(`[data-testid="${id}"]`);
const type = (value: string) => act(async () => {
  const el = input()!;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
});
const puts = () => requests.filter((r) => r.method === "PUT");
/** The owner field is a fold that mounts it (and asks for candidates) when it opens. */
const openOwner = async () => {
  const header = [...host.querySelectorAll<HTMLButtonElement>("button[aria-expanded='false']")].find((b) => b.textContent === t("settings.botmux_owner_details"));
  if (header) await act(async () => header.click());
  await settle();
};

it("shows the field only while botmux sessions are shown, and only from a hub that has it", async () => {
  await act(async () => root.render(<AgentsDisplayRow />));
  await settle();
  await openOwner();
  expect(input()).not.toBeNull();
  expect(host.textContent).toContain(t("settings.botmux_owner"));
  expect(host.textContent).toContain("~/.botmux/bots.json");

  const botmuxSwitch = [...host.querySelectorAll<HTMLButtonElement>('[role="switch"]')].find((b) => b.getAttribute("aria-label") === t("settings.show_botmux"))!;
  await act(async () => botmuxSwitch.click());
  await settle();
  expect(input()).toBeNull();

  const asked = () => requests.filter((r) => r.path.endsWith("/agents/botmux-owner-candidates")).length;
  expect(asked()).toBe(1);
  show = true; owner = undefined; // an older hub
  resetAgentsDisplay();
  await act(async () => root.render(<AgentsDisplayRow key="older" />));
  await settle();
  expect(input()).toBeNull();
  expect(asked()).toBe(1); // nothing asked of a hub without the setting
});

it("fills the suggestion without saving, then saves it trimmed, and clears it", async () => {
  await act(async () => root.render(<AgentsDisplayRow />));
  await settle();
  await openOwner();
  expect(host.querySelector('[data-testid="botmux-owner-suggestion"]')?.textContent).toContain("on_found1");
  await act(async () => button("botmux-owner-fill")!.click());
  expect(input()!.value).toBe("on_found1");
  expect(puts()).toHaveLength(0); // a suggestion is never saved by itself
  expect(button("botmux-owner-fill")).toBeNull(); // it is what the field holds now

  await type("  on_found1  ");
  await act(async () => button("botmux-owner-save")!.click());
  await settle();
  expect(puts().at(-1)?.body).toEqual({ botmux_owner_union_id: "on_found1" });
  expect(input()!.value).toBe("on_found1");
  expect(button("botmux-owner-save")!.disabled).toBe(true);

  await act(async () => button("botmux-owner-clear")!.click());
  await settle();
  expect(puts().at(-1)?.body).toEqual({ botmux_owner_union_id: "" });
  expect(input()!.value).toBe("");
  expect(button("botmux-owner-clear")).toBeNull();
});

it("refuses a value that is not a union_id before sending it", async () => {
  await act(async () => root.render(<AgentsDisplayRow />));
  await settle();
  await openOwner();
  await type("ou_not_union");
  expect(host.querySelector('[role="alert"]')?.textContent).toBe(t("settings.botmux_owner_invalid"));
  expect(button("botmux-owner-save")!.disabled).toBe(true);
  expect(puts()).toHaveLength(0);
  expect(validBotmuxOwnerUnionID("")).toBe(true);
  expect(validBotmuxOwnerUnionID(" on_A-b_9 ")).toBe(true);
  expect(validBotmuxOwnerUnionID("on_")).toBe(false);
  expect(validBotmuxOwnerUnionID("on_a b")).toBe(false);
});

it("offers no suggestion when none was found or the hub cannot say", async () => {
  candidates = [];
  await act(async () => root.render(<AgentsDisplayRow />));
  await settle();
  await openOwner();
  expect(input()).not.toBeNull();
  expect(button("botmux-owner-fill")).toBeNull();
});

describe("BotmuxOwnerField fencing", () => {
  const flush = async () => {
    for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
  };

  it("reloads and isolates candidates and draft across credential switches and blocks same-tick double saves", async () => {
    interface PendingFetch {
      id: number;
      method: string;
      path: string;
      owner: string;
      body?: Record<string, unknown>;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const pendingFetches: PendingFetch[] = [];
    vi.stubGlobal("fetch", vi.fn((url: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        const method = init?.method ?? "GET";
        const path = new URL(String(url), "http://hub").pathname;
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        const entry: PendingFetch = {
          id: pendingFetches.length + 1,
          method,
          path,
          owner: credentialOwner(),
          body,
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        init?.signal?.addEventListener("abort", () => {
          if (!entry.settled) entry.reject(new DOMException("aborted", "AbortError"));
        }, { once: true });
        pendingFetches.push(entry);
      }),
    ));

    await act(async () => setToken("bm-owner-a"));
    await act(async () => root.render(<BotmuxOwnerField saved="" disabled={false} />));
    await flush();

    // 1. Hub A fetches candidates.
    const hubAGet = pendingFetches.find((f) => f.path.endsWith("/agents/botmux-owner-candidates"))!;
    expect(hubAGet).toBeDefined();
    await act(async () =>
      hubAGet.resolve(json({ candidates: [{ union_id: "on_hubA_secret", bots: 1, sole: 1, machines: 1 }] })),
    );
    await flush();
    expect(host.querySelector('[data-testid="botmux-owner-suggestion"]')?.textContent).toContain("on_hubA_secret");

    // Type a draft on Hub A and double-click Save in the same tick -> only ONE PUT dispatched.
    await type("on_hubA_secret");
    await act(async () => {
      button("botmux-owner-save")!.click();
      button("botmux-owner-save")!.click();
    });
    const hubAPuts = pendingFetches.filter((f) => f.method === "PUT");
    expect(hubAPuts).toHaveLength(1);
    expect(input()!.disabled).toBe(true);

    // 2. Switch credential owner to Hub B (same saved="" prop!) -> draft and Hub A candidate clear immediately,
    // saving unlocks, and a fresh candidates GET fires for Hub B.
    await act(async () => setToken("bm-owner-b"));
    await flush();
    expect(input()!.value).toBe("");
    expect(input()!.disabled).toBe(false);
    expect(host.querySelector('[data-testid="botmux-owner-suggestion"]')).toBeNull();

    const hubBGet = pendingFetches.find(
      (f) => f.path.endsWith("/agents/botmux-owner-candidates") && f.owner === credentialOwner(),
    );
    expect(hubBGet).toBeDefined();

    // Hub A's in-flight PUT finishes after switching to Hub B -> must not touch Hub B.
    await act(async () =>
      hubAPuts[0].resolve(json({ show_botmux: true, configured: true, botmux_owner_union_id: "on_hubA_secret" })),
    );
    await flush();
    expect(input()!.value).toBe("");

    // Hub B's candidates resolve with Hub B's union_id.
    await act(async () =>
      hubBGet!.resolve(json({ candidates: [{ union_id: "on_hubB_only", bots: 1, sole: 1, machines: 1 }] })),
    );
    await flush();
    expect(host.querySelector('[data-testid="botmux-owner-suggestion"]')?.textContent).toContain("on_hubB_only");
    expect(host.querySelector('[data-testid="botmux-owner-suggestion"]')?.textContent).not.toContain("on_hubA_secret");

    // 3. Switch to Hub C while Hub B's candidate read is pending -> Hub B late resolve must be ignored.
    await act(async () => setToken("bm-owner-c"));
    await flush();
    const hubCGet = pendingFetches.find(
      (f) => f.path.endsWith("/agents/botmux-owner-candidates") && f.owner === credentialOwner(),
    )!;
    await act(async () => setToken("bm-owner-d"));
    await flush();
    if (!hubCGet.settled) {
      await act(async () =>
        hubCGet.resolve(json({ candidates: [{ union_id: "on_hubC_stale", bots: 1, sole: 1, machines: 1 }] })),
      );
      await flush();
    }
    expect(host.querySelector('[data-testid="botmux-owner-suggestion"]')).toBeNull();
  });

  it("maintains candidate isolation and save admission across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      method: "GET" | "PUT";
      owner: string;
      unionId?: string;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const flights: InFlight[] = [];
    const ownerTag = new Map<string, string>();

    vi.stubGlobal("fetch", vi.fn((_url: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        const method = (init?.method ?? "GET") as "GET" | "PUT";
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        const entry: InFlight = {
          id: flights.length + 1,
          method,
          owner: credentialOwner(),
          unionId: body?.botmux_owner_union_id,
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        init?.signal?.addEventListener("abort", () => {
          if (!entry.settled) entry.reject(new DOMException("aborted", "AbortError"));
        }, { once: true });
        flights.push(entry);
      }),
    ));

    const stats = {
      getsResolved: 0,
      putsDispatched: 0,
      doubleSavesBlocked: 0,
      putsResolved: 0,
      putsRejected: 0,
      ownerSwitches: 0,
      unmounts: 0,
      crossOwnerSuppressed: 0,
    };

    for (const seed of [29, 59, 89, 113]) {
      const rng = createPrng(seed);
      flights.length = 0;
      ownerTag.clear();
      resetAgentsDisplay();

      let ownerIdx = 0;
      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => setToken(`mbt-bm-${tag}`));
        ownerTag.set(credentialOwner(), tag);
      };

      await switchOwner();
      let mounted = true;
      await act(async () => root.render(<BotmuxOwnerField saved="" disabled={false} />));
      await flush();

      for (let step = 0; step < 50; step++) {
        const pending = flights.filter((f) => !f.settled);
        const curOwner = credentialOwner();
        const curTag = ownerTag.get(curOwner)!;

        // Invariant: if mounted, any shown candidate suggestion MUST belong to the active credential owner.
        if (mounted) {
          const suggestionText = host.querySelector('[data-testid="botmux-owner-suggestion"]')?.textContent ?? "";
          if (suggestionText) {
            expect(suggestionText).toContain(`on_${curTag}`);
          }
        }

        const roll = rng.int(100);
        if (mounted && roll < 28) {
          const el = input();
          if (el && !el.disabled) {
            await type(`on_${curTag}_val`);
            const saveBtn = button("botmux-owner-save");
            if (saveBtn && !saveBtn.disabled) {
              const putsBefore = flights.filter((f) => f.method === "PUT").length;
              const dbl = rng.bool(0.5);
              await act(async () => {
                saveBtn.click();
                if (dbl) saveBtn.click();
              });
              const putsAfter = flights.filter((f) => f.method === "PUT").length;
              expect(putsAfter - putsBefore).toBe(1);
              stats.putsDispatched++;
              if (dbl) stats.doubleSavesBlocked++;
            }
          }
        } else if (roll < 46) {
          await switchOwner();
          stats.ownerSwitches++;
          await flush();
          if (mounted) {
            expect(input()!.value).toBe("");
            expect(host.querySelector('[data-testid="botmux-owner-suggestion"]')).toBeNull();
          }
        } else if (roll < 58) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await act(async () => root.render(mounted ? <BotmuxOwnerField saved="" disabled={false} /> : null));
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const flightTag = ownerTag.get(flight.owner) ?? "unk";
          const sameOwner = flight.owner === credentialOwner();

          if (flight.method === "GET") {
            stats.getsResolved++;
            await act(async () =>
              flight.resolve(json({ candidates: [{ union_id: `on_${flightTag}`, bots: 1, sole: 1, machines: 1 }] })),
            );
            await flush();
            if (!sameOwner) stats.crossOwnerSuppressed++;
          } else {
            if (rng.bool(0.65)) {
              stats.putsResolved++;
              await act(async () =>
                flight.resolve(json({ show_botmux: true, configured: true, botmux_owner_union_id: flight.unionId ?? "" })),
              );
            } else {
              stats.putsRejected++;
              await act(async () => flight.reject(new Error(`put-err-${flight.id}`)));
            }
            await flush();
            if (!sameOwner) stats.crossOwnerSuppressed++;
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () =>
          flight.resolve(
            flight.method === "GET"
              ? json({ candidates: [] })
              : json({ show_botmux: true, configured: true, botmux_owner_union_id: "" }),
          ),
        );
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.getsResolved).toBeGreaterThan(5);
    expect(stats.putsDispatched).toBeGreaterThan(5);
    expect(stats.doubleSavesBlocked).toBeGreaterThan(2);
    expect(stats.putsResolved).toBeGreaterThan(2);
    expect(stats.putsRejected).toBeGreaterThan(1);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.crossOwnerSuppressed).toBeGreaterThan(0);
  });
});
