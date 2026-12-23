// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { AGENT_ARCHIVE_CLOSE_FEATURE, AGENT_ARCHIVES_FEATURE, type CloseResult } from "./agent-archives";
import { ApiError } from "./api";
import {
  agentSelectionKey,
  assessBatchArchiveTarget,
  assessBatchCloseTarget,
  dedupeAgentSessions,
  executeBatchArchive,
  executeBatchClose,
  isSelectableAgentSession,
  mergeBatchRetrySummary,
  planBatchArchive,
  planBatchClose,
  type BatchActionDeps,
} from "./agent-batch-actions";
import type { Session } from "./types";

const ALL_FEATURES = [AGENT_ARCHIVES_FEATURE, AGENT_ARCHIVE_CLOSE_FEATURE];

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    machine_id: "mac-1",
    session_id: "s-1",
    title: "Refactor auth",
    cwd: "/repo/app",
    status: "idle",
    state: "idle",
    agent: "claude",
    pane_id: "w1:p1",
    capabilities: { close: true, rename: true, interrupt: true },
    ...overrides,
  } as Session;
}

function makeDeps(sessions: Session[], overrides: Partial<BatchActionDeps> = {}): BatchActionDeps & {
  archiveCalls: Array<{ mid: string; sid: string; close: boolean }>;
  closeCalls: Array<{ mid: string; sid: string }>;
  dropped: string[];
  noted: Array<{ key: string; archived: boolean }>;
  refreshed: number;
  plainClosed: string[];
  store: Map<string, Session>;
} {
  const store = new Map(sessions.map((s) => [agentSelectionKey(s), s]));
  const archiveCalls: Array<{ mid: string; sid: string; close: boolean }> = [];
  const closeCalls: Array<{ mid: string; sid: string }> = [];
  const dropped: string[] = [];
  const noted: Array<{ key: string; archived: boolean }> = [];
  const plainClosed: string[] = [];
  const deps = {
    store,
    archiveCalls,
    closeCalls,
    dropped,
    noted,
    plainClosed,
    refreshed: 0,
    getLatestSession: (mid: string, sid: string) => store.get(`${mid}\u0000${sid}`),
    getFeatures: () => ALL_FEATURES,
    isReadOnly: () => false,
    isArchivedNow: () => false,
    isMachineOnline: () => true,
    archiveSession: async (s: Session, close: boolean): Promise<{ ok?: boolean; close?: CloseResult }> => {
      archiveCalls.push({ mid: s.machine_id, sid: s.session_id, close });
      return close ? { ok: true, close: { closed: true, outcome: "closed" } } : { ok: true };
    },
    closeSession: async (s: Session) => {
      closeCalls.push({ mid: s.machine_id, sid: s.session_id });
      return { ok: true };
    },
    dropSession: (s: Session) => {
      dropped.push(agentSelectionKey(s));
    },
    noteArchived: (s: Session, archived: boolean) => {
      noted.push({ key: agentSelectionKey(s), archived });
    },
    refresh: async () => {
      deps.refreshed++;
    },
    onPlainClosed: (s: Session) => {
      plainClosed.push(agentSelectionKey(s));
    },
    concurrency: 2,
    ...overrides,
  };
  return deps;
}

beforeEach(async () => {
  await initI18n("en");
});

describe("agent-batch-actions identity and selectability", () => {
  it("deduplicates by (machine_id, session_id) without colliding same session_id on different machines", () => {
    const a1 = makeSession({ machine_id: "mac-a", session_id: "shared" });
    const a2 = makeSession({ machine_id: "mac-a", session_id: "shared", title: "Dup" });
    const b1 = makeSession({ machine_id: "mac-b", session_id: "shared" });
    const deduped = dedupeAgentSessions([a1, a2, b1]);
    expect(deduped).toHaveLength(2);
    expect(deduped.map((s) => `${s.machine_id}/${s.session_id}`)).toEqual(["mac-a/shared", "mac-b/shared"]);
  });

  it("excludes assistant conversations, archived rows, and deleted rows from selection", () => {
    expect(isSelectableAgentSession(makeSession())).toBe(true);
    expect(isSelectableAgentSession(makeSession({ assistant: true }))).toBe(false);
    expect(isSelectableAgentSession(makeSession({ archived: true }))).toBe(false);
    expect(isSelectableAgentSession(makeSession({ deleted: true }))).toBe(false);
    expect(isSelectableAgentSession(null)).toBe(false);
  });
});

