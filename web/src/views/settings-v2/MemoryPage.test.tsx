// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { setRosterDefault } from "../../lib/manager-choice";
import { DEFAULT_MEMORY_QUALITY_SETTINGS } from "../../lib/memory-quality";
import { Toasts } from "../../ui/atoms";
import { MemoryPage } from "./MemoryPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

async function flush(times = 10) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function memoryGroup(anchor: string) {
  const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`);
  expect(group, anchor).not.toBeNull();
  return group!;
}

function memoryGroupToggle(anchor: string) {
  const toggle = memoryGroup(anchor).querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]');
  expect(toggle, anchor).not.toBeNull();
  return toggle!;
}

function expectMemoryGroupOpen(anchor: string, open: boolean) {
  expect(memoryGroupToggle(anchor).getAttribute("aria-expanded"), anchor).toBe(String(open));
  const body = memoryGroup(anchor).querySelector(".rounded-card");
  expect(body, anchor).not.toBeNull();
  expect(body!.closest("[inert]") !== null, anchor).toBe(!open);
}

async function expandMemoryGroup(anchor: string) {
  if (memoryGroupToggle(anchor).getAttribute("aria-expanded") !== "true") {
    await act(async () => memoryGroupToggle(anchor).click());
    await flush();
  }
  expectMemoryGroupOpen(anchor, true);
}

async function foldMemoryGroup(anchor: string) {
  await act(async () => memoryGroupToggle(anchor).click());
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 500));
  });
  await flush();
  expectMemoryGroupOpen(anchor, false);
}

async function renderMemory(path = "/settings?tab=memory") {
  history.replaceState(null, "", path);
  await act(async () => root.render(<MemoryPage manager="assistant" onOpenPermissions={() => {}} />));
  await flush(15);
}

function installMemoryFoldFetch() {
  const state = {
    profile: {
      manager: "assistant",
      notes: "Keep updates concise.",
      memory_dreaming: false,
      memory_extension_standing_bytes: 4096,
      task_lessons: false,
    },
    dreamState: "waiting",
    dreamError: false,
    dreamPayload: undefined as Record<string, unknown> | undefined,
    dreamGets: 0,
    history: [] as Array<Record<string, unknown>>,
    proposals: [] as Array<Record<string, unknown>>,
    proposalsFailure: undefined as 403 | 404 | 503 | "offline" | undefined,
    holdProposals: undefined as ((resolve: (response: Response) => void) => void) | undefined,
    proposalPayload: undefined as unknown,
    approvalFailure: 500,
    proposalGets: 0,
    approvalPosts: [] as string[],
    regressionCount: 0,
    preferenceEvidence: undefined as Record<string, unknown> | undefined,
    quality: { ...DEFAULT_MEMORY_QUALITY_SETTINGS },
  };
  vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    if (url.includes("/assistant/memory/dreams/proposals/") && method === "POST") {
      state.approvalPosts.push(url);
      return json({ error: "proposal action failed" }, state.approvalFailure);
    }
    if (url.endsWith("/assistant/memory/dreams/proposals") && method === "GET") {
      state.proposalGets++;
      if (state.holdProposals) return new Promise<Response>(state.holdProposals);
      if (state.proposalsFailure === "offline") throw new TypeError("Network unavailable");
      if (state.proposalsFailure) return json({ error: "proposal read failure" }, state.proposalsFailure);
      if (state.proposalPayload !== undefined) return json(state.proposalPayload);
      return json({
        proposals: state.proposals,
        regression_count: state.regressionCount,
        preference_evidence: state.preferenceEvidence,
      });
    }
    if (url.endsWith("/assistant/memory/dreams") && method === "GET") {
      state.dreamGets++;
      return state.dreamError
        ? json({ error: "dream load failed" }, 503)
        : json(state.dreamPayload ?? { current: { state: state.dreamState }, history: state.history });
    }
    if (url.endsWith("/assistant/memory/settings") && method === "PUT") {
      state.quality = JSON.parse(String(init?.body ?? "{}")) as typeof state.quality;
      return json(state.quality);
    }
    if (url.endsWith("/assistant/memory/settings")) return json(state.quality);
    if (url.endsWith("/assistant/memory/quality-report")) return json({ enabled: false });
    if (url.includes("/assistant/directions/notes")) return json({ directions: [] });
    if (url.includes("/assistant/memory?view=cards")) return json({ files: [] });
    if (url.endsWith("/assistant") && method === "PUT") {
      state.profile = { ...state.profile, ...JSON.parse(String(init?.body ?? "{}")) };
      return json(state.profile);
    }
    if (url.endsWith("/assistant")) return json(state.profile);
    return json({});
  }));
  return state;
}

const byTestId = (id: string) => host.querySelector(`[data-testid="${id}"]`);

function proposalSection() {
  const section = byTestId("memory-dream-proposals");
  expect(section).not.toBeNull();
  return section!;
}

function proposalReadRetry() {
  const alert = [...memoryGroup("memory-dreaming").querySelectorAll('[role="alert"]')]
    .find((element) => element.textContent?.includes("load the pending suggestions"));
  expect(alert).toBeDefined();
  const retry = alert?.querySelector("button");
  expect(retry?.textContent).toBe("Retry");
  return retry!;
}

const emptyProposalReceipt = () => byTestId("memory-dream-proposal-empty-receipt");

function visibleProposalIds() {
  return [...host.querySelectorAll('[data-testid="memory-dream-proposals"] > [data-testid^="memory-dream-proposal-"]')]
    .map((card) => card.getAttribute("data-testid")!.slice("memory-dream-proposal-".length));
}

function pendingProposal(id: string) {
  return { id, scope: "entity_style", status: "pending", entity_label: id, lang: "en", after: "Short updates", pairs: [] };
}

async function refreshDreams() {
  await act(async () => window.dispatchEvent(new Event("focus")));
  await flush();
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  localStorage.clear();
  history.replaceState(null, "", "/settings?tab=memory");
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  setToken("synthetic-credential");
  setRosterDefault("assistant");
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setToken("");
  localStorage.clear();
  history.replaceState(null, "", "/settings");
});

describe("MemoryPage", () => {
  it("guards toggles against rapid double-clicks, validates manager on task_lessons, and suppresses post-unmount updates", async () => {
    const puts: Array<Record<string, unknown>> = [];
    let resolveDreaming!: (res: Response) => void;
    let taskLessonsReply: Record<string, unknown> = { manager: "other-manager", task_lessons: true };

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url.includes("/assistant/memory/dreams")) return json({ runs: [] });
      if (url.includes("/assistant/directions/notes")) return json({ directions: [] });
      if (url.includes("/assistant/memory?view=cards")) return json({ files: [] });
      if (url.endsWith("/assistant") && method === "GET") {
        return json({
          manager: "assistant",
          notes: "",
          memory_dreaming: false,
          memory_extension_standing_bytes: 4096,
          task_lessons: false,
        });
      }
      if (url.endsWith("/assistant") && method === "PUT") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        puts.push(body);
        if ("memory_dreaming" in body) {
          return new Promise<Response>((resolve) => { resolveDreaming = resolve; });
        }
        if ("task_lessons" in body) {
          return json(taskLessonsReply);
        }
      }
      return json({});
    }));

    await act(async () => root.render(<MemoryPage manager="assistant" onOpenPermissions={() => {}} />));
    await flush();
    await expandMemoryGroup("memory-dreaming");

    // 1. Cross-manager response for task_lessons must be rejected and rolled back.
    const lessonsSwitch = host.querySelector<HTMLButtonElement>('[data-settings-row="task-lessons"] [role="switch"]')!;
    expect(lessonsSwitch.getAttribute("aria-checked")).toBe("false");
    await act(async () => lessonsSwitch.click());
    await flush();
    expect(puts.filter((p) => "task_lessons" in p)).toHaveLength(1);
    expect(lessonsSwitch.getAttribute("aria-checked")).toBe("false");

    // 2. Valid manager confirmation persists task_lessons.
    taskLessonsReply = { manager: "assistant", task_lessons: true };
    await act(async () => lessonsSwitch.click());
    await flush();
    expect(lessonsSwitch.getAttribute("aria-checked")).toBe("true");

    // 3. Rapid double-click on memory_dreaming sends only one PUT request.
    const dreamSwitch = host.querySelector<HTMLButtonElement>('[data-settings-row="memory-dreaming-switch"] [role="switch"]')!;
    await act(async () => {
      dreamSwitch.click();
      dreamSwitch.click();
    });
    expect(puts.filter((p) => "memory_dreaming" in p)).toHaveLength(1);

    // 4. Unmounting while PUT is in flight suppresses late resolution errors/state updates cleanly.
    await act(async () => root.unmount());
    await act(async () => {
      resolveDreaming(json({ error: "late failure" }, 500));
      await Promise.resolve();
    });
  });

  it("surfaces memory refresh errors over cached entries and passes live refreshed entries to MemoryDialog", async () => {
    let memoryCall = 0;
    let failNextMemoryLoad = false;
    let serverBody = "**Initial body**";
    let serverRevision = "rev-1";

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url.includes("/assistant/memory/dreams")) return json({ runs: [] });
      if (url.includes("/assistant/directions/notes")) return json({ directions: [] });
      if (url.includes("/assistant/memory?view=cards")) {
        memoryCall += 1;
        if (failNextMemoryLoad) return json({ user_message: "memory refresh boom" }, 500);
        return json({
          files: [{
            name: "note.md",
            content: "",
            card: { title: "Work note", category: "project", body: serverBody, revision: serverRevision, edit_metadata: true },
          }],
        });
      }
      if (url.includes("/assistant/memory/note.md") && method === "PATCH") {
        // Simulate a 409 conflict while the server now has rev-2.
        serverBody = "**Refreshed body from server**";
        serverRevision = "rev-2";
        return json({ error: "revision conflict" }, 409);
      }
      if (url.endsWith("/assistant")) {
        return json({ manager: "assistant", notes: "" });
      }
      return json({});
    }));

    await act(async () => root.render(<MemoryPage manager="assistant" onOpenPermissions={() => {}} />));
    await flush();

    // Open the memory dialog, edit, hit 409 (which triggers loadMemory -> rev-2), then cancel to inspect fresh entry.
    const rowBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Work note"))!;
    await act(async () => rowBtn.click());
    await flush();

    const dialogBtn = (label: string) =>
      [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === label)!;
    await act(async () => dialogBtn("Edit").click());
    const textarea = document.querySelector<HTMLTextAreaElement>('[role="dialog"] textarea')!;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      setter.call(textarea, "My conflicting edit");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => dialogBtn("Save").click());
    await flush();
    expect(memoryCall).toBe(2);

    await act(async () => dialogBtn("Cancel").click());
    await flush();
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("**Refreshed body from server**");

    // Next refresh fails while cached entries remain: error must be surfaced with Retry, and Retry clears it.
    failNextMemoryLoad = true;
    await act(async () => dialogBtn("Edit").click());
    const ta2 = document.querySelector<HTMLTextAreaElement>('[role="dialog"] textarea')!;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      setter.call(ta2, "Another edit");
      ta2.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => dialogBtn("Save").click());
    await flush();
    // Close dialog to inspect memory card group error banner.
    const closeBtn = document.querySelector<HTMLButtonElement>('[role="dialog"] button[aria-label="Close"]') ?? dialogBtn("Cancel");
    await act(async () => closeBtn.click());
    await flush();

    expect(host.textContent).toContain("memory refresh boom");
    expect(host.textContent).not.toContain("HTTP 500");
    expect(host.textContent).toContain("Work note");

    failNextMemoryLoad = false;
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-group="memory-files"] button')].find((b) => b.textContent?.includes("Retry"))!;
    await act(async () => retryBtn.click());
    await flush();
    expect(host.textContent).not.toContain("memory refresh boom");
  });

  it("wires MemoryQualityControls with MemoryDreams so enabling style gate refreshes proposal evidence immediately", async () => {
    let qualitySettings = {
      quality_report: false,
      task_outcome_evidence: false,
      preference_source_evidence: false,
      weighted_lexical_ranking: false,
      unique_project_alias: false,
      repeat_memory_cooldown: false,
      style_regression_gate: false,
      budget_fairness: false,
    };
    let proposalFetches = 0;

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url.endsWith("/assistant/memory/settings") && method === "GET") {
        return json(qualitySettings);
      }
      if (url.endsWith("/assistant/memory/settings") && method === "PUT") {
        qualitySettings = JSON.parse(String(init?.body ?? "{}")) as typeof qualitySettings;
        return json(qualitySettings);
      }
      if (url.endsWith("/assistant/memory/dreams/proposals")) {
        proposalFetches += 1;
        return json({
          proposals: [
            {
              id: "prop-style-live",
              scope: "entity_style",
              status: "pending",
              entity_key: "chats:team",
              entity_label: "Weekly Sync",
              entity_kind: "chats",
              lang: "en",
              after: "Short updates",
              pairs: [{ before: "Hello everyone, quick note.", after: "Quick note." }],
              summary: "1 tone example",
              created_at: "2026-12-15T10:00:00Z",
              ...(qualitySettings.style_regression_gate
                ? {
                    regression: {
                      status: "missing",
                      pass: 0,
                      fail: 0,
                      unverified: 0,
                      executable: 0,
                      hard_block: 0,
                      required_executable: 20,
                    },
                  }
                : {}),
            },
          ],
          regression_count: 4,
          ...(qualitySettings.preference_source_evidence
            ? { preference_evidence: { status: "verified", source_message_count: 3 } }
            : {}),
        });
      }
      if (url.endsWith("/assistant/memory/dreams")) {
        return json({ current: { state: "waiting" }, history: [] });
      }
      if (url.includes("/assistant/directions/notes")) return json({ directions: [] });
      if (url.includes("/assistant/memory?view=cards")) return json({ files: [] });
      if (url.endsWith("/assistant")) {
        return json({
          manager: "assistant",
          notes: "",
          memory_dreaming: true,
          memory_extension_standing_bytes: 4096,
          task_lessons: false,
        });
      }
      return json({});
    }));

    await act(async () => root.render(<MemoryPage manager="assistant" onOpenPermissions={() => {}} />));
    await flush(15);

    expect(proposalFetches).toBe(1);
    expect(host.querySelector('[data-testid="memory-dream-proposal-regression"]')).toBeNull();
    expectMemoryGroupOpen("memory-dreaming", true);
    await expandMemoryGroup("memory-quality");

    // Turning on style_regression_gate triggers an immediate MemoryDreams refresh showing the gate status.
    const gateSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="memory-quality-style-regression-gate"] [role="switch"]',
    )!;
    await act(async () => gateSwitch.click());
    await flush(15);

    expect(proposalFetches).toBe(2);
    expect(host.querySelector('[data-testid="memory-dream-proposal-regression"]')?.textContent).toContain(
      "Replay check needed",
    );
  });

  it("keeps everyday Memory groups direct, folds both expert groups, and supports manual round trips", async () => {
    installMemoryFoldFetch();
    await renderMemory();

    for (const anchor of ["knows", "memory-files", "direction-notes"]) {
      const group = memoryGroup(anchor);
      expect(group.querySelector('[data-group-title] button[aria-expanded]'), anchor).toBeNull();
      expect(group.querySelector(".rounded-card")!.closest("[inert]"), anchor).toBeNull();
    }
    expectMemoryGroupOpen("memory-dreaming", false);
    expectMemoryGroupOpen("memory-quality", false);

    await expandMemoryGroup("memory-dreaming");
    expect(memoryGroup("memory-dreaming").querySelector('[data-settings-row="standing-memory"]')!.closest("[inert]")).toBeNull();
    await foldMemoryGroup("memory-dreaming");

    await expandMemoryGroup("memory-quality");
    const quality = memoryGroup("memory-quality");
    expect(quality.querySelectorAll("button[aria-expanded]")).toHaveLength(1);
    expect(quality.querySelector('[data-settings-row="memory-quality-quality-report"]')!.closest("[inert]")).toBeNull();
    await foldMemoryGroup("memory-quality");
  });

  it.each([
    "memory-dreaming",
    "memory-dreaming-switch",
    "standing-memory",
    "task-lessons",
    "memory-quality",
    "memory-quality-repeat-memory-cooldown",
    "memory-quality-quality-report",
  ])("reveals the complete expert group for a direct #%s link", async (anchor) => {
    installMemoryFoldFetch();
    await renderMemory(`/settings?tab=memory#${anchor}`);

    const groupAnchor = anchor.startsWith("memory-quality") ? "memory-quality" : "memory-dreaming";
    expectMemoryGroupOpen(groupAnchor, true);
    const target = anchor === groupAnchor
      ? memoryGroup(groupAnchor).querySelector(".rounded-card")
      : memoryGroup(groupAnchor).querySelector(`[data-settings-row="${anchor}"]`);
    expect(target, anchor).not.toBeNull();
    expect(target!.closest("[inert]"), anchor).toBeNull();
    expect(memoryGroup(groupAnchor).querySelectorAll("button[aria-expanded]")).toHaveLength(1);
  });

  it("reveals a new running edge and keeps a manual fold through unrelated refreshes", async () => {
    const state = installMemoryFoldFetch();
    await renderMemory();
    expectMemoryGroupOpen("memory-dreaming", false);

    state.dreamState = "running";
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expectMemoryGroupOpen("memory-dreaming", true);

    await foldMemoryGroup("memory-dreaming");
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expectMemoryGroupOpen("memory-dreaming", false);

    state.dreamState = "waiting";
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    state.dreamState = "running";
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expectMemoryGroupOpen("memory-dreaming", true);
  });

  it("reveals pending proposal feedback without nested history or source folds", async () => {
    const state = installMemoryFoldFetch();
    state.history = [{
      id: "run-earlier",
      kind: "communication_style",
      state: "failed",
      started_at: "2026-12-14T10:00:00Z",
      reason: "memory",
    }];
    state.proposals = [{
      id: "prop-fold",
      scope: "entity_style",
      status: "pending",
      entity_key: "chats:team",
      entity_label: "Weekly Sync",
      entity_kind: "chats",
      lang: "en",
      after: "Short updates",
      pairs: [],
      summary: "1 tone example",
      created_at: "2026-12-15T10:00:00Z",
      sources: [{ href: "/persona/chat?machine=computer&manager=assistant", kind: "message", label: "Source thread" }],
    }];
    await renderMemory();

    expectMemoryGroupOpen("memory-dreaming", true);
    const group = memoryGroup("memory-dreaming");
    expect(group.querySelectorAll("button[aria-expanded]")).toHaveLength(1);
    expect(group.textContent).toContain("Source thread");
    expect(group.textContent).toContain("Failed");
    expect(group.querySelector("a")?.textContent).toBe("Source thread");

    await foldMemoryGroup("memory-dreaming");
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expectMemoryGroupOpen("memory-dreaming", false);
  });

  it("reveals a MemoryDreams load error and respects a later manual fold", async () => {
    const state = installMemoryFoldFetch();
    state.dreamError = true;
    await renderMemory();

    expectMemoryGroupOpen("memory-dreaming", true);
    expect(memoryGroup("memory-dreaming").querySelector('[role="alert"]')).not.toBeNull();
    await foldMemoryGroup("memory-dreaming");
    await act(async () => root.render(<MemoryPage manager="assistant" onOpenPermissions={() => {}} />));
    await flush();
    expectMemoryGroupOpen("memory-dreaming", false);
  });

  it("reveals a first proposal read failure once and keeps a manual fold through repeated failures", async () => {
    const state = installMemoryFoldFetch();
    state.proposalsFailure = 503;
    await renderMemory();

    expectMemoryGroupOpen("memory-dreaming", true);
    expect(proposalReadRetry().closest("[inert]")).toBeNull();
    expect(memoryGroup("memory-dreaming").querySelector('[data-testid="memory-dreams"] [role="status"]')).not.toBeNull();
    expect(state.proposalGets).toBe(1);

    await foldMemoryGroup("memory-dreaming");
    await refreshDreams();
    expect(state.proposalGets).toBe(2);
    expectMemoryGroupOpen("memory-dreaming", false);
    expect(proposalReadRetry().closest("[inert]")).not.toBeNull();
  });

  it("drops the failed proposal snapshot, keeps the history sources, and retries with GET only", async () => {
    const state = installMemoryFoldFetch();
    const historyRun = {
      id: "run-preferences",
      kind: "preferences",
      state: "applied",
      change: {
        summary: "History run details",
        before: "Old memory",
        after: "Updated memory",
        sources: [{ href: "/persona/chat?machine=computer&manager=assistant", kind: "message", label: "History source" }],
      },
    };
    state.history = [historyRun];
    state.proposals = [pendingProposal("previous")];
    state.regressionCount = 4;
    state.preferenceEvidence = { status: "verified", run_id: historyRun.id, source_message_count: 3 };
    await renderMemory();

    const group = memoryGroup("memory-dreaming");
    expect(proposalSection().textContent).toContain("1");
    expect(visibleProposalIds()).toEqual(["previous"]);
    expect(byTestId("memory-dream-regression-note")).not.toBeNull();
    expect(byTestId("memory-dream-preference-evidence")).not.toBeNull();
    const inspect = [...group.querySelectorAll("button")].find((button) => button.textContent?.includes("History run details"));
    expect(inspect).toBeDefined();
    await act(async () => inspect!.click());
    const review = document.querySelector('[role="dialog"]');
    expect(review?.textContent).toContain("History source");
    expect(review?.querySelector('[data-testid="dream-review-preference-evidence"]')).not.toBeNull();

    state.proposalsFailure = 503;
    await refreshDreams();
    proposalReadRetry();
    expect(visibleProposalIds()).toEqual([]);
    expect(byTestId("memory-dream-proposals")).toBeNull();
    expect(byTestId("memory-dream-regression-note")).toBeNull();
    expect(byTestId("memory-dream-preference-evidence")).toBeNull();
    expect(group.textContent).toContain("History run details");
    expect(review?.isConnected).toBe(true);
    expect(review?.textContent).toContain("History source");
    expect(review?.querySelector('[data-testid="dream-review-preference-evidence"]')).toBeNull();
    await act(async () => [...review!.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Close")!.click());

    state.proposalsFailure = undefined;
    state.proposals = [pendingProposal("fresh-a"), pendingProposal("fresh-b")];
    state.regressionCount = 0;
    state.preferenceEvidence = undefined;
    const retry = proposalReadRetry();
    await act(async () => retry.click());
    await flush();
    expect(visibleProposalIds()).toEqual(["fresh-a", "fresh-b"]);
    expect(proposalSection().textContent).toContain("2");
    expect(proposalSection().querySelector('[role="alert"]')).toBeNull();
    expect(state.proposalGets).toBe(3);
    expect(state.approvalPosts).toEqual([]);
  });

  it("retires stale cards and makes the open history read-only after a malformed dream status until Retry", async () => {
    const state = installMemoryFoldFetch();
    state.history = [{
      id: "previous-run", kind: "preferences", state: "changed",
      change: { summary: "Earlier reversible run", after: "Earlier memory text", undo: "available" },
    }];
    state.proposals = [pendingProposal("before-status-error")];
    state.regressionCount = 2;
    state.preferenceEvidence = { status: "verified", run_id: "previous-run", source_message_count: 3 };
    await renderMemory();
    expect(visibleProposalIds()).toEqual(["before-status-error"]);

    const inspect = [...memoryGroup("memory-dreaming").querySelectorAll("button")]
      .find((button) => button.textContent?.includes("Earlier reversible run"));
    expect(inspect).toBeDefined();
    await act(async () => inspect!.click());
    const review = document.querySelector('[role="dialog"]');
    const undoButton = () => [...(review?.querySelectorAll("button") ?? [])].find((button) => button.textContent === "Undo change");
    expect(undoButton()?.disabled).toBe(false);
    expect(review?.querySelector('[data-testid="dream-review-preference-evidence"]')).not.toBeNull();

    state.dreamPayload = {};
    await refreshDreams();
    expect(visibleProposalIds()).toEqual([]);
    expect(byTestId("memory-dream-regression-note")).toBeNull();
    expect(byTestId("memory-dream-preference-evidence")).toBeNull();
    expect(review?.isConnected).toBe(true);
    expect(review?.textContent).toContain("Earlier memory text");
    expect(review?.querySelector('[data-testid="dream-review-preference-evidence"]')).toBeNull();
    expect(undoButton()).toBeUndefined();
    const retry = proposalReadRetry();
    expect(state.dreamGets).toBe(2);
    expect(state.proposalGets).toBe(1);

    state.dreamPayload = undefined;
    state.proposals = [pendingProposal("after-status-retry")];
    await act(async () => retry.click());
    expect(visibleProposalIds()).toEqual(["after-status-retry"]);
    expect(undoButton()?.disabled).toBe(false);
    expect(memoryGroup("memory-dreaming").querySelector('[role="alert"]')).toBeNull();
    expect(state.dreamGets).toBe(3);
    expect(state.proposalGets).toBe(2);
  });

  it.each([403, 404] as const)("silently retires the proposal list on %s without reporting an empty success", async (status) => {
    const state = installMemoryFoldFetch();
    state.proposals = [pendingProposal("before-denial")];
    state.regressionCount = 4;
    state.preferenceEvidence = { status: "verified", source_message_count: 3 };
    await renderMemory();
    expect(visibleProposalIds()).toEqual(["before-denial"]);

    state.proposalsFailure = status;
    await refreshDreams();
    expect(byTestId("memory-dream-proposals")).toBeNull();
    expect(byTestId("memory-dream-regression-note")).toBeNull();
    expect(byTestId("memory-dream-preference-evidence")).toBeNull();
    expect(byTestId("memory-dreams")?.querySelector('[role="status"]')).not.toBeNull();
    expect(memoryGroup("memory-dreaming").querySelector('[role="alert"]')).toBeNull();

    state.proposalsFailure = undefined;
    await refreshDreams();
    expect(state.proposalGets).toBe(2);
    expect(visibleProposalIds()).toEqual([]);
  });

  it("keeps ordinary empty proposal reads quiet and confirms only an explicit empty Retry", async () => {
    const state = installMemoryFoldFetch();
    await renderMemory();
    expectMemoryGroupOpen("memory-dreaming", false);
    expect(byTestId("memory-dream-proposals")).toBeNull();

    state.proposalsFailure = "offline";
    await refreshDreams();
    expectMemoryGroupOpen("memory-dreaming", true);
    proposalReadRetry();
    expect(emptyProposalReceipt()).toBeNull();

    state.proposalsFailure = undefined;
    await refreshDreams();
    expect(byTestId("memory-dream-proposals")).toBeNull();
    expect(emptyProposalReceipt()).toBeNull();
    state.proposalsFailure = 503;
    await refreshDreams();
    state.proposalsFailure = undefined;
    await act(async () => proposalReadRetry().click());
    expect(emptyProposalReceipt()?.textContent).toBe("No proposals to review.");
    expect(emptyProposalReceipt()?.getAttribute("role")).toBe("status");
    expect(byTestId("memory-dream-proposals")).toBeNull();
    expect(state.proposalGets).toBe(5);

    await refreshDreams();
    expect(emptyProposalReceipt()?.textContent).toBe("No proposals to review.");
    state.proposals = [pendingProposal("now-pending")];
    await refreshDreams();
    expect(visibleProposalIds()).toEqual(["now-pending"]);
    expect(emptyProposalReceipt()).toBeNull();
    state.proposals = [];
    await refreshDreams();
    expect(byTestId("memory-dream-proposals")).toBeNull();
  });

  it.each(["assistant", "credential"] as const)("clears the empty Retry receipt when changing %s", async (context) => {
    const state = installMemoryFoldFetch();
    state.proposalsFailure = 503;
    await renderMemory();
    state.proposalsFailure = undefined;
    await act(async () => proposalReadRetry().click());
    expect(emptyProposalReceipt()?.textContent).toBe("No proposals to review.");
    if (context === "assistant") {
      state.profile.manager = "second-assistant";
      await act(async () => root.render(<MemoryPage manager="second-assistant" onOpenPermissions={() => {}} />));
    } else {
      await act(async () => setToken("another-synthetic-credential"));
    }
    await flush();
    expect(state.proposalGets).toBe(3);
    expect(byTestId("memory-dream-proposals")).toBeNull();
    expect(emptyProposalReceipt()).toBeNull();
  });

  it("disables a slow proposal Retry, deduplicates clicks, and enables Retry again after failure", async () => {
    const state = installMemoryFoldFetch();
    state.proposalsFailure = 503;
    await renderMemory();
    let reply: ((response: Response) => void) | undefined;
    state.holdProposals = (resolve) => { reply = resolve; };
    const retry = proposalReadRetry();
    await act(async () => {
      retry.click();
      retry.click();
    });
    expect(reply).toBeDefined();
    expect(retry.disabled).toBe(true);
    expect(retry.getAttribute("aria-busy")).toBe("true");
    expect(retry.classList.contains("touch-hit")).toBe(true);
    await act(async () => retry.click());
    await refreshDreams();
    expect(state.proposalGets).toBe(2);
    await act(async () => reply!(json({ error: "still unavailable" }, 503)));
    expect(retry.disabled).toBe(false);
    expect(retry.getAttribute("aria-busy")).toBeNull();

    state.holdProposals = undefined;
    state.proposalsFailure = undefined;
    state.proposals = [pendingProposal("after-slow-retry")];
    await act(async () => retry.click());
    expect(visibleProposalIds()).toEqual(["after-slow-retry"]);
    expect(state.proposalGets).toBe(3);
  });

  it("promotes a slow background proposal read to Retry without sending another GET", async () => {
    const state = installMemoryFoldFetch();
    state.proposalsFailure = 503;
    await renderMemory();

    let reply: ((response: Response) => void) | undefined;
    state.holdProposals = (resolve) => { reply = resolve; };
    await refreshDreams();
    expect(reply).toBeDefined();
    const retry = proposalReadRetry();
    expect(retry.disabled).toBe(false);
    await act(async () => {
      retry.click();
      retry.click();
    });
    expect(retry.getAttribute("aria-busy")).toBe("true");
    expect(retry.disabled).toBe(true);
    expect(state.dreamGets).toBe(2);
    expect(state.proposalGets).toBe(2);
    await act(async () => reply!(json({ error: "still unavailable" }, 503)));
    expect(retry.getAttribute("aria-busy")).toBeNull();
    expect(retry.disabled).toBe(false);

    await refreshDreams();
    await act(async () => retry.click());
    expect(retry.disabled).toBe(true);
    await act(async () => reply!(json({ proposals: [], regression_count: 0 })));
    expect(emptyProposalReceipt()?.textContent).toBe("No proposals to review.");
    expect(memoryGroup("memory-dreaming").querySelector('[role="alert"]')).toBeNull();
    expect(state.dreamGets).toBe(3);
    expect(state.proposalGets).toBe(3);
  });

  it("unlocks Retry after cancellation without letting a late response unlock a newer Retry", async () => {
    const state = installMemoryFoldFetch();
    state.proposalsFailure = 503;
    await renderMemory();
    let first: ((response: Response) => void) | undefined;
    state.holdProposals = (resolve) => { first = resolve; };
    await act(async () => proposalReadRetry().click());
    expect(first).toBeDefined();
    expect(proposalReadRetry().disabled).toBe(true);

    state.holdProposals = undefined;
    await expandMemoryGroup("memory-quality");
    const gate = memoryGroup("memory-quality").querySelector<HTMLButtonElement>(
      '[data-settings-row="memory-quality-style-regression-gate"] [role="switch"]',
    );
    await act(async () => gate!.click());
    await flush();
    expect(proposalReadRetry().disabled).toBe(false);

    let second: ((response: Response) => void) | undefined;
    state.holdProposals = (resolve) => { second = resolve; };
    await act(async () => proposalReadRetry().click());
    expect(second).toBeDefined();
    await act(async () => first!(json({ proposals: [pendingProposal("stale")], regression_count: 9 })));
    expect(proposalReadRetry().disabled).toBe(true);
    expect(visibleProposalIds()).toEqual([]);
    await act(async () => second!(json({ proposals: [], regression_count: 0 })));
    expect(emptyProposalReceipt()?.textContent).toBe("No proposals to review.");
  });

  it.each([
    [409, "This memory changed before you confirmed", "same"],
    [500, "update this suggestion", "different"],
    [500, "update this suggestion", "empty"],
    [409, "This memory changed before you confirmed", "dismiss"],
  ] as const)("keeps action failure %s independent of list failure and reconciles %s (%s)", async (status, message, recovery) => {
    const state = installMemoryFoldFetch();
    state.approvalFailure = status;
    state.proposals = [pendingProposal("target")];
    await renderMemory();
    const buttons = [...byTestId("memory-dream-proposal-target")!.querySelectorAll("button")];
    const approve = buttons.find((button) => button.textContent === "Approve");
    expect(approve).toBeDefined();
    state.proposalsFailure = 503;
    await act(async () => approve!.click());
    proposalReadRetry();
    const actionError = () => byTestId("memory-dream-proposal-action-error");
    expect(actionError()?.querySelector('[role="alert"]')?.textContent).toContain(message);
    expect(actionError()?.textContent).not.toContain("refreshed the list");
    expect(visibleProposalIds()).toEqual([]);
    expect(state.approvalPosts).toHaveLength(1);
    if (recovery === "dismiss") {
      const close = actionError()?.querySelector("button");
      expect(close?.textContent).toBe("Close");
      await act(async () => close!.click());
      expect(actionError()).toBeNull();
      proposalReadRetry();
    }

    state.proposalsFailure = undefined;
    if (recovery === "different") state.proposals = [pendingProposal("replacement")];
    if (recovery === "empty") state.proposals = [];
    await act(async () => proposalReadRetry().click());
    expect(visibleProposalIds()).toEqual(state.proposals.map((proposal) => proposal.id));
    if (recovery === "same") {
      expect(actionError()?.textContent).toContain(message);
      state.proposals = [pendingProposal("replacement")];
      await refreshDreams();
    }
    expect(actionError()).toBeNull();
    expect(state.approvalPosts).toHaveLength(1);
  });

  it.each([
    ["missing fields", { proposals: [] }],
    ["wrong types", { proposals: null, regression_count: 0 }],
    ["bad proposal", { proposals: [pendingProposal("valid"), { id: "broken" }], regression_count: 0 }],
    ["bad sources", { proposals: [{ ...pendingProposal("broken"), sources: [null] }], regression_count: 0 }],
  ] as const)("treats malformed proposal data (%s) as a retryable read failure", async (_kind, payload) => {
    const state = installMemoryFoldFetch();
    state.proposals = [pendingProposal("before-malformed")];
    state.regressionCount = 1;
    state.preferenceEvidence = { status: "verified", source_message_count: 1 };
    await renderMemory();
    expect(visibleProposalIds()).toEqual(["before-malformed"]);
    state.proposalPayload = payload;
    await refreshDreams();
    proposalReadRetry();
    expect(visibleProposalIds()).toEqual([]);
    expect(byTestId("memory-dream-regression-note")).toBeNull();
    expect(byTestId("memory-dream-preference-evidence")).toBeNull();
    expect(byTestId("memory-dreams")?.querySelector('[role="status"]')).not.toBeNull();
    state.proposalPayload = undefined;
    state.proposals = [pendingProposal("after-malformed")];
    await act(async () => proposalReadRetry().click());
    expect(visibleProposalIds()).toEqual(["after-malformed"]);
    expect(state.proposalGets).toBe(3);
  });

  it.each(["assistant", "credential", "sign-out"] as const)("ignores late proposal replies from the old %s context", async (change) => {
    const state = installMemoryFoldFetch();
    state.proposals = [pendingProposal("old")];
    await renderMemory();
    expect(visibleProposalIds()).toEqual(["old"]);

    let reply: ((response: Response) => void) | undefined;
    state.holdProposals = (resolve) => { reply = resolve; };
    await refreshDreams();
    expect(reply).toBeDefined();

    state.holdProposals = undefined;
    state.proposals = [pendingProposal("current")];
    if (change === "sign-out") state.proposalsFailure = 403;
    if (change === "assistant") {
      state.profile.manager = "second-assistant";
      await act(async () => root.render(<MemoryPage manager="second-assistant" onOpenPermissions={() => {}} />));
    } else {
      await act(async () => setToken(change === "credential" ? "another-synthetic-credential" : ""));
    }
    await flush();
    const expectedIds = change === "sign-out" ? [] : ["current"];
    expect(visibleProposalIds()).toEqual(expectedIds);

    await act(async () => reply!(json({
      proposals: [pendingProposal("late")], regression_count: 9,
      preference_evidence: { status: "verified", source_message_count: 99 },
    })));
    await flush();
    expect(visibleProposalIds()).toEqual(expectedIds);
    expect(byTestId("memory-dream-regression-note")).toBeNull();
    expect(byTestId("memory-dream-preference-evidence")).toBeNull();
    expect(state.approvalPosts).toEqual([]);
  });

  it("ignores an interrupted proposal read after a quality change starts a new read", async () => {
    const state = installMemoryFoldFetch();
    let finishFirst: ((response: Response) => void) | undefined;
    state.holdProposals = (resolve) => { finishFirst = resolve; };
    await renderMemory();
    expect(finishFirst).toBeDefined();
    expect(byTestId("memory-dream-proposals")).toBeNull();

    state.holdProposals = undefined;
    state.proposals = [pendingProposal("after-setting-change")];
    await expandMemoryGroup("memory-quality");
    const gate = memoryGroup("memory-quality").querySelector<HTMLButtonElement>(
      '[data-settings-row="memory-quality-style-regression-gate"] [role="switch"]',
    );
    await act(async () => gate!.click());
    await flush();
    expect(visibleProposalIds()).toEqual(["after-setting-change"]);

    await act(async () => finishFirst!(json({ proposals: [pendingProposal("interrupted")], regression_count: 9 })));
    await flush();
    expect(visibleProposalIds()).toEqual(["after-setting-change"]);
    expect(byTestId("memory-dream-regression-note")).toBeNull();
  });

  it("matches the proposal read state machine for a fixed seed", async () => {
    const state = installMemoryFoldFetch();
    await renderMemory();
    let seed = 0xc0ffee;
    let gets = 1;
    let failed = false;
    let confirmedEmpty = false;
    for (let step = 0; step < 32; step++) {
      seed = (Math.imul(1664525, seed) + 1013904223) >>> 0;
      const outcome = (seed >>> 16) % 4;
      const expectedIds = outcome === 1 ? [`seed-${step}`] : [];
      state.proposals = expectedIds.map(pendingProposal);
      state.proposalsFailure = outcome === 2 ? 503 : outcome === 3 ? "offline" : undefined;
      state.regressionCount = outcome === 1 ? 1 : 0;
      state.preferenceEvidence = outcome === 1 ? { status: "verified", source_message_count: 1 } : undefined;
      const retried = failed && Boolean((seed >>> 24) & 1);
      if (retried) {
        await act(async () => proposalReadRetry().click());
        await flush();
      } else {
        await refreshDreams();
      }
      failed = outcome >= 2;
      confirmedEmpty = outcome === 0 && (retried || confirmedEmpty);
      const alert = memoryGroup("memory-dreaming").querySelector('[role="alert"]');
      expect(state.proposalGets, `step ${step}`).toBe(++gets);
      expect(visibleProposalIds(), `step ${step}`).toEqual(expectedIds);
      expect(Boolean(alert), `step ${step}`).toBe(failed);
      expect(Boolean(byTestId("memory-dream-proposals")), `step ${step}`).toBe(outcome === 1);
      expect(emptyProposalReceipt()?.textContent === "No proposals to review.", `step ${step}`).toBe(confirmedEmpty);
      expect(Boolean(byTestId("memory-dream-regression-note")), `step ${step}`).toBe(outcome === 1);
      expect(Boolean(byTestId("memory-dream-preference-evidence")), `step ${step}`).toBe(outcome === 1);
    }
    expect(state.approvalPosts).toEqual([]);
  });

  it("reveals a curation save failure after a manual fold during the write", async () => {
    installMemoryFoldFetch();
    const baseFetch = vi.mocked(fetch);
    let releasePut!: (response: Response) => void;
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      if (String(input).endsWith("/assistant") && init?.method === "PUT") {
        const body = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        if ("memory_dreaming" in body) return new Promise<Response>((resolve) => { releasePut = resolve; });
      }
      return baseFetch(input, init);
    }));
    await renderMemory();
    await expandMemoryGroup("memory-dreaming");

    const control = memoryGroup("memory-dreaming").querySelector<HTMLButtonElement>(
      '[data-settings-row="memory-dreaming-switch"] [role="switch"]',
    )!;
    await act(async () => control.click());
    expect(control.disabled).toBe(true);
    await foldMemoryGroup("memory-dreaming");
    await act(async () => releasePut(json({ error: "curation save failed" }, 503)));
    await flush();
    expectMemoryGroupOpen("memory-dreaming", true);

    await foldMemoryGroup("memory-dreaming");
    await act(async () => root.render(<MemoryPage manager="assistant" onOpenPermissions={() => {}} />));
    await flush();
    expectMemoryGroupOpen("memory-dreaming", false);
  });

  it.each([
    { activity: "a running dream", field: "memory_dreaming", row: "memory-dreaming-switch" },
    { activity: "a running dream", field: "memory_extension_standing_bytes", row: "standing-memory" },
    { activity: "a running dream", field: "task_lessons", row: "task-lessons" },
    { activity: "pending proposals", field: "memory_dreaming", row: "memory-dreaming-switch" },
  ] as const)("reveals repeated $field save failures after manual folds during $activity", async ({ activity, field, row }) => {
    const state = installMemoryFoldFetch();
    if (activity === "a running dream") {
      state.dreamState = "running";
    } else {
      state.proposals = [{
        id: "prop-save-reveal",
        scope: "entity_style",
        status: "pending",
        entity_key: "chats:team",
        entity_label: "Weekly Sync",
        entity_kind: "chats",
        lang: "en",
        after: "Short updates",
        pairs: [],
        summary: "1 tone example",
        created_at: "2026-12-15T10:00:00Z",
      }];
    }
    const writes: Array<{ body: Record<string, unknown>; resolve: (response: Response) => void }> = [];
    const baseFetch = vi.mocked(fetch);
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      if (String(input).endsWith("/assistant") && init?.method === "PUT") {
        const body = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        return new Promise<Response>((resolve) => writes.push({ body, resolve }));
      }
      return baseFetch(input, init);
    }));
    await renderMemory();
    expectMemoryGroupOpen("memory-dreaming", true);

    for (let attempt = 0; attempt < 2; attempt++) {
      await expandMemoryGroup("memory-dreaming");
      const control = memoryGroup("memory-dreaming").querySelector<HTMLElement>(`[data-settings-row="${row}"]`);
      if (field === "memory_extension_standing_bytes") {
        const select = control!.querySelector<HTMLSelectElement>("select")!;
        await act(async () => {
          select.value = "8192";
          select.dispatchEvent(new Event("change", { bubbles: true }));
        });
      } else {
        await act(async () => control!.querySelector<HTMLButtonElement>('[role="switch"]')!.click());
      }
      expect(writes).toHaveLength(1);

      await foldMemoryGroup("memory-dreaming");
      const write = writes.shift()!;
      expect(write.body).toEqual({ [field]: field === "memory_extension_standing_bytes" ? 8192 : true });
      await act(async () => write.resolve(json({ error: "curation save failed" }, 503)));
      await flush();
      expectMemoryGroupOpen("memory-dreaming", true);
      const rolledBack = memoryGroup("memory-dreaming").querySelector<HTMLElement>(`[data-settings-row="${row}"]`)!;
      expect(rolledBack.closest("[inert]")).toBeNull();
      if (field === "memory_extension_standing_bytes") {
        expect(rolledBack.querySelector<HTMLSelectElement>("select")!.value).toBe("4096");
      } else {
        expect(rolledBack.querySelector('[role="switch"]')!.getAttribute("aria-checked")).toBe("false");
      }

      await foldMemoryGroup("memory-dreaming");
      await act(async () => window.dispatchEvent(new Event("focus")));
      await flush();
      expectMemoryGroupOpen("memory-dreaming", false);
    }
  }, 20_000);

  it("defaults memory_turn_display off, persists toggles across reload, rolls back failures, and hides the row when older hubs omit it", async () => {
    const puts: Array<Record<string, unknown>> = [];
    let serverValue: boolean | undefined = false;
    let replyOverride: (() => Response) | null = null;

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url.includes("/assistant/memory/dreams")) return json({ runs: [] });
      if (url.includes("/assistant/directions/notes")) return json({ directions: [] });
      if (url.includes("/assistant/memory?view=cards")) return json({ files: [] });
      if (url.endsWith("/assistant") && method === "GET") {
        return json({
          manager: "assistant",
          notes: "",
          ...(serverValue === undefined ? {} : { memory_turn_display: serverValue }),
        });
      }
      if (url.endsWith("/assistant") && method === "PUT") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        puts.push(body);
        if (replyOverride) return replyOverride();
        if (typeof body.memory_turn_display === "boolean") serverValue = body.memory_turn_display;
        return json({ manager: "assistant", memory_turn_display: serverValue });
      }
      return json({});
    }));

    await renderMemory();
    const row = host.querySelector<HTMLElement>('[data-settings-row="memory-turn-display-switch"]');
    expect(row).not.toBeNull();
    const toggle = row!.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(toggle.getAttribute("aria-checked")).toBe("false");

    // Toggle on -> persists across reload.
    await act(async () => toggle.click());
    await flush();
    expect(puts.at(-1)).toEqual({ memory_turn_display: true });
    expect(toggle.getAttribute("aria-checked")).toBe("true");

    await act(async () => root.unmount());
    root = createRoot(host);
    await renderMemory();
    const reloadedToggle = host.querySelector<HTMLButtonElement>('[data-settings-row="memory-turn-display-switch"] [role="switch"]')!;
    expect(reloadedToggle.getAttribute("aria-checked")).toBe("true");

    // Toggle off -> persists.
    await act(async () => reloadedToggle.click());
    await flush();
    expect(puts.at(-1)).toEqual({ memory_turn_display: false });
    expect(reloadedToggle.getAttribute("aria-checked")).toBe("false");

    // Mismatched manager reply rolls back.
    replyOverride = () => json({ manager: "other", memory_turn_display: true });
    await act(async () => reloadedToggle.click());
    await flush();
    expect(reloadedToggle.getAttribute("aria-checked")).toBe("false");

    // Older hub omitting memory_turn_display hides the row.
    replyOverride = null;
    serverValue = undefined;
    await act(async () => root.unmount());
    root = createRoot(host);
    await renderMemory();
    expect(host.querySelector('[data-settings-row="memory-turn-display-switch"]')).toBeNull();
  });

  it("keeps a loading state instead of the empty memory message while a slow retry is in flight", async () => {
    let memoryCalls = 0;
    let resolveRetry: ((response: Response) => void) | null = null;

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      if (url.includes("/assistant/memory/dreams")) return json({ runs: [] });
      if (url.includes("/assistant/directions/notes")) return json({ directions: [] });
      if (url.includes("/assistant/memory?view=cards")) {
        memoryCalls += 1;
        if (memoryCalls === 1) return json({ user_message: "memory boom" }, 500);
        return new Promise<Response>((resolve) => { resolveRetry = resolve; });
      }
      if (url.endsWith("/assistant") && (init?.method ?? "GET") === "GET") {
        return json({ manager: "assistant", notes: "" });
      }
      return json({});
    }));

    await renderMemory();
    const group = memoryGroup("memory-files");
    expect(group.querySelector('[role="alert"]')).not.toBeNull();
    expect(group.textContent).not.toContain(t("settings-assistantsettings.memory_empty"));
    expect(group.textContent).not.toContain("HTTP 500");

    const retry = [...group.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes("Retry"))!;
    await act(async () => retry.click());
    await flush(3);

    // The slow retry must show a loader and never flash the empty state.
    expect(resolveRetry).not.toBeNull();
    expect(group.querySelector('[role="status"]')).not.toBeNull();
    expect(group.textContent).not.toContain(t("settings-assistantsettings.memory_empty"));

    await act(async () => {
      resolveRetry?.(json({
        files: [{
          name: "note.md",
          content: "",
          card: { title: "Work note", category: "project", body: "Body", revision: "rev-1", edit_metadata: true },
        }],
      }));
      await Promise.resolve();
    });
    await flush();
    expect(group.textContent).toContain("Work note");
    expect(group.querySelector('[role="status"]')).toBeNull();
    expect(memoryCalls).toBe(2);
  });

  it("keeps cached memories visible with a busy, non-repeating retry after a refresh failure", async () => {
    let memoryCalls = 0;
    let failNext = false;
    let resolveRetry: ((response: Response) => void) | null = null;

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url.includes("/assistant/memory/dreams")) return json({ runs: [] });
      if (url.includes("/assistant/directions/notes")) return json({ directions: [] });
      if (url.includes("/assistant/memory?view=cards")) {
        memoryCalls += 1;
        if (failNext) return json({ user_message: "memory boom" }, 500);
        if (memoryCalls === 4) {
          return new Promise<Response>((resolve) => { resolveRetry = resolve; });
        }
        return json({
          files: [{
            name: "note.md",
            content: "",
            card: { title: "Work note", category: "project", body: "Body", revision: "rev-2", edit_metadata: true },
          }],
        });
      }
      if (url.includes("/assistant/memory/note.md") && method === "PATCH") {
        return json({ error: "revision conflict" }, 409);
      }
      if (url.endsWith("/assistant") && method === "GET") {
        return json({
          manager: "assistant",
          notes: "",
          memory_dreaming: false,
          memory_extension_standing_bytes: 4096,
          task_lessons: false,
        });
      }
      return json({});
    }));

    await renderMemory();

    // Two conflict-driven refreshes: the second one fails while cached entries remain.
    for (let attempt = 0; attempt < 2; attempt += 1) {
      const rowBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
        b.textContent?.includes("Work note"))!;
      await act(async () => rowBtn.click());
      await flush();
      const dialogBtn = (label: string) =>
        [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) =>
          b.textContent?.trim() === label)!;
      await act(async () => dialogBtn("Edit").click());
      const textarea = document.querySelector<HTMLTextAreaElement>('[role="dialog"] textarea')!;
      await act(async () => {
        const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
        setter.call(textarea, `Edit ${attempt}`);
        textarea.dispatchEvent(new Event("input", { bubbles: true }));
      });
      if (attempt === 1) failNext = true;
      await act(async () => dialogBtn("Save").click());
      await flush();
      const closeBtn = document.querySelector<HTMLButtonElement>('[role="dialog"] button[aria-label="Close"]')
        ?? dialogBtn("Cancel");
      await act(async () => closeBtn.click());
      await flush();
    }

    const group = memoryGroup("memory-files");
    expect(group.textContent).toContain("Work note");
    expect(group.textContent).toContain("memory boom");
    expect(group.textContent).not.toContain("HTTP 500");

    // The next cards request (the retry) is held open until we release it.
    failNext = false;
    const retry = [...group.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes("Retry"))!;
    await act(async () => retry.click());
    await flush(3);

    // The cached list stays, the retry button is busy and disabled, and a repeat click sends no new request.
    expect(group.textContent).toContain("Work note");
    expect(resolveRetry).not.toBeNull();
    const busyRetry = [...group.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes("Retry"))!;
    expect(busyRetry.disabled).toBe(true);
    expect(busyRetry.getAttribute("aria-busy")).toBe("true");
    await act(async () => busyRetry.click());
    await flush();
    expect(memoryCalls).toBe(4);

    await act(async () => {
      resolveRetry?.(json({
        files: [{
          name: "note.md",
          content: "",
          card: { title: "Work note", category: "project", body: "Body", revision: "rev-3", edit_metadata: true },
        }],
      }));
      await Promise.resolve();
    });
    await flush();
    expect(group.querySelector('[role="alert"]')).toBeNull();
  });

  it("labels a non-preset standing-memory option with a readable size instead of raw bytes", async () => {
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      if (url.includes("/assistant/memory/dreams")) return json({ runs: [] });
      if (url.includes("/assistant/directions/notes")) return json({ directions: [] });
      if (url.includes("/assistant/memory?view=cards")) return json({ files: [] });
      if (url.endsWith("/assistant") && (init?.method ?? "GET") === "GET") {
        return json({
          manager: "assistant",
          notes: "",
          memory_dreaming: true,
          memory_extension_standing_bytes: 12288,
          task_lessons: false,
        });
      }
      return json({});
    }));

    await renderMemory();
    const select = memoryGroup("memory-dreaming")
      .querySelector<HTMLSelectElement>('[data-settings-row="standing-memory"] select')!;
    const custom = select.querySelector<HTMLOptionElement>('option[value="12288"]')!;
    expect(custom.textContent).toBe("12 KB");
    expect(select.textContent).not.toContain("12288");
    expect(select.value).toBe("12288");
  });

  it("locks About me, Direction notes, and MemoryDialog read-only on a cross-manager GET with zero writes and no leave-page PUT", async () => {
    const writes: Array<{ method: string; url: string }> = [];
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (method !== "GET") {
        writes.push({ method, url });
        return json({ manager: "other-manager" });
      }
      if (url.endsWith("/assistant/memory/dreams/proposals")) return json({ proposals: [], regression_count: 0 });
      if (url.endsWith("/assistant/memory/dreams")) return json({ current: { state: "waiting" }, history: [] });
      if (url.endsWith("/assistant/memory/settings")) return json({ ...DEFAULT_MEMORY_QUALITY_SETTINGS });
      if (url.endsWith("/assistant/memory/quality-report")) return json({ enabled: false });
      if (url.includes("/assistant/memory?view=cards")) {
        return json({
          files: [{
            name: "card.md",
            content: "",
            card: { title: "Cross-manager card", category: "user", body: "Keep private", revision: "rev-1", edit_metadata: true },
          }],
        });
      }
      if (url.endsWith("/assistant/leaders")) {
        return json({
          leaders: [{ id: "dir_1", name: "Ops", notes: "Existing direction note", auto_review_policy: "on_demand" }],
        });
      }
      if (url.endsWith("/assistant/directions/pin_err")) {
        return json({ error: "temporary direction read error" }, 500);
      }
      if (url.endsWith("/assistant")) {
        return json({
          manager: "other-manager",
          notes: "Other assistant notes",
          memory_dreaming: false,
          memory_extension_standing_bytes: 4096,
          task_lessons: false,
          memory_turn_display: false,
          main: "main-1",
          pinned_conversations: [{ conversation_id: "pin_err", machine_id: "hub" }],
          conversations: [{ session_id: "pin_err", machine_id: "hub", title: "Pinned ops", status: "idle", assistant: true }],
        });
      }
      return json({});
    }));

    await renderMemory();

    // 1. AboutMeEditor is read-only.
    const aboutGroup = memoryGroup("knows");
    const aboutBox = aboutGroup.querySelector<HTMLTextAreaElement>("textarea")!;
    const aboutSave = [...aboutGroup.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("common.save"),
    )!;
    expect(aboutBox.value).toBe("Other assistant notes");
    expect(aboutBox.disabled).toBe(true);
    expect(aboutSave.disabled).toBe(true);
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(aboutBox, "Blocked edit");
      aboutBox.dispatchEvent(new Event("input", { bubbles: true }));
      aboutSave.click();
    });
    await flush();
    expect(aboutBox.value).toBe("Other assistant notes");

    // 2. DirectionNotes shows existing notes and read errors while disabling all write controls.
    const dirRow = host.querySelector<HTMLElement>('[data-direction="dir_1"]')!;
    const dirBox = dirRow.querySelector<HTMLTextAreaElement>("textarea")!;
    const dirSave = [...dirRow.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("common.save"),
    )!;
    const dirPolicy = dirRow.querySelector<HTMLSelectElement>("select")!;
    expect(dirBox.value).toBe("Existing direction note");
    expect(dirBox.disabled).toBe(true);
    expect(dirSave.disabled).toBe(true);
    expect(dirPolicy.disabled).toBe(true);
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(dirBox, "Blocked dir edit");
      dirBox.dispatchEvent(new Event("input", { bubbles: true }));
      dirSave.click();
      dirPolicy.value = "off";
      dirPolicy.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(dirBox.value).toBe("Existing direction note");
    const loadErr = host.querySelector('[data-direction-load-error="pin_err"]');
    expect(loadErr?.textContent).toContain("temporary direction read error");

    // 3. MemoryDialog opens for reading only: hides Edit/Delete and shows read-only hint.
    const cardBtn = [...memoryGroup("memory-files").querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes("Cross-manager card"),
    )!;
    await act(async () => cardBtn.click());
    await flush();
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog.textContent).toContain("Keep private");
    expect(dialog.textContent).toContain(t("settings-assistantsettings.memory_read_only"));
    const dialogButtons = [...dialog.querySelectorAll<HTMLButtonElement>("button")].map((b) => b.textContent?.trim());
    expect(dialogButtons).not.toContain(t("settings-assistantsettings.edit"));
    expect(dialogButtons).not.toContain(t("settings-assistantsettings.delete"));
    expect(dialog.querySelector("[data-dialog-footer]")).toBeNull();
    const closeBtn = dialog.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-atoms.close")}"]`)!;
    await act(async () => closeBtn.click());
    await flush();

    // 4. Unmounting sends zero leave-page PUTs or other mutations.
    await act(async () => root.unmount());
    await flush();
    expect(writes).toEqual([]);
  });

  it("blocks leave-page auto-save when a read-only remount sees an earlier pending save", async () => {
    let profileManager = "assistant";
    let profileNotes = "Initial notes";
    const puts: Array<Record<string, unknown>> = [];
    let releaseFirstPut!: (response: Response) => void;

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (url.endsWith("/assistant/memory/dreams/proposals")) return json({ proposals: [], regression_count: 0 });
      if (url.endsWith("/assistant/memory/dreams")) return json({ current: { state: "waiting" }, history: [] });
      if (url.endsWith("/assistant/memory/settings")) return json({ ...DEFAULT_MEMORY_QUALITY_SETTINGS });
      if (url.endsWith("/assistant/memory/quality-report")) return json({ enabled: false });
      if (url.includes("/assistant/memory?view=cards")) return json({ files: [] });
      if (url.endsWith("/assistant/leaders")) return json({ leaders: [] });
      if (url.endsWith("/assistant") && method === "PUT") {
        puts.push(JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>);
        return new Promise<Response>((resolve) => { releaseFirstPut = resolve; });
      }
      if (url.endsWith("/assistant")) {
        return json({ manager: profileManager, notes: profileNotes });
      }
      return json({});
    }));

    await renderMemory();
    const box = memoryGroup("knows").querySelector<HTMLTextAreaElement>("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Pending draft");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = [...memoryGroup("knows").querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("common.save"),
    )!;
    await act(async () => saveBtn.click());
    await flush();
    expect(puts).toHaveLength(1);

    await act(async () => root.render(null));
    await flush();

    profileManager = "other-manager";
    profileNotes = "Other assistant notes";
    await renderMemory();
    const readOnlyBox = memoryGroup("knows").querySelector<HTMLTextAreaElement>("textarea")!;
    const readOnlySave = [...memoryGroup("knows").querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("common.save"),
    )!;
    expect(readOnlyBox.value).toBe("Other assistant notes");
    expect(readOnlyBox.disabled).toBe(true);
    expect(readOnlySave.disabled).toBe(true);

    await act(async () => root.unmount());
    await flush();
    expect(puts).toHaveLength(1);

    await act(async () => {
      releaseFirstPut(json({ manager: "other-manager", notes: "Pending draft" }));
      await Promise.resolve();
    });
    await flush();
    expect(puts).toHaveLength(1);
  });

  it("reports about_save_failed on a cross-manager PUT reply, keeps the draft, and lets Save retry", async () => {
    let putManager = "other-manager";
    const puts: Array<Record<string, unknown>> = [];

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (url.endsWith("/assistant/memory/dreams/proposals")) return json({ proposals: [], regression_count: 0 });
      if (url.endsWith("/assistant/memory/dreams")) return json({ current: { state: "waiting" }, history: [] });
      if (url.endsWith("/assistant/memory/settings")) return json({ ...DEFAULT_MEMORY_QUALITY_SETTINGS });
      if (url.endsWith("/assistant/memory/quality-report")) return json({ enabled: false });
      if (url.includes("/assistant/memory?view=cards")) return json({ files: [] });
      if (url.endsWith("/assistant/leaders")) return json({ leaders: [] });
      if (url.endsWith("/assistant") && method === "PUT") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        puts.push(body);
        return json({ manager: putManager, notes: body.notes });
      }
      if (url.endsWith("/assistant")) {
        return json({ manager: "assistant", notes: "Initial notes" });
      }
      return json({});
    }));

    history.replaceState(null, "", "/settings?tab=memory");
    await act(async () => {
      root.render(
        <>
          <MemoryPage manager="assistant" onOpenPermissions={() => {}} />
          <Toasts />
        </>,
      );
    });
    await flush(15);
    for (const close of document.querySelectorAll<HTMLButtonElement>(`[aria-live="polite"] button[aria-label="${t("ui-atoms.close")}"]`)) {
      await act(async () => close.click());
    }
    await flush();

    const aboutGroup = memoryGroup("knows");
    const box = aboutGroup.querySelector<HTMLTextAreaElement>("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Draft to preserve");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const findAboutBtn = (label: string) =>
      [...aboutGroup.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label);

    await act(async () => findAboutBtn(t("common.save"))!.click());
    await flush(15);

    expect(puts).toEqual([{ notes: "Draft to preserve" }]);
    const toastRegion = document.querySelector('[aria-live="polite"]')!;
    const expectedError = t("settings-assistantsettings.about_save_failed", {
      error: t("settings-assistantsettings.memory_read_only"),
    });
    expect(toastRegion.textContent).toContain(expectedError);
    expect(toastRegion.textContent).not.toContain(t("settings-assistantsettings.saved_new_chats"));
    expect(toastRegion.textContent).not.toContain(t("settings-assistantsettings.about_saved"));
    expect(box.value).toBe("Draft to preserve");
    expect(findAboutBtn(t("settings-assistantsettings.revert"))).toBeDefined();
    expect(findAboutBtn(t("common.save"))!.disabled).toBe(false);

    // Retry succeeds once the hub replies with the matching manager.
    putManager = "assistant";
    await act(async () => findAboutBtn(t("common.save"))!.click());
    await flush(15);
    expect(puts).toEqual([{ notes: "Draft to preserve" }, { notes: "Draft to preserve" }]);
    expect(box.value).toBe("Draft to preserve");
    expect(findAboutBtn(t("settings-assistantsettings.revert"))).toBeUndefined();
    expect(findAboutBtn(t("common.save"))!.disabled).toBe(true);
    expect(toastRegion.textContent).toContain(t("settings-assistantsettings.saved_new_chats"));

    for (const close of document.querySelectorAll<HTMLButtonElement>(`[aria-live="polite"] button[aria-label="${t("ui-atoms.close")}"]`)) {
      await act(async () => close.click());
    }
  });

  it("keeps legacy responses without manager, matching manager, and profile load errors editable", async () => {
    for (const mode of ["legacy-no-manager", "matching-manager", "profile-error"] as const) {
      const writes: Array<{ method: string; url: string; body: Record<string, unknown> }> = [];
      let serverNotes = "Original notes";

      vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
        const url = String(input);
        const method = (init?.method ?? "GET").toUpperCase();
        const body = typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : {};
        if (method !== "GET") writes.push({ method, url, body });
        if (url.endsWith("/assistant/memory/dreams/proposals")) return json({ proposals: [], regression_count: 0 });
        if (url.endsWith("/assistant/memory/dreams")) return json({ current: { state: "waiting" }, history: [] });
        if (url.endsWith("/assistant/memory/settings")) return json({ ...DEFAULT_MEMORY_QUALITY_SETTINGS });
        if (url.endsWith("/assistant/memory/quality-report")) return json({ enabled: false });
        if (url.includes("/assistant/memory?view=cards")) {
          return json({
            files: [{
              name: "card.md",
              content: "",
              card: { title: "Editable card", category: "user", body: "Editable body", revision: "rev-1", edit_metadata: true },
            }],
          });
        }
        if (url.endsWith("/assistant/leaders")) {
          return json({
            leaders: [{ id: "dir_1", name: "Ops", notes: "Dir note", auto_review_policy: "on_demand" }],
          });
        }
        if (url.endsWith("/assistant/directions/dir_1/notes") && method === "PUT") {
          return json({ notes: String(body.notes ?? "") });
        }
        if (url.endsWith("/assistant/directions/dir_1/auto-review-policy") && method === "PUT") {
          return json({ auto_review_policy: String(body.auto_review_policy ?? "") });
        }
        if (url.endsWith("/assistant") && method === "PUT") {
          serverNotes = String(body.notes ?? "");
          return json(mode === "legacy-no-manager" ? { notes: serverNotes } : { manager: "assistant", notes: serverNotes });
        }
        if (url.endsWith("/assistant")) {
          if (mode === "profile-error") return json({ user_message: "temporary hub failure" }, 503);
          return json(mode === "legacy-no-manager" ? { notes: serverNotes } : { manager: "assistant", notes: serverNotes });
        }
        return json({});
      }));

      setToken(`synthetic-${mode}`);
      await renderMemory();

      if (mode === "profile-error") {
        expect(memoryGroup("knows").querySelector('[role="alert"]')?.textContent).toContain("temporary hub failure");
        expect(memoryGroup("knows").querySelector("textarea")).toBeNull();
      } else {
        const aboutBox = memoryGroup("knows").querySelector<HTMLTextAreaElement>("textarea")!;
        expect(aboutBox.disabled, mode).toBe(false);
        await act(async () => {
          Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(aboutBox, `Saved ${mode}`);
          aboutBox.dispatchEvent(new Event("input", { bubbles: true }));
        });
        const aboutSave = [...memoryGroup("knows").querySelectorAll<HTMLButtonElement>("button")].find(
          (b) => b.textContent === t("common.save"),
        )!;
        expect(aboutSave.disabled, mode).toBe(false);
        await act(async () => aboutSave.click());
        await flush();
        expect(writes.some((w) => w.method === "PUT" && w.url.endsWith("/assistant")), mode).toBe(true);
        expect(aboutSave.disabled, mode).toBe(true);
      }

      // DirectionNotes stays editable in all three modes.
      const dirRow = host.querySelector<HTMLElement>('[data-direction="dir_1"]')!;
      const dirBox = dirRow.querySelector<HTMLTextAreaElement>("textarea")!;
      const dirPolicy = dirRow.querySelector<HTMLSelectElement>("select")!;
      expect(dirBox.disabled, mode).toBe(false);
      expect(dirPolicy.disabled, mode).toBe(false);
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(dirBox, `Dir ${mode}`);
        dirBox.dispatchEvent(new Event("input", { bubbles: true }));
      });
      const dirSave = [...dirRow.querySelectorAll<HTMLButtonElement>("button")].find(
        (b) => b.textContent === t("common.save"),
      )!;
      await act(async () => dirSave.click());
      await act(async () => {
        dirPolicy.value = "off";
        dirPolicy.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await flush();
      expect(writes.some((w) => w.url.endsWith("/assistant/directions/dir_1/notes")), mode).toBe(true);
      expect(writes.some((w) => w.url.endsWith("/assistant/directions/dir_1/auto-review-policy")), mode).toBe(true);

      // MemoryDialog keeps Edit and Delete available in all three modes.
      const cardBtn = [...memoryGroup("memory-files").querySelectorAll<HTMLButtonElement>("button")].find((b) =>
        b.textContent?.includes("Editable card"),
      )!;
      await act(async () => cardBtn.click());
      await flush();
      const dialog = document.querySelector('[role="dialog"]')!;
      const dialogButtons = [...dialog.querySelectorAll<HTMLButtonElement>("button")].map((b) => b.textContent?.trim());
      expect(dialogButtons, mode).toContain(t("settings-assistantsettings.edit"));
      expect(dialogButtons, mode).toContain(t("settings-assistantsettings.delete"));
      expect(dialog.textContent, mode).not.toContain(t("settings-assistantsettings.memory_read_only"));
      const closeBtn = dialog.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-atoms.close")}"]`)!;
      await act(async () => closeBtn.click());
      await flush();

      await act(async () => root.unmount());
      root = createRoot(host);
    }
  });
});
