// Persistent browser-local drafts for non-secret, non-terminal interactive cards and task decision replies.
//
// Secret / credential fields (SecretRunCard, SecretHandoffCard, CommandInputCard, PermissionCard ix.fields) and
// terminal PTY keystroke cards (ScreenCard, MultiScreenCard) MUST NOT use this module.
//
// Loaded only by card chunks and lifecycle listeners outside the first-screen bundle so FIRST_SCREEN_BUDGET stays flat.
import { credentialOwner, getToken, onCredentialChange } from "./api";
import { BASE } from "./base";
import { browserStorage, storedCredentials } from "./compatibility";
import { conversationDeleted, onConversationDeleted } from "./conversation-deleted";
import { credentialEpoch } from "./credential-epoch";
import { decisionKey } from "./decision-pager";
import { fingerprint } from "./feed-cache";
import type { PlanNote } from "./plan-review";
import { registerSignInPreserver } from "./sign-in-preservation";
import { getState, subscribe } from "./store";
import { openAsk } from "./todos";
import type { Interaction } from "./types";
import type { VoiceLintEditReason } from "./voice-lint-wire";

export const CARD_DRAFT_PREFIX = "persona.cardDraft.v1:";
const MAX_STORED_CARD_DRAFTS = 60;

export type QuestionCardDraft = {
  kind: "question";
  version: string;
  page: number;
  picks: Record<number, string[]>;
  custom: Record<number, string>;
};

export type EditorCardDraft = {
  kind: "editor";
  version: string;
  open: boolean;
  text: string;
  planNotes?: readonly PlanNote[];
};

export type PermissionTextCardDraft = {
  kind: "permission_text";
  version: string;
  editing: boolean;
  denyOpen: boolean;
  text: string;
  note: string;
  editReason: VoiceLintEditReason | null;
};

export type DelegatedCardDraft = {
  kind: "delegated";
  version: string;
  open: boolean;
  picked: Record<number, string[]>;
  custom: Record<number, string>;
};

export type DecisionReplyCardDraft = {
  kind: "decision_reply";
  version: string;
  text: string;
};

export type CardDraftRecord =
  | QuestionCardDraft
  | EditorCardDraft
  | PermissionTextCardDraft
  | DelegatedCardDraft
  | DecisionReplyCardDraft;

interface StoredEnvelope {
  v: 1;
  updatedAt: number;
  interactionId?: string;
  conversation?: { mid: string; sid: string };
  todoId?: string;
  round?: string;
  draft: CardDraftRecord;
}

const fp = (...parts: unknown[]) => fingerprint(JSON.stringify(parts));
const retiredScopes = new Map<string, number>();
let trackedOwner = "";
let trackedBase = "";
let boundCredential = false;

/** Non-secret per-credential storage scope so reloads keep the current sign-in's drafts while sign-out / account
 *  switches / re-pairs isolate and purge old entries cleanly. */
function activeScope(): string {
  if (!boundCredential) {
    try {
      onCredentialChange(handleCredentialChange);
      boundCredential = true;
    } catch {
      // Minimal test environments may mock ./api without onCredentialChange.
    }
  }
  let owner = "";
  let hub = "";
  let base = "";
  try {
    owner = typeof credentialOwner === "function" ? credentialOwner() : "";
    const token = typeof getToken === "function" ? getToken() : "";
    hub = (globalThis.location?.origin ?? "") + BASE;
    if (token) base = fp(hub, token, storedCredentials().tokenId, credentialEpoch());
  } catch {
    // Blocked storage or minimal test environment.
  }
  if (owner) {
    if (!trackedOwner ? owner !== "credential-1" : owner !== trackedOwner || base !== trackedBase) {
      purgeAllStoredCardDrafts();
      const prev = trackedOwner ? trackedBase : base;
      if (prev) retiredScopes.set(prev, (retiredScopes.get(prev) ?? 0) + 1);
    }
    trackedOwner = owner;
    trackedBase = base;
  }
  const n = retiredScopes.get(base);
  const scope = base ? (n ? fp(1, base, n) : base) : fp(0, hub, owner);
  return `${CARD_DRAFT_PREFIX}${scope}:`;
}