describe("batch archive assessment and execution", () => {
  it("skips busy, assistant, archived, deleted, missing, readonly, and unsupported sessions", () => {
    const idle = makeSession({ session_id: "idle" });
    const working = makeSession({ session_id: "working", status: "working", state: "working" });
    const assistant = makeSession({ session_id: "chat", assistant: true });
    const archived = makeSession({ session_id: "arch", archived: true });
    const deleted = makeSession({ session_id: "del", deleted: true });
    const missing = makeSession({ session_id: "gone" });
    const deps = makeDeps([idle, working, assistant, archived, deleted]);

    const plan = planBatchArchive([idle, working, assistant, archived, deleted, missing], deps);
    expect(plan.runnable.map((s) => s.session_id)).toEqual(["idle"]);
    expect(plan.skipped.map((s) => [s.session.session_id, s.reasonCode])).toEqual([
      ["working", "busy"],
      ["chat", "protected"],
      ["arch", "already_archived"],
      ["del", "missing"],
      ["gone", "missing"],
    ]);

    expect(assessBatchArchiveTarget(idle, { ...deps, isReadOnly: () => true }).reasonCode).toBe("readonly");
    expect(assessBatchArchiveTarget(idle, { ...deps, getFeatures: () => [] }).reasonCode).toBe("unsupported");
  });

  it("handles partial failure, 409 busy refusal, single refresh, and retry without repeating succeeded items", async () => {
    const s1 = makeSession({ session_id: "s1", title: "One" });
    const s2 = makeSession({ session_id: "s2", title: "Two" });
    const s3 = makeSession({ session_id: "s3", title: "Three" });
    let failS2 = true;
    const deps = makeDeps([s1, s2, s3], {
      archiveSession: async (s, close) => {
        deps.archiveCalls.push({ mid: s.machine_id, sid: s.session_id, close });
        if (s.session_id === "s2" && failS2) throw new Error("network reset");
        if (s.session_id === "s3") throw new ApiError(409, "busy", { code: "agent_busy" });
        return { ok: true };
      },
    });

    const first = await executeBatchArchive([s1, s2, s3], deps);
    expect(first.succeeded.map((o) => o.session.session_id)).toEqual(["s1"]);
    expect(first.failed.map((o) => o.session.session_id)).toEqual(["s2"]);
    expect(first.skipped.map((o) => [o.session.session_id, o.reasonCode])).toEqual([["s3", "busy"]]);
    expect(deps.refreshed).toBe(1);

    // Retry only failed items (s2); s1 must not be archived a second time.
    failS2 = false;
    const retryTargets = first.failed.filter((o) => o.retryable).map((o) => o.session);
    const second = await executeBatchArchive(retryTargets, deps);
    const merged = mergeBatchRetrySummary(first, second);
    expect(merged.succeeded.map((o) => o.session.session_id)).toEqual(["s1", "s2"]);
    expect(merged.failed).toHaveLength(0);
    expect(deps.archiveCalls.map((c) => c.sid)).toEqual(["s1", "s2", "s3", "s2"]);
  });
});

