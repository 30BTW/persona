// Persistent browser-local drafts for non-secret, non-terminal interactive cards and task decision replies.
//
// Secret / credential fields (SecretRunCard, SecretHandoffCard, CommandInputCard, PermissionCard ix.fields) and
// terminal PTY keystroke cards (ScreenCard, MultiScreenCard) MUST NOT use this module.
//
// Loaded only by card chunks and lifecycle listeners outside the first-screen bundle so FIRST_SCREEN_BUDGET stays flat.
import { credentialOwner, getToken, onCredentialChange } from "./api";
import { canonicalAskRound, sameAskRound } from "./ask-round";
import { BASE } from "./base";
import { browserStorage, storedCredentials } from "./compatibility";
import { conversationDeleted, onConversationDeleted } from "./conversation-deleted";
import { credentialEpoch } from "./credential-epoch";
import { decisionKey } from "./decision-pager";
import { fingerprint } from "./feed-cache";
import { defaultKnown, defaultManager, sameManager } from "./manager-choice";
import { currentRoster } from "./managers";
import type { PlanNote } from "./plan-review";
import { registerSignInPreserver } from "./sign-in-preservation";
import { getState, storeReconcileState, subscribe } from "./store";
import { isClosedForHistory, openAsk, type Todo } from "./todos";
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
  manager?: string;
  conversation?: { mid: string; sid: string };
  todoId?: string;
  round?: string;
  draft: CardDraftRecord;
}

export interface TodoAskDraftBinding {
  todoId: string;
  round: string;
}

const VALID_DRAFT_KINDS = new Set<CardDraftRecord["kind"]>([
  "question",
  "editor",
  "permission_text",
  "delegated",
  "decision_reply",
]);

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

function isValidDraftRecord(draft: unknown): draft is CardDraftRecord {
  if (!draft || typeof draft !== "object") return false;
  const d = draft as Record<string, unknown>;
  if (typeof d.kind !== "string" || !VALID_DRAFT_KINDS.has(d.kind as CardDraftRecord["kind"])) return false;
  if (typeof d.version !== "string") return false;
  switch (d.kind) {
    case "question":
      return typeof d.page === "number" && typeof d.picks === "object" && d.picks !== null
        && typeof d.custom === "object" && d.custom !== null;
    case "editor":
      return typeof d.open === "boolean" && typeof d.text === "string";
    case "permission_text":
      return typeof d.editing === "boolean" && typeof d.denyOpen === "boolean"
        && typeof d.text === "string" && typeof d.note === "string";
    case "delegated":
      return typeof d.open === "boolean" && typeof d.picked === "object" && d.picked !== null
        && typeof d.custom === "object" && d.custom !== null;
    case "decision_reply":
      return typeof d.text === "string";
    default:
      return false;
  }
}

