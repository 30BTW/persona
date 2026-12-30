// Per-conversation reading anchor pins persisted in localStorage (#25420).
// Completely orthogonal to global Star (`starred-rows`): zero backend requests, zero model calls,
// and zero dependency on Labs flags. Keeps at most MAX_PINS_PER_CHAT anchors per `${mid}/${sid}` chat.
// The store, its hook, the sync with other tabs and the jump registry are in lib/message-pin-store.ts, which the first
// screen loads; this file keeps the writes and the reads only the message menus and the pinned-messages panel use.
import { useSyncExternalStore } from "react";
import { browserStorage } from "./compatibility";
import type { Item } from "./types";
import {
  boundText,
  cutUnits,
  EMPTY_MESSAGE_PINS,
  ensureCache,
  getMessagePins,
  isCurrentPinScope,
  matchesPin,
  MAX_PINS_PER_CHAT,
  messagePinsStorageKey,
  notify,
  PIN_EXCERPT_MAX,
  pinChatKey,
  pinCredentialOwner,
  pinJumperListeners,
  pinJumpers,
  subscribe,
  type MessagePin,
  type MessagePinRole,
  type PinJumpTarget,
  type PinMap,
} from "./message-pin-store";

export {
  EMPTY_MESSAGE_PINS,
  getMessagePins,
  isCurrentPinScope,
  MAX_PINS_PER_CHAT,
  MESSAGE_PINS_STORAGE_KEY,
  MESSAGE_PINS_STORAGE_PREFIX,
  messagePinsStorageKey,
  PIN_EXCERPT_MAX,
  PIN_TEXT_MAX,
  pinChatKey,
  pinCredentialOwner,
  registerPinJumper,
  resetMessagePinsForTests,
  useMessagePins,
  type MessagePin,
  type MessagePinRole,
  type PinJumpTarget,
} from "./message-pin-store";

const HTML_COMMENT = /<!--[\s\S]*?-->/g;
const MARKDOWN_LINK = /\[([^\]]*)\]\([^)]*\)/g;