function handleCredentialChange() {
  activeScope();
}

function storage(): Storage | null {
  return browserStorage();
}

function storageKey(key: string): string {
  return activeScope() + key;
}

function snapshotKeys(store: Storage, prefix: string): string[] {
  const keys: string[] = [];
  let length = 0;
  try {
    length = typeof store.length === "number" && Number.isFinite(store.length) ? store.length : 0;
  } catch {
    return keys;
  }
  if (typeof store.key !== "function") return keys;
  for (let i = 0; i < length; i++) {
    try {
      const k = store.key(i);
      if (typeof k === "string" && k.startsWith(prefix)) keys.push(k);
    } catch {
      continue;
    }
  }
  return keys;
}

function removeKeySafely(store: Storage, key: string) {
  try {
    store.removeItem(key);
  } catch {
    // Blocked storage must never throw during typing or submission.
  }
}

function readEnvelope(store: Storage, fullKey: string): StoredEnvelope | null {
  try {
    const raw = store.getItem(fullKey);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<StoredEnvelope> | null;
    if (!parsed || typeof parsed !== "object" || parsed.v !== 1 || !parsed.draft || typeof parsed.draft !== "object") return null;
    return parsed as StoredEnvelope;
  } catch {
    return null;
  }
}

function listScopedEnvelopes(store: Storage, scopePrefix: string): { key: string; env: StoredEnvelope }[] {
  const out: { key: string; env: StoredEnvelope }[] = [];
  for (const key of snapshotKeys(store, scopePrefix)) {
    const env = readEnvelope(store, key);
    if (env) out.push({ key, env });
    else removeKeySafely(store, key);
  }
  return out;
}

function enforceBound(store: Storage, scopePrefix: string, keepKey: string) {
  const entries = listScopedEnvelopes(store, scopePrefix);
  if (entries.length <= MAX_STORED_CARD_DRAFTS) return;
  const victims = entries
    .filter((entry) => entry.key !== keepKey)
    .sort((a, b) => (a.env.updatedAt ?? 0) - (b.env.updatedAt ?? 0));
  const dropCount = Math.min(entries.length - MAX_STORED_CARD_DRAFTS, victims.length);
  for (let i = 0; i < dropCount; i++) removeKeySafely(store, victims[i].key);
}

function writeEnvelope(key: string, env: StoredEnvelope) {
  const store = storage();
  if (!store) return;
  if (env.conversation && conversationDeleted(env.conversation.mid, env.conversation.sid)) return;
  const scopePrefix = activeScope();
  const fullKey = scopePrefix + key;
  const encoded = JSON.stringify(env);
  try {
    store.setItem(fullKey, encoded);
    enforceBound(store, scopePrefix, fullKey);
    return;
  } catch {
    // Quota exceeded or storage blocked: evict oldest card drafts and retry once per eviction.
  }
  const victims = listScopedEnvelopes(store, scopePrefix)
    .filter((entry) => entry.key !== fullKey)
    .sort((a, b) => (a.env.updatedAt ?? 0) - (b.env.updatedAt ?? 0));
  for (const victim of victims) {
    removeKeySafely(store, victim.key);
    try {
      store.setItem(fullKey, encoded);
      return;
    } catch {
      // Still full: keep evicting older entries.
    }
  }
}

function readTypedDraft<K extends CardDraftRecord["kind"]>(
  key: string,
  kind: K,
  version: string,
): Extract<CardDraftRecord, { kind: K }> | undefined {
  const store = storage();
  if (!store) return undefined;
  const fullKey = storageKey(key);
  const env = readEnvelope(store, fullKey);
  if (!env) return undefined;
  if (env.conversation && conversationDeleted(env.conversation.mid, env.conversation.sid)) {
    removeKeySafely(store, fullKey);
    return undefined;
  }
  if (env.draft.kind !== kind || env.draft.version !== version) return undefined;
  return env.draft as Extract<CardDraftRecord, { kind: K }>;
}

function deleteDraft(key: string) {
  const store = storage();
  if (!store) return;
  removeKeySafely(store, storageKey(key));
}

// ── Key builders ─────────────────────────────────────────