function readEnvelope(store: Storage, fullKey: string): StoredEnvelope | null {
  try {
    const raw = store.getItem(fullKey);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<StoredEnvelope> | null;
    if (!parsed || typeof parsed !== "object" || parsed.v !== 1 || !isValidDraftRecord(parsed.draft)) return null;
    if (parsed.interactionId !== undefined && typeof parsed.interactionId !== "string") return null;
    if (parsed.manager !== undefined && typeof parsed.manager !== "string") return null;
    if (parsed.todoId !== undefined && typeof parsed.todoId !== "string") return null;
    if (parsed.round !== undefined && typeof parsed.round !== "string") return null;
    if (
      parsed.conversation !== undefined
      && (!parsed.conversation || typeof parsed.conversation !== "object"
        || typeof parsed.conversation.mid !== "string" || typeof parsed.conversation.sid !== "string")
    ) {
      return null;
    }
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
  return `decision_reply:${JSON.stringify([manager ?? "", todoId, canonicalAskRound(askedAt)])}`;
}

function conversationMeta(ix: Pick<Interaction, "machine_id" | "session_id">): { mid: string; sid: string } | undefined {
  return ix.machine_id && ix.session_id ? { mid: ix.machine_id, sid: ix.session_id } : undefined;
}

// ── QuestionCard ─────────────────────────────────────────

function matchTodoAskSuffix(id: string, round: string | undefined): TodoAskDraftBinding | undefined {
  if (!round) return undefined;
  const suffix = `:${round}`;
  if (!id.endsWith(suffix) || id.length <= suffix.length) return undefined;
  return { todoId: id.slice(0, id.length - suffix.length), round };
}

function syntheticTodoAskFromInteraction(
  ix: Pick<Interaction, "machine_id" | "session_id" | "id"> & { created_at?: string },
  version: string,
): TodoAskDraftBinding | undefined {
  if (ix.machine_id || ix.session_id) return undefined;
  const versionRound = version.split("\0", 1)[0];
  return matchTodoAskSuffix(ix.id, ix.created_at) ?? matchTodoAskSuffix(ix.id, versionRound);
}

function canonicalQuestionVersion(version: string, round: string): string {
  const canon = canonicalAskRound(round);
  if (version.startsWith(`${round}\0`)) return `${canon}${version.slice(round.length)}`;
  if (version === round) return canon;
  return version;
}

function canonicalExpiredQuestionKey(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id">,
  binding: TodoAskDraftBinding,
): string {
  const canonRound = canonicalAskRound(binding.round);
  return interactionCardDraftKey("question", {
    ...ix,
    id: `${binding.todoId}:${canonRound}`,
  });
}

function envelopeManager(key: string, scopePrefix: string, env: StoredEnvelope): string | undefined {
  if (env.manager) return env.manager;
  const local = key.startsWith(scopePrefix) ? key.slice(scopePrefix.length) : key;
  const sep = local.indexOf(":");
  if (sep < 0) return undefined;
  try {
    const parsed: unknown = JSON.parse(local.slice(sep + 1));
    if (Array.isArray(parsed) && typeof parsed[0] === "string" && parsed[0]) return parsed[0];
  } catch {
    // Ignore malformed key shapes.
  }
  return undefined;
}

function todoAskBinding(
  env: StoredEnvelope,
  key?: string,
  scopePrefix?: string,
): (TodoAskDraftBinding & { manager?: string }) | undefined {
  const manager = key && scopePrefix ? envelopeManager(key, scopePrefix, env) : env.manager;
  if (env.todoId && env.round) {
    return { todoId: env.todoId, round: env.round, manager };
  }
  // Legacy ExpiredQuestion envelopes written before explicit todoId/round tagging carried only the synthetic
  // `${todo.id}:${ask.asked_at}` interactionId without a conversation scope.
  if (env.draft.kind === "question" && env.interactionId && !env.conversation) {
    const versionRound = env.draft.version.split("\0", 1)[0];
    if (versionRound) {
      const suffix = `:${versionRound}`;
      if (env.interactionId.endsWith(suffix) && env.interactionId.length > suffix.length) {
        return {
          todoId: env.interactionId.slice(0, env.interactionId.length - suffix.length),
          round: versionRound,
          manager,
        };
      }
    }
  }
  return undefined;
}

function hasQuestionDraftContent(draft: Omit<QuestionCardDraft, "kind">): boolean {
  if (draft.page > 0) return true;
  if (Object.values(draft.picks).some((list) => list.length > 0)) return true;
  if (Object.values(draft.custom).some((text) => text !== "")) return true;
  return false;
}

export function readQuestionCardDraft(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id"> & { created_at?: string },
  version: string,
  todoAsk?: TodoAskDraftBinding,
): QuestionCardDraft | undefined {
  const binding = todoAsk ?? syntheticTodoAskFromInteraction(ix, version);
  if (!binding) {
    return readTypedDraft(interactionCardDraftKey("question", ix), "question", version);
  }
  const canonVersion = canonicalQuestionVersion(version, binding.round);
  const canonKey = canonicalExpiredQuestionKey(ix, binding);
  const direct = readTypedDraft(canonKey, "question", canonVersion);
  if (direct) return { ...direct, version };
  const exactKey = interactionCardDraftKey("question", ix);
  if (exactKey !== canonKey) {
    const exact = readTypedDraft(exactKey, "question", version);
    if (exact) return exact;
  }
  // Legacy / equivalent RFC3339 representation fallback (e.g. `+08:00` vs `Z` for the same ask instant).
  const store = storage();
  if (!store) return undefined;
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.draft.kind !== "question") continue;
    const found = todoAskBinding(env, key, scopePrefix);
    if (!found || found.todoId !== binding.todoId || !sameManager(found.manager, ix.manager)) continue;
    if (!sameAskRound(found.round, binding.round)) continue;
    if (canonicalQuestionVersion(env.draft.version, found.round) !== canonVersion) continue;
    return { ...env.draft, version };
  }
  return undefined;
}

