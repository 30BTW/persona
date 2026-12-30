// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "./api";
import {
  CARD_DRAFT_PREFIX,
  dropConversationCardDrafts,
  dropDelegatedCardDraft,
  dropDecisionReplyDraft,
  dropInteractionCardDrafts,
  hasDecisionReplyDraft,
  interactionCardDraftKey,
  purgeAllStoredCardDrafts,
  readDecisionReplyDraft,
  readDelegatedCardDraft,
  readEditorCardDraft,
  readPermissionTextDraft,
  readQuestionCardDraft,
  resetCardDraftsForTests,
  writeDecisionReplyDraft,
  writeDelegatedCardDraft,
  writeEditorCardDraft,
  writePermissionTextDraft,
  writeQuestionCardDraft,
} from "./card-drafts";
import { clearConversationDeletions, rememberConversationDeleted } from "./conversation-deleted";
import { resetRoster, setRoster } from "./managers";
import { clearPrivateBrowserStorage } from "./private-storage-cleanup";
import { dismissSignInRequired, preserveForSignInReload } from "./sign-in-preservation";
import {
  applyCompleteSessions,
  dropDelegated,
  endInteraction,
  getState,
  keepDelegated,
  noteReanswer,
  previewTodoSeen,
  putTodo,
  refresh,
  refreshTodos,
  reset,
  setSpacesSupported,
  storeReconcileState,
  subscribe,
  updateTodoCache,
} from "./store";
import { enrichDomainTaskRows, TASK_CONTRACTS_FEATURE, TASK_OWNER_ROWS_HEADER } from "./todo-domain-wire";
import type { TaskSummary } from "../features/tasks/types";
import type { Todo } from "./todos";
import type { Interaction } from "./types";

const qIx: Interaction = {
  id: "ix-q1",
  machine_id: "m1",
  session_id: "s1",
  kind: "question",
  tool_name: "ask_user",
  created_at: "2026-12-30T10:00:00Z",
  questions: [
    { question: "First?", options: [{ label: "A" }] },
    { question: "Second?", options: [{ label: "B" }] },
  ],
};

const planIx: Interaction = {
  id: "ix-plan1",
  machine_id: "m1",
  session_id: "s1",
  kind: "plan",
  created_at: "2026-12-30T10:01:00Z",
  plan: "Initial plan",
};

const permIx: Interaction = {
  id: "ix-perm1",
  machine_id: "m1",
  session_id: "s1",
  kind: "permission",
  tool_name: "send_message",
  editable_text: "Original message",
  created_at: "2026-12-30T10:02:00Z",
};

const todoWithAsk = (askedAt: string | null): Todo => ({
  id: "todo-1",
  title: "Ship change",
  created_at: "2026-12-30T09:00:00Z",
  updated_at: "2026-12-30T09:05:00Z",
  ...(askedAt ? { ask: { asked_at: askedAt, verdict: "Needs your decision", question: "Proceed?" } } : {}),
});

const storedCardDraftKeys = () =>
  Array.from({ length: localStorage.length }, (_, i) => localStorage.key(i)).filter(
    (k): k is string => Boolean(k?.startsWith(CARD_DRAFT_PREFIX)),
  );

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  resetRoster();
  clearConversationDeletions();
  dismissSignInRequired();
  reset();
  setToken("tok-alpha");
  resetCardDraftsForTests();
});

