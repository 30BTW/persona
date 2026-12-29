// The per-conversation message pins (#25420) every chat view reads at startup: the anchors kept in localStorage, the
// hook the sticky anchor bar reads them through, the sync with other tabs, and the jump handler each mounted chat view
// registers. Pinning, unpinning and the other writes are in lib/message-pins.ts, which only lazy chunks import, so
// they load with the message menus and the pinned-messages panel instead of on every first screen (src/chunk-groups.ts).
import { useSyncExternalStore } from "react";
import { credentialOwner, getToken, onCredentialChange } from "./api";
import { BASE } from "./base";
import { browserStorage, storedCredentials } from "./compatibility";
import { credentialEpoch } from "./credential-epoch";
import { fingerprint } from "./feed-cache";

export const MESSAGE_PINS_STORAGE_KEY = "persona.chat-message-pins.v1";
export const MESSAGE_PINS_STORAGE_PREFIX = "persona.chat-message-pins.v2:";
export const MAX_PINS_PER_CHAT = 3;
export const PIN_EXCERPT_MAX = 140;
export const PIN_TEXT_MAX = 16_000;

export type MessagePinRole = "assistant" | "user";

export interface MessagePin {
  /** Previous address kept for a reading panel opened before this anchor was relinked. */
  previousId?: string;
  /** Stable message/item identifier (`item.id` or `UserMessage.id`). */
  id: string;
  /** Optional `ChatLine.id` (`seg:...`) for direct NavRail turn matching. */
  lineId?: string;
  role: MessagePinRole;
  /** Single-line trimmed summary shown in the sticky anchor bar and NavRail preview. */
  excerpt: string;
  /** Bounded full text preserved for side-panel reading without extra network calls. */
  text: string;
  generation?: string;
  /** Optional original message timestamp. */
  ts?: string;
  /** Epoch milliseconds when this anchor was pinned. */
  pinnedAt: number;
}