export function writeQuestionCardDraft(
  ix: Pick<Interaction, "manager" | "machine_id" | "session_id" | "id"> & { created_at?: string },
  draft: Omit<QuestionCardDraft, "kind"> | undefined,
  todoAsk?: TodoAskDraftBinding,
): void {
  const binding = todoAsk ?? (draft ? syntheticTodoAskFromInteraction(ix, draft.version) : syntheticTodoAskFromInteraction(ix, ""));
  const key = binding ? canonicalExpiredQuestionKey(ix, binding) : interactionCardDraftKey("question", ix);
  if (!draft || !hasQuestionDraftContent(draft)) {
    deleteDraft(key);
    if (binding) {
      const exactKey = interactionCardDraftKey("question", ix);
      if (exactKey !== key) deleteDraft(exactKey);
      const store = storage();
      if (store) {
        const scopePrefix = activeScope();
        for (const { key: fullKey, env } of listScopedEnvelopes(store, scopePrefix)) {
          if (env.draft.kind !== "question") continue;
          const found = todoAskBinding(env, fullKey, scopePrefix);
          if (found && found.todoId === binding.todoId && sameManager(found.manager, ix.manager) && sameAskRound(found.round, binding.round)) {
            removeKeySafely(store, fullKey);
          }
        }
      }
    }
    return;
  }
  if (binding) {
    const canonRound = canonicalAskRound(binding.round);
    const canonVersion = canonicalQuestionVersion(draft.version, binding.round);
    const exactKey = interactionCardDraftKey("question", ix);
    if (exactKey !== key) deleteDraft(exactKey);
    writeEnvelope(key, {
      v: 1,
      updatedAt: Date.now(),
      ...(ix.manager ? { manager: ix.manager } : {}),
      todoId: binding.todoId,
      round: canonRound,
      draft: { kind: "question", ...draft, version: canonVersion },
    });
    return;
  }
  writeEnvelope(key, {
    v: 1,
    updatedAt: Date.now(),
    interactionId: ix.id,
    ...(ix.manager ? { manager: ix.manager } : {}),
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
    ...(ix.manager ? { manager: ix.manager } : {}),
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
    ...(ix.manager ? { manager: ix.manager } : {}),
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
    ...(manager ? { manager } : {}),
    conversation,
    draft: { kind: "delegated", ...draft },
  });
}

export function dropDelegatedCardDraft(id: string, manager?: string): void {
  const store = storage();
  if (!store) return;
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.draft.kind !== "delegated" || env.interactionId !== id) continue;
    if (!sameManager(envelopeManager(key, scopePrefix, env), manager)) continue;
    removeKeySafely(store, key);
  }
}

// ── DecisionReply (Needs-you task custom reply) ──────────

export function readDecisionReplyDraft(
  todoId: string,
  askedAt: string,
  manager?: string,
): string {
  const canon = canonicalAskRound(askedAt);
  const direct = readTypedDraft(decisionReplyDraftKey(todoId, canon, manager), "decision_reply", canon);
  if (direct) return direct.text;
  // Legacy / non-canonical RFC3339 format fallback (e.g. written under a timezone-offset timestamp before canonicalization).
  const store = storage();
  if (!store) return "";
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.draft.kind !== "decision_reply" || env.todoId !== todoId) continue;
    if (!sameManager(envelopeManager(key, scopePrefix, env), manager)) continue;
    if (sameAskRound(env.round, askedAt)) return env.draft.text;
  }
  return "";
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
  const canon = canonicalAskRound(askedAt);
  const key = decisionReplyDraftKey(todoId, canon, manager);
  if (!text) {
    dropDecisionReplyDraft(todoId, askedAt, manager);
    return;
  }
  // Remove any legacy non-canonical key for the same manager/todo/round so duplicate entries never linger.
  if (askedAt !== canon) {
    deleteDraft(`decision_reply:${JSON.stringify([manager ?? "", todoId, askedAt])}`);
  }
  writeEnvelope(key, {
    v: 1,
    updatedAt: Date.now(),
    ...(manager ? { manager } : {}),
    todoId,
    round: canon,
    draft: { kind: "decision_reply", version: canon, text },
  });
}