export function interactionCardDraftKey(slot: "question" | "editor" | "permission_text", ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id">): string {
  return `${slot}:${decisionKey(ix as Interaction)}`;
}

export function delegatedCardDraftKey(id: string, manager?: string): string {
  return `delegated:${JSON.stringify([manager ?? "", id])}`;
}

export function decisionReplyDraftKey(todoId: string, askedAt: string, manager?: string): string {
  return `decision_reply:${JSON.stringify([manager ?? "", todoId, askedAt])}`;
}

function conversationMeta(ix: Pick<Interaction, "machine_id" | "session_id">): { mid: string; sid: string } | undefined {
  return ix.machine_id && ix.session_id ? { mid: ix.machine_id, sid: ix.session_id } : undefined;
}

// ── QuestionCard ─────────────────────────────────────────

function hasQuestionDraftContent(draft: Omit<QuestionCardDraft, "kind">): boolean {
  if (draft.page > 0) return true;
  if (Object.values(draft.picks).some((list) => list.length > 0)) return true;
  if (Object.values(draft.custom).some((text) => text !== "")) return true;
  return false;
}

export function readQuestionCardDraft(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id">,
  version: string,
): QuestionCardDraft | undefined {
  return readTypedDraft(interactionCardDraftKey("question", ix), "question", version);
}

export function writeQuestionCardDraft(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id">,
  draft: Omit<QuestionCardDraft, "kind"> | undefined,
): void {
  const key = interactionCardDraftKey("question", ix);
  if (!draft || !hasQuestionDraftContent(draft)) {
    deleteDraft(key);
    return;
  }
  writeEnvelope(key, {
    v: 1,
    updatedAt: Date.now(),
    interactionId: ix.id,
    conversation: conversationMeta(ix),
    draft: { kind: "question", ...draft },
  });
}

// ── PlanCard & ApprovalQuestion (EditorDraft) ────────────

function hasEditorDraftContent(draft: Omit<EditorCardDraft, "kind">): boolean {
  return Boolean(draft.text !== "" || (draft.planNotes && draft.planNotes.length > 0));
}

export function readEditorCardDraft(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id">,
  version: string,
): EditorCardDraft | undefined {
  return readTypedDraft(interactionCardDraftKey("editor", ix), "editor", version);
}

export function writeEditorCardDraft(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id">,
  draft: Omit<EditorCardDraft, "kind"> | undefined,
): void {
  const key = interactionCardDraftKey("editor", ix);
  if (!draft || !hasEditorDraftContent(draft)) {
    deleteDraft(key);
    return;
  }
  writeEnvelope(key, {
    v: 1,
    updatedAt: Date.now(),
    interactionId: ix.id,
    conversation: conversationMeta(ix),
    draft: {
      kind: "editor",
      version: draft.version,
      open: draft.open,
      text: draft.text,
      ...(draft.planNotes?.length ? { planNotes: draft.planNotes } : {}),
    },
  });
}

// ── PermissionCard editable_text & deny note ─────────────

function hasPermissionTextDraftContent(draft: Omit<PermissionTextCardDraft, "kind">, original: string): boolean {
  return Boolean(
    draft.text !== original
    || draft.note !== ""
    || draft.editReason !== null,
  );
}

export function readPermissionTextDraft(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id">,
  version: string,
): PermissionTextCardDraft | undefined {
  return readTypedDraft(interactionCardDraftKey("permission_text", ix), "permission_text", version);
}

export function writePermissionTextDraft(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id">,
  draft: Omit<PermissionTextCardDraft, "kind"> | undefined,
  original: string,
): void {
  const key = interactionCardDraftKey("permission_text", ix);
  if (!draft || !hasPermissionTextDraftContent(draft, original)) {
    deleteDraft(key);
    return;
  }
  writeEnvelope(key, {
    v: 1,
    updatedAt: Date.now(),
    interactionId: ix.id,
    conversation: conversationMeta(ix),
    draft: { kind: "permission_text", ...draft },
  });
}

// ── DelegatedCard ("Change answer") ──────────────────────

