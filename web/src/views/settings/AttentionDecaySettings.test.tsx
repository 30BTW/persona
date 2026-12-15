// @vitest-environment jsdom
// Settings › Notifications › Auto-quiet reminders (attention decay):
// Covers load, reversible toggle on/off, mode & delivery switching, category stats and one-click
// restore (including while the master switch is off), answer-only HTTP 403 read-only fallback,
// write-failure rollback, older-hub compatibility (missing decay / available: false / 404),
// double-click / ABA concurrency guards, cross-tab credential isolation, and unmount safety.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import type { AttentionDecayCategory, AttentionDecayState, AttentionReply } from "../../lib/space-entries";
import { getState, reset as resetStore } from "../../lib/store";
import { toast } from "../../ui/atoms";

vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: vi.fn(),
}));

import { AttentionDecaySettings } from "./AttentionDecaySettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type RecordedCall = {
  method: string;
  url: string;
  authorization: string | null;
  body?: unknown;
  signal?: AbortSignal | null;
};

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });

function makeCategory(overrides: Partial<AttentionDecayCategory> = {}): AttentionDecayCategory {
  return {
    source_key: "assistant",
    kind: "notify_user",
    presented: 5,
    acted: 1,
    dismissed: 3,
    timeout: 1,
    resolved: 5,
    ignore_rate: 0.8,
    restored: false,
    action: "held",
    ...overrides,
  };
}

function makeDecay(overrides: Partial<AttentionDecayState> = {}): AttentionDecayState {
  return {
    available: true,
    recording: false,
    enabled: false,
    mode: "suggest",
    delivery: "held",
    min_resolved: 4,
    ignore_threshold: 0.8,
    categories: [],
    ...overrides,
  };
}

function makeReply(overrides: Partial<AttentionReply> = {}): AttentionReply {
  return {
    attention: { mode: "normal" },
    modes: ["normal", "fragment", "immersive", "quiet"],
    can_write: true,
    max_minutes: 1440,
    decay: makeDecay(),
    ...overrides,
  };
}

const flush = async (ticks = 10) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;
let calls: RecordedCall[];

const render = () => act(async () => root.render(<AttentionDecaySettings />));
const masterSwitch = () =>
  host.querySelector<HTMLButtonElement>('[data-settings-row="attention-decay-enabled"] [role="switch"]');