export function dropDecisionReplyDraft(todoId: string, askedAt?: string, manager?: string): void {
  const store = storage();
  if (!store) return;
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.draft.kind !== "decision_reply" || env.todoId !== todoId) continue;
    if (askedAt !== undefined && !sameAskRound(env.round, askedAt)) continue;
    if (!sameManager(envelopeManager(key, scopePrefix, env), manager)) continue;
    removeKeySafely(store, key);
  }
}

// ── Lifecycle cleanup & sign-in preservation ─────────────

/** Removes non-delegated live interaction card drafts tied to an ended interaction id, scoped to its manager. */
export function dropInteractionCardDrafts(id: string, manager?: string): void {
  const store = storage();
  if (!store) return;
  const scopePrefix = activeScope();
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    if (env.interactionId !== id || env.draft.kind === "delegated" || todoAskBinding(env, key, scopePrefix)) continue;
    if (!sameManager(envelopeManager(key, scopePrefix, env), manager)) continue;
    removeKeySafely(store, key);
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

type TodoAskStatus =
  | { kind: "open"; round: string }
  | { kind: "unknown" }
  | { kind: "closed" };

function todoAskStatus(todo: Todo): TodoAskStatus {
  if (isClosedForHistory(todo)) return { kind: "closed" };
  const ask = openAsk(todo);
  if (ask?.asked_at) return { kind: "open", round: ask.asked_at };
  // An explicit own `ask: undefined | null` is a confirmed clear (e.g. `reconcileTodoAnswerRow` / `putTodo({ ask: undefined })`)
  // and must win even when merging over a prior row that still held `ask_pending: true`.
  const hasOwnAsk = Object.prototype.hasOwnProperty.call(todo, "ask");
  if (hasOwnAsk && todo.ask == null) return { kind: "closed" };
  // A Core task summary whose detail enrichment failed or hit the bounded cap keeps `ask_pending` (or the narrow
  // waiting fallback) without an `ask` payload. Missing detail must never be equated with a closed round.
  if (todo.ask_pending === true) return { kind: "unknown" };
  const unenrichedCoreSummary =
    todo.core_summary === true
    && !hasOwnAsk
    && todo.notes === undefined
    && todo.card_version === undefined
    && todo.notes_preview === undefined;
  if (
    unenrichedCoreSummary
    && todo.ask_pending !== false
    && (todo.phase === "needs_you" || todo.phase === "pending_review" || todo.supervision?.state === "needs_user")
  ) {
    return { kind: "unknown" };
  }
  return { kind: "closed" };
}

/** Whether a non-default or multi-manager draft's owner is proven online and covered by a fresh hub snapshot. */
function managerCoveredForAbsence(
  manager: string | undefined,
  opts?: {
    legacyAnswer?: {
      boards_by_manager?: Record<string, unknown>;
      count_revisions_by_manager?: Record<string, unknown>;
      closed_cursors?: Record<string, unknown>;
    } | null;
    listedRows?: readonly Todo[];
  },
): boolean {
  let roster: ReturnType<typeof currentRoster> = null;
  try {
    roster = currentRoster();
  } catch {
    roster = null;
  }
  const explicitOther = Boolean(manager && !sameManager(manager, defaultManager()));
  if (!roster) {
    // Before the roster loads (or when a roster read failed): single-manager hubs omit `manager` or use the default,
    // while an explicit non-default manager cannot be proved online.
    return !explicitOther;
  }
  const entry = roster.managers.find((m) => sameManager(m.id, manager));
  if (entry) {
    if (!entry.online) return false;
  } else if (explicitOther || defaultKnown()) {
    return false;
  }
  // Legacy GET /todos merges managers best-effort and may silently omit a manager that failed to answer while still
  // returning HTTP 200 (hub/ownership_lists.go mergeList). When multiple managers exist, require proof from THIS
  // response's own payload (never cumulative state.closedCursors) that the manager answered before pruning due to absence.
  if (opts?.legacyAnswer && roster.managers.length > 1) {
    const answer = opts.legacyAnswer;
    const managerId = entry?.id ?? manager ?? defaultManager();
    const answeredIn = (map?: Record<string, unknown>) =>
      Boolean(map && Object.keys(map).some((id) => sameManager(id, managerId)));
    const answeredInRows = Boolean(opts.listedRows?.some((row) => sameManager(row.manager, managerId)));
    if (
      !answeredIn(answer.boards_by_manager)
      && !answeredIn(answer.count_revisions_by_manager)
      && !answeredIn(answer.closed_cursors)
      && !answeredInRows
    ) {
      return false;
    }
  }
  return true;
}

function reconcileTodoRowAgainstDrafts(row: Todo): void {
  const store = storage();
  if (!store) return;
  const scopePrefix = activeScope();
  const status = todoAskStatus(row);
  if (status.kind === "unknown") return;
  for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
    try {
      const binding = todoAskBinding(env, key, scopePrefix);
      if (!binding || binding.todoId !== row.id || !sameManager(binding.manager, row.manager)) continue;
      if (status.kind === "closed" || (status.kind === "open" && !sameAskRound(status.round, binding.round))) {
        removeKeySafely(store, key);
      }
    } catch {
      // Isolate any malformed entry so one record never breaks reconciliation or other store subscribers.
    }
  }
}