export function readDelegatedCardDraft(
  id: string,
  version: string,
  manager?: string,
): DelegatedCardDraft | undefined {
  return readTypedDraft(delegatedCardDraftKey(id, manager), "delegated", version);
}

export function writeDelegatedCardDraft(
  id: string,
  draft: Omit<DelegatedCardDraft, "kind"> | undefined,
  manager?: string,
  conversation?: { mid: string; sid: string },
): void {
  const key = delegatedCardDraftKey(id, manager);
  if (!draft || !draft.open) {
    deleteDraft(key);
    return;
  }
  writeEnvelope(key, {
    v: 1,
    updatedAt: Date.now(),
    interactionId: id,
    conversation,
    draft: { kind: "delegated", ...draft },
  });
}

export function dropDelegatedCardDraft(id: string, manager?: string): void {
  if (manager !== undefined) {
    deleteDraft(delegatedCardDraftKey(id, manager));
    return;
  }
  const store = storage();
  if (!store) return;
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.draft.kind === "delegated" && env.interactionId === id) {
      removeKeySafely(store, key);
    }
  }
}

// ── DecisionReply (Needs-you task custom reply) ──────────

export function readDecisionReplyDraft(
  todoId: string,
  askedAt: string,
  manager?: string,
): string {
  const found = readTypedDraft(decisionReplyDraftKey(todoId, askedAt, manager), "decision_reply", askedAt);
  return found?.text ?? "";
}

export function hasDecisionReplyDraft(
  todoId: string,
  askedAt: string,
  manager?: string,
): boolean {
  return readDecisionReplyDraft(todoId, askedAt, manager) !== "";
}

export function writeDecisionReplyDraft(
  todoId: string,
  askedAt: string,
  text: string,
  manager?: string,
): void {
  const key = decisionReplyDraftKey(todoId, askedAt, manager);
  if (!text) {
    deleteDraft(key);
    return;
  }
  writeEnvelope(key, {
    v: 1,
    updatedAt: Date.now(),
    todoId,
    round: askedAt,
    draft: { kind: "decision_reply", version: askedAt, text },
  });
}

export function dropDecisionReplyDraft(todoId: string, askedAt?: string, manager?: string): void {
  if (askedAt !== undefined && manager !== undefined) {
    deleteDraft(decisionReplyDraftKey(todoId, askedAt, manager));
    return;
  }
  const store = storage();
  if (!store) return;
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.draft.kind !== "decision_reply" || env.todoId !== todoId) continue;
    if (askedAt !== undefined && env.round !== askedAt) continue;
    removeKeySafely(store, key);
  }
}

// ── Lifecycle cleanup & sign-in preservation ─────────────

/** Removes every non-delegated card draft tied to an ended interaction id (across question, editor, permission_text). */
export function dropInteractionCardDrafts(id: string): void {
  const store = storage();
  if (!store) return;
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.interactionId === id && env.draft.kind !== "delegated") {
      removeKeySafely(store, key);
    }
  }
}

/** Removes card drafts belonging to a deleted conversation. */
export function dropConversationCardDrafts(mid: string, sid: string): void {
  const store = storage();
  if (!store) return;
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.conversation?.mid === mid && env.conversation?.sid === sid) {
      removeKeySafely(store, key);
    }
  }
}

/** Removes every persisted card draft across all scopes (used on sign-out and credential changes). */
export function purgeAllStoredCardDrafts(): void {
  const store = storage();
  if (!store) return;
  for (const key of snapshotKeys(store, CARD_DRAFT_PREFIX)) {
    removeKeySafely(store, key);
  }
}

/**
 * Reconciles persisted card drafts against authoritative store transitions so a card resolved, cancelled,
 * replaced, or dismissed (here or on another device) drops its stale draft automatically, without adding any
 * first-screen imports to `lib/store.ts`.
 */
let prevInteractions: readonly Interaction[] = [];
let prevDelegated: Readonly<Record<string, unknown>> = {};
let prevReanswered: Readonly<Record<string, unknown>> = {};
let prevTodos: ReturnType<typeof getState>["todos"] = [];
let prevLoaded = false;