const radio = (testId: string) => host.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`);
const restoreBtn = (source: string, kind: string) =>
  host.querySelector<HTMLButtonElement>(`[data-testid="attention-decay-restore-${source}-${kind}"]`);

beforeEach(async () => {
  calls = [];
  localStorage.clear();
  resetStore();
  vi.mocked(toast).mockReset();
  await initI18n("en");
  setToken("alpha");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetStore();
  setToken("");
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  await flush(4);
  await initI18n("zh-Hans");
});

function stubAttentionServer(
  initial: AttentionReply,
  handler?: (call: RecordedCall, current: AttentionReply) => Response | Promise<Response> | undefined,
) {
  let current = structuredClone(initial);
  const fetchMock = vi.fn(async (input: unknown, init?: RequestInit) => {
    const url = String(typeof input === "string" ? input : (input as Request)?.url ?? "");
    const method = (init?.method ?? "GET").toUpperCase();
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    const call: RecordedCall = {
      method,
      url,
      authorization: new Headers(init?.headers).get("Authorization"),
      body,
      signal: init?.signal,
    };
    calls.push(call);
    const custom = handler?.(call, current);
    if (custom) return custom;

    if (method === "GET") return json(current);
    if (method === "PUT" && body && typeof body === "object" && "decay" in body) {
      const patch = (body as { decay: Record<string, unknown> }).decay;
      const decay = current.decay ?? makeDecay();
      if (typeof patch.enabled === "boolean") {
        decay.enabled = patch.enabled;
        if (patch.enabled) decay.recording = true;
      }
      if (typeof patch.mode === "string") decay.mode = patch.mode;
      if (typeof patch.delivery === "string") decay.delivery = patch.delivery;
      if (patch.restore && typeof patch.restore === "object") {
        const target = patch.restore as { source_key: string; kind: string };
        decay.categories = decay.categories.map((item) =>
          item.source_key === target.source_key && item.kind === target.kind
            ? { ...item, restored: true, restored_at: "2026-12-16T00:00:00Z", action: "none" }
            : item,
        );
      }
      decay.categories = decay.categories.map((item) => {
        if (item.restored || !decay.enabled || item.ignore_rate === null || item.resolved < decay.min_resolved || item.ignore_rate < decay.ignore_threshold) {
          return { ...item, action: "none" };
        }
        return { ...item, action: decay.mode === "suggest" ? "suggest" : decay.delivery };
      });
      current = { ...current, decay: structuredClone(decay) };
      return json(current);
    }
    return json(current);
  });
  vi.stubGlobal("fetch", fetchMock);
  return { fetchMock, getState: () => current };
}

describe("AttentionDecaySettings", () => {
  it("loads default-off state, explains urgent exemption, enables decay, and switches mode and delivery without touching attention mode", async () => {
    stubAttentionServer(makeReply());
    await render();
    await flush();

    expect(calls).toHaveLength(1);
    expect(calls[0].method).toBe("GET");
    expect(calls[0].url).toContain("/api/v1/assistant/attention");

    const sw = masterSwitch();
    expect(sw).not.toBeNull();
    expect(sw!.getAttribute("aria-checked")).toBe("false");
    expect(host.textContent).toContain(t("settings-notifications.decay_toggle_hint"));
    // Mode, delivery, and empty categories stay hidden while off with no recorded categories.
    expect(radio("attention-decay-mode-suggest")).toBeNull();
    expect(radio("attention-decay-delivery-held")).toBeNull();
    expect(host.querySelector("[data-attention-decay-empty]")).toBeNull();

    // Turn switch ON: sends only `{ decay: { enabled: true } }` (never top-level `mode`).
    await act(async () => sw!.click());
    await flush();
    expect(calls[1].method).toBe("PUT");
    expect(calls[1].body).toEqual({ decay: { enabled: true } });
    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("true");
    expect(radio("attention-decay-mode-suggest")?.getAttribute("aria-checked")).toBe("true");
    expect(radio("attention-decay-delivery-held")?.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector("[data-attention-decay-empty]")?.textContent).toContain("4+");
    expect(host.querySelector("[data-attention-decay-empty]")?.textContent).toContain("80%+");

    // Switch mode from suggest -> apply.
    await act(async () => radio("attention-decay-mode-apply")!.click());
    await flush();
    expect(calls[2].body).toEqual({ decay: { mode: "apply" } });
    expect(radio("attention-decay-mode-apply")?.getAttribute("aria-checked")).toBe("true");

    // Switch delivery from held -> silent.
    await act(async () => radio("attention-decay-delivery-silent")!.click());
    await flush();
    expect(calls[3].body).toEqual({ decay: { delivery: "silent" } });
    expect(radio("attention-decay-delivery-silent")?.getAttribute("aria-checked")).toBe("true");
  });

  it("lists recorded categories with ignore rates and supports one-click restore both while enabled and after turning the switch off", async () => {
    stubAttentionServer(
      makeReply({
        decay: makeDecay({
          enabled: true,
          recording: true,
          mode: "apply",
          delivery: "held",
          categories: [
            makeCategory({
              source_key: "assistant",
              kind: "notify_user",
              presented: 5,
              acted: 1,
              dismissed: 3,
              timeout: 1,
              resolved: 5,
              ignore_rate: 0.8,
              action: "held",
            }),
            makeCategory({
              source_key: "schedule",
              kind: "routine_push",
              presented: 4,
              acted: 0,
              dismissed: 2,
              timeout: 2,
              resolved: 4,
              ignore_rate: 1.0,
              action: "held",
            }),
          ],
        }),
      }),
    );

    await render();
    await flush();

    const firstRow = host.querySelector('[data-attention-decay-category="assistant:notify_user"]');
    const secondRow = host.querySelector('[data-attention-decay-category="schedule:routine_push"]');
    expect(firstRow?.textContent).toContain(t("settings-notifications.decay_cat_assistant_notify"));
    expect(firstRow?.textContent).toContain("80% ignored");
    expect(firstRow?.textContent).toContain(t("settings-notifications.decay_status_held"));
    expect(secondRow?.textContent).toContain(t("settings-notifications.decay_cat_schedule_routine"));
    expect(secondRow?.textContent).toContain("100% ignored");

    // Restore the first category while enabled.
    await act(async () => restoreBtn("assistant", "notify_user")!.click());
    await flush();
    expect(calls.at(-1)?.body).toEqual({
      decay: { restore: { source_key: "assistant", kind: "notify_user" } },
    });
    expect(restoreBtn("assistant", "notify_user")).toBeNull();
    expect(firstRow?.textContent).toContain(t("settings-notifications.decay_status_restored"));
    expect(toast).toHaveBeenCalledWith(
      t("settings-notifications.decay_restored_toast", {
        category: t("settings-notifications.decay_cat_assistant_notify"),
      }),
      "ok",
    );

    // Turn master switch OFF: mode/delivery controls hide, but recorded categories remain visible
    // and the second category can still be restored in one click.
    await act(async () => masterSwitch()!.click());
    await flush();
    expect(calls.at(-1)?.body).toEqual({ decay: { enabled: false } });
    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("false");
    expect(radio("attention-decay-mode-apply")).toBeNull();
    expect(restoreBtn("schedule", "routine_push")).not.toBeNull();

    await act(async () => restoreBtn("schedule", "routine_push")!.click());
    await flush();
    expect(calls.at(-1)?.body).toEqual({
      decay: { restore: { source_key: "schedule", kind: "routine_push" } },
    });
    expect(restoreBtn("schedule", "routine_push")).toBeNull();
    expect(secondRow?.textContent).toContain(t("settings-notifications.decay_status_restored"));
  });

  it("renders read-only state honestly when GET reports can_write: false or session is read-only", async () => {
    stubAttentionServer(
      makeReply({
        can_write: false,
        decay: makeDecay({
          enabled: true,
          recording: true,
          mode: "apply",
          delivery: "silent",
          categories: [makeCategory({ action: "silent" })],
        }),
      }),
    );

    await render();
    await flush();

    expect(host.querySelector("[data-attention-decay-readonly]")?.textContent).toContain(
      t("settings-notifications.decay_readonly_notice"),
    );
    expect(masterSwitch()!.disabled).toBe(true);
    expect(radio("attention-decay-mode-suggest")!.disabled).toBe(true);
    expect(radio("attention-decay-delivery-held")!.disabled).toBe(true);
    expect(restoreBtn("assistant", "notify_user")!.disabled).toBe(true);

    // Clicking disabled controls dispatches no PUT.
    await act(async () => {
      masterSwitch()!.click();
      restoreBtn("assistant", "notify_user")!.click();
    });
    await flush();
    expect(calls.filter((c) => c.method === "PUT")).toHaveLength(0);
  });

  it("rolls back optimistically and switches to read-only notice on HTTP 403 answer-only write rejection", async () => {
    stubAttentionServer(
      makeReply({
        can_write: true,
        decay: makeDecay({ enabled: false }),
      }),
      (call) => {
        if (call.method === "PUT") {
          return json({ error: "only the owner can change attention settings" }, 403);
        }
        return undefined;
      },
    );

    await render();
    await flush();

    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("false");
    await act(async () => masterSwitch()!.click());
    await flush();

    // Reverted back to false, locked to read-only, and reported honestly.
    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("false");
    expect(masterSwitch()!.disabled).toBe(true);
    expect(host.querySelector("[data-attention-decay-readonly]")).not.toBeNull();
    expect(toast).toHaveBeenCalledWith(t("settings-notifications.decay_readonly_error"), "error");
  });

  it("rolls back optimistic changes and toasts on ordinary server failure without locking controls", async () => {
    stubAttentionServer(
      makeReply({
        decay: makeDecay({
          enabled: true,
          recording: true,
          mode: "apply",
          categories: [makeCategory({ action: "held" })],
        }),
      }),
      (call) => {
        if (call.method === "PUT") {
          return json({ error: "storage busy" }, 503);
        }
        return undefined;
      },
    );

    await render();
    await flush();

    await act(async () => restoreBtn("assistant", "notify_user")!.click());
    await flush();

    // Category stays unrestored, button remains enabled for retry, and error toast appears.
    expect(restoreBtn("assistant", "notify_user")).not.toBeNull();
    expect(restoreBtn("assistant", "notify_user")!.disabled).toBe(false);
    expect(host.querySelector("[data-attention-decay-readonly]")).toBeNull();
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("storage busy"), "error");
  });

  it("quietly hides on older hubs without decay, with available: false, or on 404/405 without errors", async () => {
    const olderResponses: Array<() => Response> = [
      () => json({ attention: { mode: "normal" }, can_write: true }),
      () => json(makeReply({ decay: makeDecay({ available: false }) })),
      () => json({ error: "not found" }, 404),
      () => json({ error: "method not allowed" }, 405),
    ];

    for (const respond of olderResponses) {
      vi.stubGlobal("fetch", vi.fn(async () => respond()));
      act(() => root.unmount());
      root = createRoot(host);
      await render();
      await flush();
      expect(host.innerHTML).toBe("");
      expect(toast).not.toHaveBeenCalled();
    }
  });

  it("prevents double-click races by keeping only one write in flight at a time", async () => {
    let resolvePut: (res: Response) => void = () => {};
    const pendingPut = new Promise<Response>((resolve) => {
      resolvePut = resolve;
    });

    stubAttentionServer(makeReply({ decay: makeDecay({ enabled: false }) }), (call) => {
      if (call.method === "PUT") return pendingPut;
      return undefined;
    });

    await render();
    await flush();

    await act(async () => {
      masterSwitch()!.click();
      masterSwitch()!.click();
    });

    // Optimistic flip happened immediately and switch is disabled while in flight; only 1 PUT left.
    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("true");
    expect(masterSwitch()!.disabled).toBe(true);
    expect(calls.filter((c) => c.method === "PUT")).toHaveLength(1);

    await act(async () => {
      resolvePut(json(makeReply({ decay: makeDecay({ enabled: true, recording: true }) })));
      await Promise.resolve();
    });
    await flush();

    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("true");
    expect(masterSwitch()!.disabled).toBe(false);
  });

  it("isolates credentials across token switches, blocks stale cross-tab localStorage PUTs, and drops late failures", async () => {
    let resolvePutA: (res: Response) => void = () => {};
    const pendingPutA = new Promise<Response>((resolve) => {
      resolvePutA = resolve;
    });

    const alphaReply = makeReply({
      decay: makeDecay({
        enabled: true,
        recording: true,
        mode: "apply",
        categories: [makeCategory({ source_key: "assistant", kind: "notify_user", action: "held" })],
      }),
    });
    const betaReply = makeReply({
      decay: makeDecay({
        enabled: false,
        recording: false,
        categories: [],
      }),
    });

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: unknown, init?: RequestInit) => {
        const url = String(typeof input === "string" ? input : (input as Request)?.url ?? "");
        const method = (init?.method ?? "GET").toUpperCase();
        const auth = new Headers(init?.headers).get("Authorization");
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ method, url, authorization: auth, body, signal: init?.signal });
        if (method === "PUT" && auth === "Bearer alpha") return pendingPutA;
        if (auth === "Bearer beta") return json(betaReply);
        return json(alphaReply);
      }),
    );

    await render();
    await flush();
    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("true");

    // Start a PUT under alpha, then switch directly in localStorage to beta before any storage event.
    await act(async () => masterSwitch()!.click());
    expect(calls.filter((c) => c.method === "PUT" && c.authorization === "Bearer alpha")).toHaveLength(1);

    localStorage.setItem("persona.token", "beta");

    // Late 500 failure for alpha's PUT must be dropped completely (no revert, no toast into beta).
    await act(async () => {
      resolvePutA(json({ error: "retired alpha failure" }, 500));
      await Promise.resolve();
    });
    await flush();
    expect(toast).not.toHaveBeenCalled();

    // Now test pre-dispatch fence: reset to alpha, reload, swap localStorage directly to beta, then click.
    act(() => setToken("alpha"));
    await flush();
    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("true");
    const putsBeforeSwap = calls.filter((c) => c.method === "PUT").length;

    localStorage.setItem("persona.token", "beta");
    await act(async () => masterSwitch()!.click());
    await flush();

    // No PUT may be sent with beta!
    expect(calls.filter((c) => c.method === "PUT")).toHaveLength(putsBeforeSwap);
    expect(calls.some((c) => c.method === "PUT" && c.authorization === "Bearer beta")).toBe(false);
    // The component reloaded beta's state cleanly.
    expect(masterSwitch()!.getAttribute("aria-checked")).toBe("false");
  });

  it("clears state on unmount and ignores late write rejections without toasting", async () => {
    let resolvePut: (res: Response) => void = () => {};
    const pendingPut = new Promise<Response>((resolve) => {
      resolvePut = resolve;
    });

    stubAttentionServer(makeReply({ decay: makeDecay({ enabled: false }) }), (call) => {
      if (call.method === "PUT") return pendingPut;
      return undefined;
    });

    await render();
    await flush();

    await act(async () => masterSwitch()!.click());
    act(() => root.unmount());

    await act(async () => {
      resolvePut(json({ error: "late error after unmount" }, 500));
      await Promise.resolve();
    });
    await flush();

    expect(toast).not.toHaveBeenCalled();
  });

  it("locks controls reactively when store.readOnlySession is true", async () => {
    Object.assign(getState(), { readOnlySession: true });
    stubAttentionServer(makeReply({ can_write: true, decay: makeDecay({ enabled: false }) }));

    await render();
    await flush();

    expect(masterSwitch()!.disabled).toBe(true);
    expect(host.querySelector("[data-attention-decay-readonly]")).not.toBeNull();
  });
});