/** Build a clean, single-line plain excerpt from message text or Markdown. */
export function makePinExcerpt(raw: string, max = PIN_EXCERPT_MAX): string {
  const cleaned = raw
    .replace(HTML_COMMENT, "")
    .replace(MARKDOWN_LINK, "$1")
    .replace(/^#{1,6}\s+/gm, "")
    .replace(/^>\s?/gm, "")
    .replace(/^[-+*]\s+/gm, "")
    .replace(/[*`]/g, "")
    .replace(/\s+/g, " ")
    .trim();
  if (!cleaned) return "";
  if (cleaned.length <= max) return cleaned;
  return `${cutUnits(cleaned, Math.max(1, max - 1)).trimEnd()}…`;
}

const MAX_STORED_CHATS = 100;

export interface MessagePinSource {
  mid: string;
  sid: string;
  id: string;
  lineId?: string;
  role: MessagePinRole;
  ts?: string;
  generation?: string;
  credentialOwner?: string;
}

export type PinMessageResult =
  | { ok: true; pin: MessagePin; replaced: boolean }
  | { ok: false; reason: "limit"; max: number }
  | { ok: false; reason: "empty" };

export type TogglePinResult =
  | { action: "pinned"; pin: MessagePin }
  | { action: "unpinned"; pin: MessagePin }
  | { action: "other"; pin: MessagePin }
  | { action: "limit"; max: number }
  | { action: "empty" };

function trimChats(map: PinMap, keepKey?: string): void {
  if (map.size <= MAX_STORED_CHATS) return;
  const ranked = [...map.entries()].map(([key, pins]) => ({
    key,
    latest: pins.reduce((acc, p) => Math.max(acc, p.pinnedAt), 0),
  }));
  ranked.sort((a, b) => a.latest - b.latest);
  const excess = map.size - MAX_STORED_CHATS;
  let removed = 0;
  for (const entry of ranked) {
    if (removed >= excess) break;
    if (entry.key === keepKey) continue;
    map.delete(entry.key);
    removed++;
  }
}

function serializeMap(map: PinMap): string {
  const out: Record<string, readonly MessagePin[]> = {};
  for (const [key, pins] of map) {
    if (pins.length > 0) out[key] = pins;
  }
  return JSON.stringify(out);
}

function persist(map: PinMap, expectedOwner: string, keepKey?: string): void {
  if (!isCurrentPinScope(expectedOwner, map)) return;
  const storage = browserStorage();
  if (!storage) return;
  const storageKey = messagePinsStorageKey();
  if (!isCurrentPinScope(expectedOwner, map)) return;
  trimChats(map, keepKey);
  if (map.size === 0) {
    try {
      storage.removeItem(storageKey);
    } catch {
      // Storage unavailable (private mode or blocked): keep in-memory state.
    }
    return;
  }
  try {
    storage.setItem(storageKey, serializeMap(map));
  } catch {
    // Quota protection: drop oldest chats and retry once, keeping the active chat intact.
    const ranked = [...map.entries()]
      .filter(([key]) => key !== keepKey)
      .map(([key, pins]) => ({ key, latest: pins.reduce((acc, p) => Math.max(acc, p.pinnedAt), 0) }))
      .sort((a, b) => a.latest - b.latest);
    const dropCount = Math.max(1, Math.ceil(ranked.length / 2));
    for (let i = 0; i < dropCount && i < ranked.length; i++) map.delete(ranked[i]!.key);
    if (!isCurrentPinScope(expectedOwner, map)) return;
    try {
      storage.setItem(storageKey, serializeMap(map));
    } catch {
      // Still full or blocked: stay functional in memory without throwing.
    }
  }
}

// Pin storage has one slot per address. A replacement must not unpin or
// overwrite the snapshot that the reading panel still owns.
export function usePinState(source?: MessagePinSource) {
  return useSyncExternalStore(subscribe, () => {
    const pin = source && getMessagePins(source.mid, source.sid).find((p) => p.id === source.id);
    if (!pin || !source) return "absent";
    return matchesPin(pin, source.generation, source.ts) ? "pinned" : "other";
  }, () => "absent");
}

export function isMessagePinned(mid: string | undefined, sid: string | undefined, id: string | undefined): boolean {
  if (!mid || !sid || !id) return false;
  return getMessagePins(mid, sid).some((pin) => pin.id === id);
}

/** Move only verified anchors. Keep their saved text, ordering and pin times even if a page is clipped. */
export function relinkMessagePins(mid: string, sid: string, items: readonly Item[], expectedOwner?: string) {
  if (!isCurrentPinScope(expectedOwner)) return;
  const owner = pinCredentialOwner();
  const current = getMessagePins(mid, sid);
  if (!current.length) return;
  const next = current.map((pin) => {
    if (pin.role !== "user" || !pin.ts || pin.generation) return pin;
    const time = Date.parse(pin.ts);
    const original = items.find((it) => it.id && it.previous_item_id === pin.id && it.role === pin.role && it.ts &&
      Date.parse(it.ts) === time);
    if (!original || current.some((p) => p.id === original.id)) return pin;
    return Object.freeze({ ...pin, previousId: pin.id, id: original.id, lineId: `seg:${original.id}` });
  });
  if (next.every((pin, i) => pin === current[i])) return;
  const map = ensureCache();
  if (!isCurrentPinScope(owner, map)) return;
  map.set(pinChatKey(mid, sid), Object.freeze(next));
  // A background repair must never evict unrelated anchors to make room for longer IDs.
  const storage = browserStorage();
  const storageKey = messagePinsStorageKey();
  if (storage && isCurrentPinScope(owner, map)) {
    try {
      storage.setItem(storageKey, serializeMap(map));
    } catch {
      // Keep the in-memory binding. The stored snapshot remains available on the next load.
    }
  }
  notify();
}

export function pinMessage(source: MessagePinSource, text: string, now = Date.now(), expectedOwner?: string): PinMessageResult {
  const ownerGate = expectedOwner ?? source.credentialOwner;
  if (!isCurrentPinScope(ownerGate)) return { ok: false, reason: "empty" };
  const owner = pinCredentialOwner();
  const id = source.id.trim();
  const bounded = boundText(text);
  const excerpt = makePinExcerpt(bounded);
  if (!source.mid || !source.sid || !id || !excerpt) return { ok: false, reason: "empty" };

  const map = ensureCache();
  if (!isCurrentPinScope(owner, map)) return { ok: false, reason: "empty" };
  const key = pinChatKey(source.mid, source.sid);
  const current = map.get(key) ?? EMPTY_MESSAGE_PINS;
  const existingIndex = current.findIndex((pin) => pin.id === id);

  if (existingIndex === -1 && current.length >= MAX_PINS_PER_CHAT) {
    return { ok: false, reason: "limit", max: MAX_PINS_PER_CHAT };
  }

  const nextPin: MessagePin = Object.freeze({
    id,
    role: source.role,
    generation: source.generation,
    excerpt,
    text: bounded,
    pinnedAt: existingIndex >= 0 ? current[existingIndex]!.pinnedAt : now,
    ...(source.lineId ? { lineId: source.lineId } : existingIndex >= 0 && current[existingIndex]!.lineId ? { lineId: current[existingIndex]!.lineId } : {}),
    ...(source.ts ? { ts: source.ts } : existingIndex >= 0 && current[existingIndex]!.ts ? { ts: current[existingIndex]!.ts } : {}),
  });

  const nextList = existingIndex >= 0
    ? current.map((pin, index) => (index === existingIndex ? nextPin : pin))
    : [...current, nextPin];

  map.set(key, Object.freeze(nextList));
  persist(map, owner, key);
  notify();
  return { ok: true, pin: nextPin, replaced: existingIndex >= 0 };
}

/** Refresh a pinned message's stored text once full paged text loads (no-op if no longer pinned). */
export function updatePinnedMessageText(
  mid: string,
  sid: string,
  id: string,
  fullText: string,
  source?: MessagePinSource,
  expectedOwner?: string,
): void {
  if (!mid || !sid || !id) return;
  const ownerGate = expectedOwner ?? source?.credentialOwner;
  if (!isCurrentPinScope(ownerGate)) return;
  const owner = pinCredentialOwner();
  const map = ensureCache();
  if (!isCurrentPinScope(owner, map)) return;
  const key = pinChatKey(mid, sid);
  const current = map.get(key);
  if (!current) return;
  const index = current.findIndex((pin) => pin.id === id);
  if (index === -1) return;
  const bounded = boundText(fullText);
  const excerpt = makePinExcerpt(bounded);
  if (!excerpt) return;
  const prev = current[index]!;
  if (source && !matchesPin(prev, source.generation, source.ts)) return;
  if (prev.text === bounded && prev.excerpt === excerpt) return;
  const updated: MessagePin = Object.freeze({ ...prev, text: bounded, excerpt });
  map.set(key, Object.freeze(current.map((pin, i) => (i === index ? updated : pin))));
  persist(map, owner, key);
  notify();
}

export function unpinMessage(mid: string, sid: string, id: string, expectedOwner?: string): MessagePin | null {
  if (!mid || !sid || !id) return null;
  if (!isCurrentPinScope(expectedOwner)) return null;
  const owner = pinCredentialOwner();
  const map = ensureCache();
  if (!isCurrentPinScope(owner, map)) return null;
  const key = pinChatKey(mid, sid);
  const current = map.get(key);
  if (!current) return null;
  const removed = current.find((pin) => pin.id === id) ?? null;
  if (!removed) return null;
  const nextList = current.filter((pin) => pin.id !== id);
  if (nextList.length === 0) map.delete(key);
  else map.set(key, Object.freeze(nextList));
  persist(map, owner, key);
  notify();
  return removed;
}

export function toggleMessagePin(source: MessagePinSource, text: string, now = Date.now(), expectedOwner?: string): TogglePinResult {
  const ownerGate = expectedOwner ?? source.credentialOwner;
  if (!isCurrentPinScope(ownerGate)) return { action: "empty" };
  const owner = pinCredentialOwner();
  const saved = getMessagePins(source.mid, source.sid).find((p) => p.id === source.id);
  if (saved && !matchesPin(saved, source.generation, source.ts)) return { action: "other", pin: saved };
  const existing = unpinMessage(source.mid, source.sid, source.id, owner);
  if (existing) return { action: "unpinned", pin: existing };
  const result = pinMessage(source, text, now, owner);
  if (!result.ok) {
    return result.reason === "limit"
      ? { action: "limit", max: result.max }
      : { action: "empty" };
  }
  return { action: "pinned", pin: result.pin };
}

export function useIsMessagePinned(mid: string | undefined, sid: string | undefined, id: string | undefined): boolean {
  return useSyncExternalStore(
    subscribe,
    () => isMessagePinned(mid, sid, id),
    () => false,
  );
}

/** Jump the active conversation view back to a pinned/referenced message; returns false if no chat view is mounted. */
export function jumpToConversationMessage(mid: string, sid: string, target: PinJumpTarget): boolean {
  if (!mid || !sid || !target.id) return false;
  const list = pinJumpers.get(pinChatKey(mid, sid));
  const jump = list?.[list.length - 1];
  if (!jump) return false;
  void jump(target);
  return true;
}

export function useHasPinJumper(mid: string, sid: string): boolean {
  return useSyncExternalStore(
    (listener) => {
      pinJumperListeners.add(listener);
      return () => {
        pinJumperListeners.delete(listener);
      };
    },
    () => Boolean(mid && sid && pinJumpers.get(pinChatKey(mid, sid))?.length),
    () => false,
  );
}