function reconcileWithStore(): void {
  let snap: ReturnType<typeof getState>;
  try {
    snap = getState();
  } catch {
    return;
  }
  const { interactions, delegated, reanswered, todos, loaded } = snap;
  // Interactions: drop drafts for any interaction that left `state.interactions` (resolved, cancelled, expired,
  // handed back, or removed by snapshot refresh).
  if (interactions !== prevInteractions || (loaded && !prevLoaded)) {
    const liveIds = new Set(interactions.map((ix) => ix.id));
    if (interactions !== prevInteractions) {
      for (const prev of prevInteractions) {
        if (!liveIds.has(prev.id)) dropInteractionCardDrafts(prev.id);
      }
    }
    if (loaded && !prevLoaded) {
      // Initial authoritative snapshot after reload: prune drafts whose interaction is already gone.
      const store = storage();
      if (store) {
        const scopePrefix = activeScope();
        for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
          if (env.interactionId && env.draft.kind !== "delegated" && !liveIds.has(env.interactionId)) {
            removeKeySafely(store, key);
          }
        }
      }
    }
    prevInteractions = interactions;
  }
  // Delegated answers: drop draft when dismissed or reanswered on this or another device.
  if (delegated !== prevDelegated) {
    for (const id of Object.keys(prevDelegated)) {
      if (!(id in delegated)) dropDelegatedCardDraft(id);
    }
    prevDelegated = delegated;
  }
  if (reanswered !== prevReanswered) {
    for (const id of Object.keys(reanswered)) {
      if (reanswered[id] !== prevReanswered[id]) dropDelegatedCardDraft(id);
    }
    prevReanswered = reanswered;
  }
  // Task decisions: drop drafts for any ask round that closed or advanced to a new round.
  if (todos !== prevTodos || (loaded && !prevLoaded)) {
    const prevOpen = new Map<string, string>();
    for (const todo of prevTodos) {
      const ask = openAsk(todo);
      if (ask?.asked_at) prevOpen.set(todo.id, ask.asked_at);
    }
    const nextOpen = new Map<string, string>();
    for (const todo of todos) {
      const ask = openAsk(todo);
      if (ask?.asked_at) nextOpen.set(todo.id, ask.asked_at);
    }
    if (todos !== prevTodos) {
      for (const [todoId, round] of prevOpen) {
        if (nextOpen.get(todoId) !== round) dropDecisionReplyDraft(todoId, round);
      }
    }
    if (loaded && !prevLoaded && todos.length > 0) {
      const store = storage();
      if (store) {
        const scopePrefix = activeScope();
        for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
          if (env.draft.kind === "decision_reply" && env.todoId && env.round) {
            const match = todos.find((todo) => todo.id === env.todoId);
            if (match && nextOpen.get(match.id) !== env.round) removeKeySafely(store, key);
          }
        }
      }
    }
    prevTodos = todos;
  }
  prevLoaded = loaded;
}

try {
  const initial = getState();
  prevInteractions = initial.interactions;
  prevDelegated = initial.delegated;
  prevReanswered = initial.reanswered;
  prevTodos = initial.todos;
  prevLoaded = initial.loaded;
  subscribe(reconcileWithStore);
} catch {
  // Minimal unit test environments may mock ./store without getState/subscribe.
}

function hasAnyStoredCardDraft(): boolean {
  const store = storage();
  if (!store) return false;
  const scopePrefix = activeScope();
  return listScopedEnvelopes(store, scopePrefix).length > 0;
}

onConversationDeleted((mid, sid) => {
  dropConversationCardDrafts(mid, sid);
});

registerSignInPreserver({
  hasWork: hasAnyStoredCardDraft,
});

/** Test isolation helper. */
export function resetCardDraftsForTests(): void {
  purgeAllStoredCardDrafts();
  retiredScopes.clear();
  trackedOwner = "";
  trackedBase = "";
  try {
    const initial = getState();
    prevInteractions = initial.interactions;
    prevDelegated = initial.delegated;
    prevReanswered = initial.reanswered;
    prevTodos = initial.todos;
    prevLoaded = initial.loaded;
  } catch {
    prevInteractions = [];
    prevDelegated = {};
    prevReanswered = {};
    prevTodos = [];
    prevLoaded = false;
  }
}