/** Numeric addresses can be reused even when the replacement has identical words. */
export function matchesPin(pin: MessagePin, generation?: string, ts?: string) {
  if (pin.role !== "user" || !/^\d+#\d+$/.test(pin.id)) return true;
  if (pin.generation) return pin.generation === generation;
  return !!pin.ts && !!ts && Date.parse(pin.ts) === Date.parse(ts);
}

export interface PinJumpTarget {
  id: string;
  lineId?: string;
}

/** Keep the original time on saved position links. A different input can reuse the position after a rewind. */
export function savedInputTarget(id: string, role: string, ts?: string, proof?: string) {
  if (role !== "user" || !/^\d+#\d+$/.test(id)) return id;
  const time = Date.parse(ts ?? "");
  const stamp = Number.isFinite(time) ? time || "epoch" : "none";
  return `input-at:${stamp}:${proof ? proof + ":" : ""}${id}`;
}

export const EMPTY_MESSAGE_PINS: readonly MessagePin[] = Object.freeze([]);

export type PinMap = Map<string, readonly MessagePin[]>;

let cache: PinMap | null = null;
const listeners = new Set<() => void>();

const readOwner = (): string => {
  try {
    return typeof credentialOwner === "function" ? credentialOwner() : "";
  } catch {
    return "";
  }
};

function readScope(): { base: string; hub: string } {
  let token = "";
  let tokenId = "";
  let epoch = "";
  let hub = "";
  try {
    token = typeof getToken === "function" ? getToken() : "";
    tokenId = storedCredentials().tokenId;
    epoch = credentialEpoch();
    hub = (globalThis.location?.origin ?? "") + BASE;
  } catch {
    // Blocked storage or minimal test environment: fall back to the in-memory credential partition.
  }
  return {
    base: token ? fingerprint(JSON.stringify([hub, token, tokenId, epoch])) : "",
    hub,
  };
}

const initialBase = readScope().base || null;

let trackedOwner: string | null = null;
let trackedBase: string | null = null;
let trackedKey: string | null = null;
const departed = new Set<string>();
const retired = new Map<string, number>();

const effectiveScope = (base: string): string => {
  const n = retired.get(base);
  return n ? fingerprint(JSON.stringify([1, base, n])) : base;
};

const keyFor = (base: string, hub: string, owner: string): string =>
  MESSAGE_PINS_STORAGE_PREFIX + (base ? effectiveScope(base) : fingerprint(JSON.stringify([0, hub, owner])));

const rmKey = (key: string | null | undefined, s = browserStorage()): void => {
  if (!s || !key) return;
  try { s.removeItem(key); } catch { /* ignore blocked storage */ }
};

const hasKey = (key: string, s = browserStorage()): boolean => {
  if (!s || !key) return false;
  try { return s.getItem(key) !== null; } catch { return true; }
};

function retire(base: string): void {
  if (!base) return;
  const active = effectiveScope(base);
  rmKey(MESSAGE_PINS_STORAGE_PREFIX + base);
  if (active !== base) rmKey(MESSAGE_PINS_STORAGE_PREFIX + active);
  retired.set(base, (retired.get(base) ?? 0) + 1);
}

function transition(nextOwner: string, fromEvent: boolean): boolean {
  const { base, hub } = readScope();
  const nextBase = base || null;

  if (trackedOwner === null) {
    trackedOwner = nextOwner;
    trackedBase = nextBase;
    let didRetire = false;
    if (nextOwner && nextOwner !== "credential-1") {
      rmKey(MESSAGE_PINS_STORAGE_KEY);
      if (fromEvent && initialBase && initialBase !== nextBase) {
        departed.add(initialBase);
        retire(initialBase);
        didRetire = true;
      }
      if (nextBase && ((fromEvent && nextBase === initialBase) || hasKey(MESSAGE_PINS_STORAGE_PREFIX + nextBase))) {
        retire(nextBase);
        didRetire = true;
      }
    }
    trackedKey = keyFor(base, hub, nextOwner);
    if (fromEvent && (nextOwner !== "credential-1" || didRetire)) {
      cache = null;
      notify();
      return true;
    }
    return false;
  }

  const nextKey = keyFor(base, hub, nextOwner);
  if (nextOwner === trackedOwner && nextBase === trackedBase && nextKey === trackedKey) return false;

  const prevBase = trackedBase;
  rmKey(MESSAGE_PINS_STORAGE_KEY);
  rmKey(trackedKey);
  if (prevBase) {
    if (nextBase !== prevBase) departed.add(prevBase);
    retire(prevBase);
  }
  if (nextBase && nextBase !== prevBase && (departed.has(nextBase) || (!prevBase && hasKey(MESSAGE_PINS_STORAGE_PREFIX + nextBase)))) {
    retire(nextBase);
  }

  trackedOwner = nextOwner;
  trackedBase = nextBase;
  trackedKey = keyFor(base, hub, nextOwner);
  cache = null;
  notify();
  return true;
}

if (typeof onCredentialChange === "function") {
  onCredentialChange((owner) => { transition(owner, true); });
}

function sync(): boolean {
  const beforeOwner = trackedOwner;
  const beforeKey = trackedKey;
  return transition(readOwner(), false) || (beforeOwner !== null && (trackedOwner !== beforeOwner || trackedKey !== beforeKey));
}

export function pinCredentialOwner(): string {
  sync();
  return trackedOwner ?? readOwner();
}

export function messagePinsStorageKey(): string {
  sync();
  if (trackedKey) return trackedKey;
  const { base, hub } = readScope();
  return keyFor(base, hub, trackedOwner ?? readOwner());
}

export function isCurrentPinScope(expectedOwner?: string, expectedMap?: PinMap): boolean {
  sync();
  if (expectedOwner !== undefined && expectedOwner !== (trackedOwner ?? readOwner())) return false;
  return expectedMap === undefined || expectedMap === cache;
}

export function notify() {
  for (const listener of listeners) listener();
}

export function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function pinChatKey(mid: string, sid: string): string {
  return `${mid}/${sid}`;
}

/** Cut `text` to at most `max` UTF-16 units without splitting a surrogate pair. */
function cutUnits(text: string, max: number): string {
  if (text.length <= max) return text;
  const last = text.charCodeAt(max - 1);
  return text.slice(0, last >= 0xd800 && last <= 0xdbff ? max - 1 : max);
}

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

export function boundText(raw: string): string {
  const trimmed = raw.trim();
  if (trimmed.length <= PIN_TEXT_MAX) return trimmed;
  return cutUnits(trimmed, PIN_TEXT_MAX);
}

function parsePin(entry: unknown): MessagePin | null {
  if (!entry || typeof entry !== "object") return null;
  const obj = entry as Record<string, unknown>;
  if (typeof obj.id !== "string" || !obj.id.trim()) return null;
  if (obj.role !== "assistant" && obj.role !== "user") return null;
  const rawText = typeof obj.text === "string" ? boundText(obj.text) : "";
  const rawExcerpt = typeof obj.excerpt === "string" ? obj.excerpt.trim() : "";
  const excerpt = rawExcerpt ? cutUnits(rawExcerpt, PIN_EXCERPT_MAX) : makePinExcerpt(rawText);
  if (!excerpt && !rawText) return null;
  const pinnedAt = typeof obj.pinnedAt === "number" && Number.isFinite(obj.pinnedAt) ? obj.pinnedAt : 0;
  const pin: MessagePin = {
    id: obj.id,
    role: obj.role,
    excerpt: excerpt || cutUnits(rawText, PIN_EXCERPT_MAX),
    text: rawText || excerpt,
    pinnedAt,
  };
  if (typeof obj.lineId === "string" && obj.lineId.trim()) pin.lineId = obj.lineId;
  if (typeof obj.ts === "string" && obj.ts.trim()) pin.ts = obj.ts;
  if (typeof obj.generation === "string" && /^[a-f0-9]{32}$/.test(obj.generation)) pin.generation = obj.generation;
  if (typeof obj.previousId === "string" && obj.previousId) pin.previousId = obj.previousId;
  return Object.freeze(pin);
}

function readFromStorage(storageKey: string): PinMap {
  const map: PinMap = new Map();
  const storage = browserStorage();
  if (!storage || !storageKey) return map;
  let raw: string | null = null;
  try {
    raw = storage.getItem(storageKey);
  } catch {
    return map;
  }
  if (!raw) return map;
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return map;
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return map;
  for (const [chatKey, value] of Object.entries(parsed as Record<string, unknown>)) {
    if (!chatKey || !Array.isArray(value)) continue;
    const seen = new Set<string>();
    const list: MessagePin[] = [];
    for (const item of value) {
      const pin = parsePin(item);
      if (!pin || seen.has(pin.id)) continue;
      seen.add(pin.id);
      list.push(pin);
      if (list.length >= MAX_PINS_PER_CHAT) break;
    }
    if (list.length > 0) map.set(chatKey, Object.freeze(list));
  }
  return map;
}

export function ensureCache(): PinMap {
  sync();
  if (!cache) cache = readFromStorage(trackedKey ?? messagePinsStorageKey());
  return cache;
}

export function getMessagePins(mid: string, sid: string): readonly MessagePin[] {
  if (!mid || !sid) return EMPTY_MESSAGE_PINS;
  return ensureCache().get(pinChatKey(mid, sid)) ?? EMPTY_MESSAGE_PINS;
}

export function useMessagePins(mid: string, sid: string): readonly MessagePin[] {
  return useSyncExternalStore(
    subscribe,
    () => getMessagePins(mid, sid),
    () => EMPTY_MESSAGE_PINS,
  );
}

/** Sync across tabs when another tab updates credentials or message pins for the active scope. */
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (sync()) return;
    const k = messagePinsStorageKey();
    if (e.key === null || e.key === k) {
      cache = readFromStorage(k);
      notify();
    }
  });
}