describe("batch close protection and state re-validation", () => {
  it("explicitly checks closeBusy even when closeOffer would return plain close for busy agents", () => {
    // Each of these has capabilities.close=true so single-item closeOffer() returns "close",
    // yet batch close MUST skip them via closeBusy().
    const working = makeSession({ session_id: "working", status: "working", state: "working" });
    const waiting = makeSession({ session_id: "waiting", status: "blocked", state: "needs_you", pending_interactions: 1 });
    const looping = makeSession({ session_id: "looping", loop: { prompt: "poll" } as Session["loop"] });
    const server = makeSession({ session_id: "server", ports: [{ port: 3000 }] as Session["ports"] });
    const queued = makeSession({ session_id: "queued", queued: ["follow-up"] as Session["queued"] });
    const offline = makeSession({ session_id: "offline", status: "offline", state: "offline" });
    const deleted = makeSession({ session_id: "deleted", deleted: true });
    const idleArchive = makeSession({ session_id: "idle-archive" });
    const idlePlain = makeSession({ session_id: "idle-plain", agent: "codex", started_by_persona: false });

    const deps = makeDeps([working, waiting, looping, server, queued, offline, deleted, idleArchive, idlePlain]);
    const plan = planBatchClose([working, waiting, looping, server, queued, offline, deleted, idleArchive, idlePlain], deps);

    expect(plan.runnable.map((r) => [r.session.session_id, r.mode])).toEqual([
      ["idle-archive", "archive"],
      ["idle-plain", "close"],
    ]);
    expect(plan.skipped.map((s) => [s.session.session_id, s.reasonCode])).toEqual([
      ["working", "busy_working"],
      ["waiting", "busy_waiting"],
      ["looping", "busy_loop"],
      ["server", "busy_server"],
      ["queued", "busy_working"],
      ["offline", "offline"],
      ["deleted", "missing"],
    ]);
  });

  it("skips items whose state becomes deleted, busy, or changes close mode after confirmation", async () => {
    const sDeleted = makeSession({ session_id: "s-del" });
    const sBusy = makeSession({ session_id: "s-busy" });
    const sModeChanged = makeSession({ session_id: "s-mode", agent: "codex", started_by_persona: false });
    const sOk = makeSession({ session_id: "s-ok" });

    const deps = makeDeps([sDeleted, sBusy, sModeChanged, sOk]);
    const plan = planBatchClose([sDeleted, sBusy, sModeChanged, sOk], deps);
    expect(plan.runnable.map((r) => [r.session.session_id, r.mode])).toEqual([
      ["s-del", "archive"],
      ["s-busy", "archive"],
      ["s-mode", "close"],
      ["s-ok", "archive"],
    ]);

    // Mutate latest state AFTER confirmation before execution begins:
    deps.store.set(agentSelectionKey(sDeleted), { ...sDeleted, deleted: true });
    deps.store.set(agentSelectionKey(sBusy), { ...sBusy, status: "working", state: "working" });
    // sModeChanged flips from plain "close" to "archive" (e.g. started_by_persona became true).
    deps.store.set(agentSelectionKey(sModeChanged), { ...sModeChanged, started_by_persona: true });

    const summary = await executeBatchClose(plan, deps);
    expect(deps.archiveCalls).toEqual([{ mid: "mac-1", sid: "s-ok", close: true }]);
    expect(deps.closeCalls).toEqual([]);
    expect(summary.succeeded.map((o) => o.session.session_id)).toEqual(["s-ok"]);
    expect(summary.skipped.map((o) => [o.session.session_id, o.reasonCode])).toEqual([
      ["s-del", "missing"],
      ["s-busy", "busy_working"],
      ["s-mode", "state_changed"],
    ]);
  });

  it("reports archived-but-not-closed and unknown-close-result as partial without force-closing or retrying", async () => {
    const sUnknown = makeSession({ session_id: "s-unknown" });
    const sStillOpen = makeSession({ session_id: "s-open" });
    const sNotRunning = makeSession({ session_id: "s-not-running" });
    const deps = makeDeps([sUnknown, sStillOpen, sNotRunning], {
      archiveSession: async (s, close) => {
        deps.archiveCalls.push({ mid: s.machine_id, sid: s.session_id, close });
        if (s.session_id === "s-unknown") return { ok: true };
        if (s.session_id === "s-open") return { ok: true, close: { closed: false, outcome: "refused", reason: "pane busy" } };
        return { ok: true, close: { closed: false, outcome: "not_running" } };
      },
    });

    const plan = planBatchClose([sUnknown, sStillOpen, sNotRunning], deps);
    const summary = await executeBatchClose(plan, deps);
    expect(summary.succeeded.map((o) => o.session.session_id)).toEqual(["s-not-running"]);
    expect(summary.partial.map((o) => [o.session.session_id, o.retryable])).toEqual([
      ["s-unknown", false],
      ["s-open", false],
    ]);
    expect(summary.partial[1]?.reason).toContain("pane busy");
    expect(deps.closeCalls).toEqual([]);
  });

  it("never sends terminal_token when plain close hits an occupied terminal error", async () => {
    const plain = makeSession({ session_id: "s-plain", agent: "codex", started_by_persona: false });
    const closeSpy = vi.fn(async () => {
      throw new ApiError(409, "Terminal holds vim", { code: "agent_busy", close_token: "tok-secret", occupant: "command", program: "vim" });
    });
    const deps = makeDeps([plain], { closeSession: closeSpy });
    const plan = planBatchClose([plain], deps);
    const summary = await executeBatchClose(plan, deps);

    expect(closeSpy).toHaveBeenCalledTimes(1);
    expect(summary.skipped.map((o) => [o.session.session_id, o.reasonCode])).toEqual([["s-plain", "terminal_occupied"]]);
    expect(summary.failed).toHaveLength(0);
  });

  it("skips when computer is offline or view is read-only", () => {
    const s = makeSession();
    const offlineDeps = makeDeps([s], { isMachineOnline: () => false });
    expect(assessBatchCloseTarget(s, offlineDeps).reasonCode).toBe("offline");

    const roDeps = makeDeps([s], { isReadOnly: () => true });
    expect(assessBatchCloseTarget(s, roDeps).reasonCode).toBe("readonly");
  });
});
