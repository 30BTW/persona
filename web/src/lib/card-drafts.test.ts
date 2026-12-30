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
import { clearPrivateBrowserStorage } from "./private-storage-cleanup";
import { dismissSignInRequired, preserveForSignInReload } from "./sign-in-preservation";
import { dropDelegated, endInteraction, getState, keepDelegated, noteReanswer, putTodo, reset } from "./store";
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
  clearConversationDeletions();
  dismissSignInRequired();
  reset();
  setToken("tok-alpha");
  resetCardDraftsForTests();
});

afterEach(() => {
  resetCardDraftsForTests();
  clearConversationDeletions();
  dismissSignInRequired();
  reset();
  setToken("");
  localStorage.clear();
  sessionStorage.clear();
  vi.restoreAllMocks();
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
});