/**
 * Reconciles persisted card drafts against authoritative store transitions so a card resolved, cancelled,
 * replaced, or dismissed (here or on another device) drops its stale draft automatically, without adding any
 * first-screen imports to `lib/store.ts`.
 */
let prevRev = -1;
let prevInteractions: readonly Interaction[] = [];
let prevInteractionsSeq = 0;
let prevDelegated: Readonly<Record<string, { ix?: { manager?: string } } | undefined>> = {};
let prevReanswered: Readonly<Record<string, unknown>> = {};
let prevTodosSnap: ReturnType<typeof storeReconcileState>[1];
let prevTodoWrite: Todo | undefined;

function readReconcileMeta() {
  try {
    return typeof storeReconcileState === "function" ? storeReconcileState() : ([0, undefined, undefined] as const);
  } catch {
    return [0, undefined, undefined] as const;
  }
}

function reconcileWithStoreInner(): void {
  let snap: ReturnType<typeof getState>;
  try {
    snap = getState();
  } catch {
    return;
  }
  const [interactionsSeq, todosSnap, lastTodoWrite] = readReconcileMeta();
  const { rev, interactions, delegated, reanswered } = snap;
  // A login reset (`reset()`) clears store slices back to empty; do not treat that reset as authoritative card closure.
  if (rev !== prevRev) {
    prevRev = rev;
    prevInteractions = interactions;
    prevInteractionsSeq = 0;
    prevDelegated = delegated;
    prevReanswered = reanswered;
    prevTodosSnap = undefined;
    prevTodoWrite = undefined;
    if (interactionsSeq === 0 && !todosSnap && !lastTodoWrite) return;
  }

  // Interactions:
  // 1. Authoritative GET /interactions snapshot (`interactionsSeq` advanced): sweep live interaction drafts whose id is
  //    absent from the newly received snapshot, only for managers proven online/covered at snapshot arrival.
  // 2. Incremental transitions (WS `interaction_resolved` / `endInteraction`) when `interactionsSeq` did not advance:
  //    drop only the specific interaction that left `prevInteractions`, scoped to its manager.
  const gotInteractionSnapshot = interactionsSeq > prevInteractionsSeq;
  if (interactions !== prevInteractions || gotInteractionSnapshot) {
    const liveByKey = new Set(interactions.map((ix) => `${ix.manager || defaultManager()}\0${ix.id}`));
    const isLive = (id: string, manager: string | undefined) => liveByKey.has(`${manager || defaultManager()}\0${id}`);
    if (interactions !== prevInteractions && !gotInteractionSnapshot) {
      for (const prev of prevInteractions) {
        if (!isLive(prev.id, prev.manager) && managerCoveredForAbsence(prev.manager)) {
          dropInteractionCardDrafts(prev.id, prev.manager ?? defaultManager());
        }
      }
    }
    if (gotInteractionSnapshot) {
      prevInteractionsSeq = interactionsSeq;
      const store = storage();
      if (store) {
        const scopePrefix = activeScope();
        for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
          try {
            if (!env.interactionId || env.draft.kind === "delegated" || todoAskBinding(env, key, scopePrefix)) continue;
            const mgr = envelopeManager(key, scopePrefix, env);
            if (!isLive(env.interactionId, mgr) && managerCoveredForAbsence(mgr)) {
              removeKeySafely(store, key);
            }
          } catch {
            // Isolate malformed records.
          }
        }
      }
    }
    prevInteractions = interactions;
  }

  // Delegated answers: drop draft when dismissed or reanswered on this or another device.
  if (delegated !== prevDelegated) {
    for (const id of Object.keys(prevDelegated)) {
      if (!(id in delegated)) dropDelegatedCardDraft(id, prevDelegated[id]?.ix?.manager);
    }
    prevDelegated = delegated;
  }
  if (reanswered !== prevReanswered) {
    for (const id of Object.keys(reanswered)) {
      if (reanswered[id] !== prevReanswered[id]) {
        const mgr = (delegated as Record<string, { ix?: { manager?: string } } | undefined>)[id]?.ix?.manager
          ?? prevDelegated[id]?.ix?.manager;
        dropDelegatedCardDraft(id, mgr);
      }
    }
    prevReanswered = reanswered;
  }

  // Single-row confirmed writes (`putTodo`): reconcile ONLY the written task row so local cache mutations
  // (e.g. `previewTodoSeen`, unrelated `putTodo`, or `olderClosedTodos` lookup appends) never sweep other drafts.
  if (lastTodoWrite && lastTodoWrite !== prevTodoWrite) {
    prevTodoWrite = lastTodoWrite;
    reconcileTodoRowAgainstDrafts(lastTodoWrite);
  }

  // Authoritative list snapshot (`applyTodos`, including 304 Not Modified re-validation):
  // Reconcile against the actual server-listed rows (`todosSnap[2]`, never stale `olderClosedTodos`).
  if (todosSnap && todosSnap !== prevTodosSnap) {
    prevTodosSnap = todosSnap;
    const [complete, legacyAnswer, listedRows] = todosSnap;
    const store = storage();
    if (store) {
      const scopePrefix = activeScope();
      const canPruneAbsent = Boolean(
        complete
        && snap.todosSupported
        && snap.todosError === null
        && !snap.todosRecovering,
      );
      for (const { key, env } of listScopedEnvelopes(store, scopePrefix)) {
        try {
          const binding = todoAskBinding(env, key, scopePrefix);
          if (!binding) continue;
          const match = listedRows.find((todo) => todo.id === binding.todoId && sameManager(todo.manager, binding.manager));
          if (match) {
            const status = todoAskStatus(match);
            if (status.kind === "closed" || (status.kind === "open" && !sameAskRound(status.round, binding.round))) {
              removeKeySafely(store, key);
            }
          } else if (
            canPruneAbsent
            && managerCoveredForAbsence(binding.manager, { legacyAnswer, listedRows })
          ) {
            removeKeySafely(store, key);
          }
        } catch {
          // Isolate malformed records.
        }
      }
    }
  }
}