afterEach(() => {
  resetCardDraftsForTests();
  resetRoster();
  clearConversationDeletions();
  dismissSignInRequired();
  reset();
  setToken("");
  localStorage.clear();
  sessionStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("card-drafts persistence and cleanup", () => {
  it("persists and restores QuestionCard, PlanCard/ApprovalQuestion, PermissionText, Delegated, and DecisionReply drafts", () => {
    writeQuestionCardDraft(qIx, {
      version: "v1",
      page: 1,
      picks: { 0: ["A"] },
      custom: { 1: "Line 1\nLine 2" },
    });
    expect(readQuestionCardDraft(qIx, "v1")).toEqual({
      kind: "question",
      version: "v1",
      page: 1,
      picks: { 0: ["A"] },
      custom: { 1: "Line 1\nLine 2" },
    });
    // Version mismatch invalidates stale draft.
    expect(readQuestionCardDraft(qIx, "v2")).toBeUndefined();

    writeEditorCardDraft(planIx, {
      version: "p1",
      open: true,
      text: "Please split step 2\ninto two stages",
      planNotes: [{ partStart: 0, section: 1, anchor: "Step 1", text: "Keep this concise" }],
    });
    expect(readEditorCardDraft(planIx, "p1")).toEqual({
      kind: "editor",
      version: "p1",
      open: true,
      text: "Please split step 2\ninto two stages",
      planNotes: [{ partStart: 0, section: 1, anchor: "Step 1", text: "Keep this concise" }],
    });

    writePermissionTextDraft(
      permIx,
      {
        version: "perm-v1",
        editing: true,
        denyOpen: true,
        text: "Edited message",
        note: "Wrong recipient\nCheck channel",
        editReason: "tone",
      },
      "Original message",
    );
    expect(readPermissionTextDraft(permIx, "perm-v1")).toEqual({
      kind: "permission_text",
      version: "perm-v1",
      editing: true,
      denyOpen: true,
      text: "Edited message",
      note: "Wrong recipient\nCheck channel",
      editReason: "tone",
    });

    writeDelegatedCardDraft(
      "del-1",
      { version: "d1", open: true, picked: {}, custom: { 0: "Wait until Monday\nafter release" } },
      "mgr-1",
      { mid: "m1", sid: "s1" },
    );
    expect(readDelegatedCardDraft("del-1", "d1", "mgr-1")).toEqual({
      kind: "delegated",
      version: "d1",
      open: true,
      picked: {},
      custom: { 0: "Wait until Monday\nafter release" },
    });

    writeDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z", "Ship staging first\nthen prod", "mgr-1");
    expect(hasDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z", "mgr-1")).toBe(true);
    expect(readDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z", "mgr-1")).toBe("Ship staging first\nthen prod");
    // Unsent card drafts block automatic sign-in reloads so the user's draft is preserved.
    expect(preserveForSignInReload()).toBe(false);
  });

  it("does not store empty / pristine drafts and removes entries when cleared back to pristine", () => {
    writeQuestionCardDraft(qIx, { version: "v1", page: 0, picks: {}, custom: { 0: "" } });
    writeEditorCardDraft(planIx, { version: "p1", open: true, text: "" });
    writePermissionTextDraft(
      permIx,
      { version: "perm-v1", editing: true, denyOpen: true, text: "Original message", note: "", editReason: null },
      "Original message",
    );
    writeDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z", "");
    expect(storedCardDraftKeys()).toHaveLength(0);
    expect(preserveForSignInReload()).toBe(true);

    writePermissionTextDraft(
      permIx,
      { version: "perm-v1", editing: false, denyOpen: true, text: "Original message", note: "Hold on", editReason: null },
      "Original message",
    );
    expect(storedCardDraftKeys()).toHaveLength(1);
    writePermissionTextDraft(
      permIx,
      { version: "perm-v1", editing: false, denyOpen: true, text: "Original message", note: "", editReason: null },
      "Original message",
    );
    expect(storedCardDraftKeys()).toHaveLength(0);
  });

  it("automatically drops drafts when interactions end, delegated cards dismiss/reanswer, or todo ask rounds close/advance", () => {
    const delegatedIx: Interaction = { ...qIx, id: "ix-delegated-1" };
    Object.assign(getState(), { loaded: true, interactions: [qIx, planIx, permIx] });
    // Sync prevInteractions snapshot before ending them.
    resetCardDraftsForTests();
    putTodo(todoWithAsk("2026-12-30T10:00:00Z"), true);
    keepDelegated(delegatedIx, { answers: { "First?": "A" }, reason: "auto" });

    writeQuestionCardDraft(qIx, { version: "v1", page: 0, picks: {}, custom: { 0: "draft q" } });
    writeEditorCardDraft(planIx, { version: "p1", open: true, text: "draft plan" });
    writePermissionTextDraft(
      permIx,
      { version: "perm-v1", editing: false, denyOpen: true, text: "Original message", note: "draft deny", editReason: null },
      "Original message",
    );
    writeDelegatedCardDraft(delegatedIx.id, { version: "d1", open: true, picked: {}, custom: { 0: "draft reanswer" } }, undefined, { mid: "m1", sid: "s1" });
    writeDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z", "draft reply");

    // End qIx and planIx in store -> their interaction drafts vanish, while permIx and delegated draft stay.
    endInteraction(qIx.id);
    endInteraction(planIx.id);
    expect(readQuestionCardDraft(qIx, "v1")).toBeUndefined();
    expect(readEditorCardDraft(planIx, "p1")).toBeUndefined();
    expect(readPermissionTextDraft(permIx, "perm-v1")?.note).toBe("draft deny");
    expect(readDelegatedCardDraft(delegatedIx.id, "d1")?.custom[0]).toBe("draft reanswer");

    // Reanswer on delegated card drops its draft.
    noteReanswer(delegatedIx.id, { "First?": "new" });
    expect(readDelegatedCardDraft(delegatedIx.id, "d1")).toBeUndefined();

    // Dismissing another delegated card drops its draft.
    writeDelegatedCardDraft(delegatedIx.id, { version: "d2", open: true, picked: {}, custom: { 0: "again" } }, undefined, { mid: "m1", sid: "s1" });
    dropDelegated(delegatedIx.id);
    expect(readDelegatedCardDraft(delegatedIx.id, "d2")).toBeUndefined();

    // Advancing the ask round drops the previous round's decision reply draft.
    putTodo(todoWithAsk("2026-12-30T11:00:00Z"));
    expect(readDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z")).toBe("");

    // Explicit helpers also clear cleanly.
    dropInteractionCardDrafts(permIx.id);
    expect(readPermissionTextDraft(permIx, "perm-v1")).toBeUndefined();
    writeDecisionReplyDraft("todo-1", "2026-12-30T11:00:00Z", "round 2");
    dropDecisionReplyDraft("todo-1", "2026-12-30T11:00:00Z");
    expect(readDecisionReplyDraft("todo-1", "2026-12-30T11:00:00Z")).toBe("");
    writeDelegatedCardDraft("del-x", { version: "dx", open: true, picked: {}, custom: { 0: "tmp" } });
    dropDelegatedCardDraft("del-x");
    expect(readDelegatedCardDraft("del-x", "dx")).toBeUndefined();
  });

  it("clears drafts on conversation deletion, credential switch, and sign-out private storage cleanup", () => {
    writeQuestionCardDraft(qIx, { version: "v1", page: 0, picks: {}, custom: { 0: "conv-1 draft" } });
    const otherIx: Interaction = { ...qIx, id: "ix-q2", session_id: "s2" };
    writeQuestionCardDraft(otherIx, { version: "v1", page: 0, picks: {}, custom: { 0: "conv-2 draft" } });

    rememberConversationDeleted("m1", "s1");
    expect(readQuestionCardDraft(qIx, "v1")).toBeUndefined();
    expect(readQuestionCardDraft(otherIx, "v1")?.custom[0]).toBe("conv-2 draft");

    // Deleted conversation rejects further writes.
    writeQuestionCardDraft(qIx, { version: "v1", page: 0, picks: {}, custom: { 0: "should not write" } });
    expect(readQuestionCardDraft(qIx, "v1")).toBeUndefined();

    // Direct helper works too.
    dropConversationCardDrafts("m1", "s2");
    expect(readQuestionCardDraft(otherIx, "v1")).toBeUndefined();

    // Switching credentials purges previous credential's drafts.
    writeDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z", "alpha secret");
    expect(storedCardDraftKeys()).toHaveLength(1);
    setToken("tok-beta");
    expect(readDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z")).toBe("");
    expect(storedCardDraftKeys()).toHaveLength(0);

    // Sign-out private browser storage cleanup wipes card drafts while preserving preferences.
    writeDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z", "beta draft");
    localStorage.setItem("persona.theme", "dark");
    clearPrivateBrowserStorage();
    expect(storedCardDraftKeys()).toHaveLength(0);
    expect(localStorage.getItem("persona.theme")).toBe("dark");

    // Explicit purge wipes all scopes.
    writeDecisionReplyDraft("todo-1", "2026-12-30T10:00:00Z", "temp");
    purgeAllStoredCardDrafts();
    expect(storedCardDraftKeys()).toHaveLength(0);
  });

  it("bounds stored drafts and evicts oldest entries cleanly", () => {
    let clock = 1_000;
    vi.spyOn(Date, "now").mockImplementation(() => ++clock);
    for (let i = 0; i < 65; i++) {
      writeDecisionReplyDraft(`todo-${i}`, "2026-12-30T10:00:00Z", `draft ${i}`);
    }
    expect(storedCardDraftKeys().length).toBeLessThanOrEqual(60);
    expect(readDecisionReplyDraft("todo-0", "2026-12-30T10:00:00Z")).toBe("");
    expect(readDecisionReplyDraft("todo-64", "2026-12-30T10:00:00Z")).toBe("draft 64");
  });

  it("preserves all pending interaction drafts when the first /interactions read fails and prunes only after an authoritative read succeeds", async () => {
    writeQuestionCardDraft(qIx, { version: "v1", page: 0, picks: { 0: ["A"] }, custom: { 0: "unsent question" } });
    writeEditorCardDraft(planIx, { version: "p1", open: true, text: "unsent plan note" });
    writePermissionTextDraft(
      permIx,
      { version: "perm-v1", editing: false, denyOpen: true, text: "Original message", note: "unsent deny note", editReason: null },
      "Original message",
    );

    let interactionsResponse: () => Response = () => Response.json({ error: "Temporarily unavailable" }, { status: 503 });
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/interactions")) return Promise.resolve(interactionsResponse());
        if (pathname.endsWith("/todos")) return Promise.resolve(Response.json({ todos: [] }));
        return Promise.resolve(Response.json({}));
      }),
    );

    // First refresh: /interactions fails while refreshState still sets loaded = true.
    await refresh();
    expect(getState().loaded).toBe(true);
    expect(storeReconcileState()[0]).toBe(0);
    expect(readQuestionCardDraft(qIx, "v1")?.custom[0]).toBe("unsent question");
    expect(readEditorCardDraft(planIx, "p1")?.text).toBe("unsent plan note");
    expect(readPermissionTextDraft(permIx, "perm-v1")?.note).toBe("unsent deny note");

    // While /interactions still has not succeeded, incremental updates to another card must not trigger a full sweep.
    const transientIx: Interaction = { ...qIx, id: "ix-ws-only" };
    writeQuestionCardDraft(transientIx, { version: "v1", page: 0, picks: {}, custom: { 0: "ws card draft" } });
    applyCompleteSessions(
      [{ machine_id: "m1", session_id: "s1", state: "waiting" } as never],
      [],
      { interactions: [transientIx] },
    );
    endInteraction(transientIx.id);
    expect(readQuestionCardDraft(transientIx, "v1")).toBeUndefined();
    expect(readQuestionCardDraft(qIx, "v1")?.custom[0]).toBe("unsent question");
    expect(readEditorCardDraft(planIx, "p1")?.text).toBe("unsent plan note");
    expect(readPermissionTextDraft(permIx, "perm-v1")?.note).toBe("unsent deny note");

    // Subsequent authoritative /interactions read succeeds with only permIx still pending:
    // qIx and planIx drafts are now pruned, while permIx remains intact.
    interactionsResponse = () => Response.json({ interactions: [permIx] });
    await refresh();
    expect(storeReconcileState()[0]).toBe(1);
    expect(readQuestionCardDraft(qIx, "v1")).toBeUndefined();
    expect(readEditorCardDraft(planIx, "p1")).toBeUndefined();
    expect(readPermissionTextDraft(permIx, "perm-v1")?.note).toBe("unsent deny note");

    // When permIx later leaves the authoritative snapshot, its draft is also cleaned up.
    interactionsResponse = () => Response.json({ interactions: [] });
    await refresh();
    expect(readPermissionTextDraft(permIx, "perm-v1")).toBeUndefined();
  });

  it("defers pruning drafts for an offline manager until that manager is back online", async () => {
    const remoteIx: Interaction = { ...qIx, id: "ix-remote-1", manager: "mgr-remote" };
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", online: true, default: true },
        { id: "mgr-remote", name: "Remote", online: false },
      ],
    });
    writeQuestionCardDraft(qIx, { version: "v1", page: 0, picks: {}, custom: { 0: "local stale" } });
    writeQuestionCardDraft(remoteIx, { version: "v1", page: 0, picks: {}, custom: { 0: "remote offline" } });

    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/interactions")) return Promise.resolve(Response.json({ interactions: [] }));
        if (pathname.endsWith("/todos")) return Promise.resolve(Response.json({ todos: [] }));
        return Promise.resolve(Response.json({}));
      }),
    );

    await refresh();
    // Online default manager's gone card is pruned; offline manager's draft is preserved.
    expect(readQuestionCardDraft(qIx, "v1")).toBeUndefined();
    expect(readQuestionCardDraft(remoteIx, "v1")?.custom[0]).toBe("remote offline");

    // Once the remote manager is online and an authoritative snapshot still omits it, the draft is pruned.
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", online: true, default: true },
        { id: "mgr-remote", name: "Remote", online: true },
      ],
    });
    await refresh();
    expect(readQuestionCardDraft(remoteIx, "v1")).toBeUndefined();
  });

  it("preserves decision reply drafts when a waiting Core task row temporarily lacks ask detail and prunes on authoritative close/advance/removal", async () => {
    const round1 = "2026-12-30T10:00:00Z";
    const round2 = "2026-12-30T11:00:00Z";
    const coreWaitingSummary: TaskSummary = {
      id: "todo-1",
      title: "Ship change",
      updated_at: "2026-12-30T10:01:00Z",
      phase: "needs_you",
      ask_pending: true,
      effective_direction_id: "dir-1" as TaskSummary["effective_direction_id"],
    } as TaskSummary;
    const [unenrichedWaitingRow] = enrichDomainTaskRows([coreWaitingSummary], new Map());
    expect(unenrichedWaitingRow.ask).toBeUndefined();
    expect(unenrichedWaitingRow.ask_pending).toBe(true);

    const [fallbackOnlyWaitingRow] = enrichDomainTaskRows(
      [{ id: "todo-1", title: "Ship change", updated_at: "2026-12-30T10:01:00Z", phase: "needs_you" } as TaskSummary],
      new Map(),
    );
    expect(fallbackOnlyWaitingRow.ask).toBeUndefined();
    expect(fallbackOnlyWaitingRow.supervision?.state).toBe("needs_user");

    let todosAnswer: () => Response = () => Response.json({ todos: [todoWithAsk(round1)] });
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/todos")) return Promise.resolve(todosAnswer());
        if (pathname.endsWith("/interactions")) return Promise.resolve(Response.json({ interactions: [] }));
        return Promise.resolve(Response.json({}));
      }),
    );

    // 1. Dynamic transition via applyTodos/refreshTodos: enriched row with openAsk -> unenriched waiting fallback row
    //    (detail enrichment failed or capped).
    await refreshTodos({ invalidate: true });
    writeDecisionReplyDraft("todo-1", round1, "keep this unsent reply");
    todosAnswer = () => Response.json({ todos: [unenrichedWaitingRow] });
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-1", round1)).toBe("keep this unsent reply");

    // Narrow waiting fallback (needs_you / needs_user without ask detail) also preserves the draft.
    todosAnswer = () => Response.json({ todos: [fallbackOnlyWaitingRow] });
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-1", round1)).toBe("keep this unsent reply");

    // 2. Startup / authoritative refresh with an unenriched waiting row (ask_pending without ask) must also preserve the draft.
    reset();
    resetCardDraftsForTests();
    writeDecisionReplyDraft("todo-1", round1, "keep across startup sweep");
    todosAnswer = () => Response.json({ todos: [unenrichedWaitingRow] });
    await refresh();
    expect(readDecisionReplyDraft("todo-1", round1)).toBe("keep across startup sweep");

    // 3. A failed /todos refresh (todosLoaded = true, todosError != null, todos = []) must not drop the draft either.
    reset();
    resetCardDraftsForTests();
    writeDecisionReplyDraft("todo-1", round1, "keep across todo read failure");
    todosAnswer = () => Response.json({ error: "Temporarily unavailable" }, { status: 503 });
    await refreshTodos();
    expect(getState().todosLoaded).toBe(true);
    expect(getState().todosError).not.toBeNull();
    expect(readDecisionReplyDraft("todo-1", round1)).toBe("keep across todo read failure");

    // 4. Authoritative recovery to the same round keeps the draft; advancing to a new round drops round 1.
    todosAnswer = () => Response.json({ todos: [todoWithAsk(round1)] });
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-1", round1)).toBe("keep across todo read failure");

    todosAnswer = () => Response.json({ todos: [todoWithAsk(round2)] });
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-1", round1)).toBe("");

    // 5. Explicit closed/non-waiting row (working without ask_pending, or legacy row without ask) drops round 2.
    writeDecisionReplyDraft("todo-1", round2, "round 2 reply");
    const [workingCoreRow] = enrichDomainTaskRows(
      [{ id: "todo-1", title: "Ship change", updated_at: "2026-12-30T11:05:00Z", phase: "working" } as TaskSummary],
      new Map(),
    );
    todosAnswer = () => Response.json({ todos: [workingCoreRow] });
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-1", round2)).toBe("");

    // Done/cancelled row drops even if stale ask_pending is set.
    writeDecisionReplyDraft("todo-1", round2, "done task reply");
    todosAnswer = () => Response.json({ todos: [{ ...unenrichedWaitingRow, done_at: "2026-12-30T12:00:00Z" }] });
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-1", round2)).toBe("");

    // 6. Task absent from a complete authoritative read drops its stale draft.
    writeDecisionReplyDraft("todo-gone", round1, "deleted task reply");
    todosAnswer = () => Response.json({ todos: [] });
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-gone", round1)).toBe("");

    // 7. Multi-manager scoping: closing mgr-a's row does not drop mgr-b's draft for the same todo id & round.
    writeDecisionReplyDraft("todo-shared", round1, "mgr-a draft", "mgr-a");
    writeDecisionReplyDraft("todo-shared", round1, "mgr-b draft", "mgr-b");
    todosAnswer = () =>
      Response.json({
        todos: [
          { ...todoWithAsk(null), id: "todo-shared", manager: "mgr-a" },
          { ...todoWithAsk(round1), id: "todo-shared", manager: "mgr-b" },
        ],
      });
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-shared", round1, "mgr-a")).toBe("");
    expect(readDecisionReplyDraft("todo-shared", round1, "mgr-b")).toBe("mgr-b draft");
  });

  it("preserves drafts for tasks outside a truncated Core /tasks pagination read", async () => {
    const round1 = "2026-12-30T10:00:00Z";
    reset();
    Object.assign(getState(), { features: [TASK_CONTRACTS_FEATURE] });
    resetCardDraftsForTests();
    writeDecisionReplyDraft("todo-page-2", round1, "still waiting on page 2");

    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://hub");
        if (url.pathname.endsWith("/tasks")) {
          if (url.searchParams.get("filter") === "closed") {
            return Promise.resolve(Response.json({ tasks: [], counts: { open: 2, closed: 0 } }));
          }
          if (url.searchParams.get("cursor")) {
            return Promise.resolve(Response.json({ error: "Page 2 failed" }, { status: 503 }));
          }
          return Promise.resolve(
            Response.json(
              {
                tasks: [{ id: "todo-page-1", title: "Page 1 task", updated_at: round1, phase: "working" }],
                next_cursor: "cursor-page-2",
                counts: { open: 2, closed: 0 },
              },
              { headers: { [TASK_OWNER_ROWS_HEADER]: "1" } },
            ),
          );
        }
        return Promise.resolve(Response.json({}));
      }),
    );

    await refreshTodos({ invalidate: true });
    expect(getState().todosLoaded).toBe(true);
    expect(storeReconcileState()[1]?.[0]).toBe(false);
    expect(readDecisionReplyDraft("todo-page-2", round1)).toBe("still waiting on page 2");
  });

  it("excludes ExpiredQuestion synthetic IDs (new and legacy envelopes) from live interaction pruning and reconciles them against their todo ask round", async () => {
    const askedAt = "2026-12-30T10:00:00Z";
    const nextAskedAt = "2026-12-30T11:00:00Z";
    const expiredTodo: Todo = {
      ...todoWithAsk(askedAt),
      id: "todo_expired_1",
      ask: {
        asked_at: askedAt,
        verdict: "Pick follow-up",
        question: "Pick follow-up",
        questions: [{ question: "Pick follow-up", options: [{ label: "Docs" }, { label: "Tests" }] }],
      },
    };
    const expiredIx: Interaction = {
      id: `${expiredTodo.id}:${askedAt}`,
      manager: expiredTodo.manager,
      machine_id: "",
      session_id: "",
      kind: "question",
      tool_name: "ask_user",
      questions: expiredTodo.ask!.questions,
      created_at: askedAt,
    };
    const version = `${askedAt}\0${JSON.stringify(expiredIx.questions)}`;

    writeQuestionCardDraft(expiredIx, { version, page: 0, picks: {}, custom: { 0: "Custom expired answer\nLine 2" } });

    // Also seed a legacy #50058-format envelope (only interactionId, no explicit todoId/round) to prove upgrade safety.
    const legacyTodo: Todo = { ...expiredTodo, id: "todo_expired_legacy" };
    const legacyIx: Interaction = { ...expiredIx, id: `${legacyTodo.id}:${askedAt}` };
    const scopePrefix = storedCardDraftKeys()[0].slice(0, storedCardDraftKeys()[0].indexOf("question:"));
    localStorage.setItem(
      scopePrefix + interactionCardDraftKey("question", legacyIx),
      JSON.stringify({
        v: 1,
        updatedAt: Date.now(),
        interactionId: legacyIx.id,
        draft: { kind: "question", version, page: 0, picks: {}, custom: { 0: "Legacy expired draft" } },
      }),
    );

    let todosPayload: Todo[] = [expiredTodo, legacyTodo];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/interactions")) return Promise.resolve(Response.json({ interactions: [] }));
        if (pathname.endsWith("/todos")) return Promise.resolve(Response.json({ todos: todosPayload }));
        return Promise.resolve(Response.json({}));
      }),
    );

    // Authoritative /interactions read returns [] (synthetic ID is never in state.interactions):
    // Both new and legacy ExpiredQuestion drafts must survive while their todo ask rounds are open.
    await refresh();
    expect(storeReconcileState()[0]).toBe(1);
    expect(readQuestionCardDraft(expiredIx, version)?.custom[0]).toBe("Custom expired answer\nLine 2");
    expect(readQuestionCardDraft(legacyIx, version)?.custom[0]).toBe("Legacy expired draft");

    // Transient unenriched waiting fallback row (ask_pending without ask) also preserves ExpiredQuestion drafts.
    const [unenrichedExpired] = enrichDomainTaskRows(
      [{ id: expiredTodo.id, title: expiredTodo.title, updated_at: askedAt, phase: "needs_you", ask_pending: true } as TaskSummary],
      new Map(),
    );
    todosPayload = [unenrichedExpired, legacyTodo];
    await refreshTodos({ invalidate: true });
    expect(readQuestionCardDraft(expiredIx, version)?.custom[0]).toBe("Custom expired answer\nLine 2");
    expect(readQuestionCardDraft(legacyIx, version)?.custom[0]).toBe("Legacy expired draft");

    // Advancing expiredTodo to a newer ask round prunes its old ExpiredQuestion draft without touching legacyTodo.
    todosPayload = [{ ...expiredTodo, ask: { ...expiredTodo.ask!, asked_at: nextAskedAt } }, legacyTodo];
    await refreshTodos({ invalidate: true });
    expect(readQuestionCardDraft(expiredIx, version)).toBeUndefined();
    expect(readQuestionCardDraft(legacyIx, version)?.custom[0]).toBe("Legacy expired draft");

    // Closing the todo's ask prunes both new and legacy ExpiredQuestion drafts.
    writeQuestionCardDraft(expiredIx, { version, page: 0, picks: {}, custom: { 0: "Another draft" } });
    todosPayload = [{ ...expiredTodo, ask: undefined }, { ...legacyTodo, ask: undefined }];
    await refreshTodos({ invalidate: true });
    expect(readQuestionCardDraft(expiredIx, version)).toBeUndefined();
    expect(readQuestionCardDraft(legacyIx, version)).toBeUndefined();

    // Removing the todo from a complete authoritative list also prunes the ExpiredQuestion draft.
    writeQuestionCardDraft(expiredIx, { version, page: 0, picks: {}, custom: { 0: "Removed task draft" } });
    todosPayload = [];
    await refreshTodos({ invalidate: true });
    expect(readQuestionCardDraft(expiredIx, version)).toBeUndefined();
  });

  it("keeps offline-manager drafts across unrelated updates until a fresh /interactions snapshot arrives after recovery", async () => {
    const remoteIx: Interaction = { ...qIx, id: "ix-remote-deferred", manager: "mgr-remote" };
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", online: true, default: true },
        { id: "mgr-remote", name: "Remote", online: false },
      ],
    });
    writeQuestionCardDraft(remoteIx, { version: "v1", page: 0, picks: {}, custom: { 0: "keep until fresh snap" } });

    let ixPayload: Interaction[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/interactions")) return Promise.resolve(Response.json({ interactions: ixPayload }));
        if (pathname.endsWith("/todos")) return Promise.resolve(Response.json({ todos: [] }));
        return Promise.resolve(Response.json({}));
      }),
    );

    // While mgr-remote is offline, empty /interactions preserves its draft.
    await refresh();
    expect(readQuestionCardDraft(remoteIx, "v1")?.custom[0]).toBe("keep until fresh snap");

    // mgr-remote comes back online, but before any fresh /interactions response arrives,
    // an unrelated store update must NOT prune against the stale empty snapshot.
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", online: true, default: true },
        { id: "mgr-remote", name: "Remote", online: true },
      ],
    });
    setSpacesSupported(false);
    expect(readQuestionCardDraft(remoteIx, "v1")?.custom[0]).toBe("keep until fresh snap");

    // Fresh /interactions returns with remoteIx still live -> still preserved.
    ixPayload = [remoteIx];
    await refresh();
    expect(readQuestionCardDraft(remoteIx, "v1")?.custom[0]).toBe("keep until fresh snap");

    // Manager goes offline again and returns [] -> preserved while offline, then pruned once back online + fresh [].
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", online: true, default: true },
        { id: "mgr-remote", name: "Remote", online: false },
      ],
    });
    ixPayload = [];
    await refresh();
    expect(readQuestionCardDraft(remoteIx, "v1")?.custom[0]).toBe("keep until fresh snap");

    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", online: true, default: true },
        { id: "mgr-remote", name: "Remote", online: true },
      ],
    });
    await refresh();
    expect(readQuestionCardDraft(remoteIx, "v1")).toBeUndefined();
  });

  it("ignores HTTP 200 malformed or empty payloads on /interactions, /todos, and /tasks without wiping drafts", async () => {
    const round = "2026-12-30T10:00:00Z";
    writeQuestionCardDraft(qIx, { version: "v1", page: 0, picks: {}, custom: { 0: "survives bad 200" } });
    writeDecisionReplyDraft("todo-bad-200", round, "reply survives bad 200");

    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/interactions")) return Promise.resolve(new Response("not-json", { status: 200 }));
        if (pathname.endsWith("/todos")) return Promise.resolve(Response.json({}));
        return Promise.resolve(Response.json({}));
      }),
    );

    await refresh();
    expect(storeReconcileState()[0]).toBe(0);
    expect(storeReconcileState()[1]?.[0]).toBe(false);
    expect(readQuestionCardDraft(qIx, "v1")?.custom[0]).toBe("survives bad 200");
    expect(readDecisionReplyDraft("todo-bad-200", round)).toBe("reply survives bad 200");

    // Also test Core /tasks page 0 returning 200 {} (missing tasks array) and page 1 returning 200 {}.
    Object.assign(getState(), { features: [TASK_CONTRACTS_FEATURE] });
    let page0Valid = false;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://hub");
        if (url.pathname.endsWith("/tasks") && url.searchParams.get("filter") === "active") {
          if (!url.searchParams.get("cursor")) {
            return Promise.resolve(
              new Response(
                JSON.stringify(page0Valid ? { tasks: [], next_cursor: "c2" } : {}),
                { status: 200, headers: { "Content-Type": "application/json", [TASK_OWNER_ROWS_HEADER]: "1" } },
              ),
            );
          }
          return Promise.resolve(
            new Response("{}", { status: 200, headers: { "Content-Type": "application/json", [TASK_OWNER_ROWS_HEADER]: "1" } }),
          );
        }
        return Promise.resolve(Response.json({}));
      }),
    );

    await refreshTodos({ invalidate: true });
    expect(storeReconcileState()[1]?.[0]).toBe(false);
    expect(readDecisionReplyDraft("todo-bad-200", round)).toBe("reply survives bad 200");

    page0Valid = true;
    await refreshTodos({ invalidate: true });
    expect(storeReconcileState()[1]?.[0]).toBe(false);
    expect(readDecisionReplyDraft("todo-bad-200", round)).toBe("reply survives bad 200");
  });

  it("requires source coverage before absence pruning (unloaded roster, omitted legacy manager, Core count mismatch and revision drift)", async () => {
    const round = "2026-12-30T10:00:00Z";
    const remoteIx: Interaction = { ...qIx, id: "ix-unloaded-roster", manager: "mgr-other" };
    resetRoster();
    writeQuestionCardDraft(qIx, { version: "v1", page: 0, picks: {}, custom: { 0: "default stale" } });
    writeQuestionCardDraft(remoteIx, { version: "v1", page: 0, picks: {}, custom: { 0: "other manager before roster" } });
    writeDecisionReplyDraft("todo-other", round, "other reply before roster", "mgr-other");

    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/interactions")) return Promise.resolve(Response.json({ interactions: [] }));
        if (pathname.endsWith("/todos")) return Promise.resolve(Response.json({ todos: [] }));
        return Promise.resolve(Response.json({}));
      }),
    );

    await refresh();
    expect(readQuestionCardDraft(qIx, "v1")).toBeUndefined();
    expect(readQuestionCardDraft(remoteIx, "v1")?.custom[0]).toBe("other manager before roster");
    expect(readDecisionReplyDraft("todo-other", round, "mgr-other")).toBe("other reply before roster");

    // Multi-manager legacy GET /todos: hub may skip an unresponsive manager in HTTP 200 mergeList.
    // Even if a PRIOR response populated state.closedCursors["mgr-b"], a subsequent response that omits mgr-b
    // must NOT treat the stale cumulative cursor as coverage proof for mgr-b.
    setRoster({
      default: "mgr-a",
      managers: [
        { id: "mgr-a", name: "A", online: true, default: true },
        { id: "mgr-b", name: "B", online: true },
      ],
    });
    const todoB: Todo = { ...todoWithAsk(round), id: "todo-b", manager: "mgr-b" };
    let legacyBody: Record<string, unknown> = {
      todos: [todoB],
      closed_cursors: {
        "mgr-a": { next_cursor: "ca", has_more: false },
        "mgr-b": { next_cursor: "cb", has_more: false },
      },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/todos")) return Promise.resolve(Response.json(legacyBody));
        return Promise.resolve(Response.json({}));
      }),
    );

    // First read seeds state.closedCursors["mgr-b"] while todo-b is open.
    await refreshTodos({ invalidate: true });
    expect(getState().closedCursors["mgr-b"]).toBeDefined();

    writeDecisionReplyDraft("todo-a", round, "reply a", "mgr-a");
    writeDecisionReplyDraft("todo-b", round, "reply b", "mgr-b");

    // Second read: mgr-b failed to answer and was omitted by mergeList, while state.closedCursors still retains mgr-b.
    legacyBody = {
      todos: [],
      count_revisions_by_manager: { "mgr-a": "rev-a-1" },
      closed_cursors: { "mgr-a": { next_cursor: "ca", has_more: false } },
    };
    await refreshTodos({ invalidate: true });
    expect(getState().closedCursors["mgr-b"]).toBeDefined();
    // mgr-a proved it answered (in count_revisions_by_manager) -> absent todo-a pruned; mgr-b omitted -> preserved.
    expect(readDecisionReplyDraft("todo-a", round, "mgr-a")).toBe("");
    expect(readDecisionReplyDraft("todo-b", round, "mgr-b")).toBe("reply b");

    // Once mgr-b answers in THIS response (evidenced by its revision/cursor/board), absence prunes todo-b.
    legacyBody = {
      todos: [],
      count_revisions_by_manager: { "mgr-a": "rev-a-1", "mgr-b": "rev-b-1" },
    };
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-b", round, "mgr-b")).toBe("");

    // Core /tasks: count mismatch (tasks.length < counts.open) and cross-page revision drift mark snapshot incomplete.
    Object.assign(getState(), { features: [TASK_CONTRACTS_FEATURE] });
    writeDecisionReplyDraft("todo-count-gap", round, "count gap draft", "mgr-a");
    let mode: "count_gap" | "rev_drift" = "count_gap";
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://hub");
        if (url.pathname.endsWith("/tasks") && url.searchParams.get("filter") === "active") {
          const cursor = url.searchParams.get("cursor");
          if (mode === "count_gap") {
            return Promise.resolve(
              new Response(
                JSON.stringify({ tasks: [], counts: { open: 1, closed: 0 } }),
                { status: 200, headers: { "Content-Type": "application/json", [TASK_OWNER_ROWS_HEADER]: "1" } },
              ),
            );
          }
          if (!cursor) {
            return Promise.resolve(
              new Response(
                JSON.stringify({
                  tasks: [{ id: "todo-p1", title: "P1", updated_at: round, phase: "working", manager: "mgr-a" }],
                  next_cursor: "p2",
                  counts: { open: 2, closed: 0 },
                }),
                {
                  status: 200,
                  headers: {
                    "Content-Type": "application/json",
                    [TASK_OWNER_ROWS_HEADER]: "1",
                    "X-Persona-Tasks-Revision": "rev-1",
                  },
                },
              ),
            );
          }
          return Promise.resolve(
            new Response(
              JSON.stringify({
                tasks: [{ id: "todo-p2", title: "P2", updated_at: round, phase: "working", manager: "mgr-a" }],
                counts: { open: 2, closed: 0 },
              }),
              {
                status: 200,
                headers: {
                  "Content-Type": "application/json",
                  [TASK_OWNER_ROWS_HEADER]: "1",
                  "X-Persona-Tasks-Revision": "rev-2",
                },
              },
            ),
          );
        }
        return Promise.resolve(Response.json({ tasks: [] }));
      }),
    );

    await refreshTodos({ invalidate: true });
    expect(storeReconcileState()[1]?.[0]).toBe(false);
    expect(readDecisionReplyDraft("todo-count-gap", round, "mgr-a")).toBe("count gap draft");

    mode = "rev_drift";
    await refreshTodos({ invalidate: true });
    expect(storeReconcileState()[1]?.[0]).toBe(false);
    expect(readDecisionReplyDraft("todo-count-gap", round, "mgr-a")).toBe("count gap draft");
  });

  it("isolates local todo cache mutations from full sweeps, re-validates on 304, and ignores stale olderClosedTodos rows", async () => {
    const round1 = "2026-12-30T10:00:00Z";
    const round2 = "2026-12-30T11:00:00Z";
    const todoA: Todo = { ...todoWithAsk(round1), id: "todo-local-a" };
    const todoB: Todo = { ...todoWithAsk(round1), id: "todo-local-b" };

    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", online: true, default: true },
        { id: "mgr-remote", name: "Remote", online: false },
      ],
    });
    writeDecisionReplyDraft("todo-remote-304", round1, "remote deferred", "mgr-remote");

    let send304 = false;
    let listed: Todo[] = [todoA, todoB];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/todos")) {
          if (send304) return Promise.resolve(new Response(null, { status: 304, headers: { ETag: "\"v1\"" } }));
          return Promise.resolve(
            new Response(JSON.stringify({ todos: listed, count_revisions_by_manager: { assistant: "1", "mgr-remote": "1" } }), {
              status: 200,
              headers: { "Content-Type": "application/json", ETag: "\"v1\"" },
            }),
          );
        }
        return Promise.resolve(Response.json({}));
      }),
    );

    await refreshTodos({ invalidate: true });
    // Remote manager is offline -> draft survives.
    expect(readDecisionReplyDraft("todo-remote-304", round1, "mgr-remote")).toBe("remote deferred");

    // Suppose the user opens todoB on a newer round (round2) before list refresh catches up,
    // then previews seen on unrelated todoA: previewTodoSeen must NOT sweep todoB's round2 draft!
    writeDecisionReplyDraft(todoB.id, round2, "newer round draft");
    const finishSeen = previewTodoSeen(todoA, "2026-12-30T10:05:00Z");
    expect(readDecisionReplyDraft(todoB.id, round2)).toBe("newer round draft");
    finishSeen?.();
    expect(readDecisionReplyDraft(todoB.id, round2)).toBe("newer round draft");

    // Remote manager comes back online: an unrelated putTodo on todoA must NOT sweep mgr-remote's draft against stale state.todos.
    setRoster({
      default: "assistant",
      managers: [
        { id: "assistant", name: "Main", online: true, default: true },
        { id: "mgr-remote", name: "Remote", online: true },
      ],
    });
    putTodo({ ...todoA, title: "Renamed A" });
    expect(readDecisionReplyDraft("todo-remote-304", round1, "mgr-remote")).toBe("remote deferred");

    // A 304 Not Modified re-validates the authoritative list snapshot and now prunes mgr-remote's absent draft.
    send304 = true;
    await refreshTodos();
    expect(readDecisionReplyDraft("todo-remote-304", round1, "mgr-remote")).toBe("");

    // A stale unclosed row lingering in olderClosedTodos must not block pruning when the fresh server list omits it.
    const staleOld: Todo = { ...todoWithAsk(round1), id: "todo-stale-old" };
    writeDecisionReplyDraft(staleOld.id, round1, "should prune when absent from server list");
    updateTodoCache((cache) => ({
      todos: [...cache.todos, staleOld],
      olderClosedTodos: [...cache.olderClosedTodos, staleOld],
    }));
    send304 = false;
    listed = [];
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft(staleOld.id, round1)).toBe("");
  });

  it("keeps same-ID tasks and interactions isolated across managers on the real Core /tasks path", async () => {
    const roundA = "2026-12-30T10:00:00Z";
    const roundB = "2026-12-30T10:30:00Z";
    setRoster({
      default: "mgr-a",
      managers: [
        { id: "mgr-a", name: "A", online: true, default: true },
        { id: "mgr-b", name: "B", online: true },
      ],
    });
    Object.assign(getState(), { features: [TASK_CONTRACTS_FEATURE] });

    // Manager-scoped interaction drop (including default-manager undefined) never deletes another manager's same-ID draft.
    const ixDefault: Interaction = { ...qIx, id: "ix-shared", manager: undefined };
    const ixB: Interaction = { ...qIx, id: "ix-shared", manager: "mgr-b" };
    writeQuestionCardDraft(ixDefault, { version: "v1", page: 0, picks: {}, custom: { 0: "draft default" } });
    writeQuestionCardDraft(ixB, { version: "v1", page: 0, picks: {}, custom: { 0: "draft b" } });
    dropInteractionCardDrafts("ix-shared");
    expect(readQuestionCardDraft(ixDefault, "v1")).toBeUndefined();
    expect(readQuestionCardDraft(ixB, "v1")?.custom[0]).toBe("draft b");

    // Same isolation for delegated card drafts when manager is omitted (default manager).
    writeDelegatedCardDraft("del-shared", { version: "d1", open: true, picked: {}, custom: { 0: "def" } });
    writeDelegatedCardDraft("del-shared", { version: "d1", open: true, picked: {}, custom: { 0: "b" } }, "mgr-b");
    dropDelegatedCardDraft("del-shared");
    expect(readDelegatedCardDraft("del-shared", "d1")).toBeUndefined();
    expect(readDelegatedCardDraft("del-shared", "d1", "mgr-b")?.custom?.[0]).toBe("b");

    // Manager-scoped decision reply drop does not delete another manager's draft with the same todoId and round.
    writeDecisionReplyDraft("shared-task", roundA, "reply a", "mgr-a");
    writeDecisionReplyDraft("shared-task", roundA, "reply b same round", "mgr-b");
    dropDecisionReplyDraft("shared-task", roundA, "mgr-a");
    expect(readDecisionReplyDraft("shared-task", roundA, "mgr-a")).toBe("");
    expect(readDecisionReplyDraft("shared-task", roundA, "mgr-b")).toBe("reply b same round");

    // Core /tasks returns same-ID tasks for mgr-a and mgr-b with distinct inline waiting cards.
    writeDecisionReplyDraft("shared-task", roundA, "mgr-a open", "mgr-a");
    writeDecisionReplyDraft("shared-task", roundB, "mgr-b open", "mgr-b");
    let mgrAAskOpen = true;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://hub");
        if (url.pathname.endsWith("/tasks") && url.searchParams.get("filter") === "active") {
          const cards = [
            ...(mgrAAskOpen
              ? [{
                  id: "shared-task",
                  manager: "mgr-a",
                  version: "va1",
                  task: {
                    id: "shared-task",
                    title: "A task",
                    updated_at: roundA,
                    phase: "needs_you",
                    ask: { asked_at: roundA, question: "A?" },
                  },
                }]
              : []),
            {
              id: "shared-task",
              manager: "mgr-b",
              version: "vb1",
              task: {
                id: "shared-task",
                title: "B task",
                updated_at: roundB,
                phase: "needs_you",
                ask: { asked_at: roundB, question: "B?" },
              },
            },
          ];
          return Promise.resolve(
            new Response(
              JSON.stringify({
                tasks: [
                  {
                    id: "shared-task",
                    manager: "mgr-a",
                    title: "A task",
                    updated_at: roundA,
                    phase: mgrAAskOpen ? "needs_you" : "working",
                    ask_pending: mgrAAskOpen,
                  },
                  {
                    id: "shared-task",
                    manager: "mgr-b",
                    title: "B task",
                    updated_at: roundB,
                    phase: "needs_you",
                    ask_pending: true,
                  },
                ],
                cards,
                counts: { open: 2, closed: 0 },
              }),
              { status: 200, headers: { "Content-Type": "application/json", [TASK_OWNER_ROWS_HEADER]: "1" } },
            ),
          );
        }
        return Promise.resolve(Response.json({ tasks: [] }));
      }),
    );

    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("shared-task", roundA, "mgr-a")).toBe("mgr-a open");
    expect(readDecisionReplyDraft("shared-task", roundB, "mgr-b")).toBe("mgr-b open");

    // Closing mgr-a's ask prunes only mgr-a's draft and leaves mgr-b's draft intact.
    mgrAAskOpen = false;
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("shared-task", roundA, "mgr-a")).toBe("");
    expect(readDecisionReplyDraft("shared-task", roundB, "mgr-b")).toBe("mgr-b open");
  });

  it("canonicalizes equivalent RFC3339 ask rounds while preserving sub-millisecond distinctions", async () => {
    const utcRound = "2026-12-30T10:00:00Z";
    const offsetRound = "2026-12-30T18:00:00.000+08:00";
    const subMsA = "2026-12-30T10:00:00.000001Z";
    const subMsB = "2026-12-30T10:00:00.000002Z";

    writeDecisionReplyDraft("todo-tz", offsetRound, "tz reply");
    expect(readDecisionReplyDraft("todo-tz", utcRound)).toBe("tz reply");

    const questions = [{ question: "Pick?", options: [{ label: "Yes" }] }];
    const offsetIx: Interaction = {
      id: `todo-tz:${offsetRound}`,
      machine_id: "",
      session_id: "",
      kind: "question",
      tool_name: "ask_user",
      questions,
      created_at: offsetRound,
    };
    const utcIx: Interaction = { ...offsetIx, id: `todo-tz:${utcRound}`, created_at: utcRound };
    const offsetVer = `${offsetRound}\0${JSON.stringify(questions)}`;
    const utcVer = `${utcRound}\0${JSON.stringify(questions)}`;
    writeQuestionCardDraft(offsetIx, { version: offsetVer, page: 0, picks: {}, custom: { 0: "tz expired" } });
    expect(readQuestionCardDraft(utcIx, utcVer)?.custom[0]).toBe("tz expired");

    // Reconciling against UTC timestamp keeps both drafts alive.
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/todos")) {
          return Promise.resolve(
            Response.json({
              todos: [{ ...todoWithAsk(utcRound), id: "todo-tz" }],
            }),
          );
        }
        return Promise.resolve(Response.json({}));
      }),
    );
    await refreshTodos({ invalidate: true });
    expect(readDecisionReplyDraft("todo-tz", utcRound)).toBe("tz reply");
    expect(readQuestionCardDraft(utcIx, utcVer)?.custom[0]).toBe("tz expired");

    // Sub-millisecond instants remain distinct rounds.
    writeDecisionReplyDraft("todo-subms", subMsA, "microsecond A");
    expect(readDecisionReplyDraft("todo-subms", subMsB)).toBe("");
    putTodo({ ...todoWithAsk(subMsB), id: "todo-subms" }, true);
    expect(readDecisionReplyDraft("todo-subms", subMsA)).toBe("");
  });

  it("clears drafts when putTodo writes an explicit own ask: undefined over an ask_pending summary", () => {
    const round = "2026-12-30T10:00:00Z";
    const [unenriched] = enrichDomainTaskRows(
      [{ id: "todo-clear-pending", title: "Waiting", updated_at: round, phase: "needs_you", ask_pending: true } as TaskSummary],
      new Map(),
    );
    writeDecisionReplyDraft("todo-clear-pending", round, "pending draft");
    putTodo(unenriched, true);
    expect(readDecisionReplyDraft("todo-clear-pending", round)).toBe("pending draft");

    // Explicit own `ask: undefined` (as reconcileTodoAnswerRow writes) overrides inherited `ask_pending: true`.
    putTodo({ ...unenriched, ask: undefined });
    expect(readDecisionReplyDraft("todo-clear-pending", round)).toBe("");
  });

  it("isolates corrupted v1 storage envelopes without breaking reconciliation or other store subscribers", async () => {
    const round = "2026-12-30T10:00:00Z";
    writeDecisionReplyDraft("todo-valid", round, "valid reply");
    const validKey = storedCardDraftKeys()[0];
    const scopePrefix = validKey.slice(0, validKey.indexOf("decision_reply:"));

    localStorage.setItem(`${scopePrefix}question:${JSON.stringify(["", "bad-no-version"])}`, JSON.stringify({
      v: 1,
      updatedAt: Date.now(),
      interactionId: "bad-no-version",
      draft: { kind: "question", page: 0, picks: {}, custom: {} },
    }));
    localStorage.setItem(`${scopePrefix}decision_reply:${JSON.stringify(["", "bad-null-draft", round])}`, JSON.stringify({
      v: 1,
      updatedAt: Date.now(),
      todoId: "bad-null-draft",
      round,
      draft: null,
    }));
    localStorage.setItem(`${scopePrefix}editor:${JSON.stringify(["", "bad-kind"])}`, JSON.stringify({
      v: 1,
      updatedAt: Date.now(),
      interactionId: "bad-kind",
      draft: { kind: "unknown", version: "v1" },
    }));

    const downstream = vi.fn();
    const unsub = subscribe(downstream);
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const pathname = new URL(String(input), "http://hub").pathname;
        if (pathname.endsWith("/interactions")) return Promise.resolve(Response.json({ interactions: [] }));
        if (pathname.endsWith("/todos")) return Promise.resolve(Response.json({ todos: [{ ...todoWithAsk(round), id: "todo-valid" }] }));
        return Promise.resolve(Response.json({}));
      }),
    );

    try {
      await expect(refresh()).resolves.toBeUndefined();
      expect(downstream).toHaveBeenCalled();
      expect(readDecisionReplyDraft("todo-valid", round)).toBe("valid reply");
      // Corrupted envelopes were pruned cleanly.
      expect(storedCardDraftKeys()).toHaveLength(1);
    } finally {
      unsub();
    }
  });
});
