// @vitest-environment jsdom
// Settings › Persona › Direction notes (#10086): each current direction is listed with its notes; an edit enables Save,
// which PUTs that direction's notes and shows what the hub kept; Revert goes back; a failed save keeps the edit and says
// so; ended directions are left out; no directions says how to make one; the settings search finds the group.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { searchSettings } from "./search";

const toast = vi.fn();
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: (...a: unknown[]) => toast(...a) }));

const { DirectionNotes, directionNotesDeps } = await import("./DirectionNotes");
import type { DirectionNotesDeps, DirectionNotesEntry } from "./DirectionNotes";

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  toast.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const LEADERS: DirectionNotesEntry[] = [
  { id: "conv_a", name: "Weather", project: "weather-app", notes: "Readings: build number", notes_at: new Date().toISOString() },
  { id: "conv_b", title: "Infra" },
  { id: "conv_c", name: "Old", ended: true, notes: "gone" },
];

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function setValue(el: HTMLTextAreaElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
  set.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

async function mount(deps: DirectionNotesDeps) {
  await act(async () => root.render(<DirectionNotes deps={deps} />));
}

const area = (id: string) => host.querySelector<HTMLTextAreaElement>(`[data-direction="${id}"] textarea`)!;
const button = (id: string, label: string) =>
  [...host.querySelectorAll<HTMLButtonElement>(`[data-direction="${id}"] button`)].find((b) => b.textContent === label)!;

describe("DirectionNotes", () => {
  it("lists current directions and saves one direction's notes", async () => {
    const save = vi.fn(async (_id: string, notes: string) => notes.trim());
    await mount({ list: async () => LEADERS, save });
    expect(host.querySelectorAll("[data-direction]")).toHaveLength(2);
    expect(host.textContent).toContain("Weather");
    expect(host.textContent).toContain("Infra");
    expect(host.textContent).not.toContain("Old");
    expect(area("conv_a").value).toBe("Readings: build number");
    expect(button("conv_a", t("common.save")).disabled).toBe(true);

    await act(async () => setValue(area("conv_b"), "  Back up first  "));
    expect(button("conv_b", t("common.save")).disabled).toBe(false);
    await act(async () => button("conv_b", t("common.save")).click());
    expect(save).toHaveBeenCalledWith("conv_b", "  Back up first  ");
    expect(area("conv_b").value).toBe("Back up first");
    expect(toast).toHaveBeenCalledWith(t("settings-directionnotes.saved", { name: "Infra" }), "ok");
    expect(button("conv_b", t("common.save")).disabled).toBe(true);
  });

  it("reverts an edit, and keeps it when the save fails", async () => {
    await mount({ list: async () => LEADERS, save: async () => { throw new Error("hub down"); } });
    await act(async () => setValue(area("conv_a"), "changed"));
    await act(async () => button("conv_a", t("settings-assistantsettings.revert")).click());
    expect(area("conv_a").value).toBe("Readings: build number");
    await act(async () => setValue(area("conv_a"), "changed"));
    await act(async () => button("conv_a", t("common.save")).click());
    expect(area("conv_a").value).toBe("changed");
    expect(toast.mock.calls.at(-1)?.[1]).toBe("error");
  });

  it("says how to make a direction when there is none, and why when the list fails", async () => {
    await mount({ list: async () => [], save: vi.fn() });
    expect(host.textContent).toContain(t("settings-directionnotes.empty"));
    act(() => root.unmount());
    root = createRoot(host);
    await mount({ list: async () => { throw new Error("hub down"); }, save: vi.fn() });
    expect(host.textContent).toContain("hub down");
  });

  it("calls the hub's routes and merges pinned ordinary conversations with 404 fallback", async () => {
    const calls: { path: string; init?: { method?: string; json?: unknown } }[] = [];
    const { ApiError } = await import("../../lib/api");
    const fake = (async (path: string, init?: { method?: string; json?: unknown }) => {
      calls.push({ path, init });
      if (path === "/assistant/leaders") return { leaders: LEADERS };
      if (path === "/assistant") {
        return {
          main: "main-1",
          background_supervisor: "bg-1",
          pinned_conversations: [
            { conversation_id: "conv_a", machine_id: "hub" },
            { conversation_id: "pin_notes", machine_id: "hub" },
            { conversation_id: "pin_legacy_404", machine_id: "hub" },
            { conversation_id: "main-1", machine_id: "hub" },
          ],
          conversations: [
            { session_id: "pin_notes", machine_id: "hub", title: "Release checklist", status: "idle", assistant: true },
            { session_id: "pin_legacy_404", machine_id: "hub", title: "Legacy pinned chat", status: "idle", assistant: true },
          ],
        };
      }
      if (path === "/assistant/directions/pin_notes") {
        return { name: "Release checklist", project: "ops", notes: "Verify staging", notes_at: "2026-12-25T00:00:00Z" };
      }
      if (path === "/assistant/directions/pin_legacy_404") {
        throw new ApiError(404, "not found", { code: "direction_not_found" });
      }
      if (path.endsWith("/auto-review-policy")) return { auto_review_policy: "before_leader" };
      return path.endsWith("/notes") ? { notes: "kept" } : {};
    }) as unknown as Parameters<typeof directionNotesDeps>[0];
    const deps = directionNotesDeps(fake);
    const listed = await deps.list();
    // 3 leader entries (conv_a, conv_b, ended conv_c) + 2 deduplicated pinned chats (conv_a deduped, main-1 excluded)
    expect(listed.map((d) => d.id)).toEqual(["conv_a", "conv_b", "conv_c", "pin_notes", "pin_legacy_404"]);
    expect(listed.find((d) => d.id === "pin_notes")).toMatchObject({ name: "Release checklist", project: "ops", notes: "Verify staging" });
    expect(listed.find((d) => d.id === "pin_legacy_404")).toMatchObject({ title: "Legacy pinned chat", notes: "" });

    expect(await deps.save("conv a", "x")).toBe("kept");
    expect(calls.find((c) => c.path === "/assistant/directions/conv%20a/notes")).toMatchObject({
      init: { method: "PUT", json: { notes: "x" } },
    });
    expect(await deps.savePolicy!("conv a", "before_leader")).toBe("before_leader");
    expect(calls.find((c) => c.path === "/assistant/directions/conv%20a/auto-review-policy")).toMatchObject({
      init: { method: "PUT", json: { auto_review_policy: "before_leader" } },
    });
  });

  it("blocks saving on transient 500/network pinned-note read errors and recovers via Retry", async () => {
    const { ApiError } = await import("../../lib/api");
    let failOnce = true;
    const fake = (async (path: string, init?: { method?: string; json?: unknown }) => {
      if (path === "/assistant/leaders") return { leaders: [] };
      if (path === "/assistant") {
        return {
          main: "main-1",
          pinned_conversations: [{ conversation_id: "pin_500", machine_id: "hub" }],
          conversations: [{ session_id: "pin_500", machine_id: "hub", title: "Production ops", status: "idle", assistant: true }],
        };
      }
      if (path === "/assistant/directions/pin_500") {
        if (failOnce) {
          failOnce = false;
          throw new ApiError(500, "database timeout", {});
        }
        return { name: "Production ops", notes: "Never skip canary", notes_at: "2026-12-25T01:00:00Z" };
      }
      if (path.endsWith("/notes") && init?.method === "PUT") return { notes: String((init.json as { notes?: string })?.notes ?? "") };
      throw new ApiError(404, "not found", {});
    }) as unknown as Parameters<typeof directionNotesDeps>[0];

    const deps = directionNotesDeps(fake);
    await mount(deps);

    // On 500 failure, the row shows an inline error alert, omits the editable textarea/save button, and offers Retry.
    const errEl = host.querySelector('[data-direction-load-error="pin_500"]');
    expect(errEl).not.toBeNull();
    expect(errEl!.textContent).toContain("database timeout");
    expect(host.querySelector('[data-direction="pin_500"] textarea')).toBeNull();

    const retryBtn = host.querySelector<HTMLButtonElement>('[data-direction-retry="pin_500"]')!;
    expect(retryBtn).not.toBeNull();
    await act(async () => { retryBtn.click(); });

    expect(host.querySelector('[data-direction-load-error="pin_500"]')).toBeNull();
    expect(area("pin_500").value).toBe("Never skip canary");
    expect(button("pin_500", t("common.save")).disabled).toBe(true);
  });

  it("changes and reverts direction auto_review_policy on save failure", async () => {
    const savePolicy = vi.fn(async (_id: string, policy: "" | "off" | "on_demand" | "before_leader") => policy);
    await mount({
      list: async () => [{ ...LEADERS[0], auto_review_policy: "on_demand" }, LEADERS[1]],
      save: vi.fn(),
      savePolicy,
    });
    const sel = host.querySelector<HTMLSelectElement>('[data-direction="conv_a"] select')!;
    expect(sel.value).toBe("on_demand");
    await act(async () => {
      sel.value = "before_leader";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(savePolicy).toHaveBeenCalledWith("conv_a", "before_leader");
    expect(sel.value).toBe("before_leader");
    expect(toast).toHaveBeenCalledWith(t("settings-directionnotes.policy_saved", { name: "Weather" }), "ok");

    savePolicy.mockRejectedValueOnce(new Error("forbidden"));
    await act(async () => {
      sel.value = "off";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(sel.value).toBe("before_leader");
    expect(toast.mock.calls.at(-1)?.[1]).toBe("error");
  });

  it("opens the shared new-conversation permission setting from a direction", async () => {
    const openPermissions = vi.fn();
    const deps: DirectionNotesDeps = { list: async () => LEADERS, save: vi.fn() };
    const props = { deps, onOpenPermissions: openPermissions } as unknown as { deps: DirectionNotesDeps };
    await act(async () => root.render(<DirectionNotes {...props} />));
    const link = host.querySelector<HTMLButtonElement>('[data-settings-row="direction-permissions"]');
    expect(link).not.toBeNull();
    expect(link!.textContent).toContain(t("settings-directionnotes.permissions"));
    await act(async () => link!.click());
    expect(openPermissions).toHaveBeenCalledOnce();
  });

  it("is found by the settings search", () => {
    expect(searchSettings(t("settings-directionnotes.title")).groups.some((r) => r.anchor === "direction-notes")).toBe(true);
    expect(searchSettings(t("settings-directionnotes.title")).groups.some((r) => r.anchor === "default-permissions")).toBe(true);
  });

  it("clears stale error and previous rows when deps scope changes", async () => {
    const failedDeps: DirectionNotesDeps = {
      list: async () => { throw new Error("hub down"); },
      save: vi.fn(),
    };
    await mount(failedDeps);
    expect(host.textContent).toContain("hub down");

    const emptyDeps: DirectionNotesDeps = {
      list: async () => [],
      save: vi.fn(),
    };
    await mount(emptyDeps);
    expect(host.textContent).not.toContain("hub down");
    expect(host.textContent).toContain(t("settings-directionnotes.empty"));

    const loadedDeps: DirectionNotesDeps = {
      list: async () => LEADERS,
      save: vi.fn(),
    };
    await mount(loadedDeps);
    expect(host.querySelectorAll("[data-direction]")).toHaveLength(2);

    const pending = deferred<DirectionNotesEntry[]>();
    const switchingDeps: DirectionNotesDeps = {
      list: () => pending.promise,
      save: vi.fn(),
    };
    await mount(switchingDeps);
    expect(host.querySelectorAll("[data-direction]")).toHaveLength(0);

    await act(async () => {
      pending.resolve([{ id: "conv_new", name: "Next Scope", notes: "fresh" }]);
      await pending.promise;
    });
    expect(host.querySelectorAll("[data-direction]")).toHaveLength(1);
    expect(area("conv_new").value).toBe("fresh");
  });

  it("preserves newer draft edits typed while a note save is in flight", async () => {
    const pending = deferred<string>();
    const save = vi.fn(() => pending.promise);
    await mount({ list: async () => LEADERS, save });

    await act(async () => setValue(area("conv_b"), "  first draft  "));
    await act(async () => {
      button("conv_b", t("common.save")).click();
    });
    expect(save).toHaveBeenCalledWith("conv_b", "  first draft  ");

    await act(async () => setValue(area("conv_b"), "first draft + newer edit"));

    await act(async () => {
      pending.resolve("first draft");
      await pending.promise;
    });

    expect(area("conv_b").value).toBe("first draft + newer edit");
    expect(button("conv_b", t("common.save")).disabled).toBe(false);
    expect(toast).toHaveBeenCalledWith(t("settings-directionnotes.saved", { name: "Infra" }), "ok");

    await act(async () => button("conv_b", t("settings-assistantsettings.revert")).click());
    expect(area("conv_b").value).toBe("first draft");
    expect(button("conv_b", t("common.save")).disabled).toBe(true);
  });

  it("ignores same-tick duplicate clicks on Save and policy changes", async () => {
    const noteSave = deferred<string>();
    const policySave = deferred<"" | "off" | "on_demand" | "before_leader">();
    const save = vi.fn(() => noteSave.promise);
    const savePolicy = vi.fn(() => policySave.promise);
    await mount({
      list: async () => [{ ...LEADERS[0], auto_review_policy: "on_demand" }],
      save,
      savePolicy,
    });

    await act(async () => setValue(area("conv_a"), "updated note"));
    await act(async () => {
      const btn = button("conv_a", t("common.save"));
      btn.click();
      btn.click();
    });
    expect(save).toHaveBeenCalledTimes(1);

    await act(async () => {
      const sel = host.querySelector<HTMLSelectElement>('[data-direction="conv_a"] select')!;
      sel.value = "before_leader";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
      sel.value = "off";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(savePolicy).toHaveBeenCalledTimes(1);
    expect(savePolicy).toHaveBeenCalledWith("conv_a", "before_leader");

    await act(async () => {
      noteSave.resolve("updated note");
      policySave.resolve("before_leader");
      await Promise.all([noteSave.promise, policySave.promise]);
    });
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_a"] select')!.value).toBe("before_leader");
  });

  it("suppresses stale toasts when unmounted while note or policy saves are in flight", async () => {
    const noteSave = deferred<string>();
    const policySave = deferred<"" | "off" | "on_demand" | "before_leader">();
    await mount({
      list: async () => [{ ...LEADERS[0], auto_review_policy: "on_demand" }],
      save: () => noteSave.promise,
      savePolicy: () => policySave.promise,
    });

    await act(async () => setValue(area("conv_a"), "pending save"));
    await act(async () => {
      button("conv_a", t("common.save")).click();
      const sel = host.querySelector<HTMLSelectElement>('[data-direction="conv_a"] select')!;
      sel.value = "off";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });

    act(() => root.unmount());

    await act(async () => {
      noteSave.resolve("pending save");
      policySave.reject(new Error("aborted"));
      await Promise.allSettled([noteSave.promise, policySave.promise]);
    });

    expect(toast).not.toHaveBeenCalled();
  });

  it("surfaces /assistant load failure with Retry instead of silently dropping pinned and group chats, then recovers on Retry", async () => {
    const { ApiError, errorText } = await import("../../lib/api");
    const err = new ApiError(500, "assistant store unavailable", {});
    let assistantCalls = 0;
    const fake = (async (path: string) => {
      if (path === "/assistant/leaders") return { leaders: LEADERS };
      if (path === "/assistant") {
        assistantCalls += 1;
        if (assistantCalls === 1) {
          throw err;
        }
        return {
          main: "main-1",
          background_supervisor: "bg-1",
          pinned_conversations: [{ conversation_id: "pin_ops", machine_id: "hub" }],
          conversation_groups: [{ tag: "release-group", color: "blue" }],
          conversations: [
            { session_id: "pin_ops", machine_id: "hub", title: "Release checklist", status: "idle", assistant: true },
            { session_id: "grp_ops", machine_id: "hub", title: "Ops group chat", tags: ["release-group"], status: "idle", assistant: true },
          ],
        };
      }
      if (path === "/assistant/directions/pin_ops") {
        return { name: "Release checklist", project: "ops", notes: "Verify canary before rollout" };
      }
      if (path === "/assistant/directions/grp_ops") {
        return { name: "Ops group chat", project: "ops", notes: "Group escalation playbook" };
      }
      throw new ApiError(404, "not found", {});
    }) as unknown as Parameters<typeof directionNotesDeps>[0];

    await mount(directionNotesDeps(fake));

    const alert = host.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert!.textContent).toContain(t("settings-directionnotes.load_failed", { error: errorText(err) }));
    // Loaded leaders stay visible/editable while the error alert + Retry surfaces the /assistant failure.
    expect([...host.querySelectorAll<HTMLElement>("[data-direction]")].map((el) => el.dataset.direction)).toEqual([
      "conv_a",
      "conv_b",
    ]);
    await expect(
      directionNotesDeps((async (path: string) => {
        if (path === "/assistant/leaders") return { leaders: LEADERS };
        if (path === "/assistant") throw err;
        throw new ApiError(404, "not found", {});
      }) as unknown as Parameters<typeof directionNotesDeps>[0]).list(),
    ).rejects.toThrow("assistant store unavailable");

    const retryBtn = [...alert!.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("sidebar.retry"),
    );
    expect(retryBtn).toBeDefined();

    await act(async () => {
      retryBtn!.click();
    });

    expect(assistantCalls).toBe(2);
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect([...host.querySelectorAll<HTMLElement>("[data-direction]")].map((el) => el.dataset.direction)).toEqual([
      "conv_a",
      "conv_b",
      "pin_ops",
      "grp_ops",
    ]);
    expect(area("pin_ops").value).toBe("Verify canary before rollout");
    expect(area("grp_ops").value).toBe("Group escalation playbook");
  });

  it("deduplicates same-tick duplicate clicks on list Retry and row Retry", async () => {
    const retryPending = deferred<DirectionNotesEntry[]>();
    let listCalls = 0;
    const list = vi.fn(() => {
      listCalls += 1;
      if (listCalls === 1) return Promise.reject(new Error("temporary 500"));
      return retryPending.promise;
    });
    const reloadPending = deferred<DirectionNotesEntry>();
    const reload = vi.fn(() => reloadPending.promise);

    await mount({ list, save: vi.fn(), reload });
    const alert = host.querySelector('[role="alert"]')!;
    expect(alert).not.toBeNull();
    const listRetryBtn = [...alert.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("sidebar.retry"),
    )!;
    expect(listRetryBtn).toBeDefined();

    await act(async () => {
      listRetryBtn.click();
      listRetryBtn.click();
    });
    expect(list).toHaveBeenCalledTimes(2);

    await act(async () => {
      retryPending.resolve([{ id: "pin_err", title: "Pinned", load_error: "row 500" }]);
      await retryPending.promise;
    });

    const rowRetryBtn = host.querySelector<HTMLButtonElement>('[data-direction-retry="pin_err"]')!;
    expect(rowRetryBtn).not.toBeNull();
    await act(async () => {
      rowRetryBtn.click();
      rowRetryBtn.click();
    });
    expect(reload).toHaveBeenCalledTimes(1);

    await act(async () => {
      reloadPending.resolve({ id: "pin_err", title: "Pinned", notes: "recovered note" });
      await reloadPending.promise;
    });
    expect(area("pin_err").value).toBe("recovered note");
  });

  it("aborts in-flight requests and ignores stale errors or responses when switching deps scope", async () => {
    const signalsA: AbortSignal[] = [];
    const pendingA = deferred<DirectionNotesEntry[]>();
    const depsA: DirectionNotesDeps = {
      list: (opts) => {
        if (opts?.signal) signalsA.push(opts.signal);
        return pendingA.promise;
      },
      save: vi.fn(),
    };
    const depsB: DirectionNotesDeps = {
      list: async () => [{ id: "dir_b", name: "Assistant B", notes: "fresh B notes" }],
      save: vi.fn(),
    };

    await mount(depsA);
    expect(signalsA).toHaveLength(1);
    expect(signalsA[0].aborted).toBe(false);

    await mount(depsB);
    expect(signalsA[0].aborted).toBe(true);
    expect(area("dir_b").value).toBe("fresh B notes");

    await act(async () => {
      pendingA.reject(new Error("stale assistant A error"));
      await Promise.allSettled([pendingA.promise]);
    });
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(area("dir_b").value).toBe("fresh B notes");

    const pendingA2 = deferred<DirectionNotesEntry[]>();
    const depsA2: DirectionNotesDeps = {
      list: () => pendingA2.promise,
      save: vi.fn(),
    };
    await mount(depsA2);
    await mount(depsB);
    await act(async () => {
      pendingA2.resolve([{ id: "stale_a", name: "Stale A", notes: "wrong scope" }]);
      await pendingA2.promise;
    });
    expect(host.querySelector('[data-direction="stale_a"]')).toBeNull();
    expect(area("dir_b").value).toBe("fresh B notes");
  });

  it("aborts in-flight load on unmount and does not issue follow-up /assistant requests", async () => {
    const leadersPending = deferred<{ leaders: DirectionNotesEntry[] }>();
    const paths: string[] = [];
    const signals: AbortSignal[] = [];
    const fake = ((path: string, init?: { signal?: AbortSignal }) => {
      paths.push(path);
      if (init?.signal) signals.push(init.signal);
      if (path === "/assistant/leaders") return leadersPending.promise;
      if (path === "/assistant") return Promise.resolve({ main: "main-1", conversations: [] });
      return Promise.resolve({});
    }) as unknown as Parameters<typeof directionNotesDeps>[0];

    await mount(directionNotesDeps(fake));
    expect(paths).toEqual(["/assistant/leaders"]);
    expect(signals).toHaveLength(1);
    expect(signals[0].aborted).toBe(false);

    act(() => root.unmount());
    expect(signals[0].aborted).toBe(true);

    await act(async () => {
      leadersPending.resolve({ leaders: LEADERS });
      await leadersPending.promise;
    });
    expect(paths).toEqual(["/assistant/leaders"]);
  });

  it("re-runs full list via reloadTick when a row fails without deps.reload", async () => {
    let calls = 0;
    const deps: DirectionNotesDeps = {
      list: async () => {
        calls += 1;
        if (calls === 1) return [{ id: "pin_fallback", title: "Fallback row", load_error: "transient read" }];
        return [{ id: "pin_fallback", title: "Fallback row", notes: "loaded via list" }];
      },
      save: vi.fn(),
    };

    await mount(deps);
    const rowRetry = host.querySelector<HTMLButtonElement>('[data-direction-retry="pin_fallback"]')!;
    expect(rowRetry).not.toBeNull();
    await act(async () => {
      rowRetry.click();
    });
    expect(calls).toBe(2);
    expect(area("pin_fallback").value).toBe("loaded via list");
  });

  it("shows error with Retry instead of empty state when leaders is empty and /assistant fails", async () => {
    const { ApiError } = await import("../../lib/api");
    let assistantCalls = 0;
    const fake = (async (path: string) => {
      if (path === "/assistant/leaders") return { leaders: [] };
      if (path === "/assistant") {
        assistantCalls += 1;
        if (assistantCalls === 1) throw new ApiError(500, "assistant read timeout", {});
        return {
          main: "main-1",
          pinned_conversations: [{ conversation_id: "pin_only", machine_id: "hub" }],
          conversations: [{ session_id: "pin_only", machine_id: "hub", title: "Pinned Only", status: "idle", assistant: true }],
        };
      }
      if (path === "/assistant/directions/pin_only") {
        return { name: "Pinned Only", notes: "Recovered pinned note" };
      }
      throw new ApiError(404, "not found", {});
    }) as unknown as Parameters<typeof directionNotesDeps>[0];

    await mount(directionNotesDeps(fake));
    expect(host.textContent).not.toContain(t("settings-directionnotes.empty"));
    const alert = host.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert!.textContent).toContain("assistant read timeout");

    const retryBtn = [...alert!.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("sidebar.retry"),
    )!;
    expect(retryBtn).toBeDefined();
    await act(async () => {
      retryBtn.click();
    });
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(area("pin_only").value).toBe("Recovered pinned note");
  });

  it("keeps rows mounted and preserves unsaved drafts during and after list Retry while syncing unmodified rows", async () => {
    const { ApiError } = await import("../../lib/api");
    let leadersCalls = 0;
    let assistantCalls = 0;
    const retryAssistant = deferred<{
      main: string;
      background_supervisor: string;
      pinned_conversations: { conversation_id: string; machine_id: string }[];
      conversations: { session_id: string; machine_id: string; title: string; status: string; assistant: boolean }[];
    }>();

    const fake = (async (path: string) => {
      if (path === "/assistant/leaders") {
        leadersCalls += 1;
        if (leadersCalls === 1) return { leaders: LEADERS };
        return {
          leaders: [
            { id: "conv_a", name: "Weather", project: "weather-app", notes: "Server updated Weather", notes_at: new Date().toISOString() },
            { id: "conv_b", title: "Infra", notes: "Server updated Infra", notes_at: new Date().toISOString() },
          ],
        };
      }
      if (path === "/assistant") {
        assistantCalls += 1;
        if (assistantCalls === 1) throw new ApiError(500, "assistant store unavailable", {});
        return retryAssistant.promise;
      }
      if (path === "/assistant/directions/pin_ops") {
        return { name: "Release checklist", project: "ops", notes: "Verify canary" };
      }
      throw new ApiError(404, "not found", {});
    }) as unknown as Parameters<typeof directionNotesDeps>[0];

    await mount(directionNotesDeps(fake));

    const areaABefore = area("conv_a");
    await act(async () => setValue(areaABefore, "Draft kept across retry"));
    expect(area("conv_a").value).toBe("Draft kept across retry");
    expect(button("conv_a", t("common.save")).disabled).toBe(false);

    const getRetryBtn = () =>
      [...host.querySelectorAll<HTMLButtonElement>('[role="alert"] button')].find(
        (b) => b.textContent?.trim() === t("sidebar.retry"),
      )!;

    await act(async () => {
      getRetryBtn().click();
    });

    // While Retry is in flight: rows stay mounted, draft stays intact, no Loading replaces them, and Retry is busy/disabled.
    expect(host.querySelector('[role="status"]')).toBeNull();
    expect(area("conv_a")).toBe(areaABefore);
    expect(area("conv_a").value).toBe("Draft kept across retry");
    expect(button("conv_a", t("common.save")).disabled).toBe(false);
    expect(getRetryBtn().disabled).toBe(true);
    expect(getRetryBtn().getAttribute("aria-busy")).toBe("true");

    // Clicking disabled/busy Retry again does not trigger a duplicate fetch.
    await act(async () => {
      getRetryBtn().click();
    });
    expect(leadersCalls).toBe(2);
    expect(assistantCalls).toBe(2);

    await act(async () => {
      retryAssistant.resolve({
        main: "main-1",
        background_supervisor: "bg-1",
        pinned_conversations: [{ conversation_id: "pin_ops", machine_id: "hub" }],
        conversations: [
          { session_id: "pin_ops", machine_id: "hub", title: "Release checklist", status: "idle", assistant: true },
        ],
      });
      await retryAssistant.promise;
    });

    // After Retry succeeds: banner clears, edited row stays mounted with its unsaved draft, clean row updates, new row mounts.
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(area("conv_a")).toBe(areaABefore);
    expect(area("conv_a").value).toBe("Draft kept across retry");
    expect(button("conv_a", t("common.save")).disabled).toBe(false);
    expect(area("conv_b").value).toBe("Server updated Infra");
    expect(area("pin_ops").value).toBe("Verify canary");

    // Reverting the dirty row restores the reconciled server baseline from the retry.
    await act(async () => button("conv_a", t("settings-assistantsettings.revert")).click());
    expect(area("conv_a").value).toBe("Server updated Weather");
    expect(button("conv_a", t("common.save")).disabled).toBe(true);
  });

  it("preserves mounted rows and unsaved drafts when list Retry fails completely, then recovers on a subsequent Retry", async () => {
    const secondAttempt = deferred<{ entries: DirectionNotesEntry[]; error?: string }>();
    let calls = 0;
    const listDetailed = vi.fn(() => {
      calls += 1;
      if (calls === 1) return Promise.resolve({ entries: LEADERS, error: "assistant store down" });
      if (calls === 2) return secondAttempt.promise;
      return Promise.resolve({
        entries: [
          ...LEADERS,
          { id: "pin_after", name: "Recovered chat", notes: "Ready" },
        ],
      });
    });

    await mount({ list: vi.fn(), listDetailed, save: vi.fn() });

    const areaABefore = area("conv_a");
    await act(async () => setValue(areaABefore, "Unsaved across failed retry"));

    const getRetryBtn = () =>
      [...host.querySelectorAll<HTMLButtonElement>('[role="alert"] button')].find(
        (b) => b.textContent?.trim() === t("sidebar.retry"),
      )!;

    await act(async () => {
      getRetryBtn().click();
    });
    expect(getRetryBtn().disabled).toBe(true);

    await act(async () => {
      secondAttempt.reject(new Error("leaders endpoint 503"));
      await Promise.allSettled([secondAttempt.promise]);
    });

    expect(area("conv_a")).toBe(areaABefore);
    expect(area("conv_a").value).toBe("Unsaved across failed retry");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("leaders endpoint 503");
    expect(getRetryBtn().disabled).toBe(false);

    await act(async () => {
      getRetryBtn().click();
    });
    expect(calls).toBe(3);
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(area("conv_a")).toBe(areaABefore);
    expect(area("conv_a").value).toBe("Unsaved across failed retry");
    expect(area("pin_after").value).toBe("Ready");
  });

  it("clears previous rows and drafts immediately when switching deps scope even with unsaved drafts or retry in flight", async () => {
    const signalsA: AbortSignal[] = [];
    const retryA = deferred<{ entries: DirectionNotesEntry[]; error?: string }>();
    let callsA = 0;
    const depsA: DirectionNotesDeps = {
      list: vi.fn(),
      listDetailed: (opts) => {
        if (opts?.signal) signalsA.push(opts.signal);
        callsA += 1;
        if (callsA === 1) return Promise.resolve({ entries: LEADERS, error: "assistant A error" });
        return retryA.promise;
      },
      save: vi.fn(),
    };
    const pendingB = deferred<{ entries: DirectionNotesEntry[]; error?: string }>();
    const depsB: DirectionNotesDeps = {
      list: vi.fn(),
      listDetailed: () => pendingB.promise,
      save: vi.fn(),
    };

    await mount(depsA);
    await act(async () => setValue(area("conv_a"), "Assistant A unsaved draft"));
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>('[role="alert"] button')].find(
      (b) => b.textContent?.trim() === t("sidebar.retry"),
    )!;
    await act(async () => {
      retryBtn.click();
    });
    expect(signalsA[1]?.aborted).toBe(false);

    // Switching assistant/credential scope immediately clears old rows/drafts/errors and aborts the previous retry.
    await mount(depsB);
    expect(signalsA[1]?.aborted).toBe(true);
    expect(host.querySelector('[data-direction="conv_a"]')).toBeNull();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(host.querySelector('[role="status"]')).not.toBeNull();

    // Even if the new scope has a direction with the same id, the old draft never leaks into it.
    await act(async () => {
      pendingB.resolve({
        entries: [{ id: "conv_a", name: "Assistant B Weather", notes: "Assistant B server note" }],
      });
      await pendingB.promise;
    });
    expect(area("conv_a").value).toBe("Assistant B server note");

    // Switching to a third scope whose initial load fails clears the previous scope's rows rather than keeping them.
    const depsC: DirectionNotesDeps = {
      list: async () => { throw new Error("assistant C down"); },
      save: vi.fn(),
    };
    await mount(depsC);
    expect(host.querySelectorAll("[data-direction]")).toHaveLength(0);
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("assistant C down");
  });

  it("keeps an unsaved draft editable if list Retry reports a transient row load_error and protects in-flight saves", async () => {
    const savePending = deferred<string>();
    const save = vi.fn(() => savePending.promise);
    let calls = 0;
    const listDetailed = vi.fn(() => {
      calls += 1;
      if (calls === 1) {
        return Promise.resolve({
          entries: [{ id: "conv_a", name: "Weather", notes: "Original" }],
          error: "partial failure",
        });
      }
      if (calls === 2) {
        return Promise.resolve({
          entries: [{ id: "conv_a", name: "Weather", load_error: "row read 500" }],
          error: "partial failure 2",
        });
      }
      return Promise.resolve({
        entries: [{ id: "conv_a", name: "Weather", notes: "Original" }],
      });
    });

    await mount({ list: vi.fn(), listDetailed, save });
    await act(async () => setValue(area("conv_a"), "Local edit"));

    const getRetryBtn = () =>
      [...host.querySelectorAll<HTMLButtonElement>('[role="alert"] button')].find(
        (b) => b.textContent?.trim() === t("sidebar.retry"),
      )!;

    // A transient per-row load_error on list Retry must not replace the dirty textarea and discard the draft.
    await act(async () => {
      getRetryBtn().click();
    });
    expect(host.querySelector('[data-direction-load-error="conv_a"]')).toBeNull();
    expect(area("conv_a").value).toBe("Local edit");

    // Start saving while clicking list Retry; stale GET must not overwrite the in-flight save baseline.
    await act(async () => {
      button("conv_a", t("common.save")).click();
      getRetryBtn().click();
    });
    expect(save).toHaveBeenCalledWith("conv_a", "Local edit");
    expect(area("conv_a").value).toBe("Local edit");

    await act(async () => {
      savePending.resolve("Local edit");
      await savePending.promise;
    });
    expect(area("conv_a").value).toBe("Local edit");
    expect(button("conv_a", t("common.save")).disabled).toBe(true);
  });

  it("fences list Retry reconciliation against note and policy PUTs completed after Retry captured an older leaders snapshot", async () => {
    const { ApiError } = await import("../../lib/api");
    let leadersCalls = 0;
    let assistantCalls = 0;
    const retryPinnedDetail = deferred<{
      name?: string;
      project?: string;
      notes?: string;
      notes_at?: string;
      auto_review_policy?: "" | "off" | "on_demand" | "before_leader";
    }>();
    const putCalls: { path: string; json?: unknown }[] = [];

    const fake = (async (path: string, init?: { method?: string; json?: unknown }) => {
      if (init?.method === "PUT") {
        putCalls.push({ path, json: init.json });
        if (path === "/assistant/directions/conv_a/notes") {
          return { notes: String((init.json as { notes?: string })?.notes ?? "") };
        }
        if (path === "/assistant/directions/conv_a/auto-review-policy") {
          return { auto_review_policy: (init.json as { auto_review_policy?: string })?.auto_review_policy ?? "" };
        }
      }
      if (path === "/assistant/leaders") {
        leadersCalls += 1;
        if (leadersCalls === 1) {
          return {
            leaders: [
              { id: "conv_a", name: "Weather", project: "weather-app", notes: "Original A", auto_review_policy: "on_demand" },
              { id: "conv_b", title: "Infra", notes: "Original B", auto_review_policy: "off" },
              { id: "conv_c", title: "Release", notes: "Original C", auto_review_policy: "on_demand" },
            ],
          };
        }
        // Retry's /leaders snapshot predates the user's completed PUTs on conv_a, while carrying newer server data for conv_b/conv_c.
        return {
          leaders: [
            { id: "conv_a", name: "Weather", project: "weather-v2", notes: "Original A", auto_review_policy: "on_demand" },
            { id: "conv_b", title: "Infra", notes: "Server updated B", auto_review_policy: "before_leader" },
            { id: "conv_c", title: "Release", notes: "Server updated C", auto_review_policy: "off" },
          ],
        };
      }
      if (path === "/assistant") {
        assistantCalls += 1;
        if (assistantCalls === 1) {
          throw new ApiError(500, "assistant store unavailable", {});
        }
        return {
          main: "main-1",
          background_supervisor: "bg-1",
          pinned_conversations: [{ conversation_id: "pin_ops", machine_id: "hub" }],
          conversations: [
            { session_id: "pin_ops", machine_id: "hub", title: "Ops pin", status: "idle", assistant: true },
          ],
        };
      }
      if (path === "/assistant/directions/pin_ops") {
        return retryPinnedDetail.promise;
      }
      throw new ApiError(404, "not found", {});
    }) as unknown as Parameters<typeof directionNotesDeps>[0];

    await mount(directionNotesDeps(fake));

    // Leave an unsaved draft on conv_c before clicking Retry.
    await act(async () => setValue(area("conv_c"), "Unsaved draft C"));

    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>('[role="alert"] button')].find(
      (b) => b.textContent?.trim() === t("sidebar.retry"),
    )!;
    expect(retryBtn).toBeDefined();

    // Start Retry: /assistant/leaders resolves with the older snapshot, then blocks on pinned detail.
    await act(async () => {
      retryBtn.click();
    });
    expect(leadersCalls).toBe(2);
    expect(assistantCalls).toBe(2);

    // While Retry is still awaiting pinned details, complete BOTH a note PUT and a policy PUT on conv_a.
    await act(async () => setValue(area("conv_a"), "Acknowledged A"));
    await act(async () => {
      button("conv_a", t("common.save")).click();
    });
    const policyA = host.querySelector<HTMLSelectElement>('[data-direction="conv_a"] select')!;
    await act(async () => {
      policyA.value = "before_leader";
      policyA.dispatchEvent(new Event("change", { bubbles: true }));
    });
    // Both PUTs are already completed (busyRef/policyBusyRef are both false).
    expect(button("conv_a", t("common.save")).disabled).toBe(true);
    expect(policyA.disabled).toBe(false);
    expect(area("conv_a").value).toBe("Acknowledged A");
    expect(policyA.value).toBe("before_leader");
    expect(putCalls).toHaveLength(2);

    // Now finish Retry so the older leaders snapshot reconciles into the mounted rows.
    await act(async () => {
      retryPinnedDetail.resolve({ name: "Ops pin", notes: "Pinned note", auto_review_policy: "on_demand" });
      await retryPinnedDetail.promise;
    });

    // Acknowledged note and policy on conv_a must NOT be overwritten by the older leaders snapshot.
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(area("conv_a").value).toBe("Acknowledged A");
    expect(button("conv_a", t("common.save")).disabled).toBe(true);
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_a"] select')!.value).toBe("before_leader");
    expect(host.querySelector('[data-direction="conv_a"]')!.textContent).toContain("weather-v2");

    // Verify conv_a's baseline (not just textarea text) remained "Acknowledged A" by editing and reverting.
    await act(async () => setValue(area("conv_a"), "Temporary edit"));
    await act(async () => button("conv_a", t("settings-assistantsettings.revert")).click());
    expect(area("conv_a").value).toBe("Acknowledged A");

    // Unmodified conv_b merged cleanly, conv_c kept its unsaved draft while updating policy & baseline, and pin_ops mounted.
    expect(area("conv_b").value).toBe("Server updated B");
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_b"] select')!.value).toBe("before_leader");
    expect(area("conv_c").value).toBe("Unsaved draft C");
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_c"] select')!.value).toBe("off");
    await act(async () => button("conv_c", t("settings-assistantsettings.revert")).click());
    expect(area("conv_c").value).toBe("Server updated C");
    expect(area("pin_ops").value).toBe("Pinned note");
  });

  it("fences writes started before Retry that complete before Retry applies, keeps per-field fencing independent, and lets a later Retry sync", async () => {
    const noteSaveA = deferred<string>();
    const policySaveB = deferred<"" | "off" | "on_demand" | "before_leader">();
    const retry1 = deferred<{ entries: DirectionNotesEntry[]; error?: string }>();
    const retry2 = deferred<{ entries: DirectionNotesEntry[]; error?: string }>();
    let listCalls = 0;

    const listDetailed = vi.fn(() => {
      listCalls += 1;
      if (listCalls === 1) {
        return Promise.resolve({
          entries: [
            { id: "conv_a", name: "Alpha", notes: "A0", auto_review_policy: "off" as const },
            { id: "conv_b", name: "Beta", notes: "B0", auto_review_policy: "off" as const },
            { id: "conv_err", name: "Gamma", notes: "G0", auto_review_policy: "off" as const },
          ],
          error: "partial 1",
        });
      }
      if (listCalls === 2) return retry1.promise;
      return retry2.promise;
    });

    const save = vi.fn((id: string, notes: string) => {
      if (id === "conv_a") return noteSaveA.promise;
      return Promise.resolve(notes);
    });
    const savePolicy = vi.fn((id: string, policy: "" | "off" | "on_demand" | "before_leader") => {
      if (id === "conv_b") return policySaveB.promise;
      return Promise.resolve(policy);
    });

    await mount({ list: vi.fn(), listDetailed, save, savePolicy });

    // Start conv_a note PUT and conv_b policy PUT BEFORE clicking Retry.
    await act(async () => setValue(area("conv_a"), "A1 saved"));
    await act(async () => {
      button("conv_a", t("common.save")).click();
      const selB = host.querySelector<HTMLSelectElement>('[data-direction="conv_b"] select')!;
      selB.value = "on_demand";
      selB.dispatchEvent(new Event("change", { bubbles: true }));
    });

    const getRetryBtn = () =>
      [...host.querySelectorAll<HTMLButtonElement>('[role="alert"] button')].find(
        (b) => b.textContent?.trim() === t("sidebar.retry"),
      )!;

    // Start Retry 1 while both writes are still in flight.
    await act(async () => {
      getRetryBtn().click();
    });

    // Complete conv_a note PUT, conv_b policy PUT, and a conv_err note PUT BEFORE Retry 1 resolves.
    await act(async () => {
      noteSaveA.resolve("A1 saved");
      policySaveB.resolve("on_demand");
      await Promise.all([noteSaveA.promise, policySaveB.promise]);
    });
    // Start a follow-up unsaved draft on conv_a after A1 saved, and complete a save on conv_err.
    await act(async () => {
      setValue(area("conv_a"), "A1 saved + draft 2");
      setValue(area("conv_err"), "G1 saved");
    });
    await act(async () => {
      button("conv_err", t("common.save")).click();
    });

    // Retry 1 resolves with older snapshot for conv_a/conv_b and a stale load_error for conv_err.
    await act(async () => {
      retry1.resolve({
        entries: [
          { id: "conv_a", name: "Alpha", notes: "A0", auto_review_policy: "before_leader" },
          { id: "conv_b", name: "Beta", notes: "B1 server", auto_review_policy: "off" },
          { id: "conv_err", name: "Gamma", load_error: "stale row 500" },
        ],
        error: "partial 2",
      });
      await retry1.promise;
    });

    // conv_a: note fenced (draft kept AND base stays "A1 saved"), while unfenced policy syncs to "before_leader".
    expect(area("conv_a").value).toBe("A1 saved + draft 2");
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_a"] select')!.value).toBe("before_leader");
    await act(async () => button("conv_a", t("settings-assistantsettings.revert")).click());
    expect(area("conv_a").value).toBe("A1 saved");

    // conv_b: policy fenced ("on_demand"), while unfenced note syncs to "B1 server".
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_b"] select')!.value).toBe("on_demand");
    expect(area("conv_b").value).toBe("B1 server");

    // conv_err: stale load_error does not clobber a row whose write completed after Retry 1 began.
    expect(host.querySelector('[data-direction-load-error="conv_err"]')).toBeNull();
    expect(area("conv_err").value).toBe("G1 saved");

    // Retry 2 starts AFTER all prior writes completed, so fresh server values from another client apply cleanly.
    await act(async () => {
      getRetryBtn().click();
    });
    await act(async () => {
      retry2.resolve({
        entries: [
          { id: "conv_a", name: "Alpha", notes: "A2 remote", auto_review_policy: "off" },
          { id: "conv_b", name: "Beta", notes: "B2 remote", auto_review_policy: "before_leader" },
          { id: "conv_err", name: "Gamma", notes: "G2 remote", auto_review_policy: "on_demand" },
        ],
      });
      await retry2.promise;
    });

    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(area("conv_a").value).toBe("A2 remote");
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_a"] select')!.value).toBe("off");
    expect(area("conv_b").value).toBe("B2 remote");
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_b"] select')!.value).toBe("before_leader");
    expect(area("conv_err").value).toBe("G2 remote");
  });

  it("does not fence Retry reconciliation after a failed note or policy PUT", async () => {
    const retryPending = deferred<{ entries: DirectionNotesEntry[]; error?: string }>();
    let listCalls = 0;
    const listDetailed = vi.fn(() => {
      listCalls += 1;
      if (listCalls === 1) {
        return Promise.resolve({
          entries: [
            { id: "conv_a", name: "Alpha", notes: "A0", auto_review_policy: "off" as const },
            { id: "conv_b", name: "Beta", notes: "B0", auto_review_policy: "off" as const },
          ],
          error: "partial",
        });
      }
      return retryPending.promise;
    });

    await mount({
      list: vi.fn(),
      listDetailed,
      save: async () => { throw new Error("save 500"); },
      savePolicy: async () => { throw new Error("policy 500"); },
    });

    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>('[role="alert"] button')].find(
      (b) => b.textContent?.trim() === t("sidebar.retry"),
    )!;
    await act(async () => {
      retryBtn.click();
    });

    // Both PUTs fail while Retry is in flight.
    await act(async () => setValue(area("conv_a"), "Unsaved failed draft"));
    await act(async () => {
      button("conv_a", t("common.save")).click();
      const selB = host.querySelector<HTMLSelectElement>('[data-direction="conv_b"] select')!;
      selB.value = "before_leader";
      selB.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_b"] select')!.value).toBe("off");

    await act(async () => {
      retryPending.resolve({
        entries: [
          { id: "conv_a", name: "Alpha", notes: "A1 server", auto_review_policy: "on_demand" },
          { id: "conv_b", name: "Beta", notes: "B1 server", auto_review_policy: "on_demand" },
        ],
      });
      await retryPending.promise;
    });

    // conv_a preserves the failed draft in textarea, while updating baseline to "A1 server".
    expect(area("conv_a").value).toBe("Unsaved failed draft");
    await act(async () => button("conv_a", t("settings-assistantsettings.revert")).click());
    expect(area("conv_a").value).toBe("A1 server");
    // conv_b's policy was rolled back on failure, so Retry's server policy applies cleanly.
    expect(host.querySelector<HTMLSelectElement>('[data-direction="conv_b"] select')!.value).toBe("on_demand");
  });
});