type PinJumper = (target: PinJumpTarget) => void | Promise<unknown>;
export const pinJumpers = new Map<string, PinJumper[]>();
export const pinJumperListeners = new Set<() => void>();

function notifyPinJumpers(): void {
  for (const listener of pinJumperListeners) listener();
}

/** Register the mounted chat view's scroll-and-highlight handler so the side panel can locate the original message. */
export function registerPinJumper(mid: string, sid: string, jump: PinJumper): () => void {
  if (!mid || !sid) return () => {};
  const key = pinChatKey(mid, sid);
  pinJumpers.set(key, [...(pinJumpers.get(key) ?? []), jump]);
  notifyPinJumpers();
  return () => {
    const rest = (pinJumpers.get(key) ?? []).filter((fn) => fn !== jump);
    if (rest.length > 0) pinJumpers.set(key, rest);
    else pinJumpers.delete(key);
    notifyPinJumpers();
  };
}

/** Test-only helper to reset both in-memory cache and localStorage state. */
export function resetMessagePinsForTests(): void {
  cache = null;
  pinJumpers.clear();
  departed.clear();
  retired.clear();
  const s = browserStorage();
  if (s) {
    try {
      const keys: string[] = [MESSAGE_PINS_STORAGE_KEY];
      for (let i = 0; i < s.length; i++) {
        const k = s.key(i);
        if (k && k.startsWith(MESSAGE_PINS_STORAGE_PREFIX)) keys.push(k);
      }
      for (const k of keys) s.removeItem(k);
    } catch {
      // ignore
    }
  }
  const owner = readOwner();
  const { base, hub } = readScope();
  trackedOwner = owner;
  trackedBase = base || null;
  trackedKey = keyFor(base, hub, owner);
  notify();
  notifyPinJumpers();
}