function reconcileWithStore(): void {
  try {
    reconcileWithStoreInner();
  } catch {
    // Never let draft reconciliation throw inside store.notify() and break downstream subscribers.
  }
}

try {
  const initial = getState();
  const [initialIxSeq, initialTodosSnap, initialTodoWrite] = readReconcileMeta();
  prevRev = initial.rev;
  prevInteractions = initial.interactions;
  prevInteractionsSeq = 0;
  prevDelegated = initial.delegated;
  prevReanswered = initial.reanswered;
  prevTodosSnap = undefined;
  prevTodoWrite = undefined;
  subscribe(reconcileWithStore);
  if (initialIxSeq > 0 || initialTodosSnap || initialTodoWrite) {
    reconcileWithStore();
  }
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
    const [initialIxSeq, initialTodosSnap, initialTodoWrite] = readReconcileMeta();
    prevRev = initial.rev;
    prevInteractions = initial.interactions;
    prevInteractionsSeq = initialIxSeq;
    prevDelegated = initial.delegated;
    prevReanswered = initial.reanswered;
    prevTodosSnap = initialTodosSnap;
    prevTodoWrite = initialTodoWrite;
  } catch {
    prevRev = -1;
    prevInteractions = [];
    prevInteractionsSeq = 0;
    prevDelegated = {};
    prevReanswered = {};
    prevTodosSnap = undefined;
    prevTodoWrite = undefined;
  }
}
