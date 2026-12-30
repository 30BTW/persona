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

const STORAGE_BASE = "persona.chat-message-pins.";
export const MESSAGE_PINS_STORAGE_KEY = `${STORAGE_BASE}v1`;
export const MESSAGE_PINS_STORAGE_PREFIX = `${STORAGE_BASE}v2:`;
export const MAX_PINS_PER_CHAT = 3;
export const PIN_EXCERPT_MAX = 140;
export const PIN_TEXT_MAX = 16_000;

const NUM_ID = /^\d+#\d+$/;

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
  if (pin.role !== "user" || !NUM_ID.test(pin.id)) return true;
  if (pin.generation) return pin.generation === generation;
  return !!pin.ts && !!ts && Date.parse(pin.ts) === Date.parse(ts);
}

export interface PinJumpTarget {
  id: string;
  lineId?: string;
}

/** Keep the original time on saved position links. A different input can reuse the position after a rewind. */
export function savedInputTarget(id: string, role: string, ts?: string, proof?: string) {
  if (role !== "user" || !NUM_ID.test(id)) return id;
  const time = Date.parse(ts ?? "");
  const stamp = Number.isFinite(time) ? time || "epoch" : "none";
  return `input-at:${stamp}:${proof ? proof + ":" : ""}${id}`;
}

export const EMPTY_MESSAGE_PINS: readonly MessagePin[] = Object.freeze([]);

export type PinMap = Map<string, readonly MessagePin[]>;

let cache: PinMap | null = null;
const listeners = new Set<() => void>();

const readOwner = () => {
  try { return credentialOwner?.() ?? ""; } catch { return ""; }
};

const fp = (...a: unknown[]) => fingerprint(JSON.stringify(a));
const pk = (s: string) => MESSAGE_PINS_STORAGE_PREFIX + s;

function readScope(): [string, string] {
  let hub = "";
  try {
    const token = getToken?.() ?? "";
    hub = (globalThis.location?.origin ?? "") + BASE;
    return [token ? fp(hub, token, storedCredentials().tokenId, credentialEpoch()) : "", hub];
  } catch {
    return ["", hub];
  }
}

const initialBase = readScope()[0] || null;

let trackedOwner: string | null = null;
let trackedBase: string | null = null;
let trackedKey = "";
const departed = new Set<string>();
const retired = new Map<string, number>();

const eff = (base: string) => {
  const n = retired.get(base);
  return n ? fp(1, base, n) : base;
};

const keyFor = (base: string, hub: string, owner: string) => pk(base ? eff(base) : fp(0, hub, owner));

const rmKey = (key: string) => {
  try { if (key) browserStorage()?.removeItem(key); } catch { /* ignore blocked storage */ }
};

const hasKey = (key: string) => {
  try { return browserStorage()?.getItem(key) !== null; } catch { return true; }
};

function retire(base: string) {
  const active = eff(base);
  rmKey(pk(base));
  if (active !== base) rmKey(pk(active));
  retired.set(base, (retired.get(base) ?? 0) + 1);
}

function transition(nextOwner: string, fromEvent: boolean): boolean {
  const [base, hub] = readScope();
  const nextBase = base || null;
  const prevBase = trackedBase;
  let changed: boolean;

  if (trackedOwner === null) {
    if (nextOwner && nextOwner !== "credential-1") {
      rmKey(MESSAGE_PINS_STORAGE_KEY);
      if (fromEvent && initialBase && initialBase !== nextBase) {
        departed.add(initialBase);
        retire(initialBase);
      }
      if (nextBase && ((fromEvent && nextBase === initialBase) || hasKey(pk(nextBase)))) {
        retire(nextBase);
      }
    }
    changed = fromEvent && nextOwner !== "credential-1";
  } else {
    if (nextOwner === trackedOwner && nextBase === prevBase && keyFor(base, hub, nextOwner) === trackedKey) return false;
    rmKey(MESSAGE_PINS_STORAGE_KEY);
    rmKey(trackedKey);
    if (prevBase) {
      if (nextBase !== prevBase) departed.add(prevBase);
      retire(prevBase);
    }
    if (nextBase && nextBase !== prevBase && (departed.has(nextBase) || (!prevBase && hasKey(pk(nextBase))))) {
      retire(nextBase);
    }
    changed = true;
  }

  trackedOwner = nextOwner;
  trackedBase = nextBase;
  trackedKey = keyFor(base, hub, nextOwner);
  if (!changed) return false;
  cache = null;
  notify();
  return true;
}

onCredentialChange?.((owner) => { transition(owner, true); });

function sync(): boolean {
  const o = trackedOwner, k = trackedKey;
  return transition(readOwner(), false) || (o !== null && (trackedOwner !== o || trackedKey !== k));
}

export function pinCredentialOwner(): string {
  sync();
  return trackedOwner!;
}

export function messagePinsStorageKey(): string {
  sync();
  return trackedKey;
}

export function isCurrentPinScope(expectedOwner?: string, expectedMap?: PinMap): boolean {
  sync();
  return (expectedOwner === undefined || expectedOwner === trackedOwner) && (expectedMap === undefined || expectedMap === cache);
}

const emit = (s: Set<() => void>) => {
  for (const listener of s) listener();
};

export const notify = () => emit(listeners);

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
export function cutUnits(text: string, max: number): string {
  if (text.length <= max) return text;
  const last = text.charCodeAt(max - 1);
  return text.slice(0, last >= 0xd800 && last <= 0xdbff ? max - 1 : max);
}

export function boundText(raw: string): string {
  return cutUnits(raw.trim(), PIN_TEXT_MAX);
}

const str = (v: unknown) => typeof v === "string" ? v : "";

function parsePin(entry: unknown): MessagePin | null {
  if (!entry || typeof entry !== "object") return null;
  const obj = entry as Record<string, unknown>;
  const id = str(obj.id);
  if (!id.trim() || (obj.role !== "assistant" && obj.role !== "user")) return null;
  const rawText = boundText(str(obj.text));
  const excerpt = cutUnits(str(obj.excerpt).trim() || rawText.replace(/\s+/g, " "), PIN_EXCERPT_MAX);
  if (!excerpt) return null;
  const lineId = str(obj.lineId);
  const ts = str(obj.ts);
  const generation = str(obj.generation);
  const previousId = str(obj.previousId);
  const pin: MessagePin = {
    id,
    role: obj.role,
    excerpt,
    text: rawText || excerpt,
    pinnedAt: typeof obj.pinnedAt === "number" && Number.isFinite(obj.pinnedAt) ? obj.pinnedAt : 0,
  };
  if (lineId.trim()) pin.lineId = lineId;
  if (ts.trim()) pin.ts = ts;
  if (/^[a-f0-9]{32}$/.test(generation)) pin.generation = generation;
  if (previousId) pin.previousId = previousId;
  return Object.freeze(pin);
}

function readFromStorage(storageKey: string): PinMap {
  const map: PinMap = new Map();
  let parsed: unknown;
  try {
    const raw = browserStorage()?.getItem(storageKey);
    if (!raw) return map;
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
    if (list.length) map.set(chatKey, Object.freeze(list));
  }
  return map;
}

export function ensureCache(): PinMap {
  sync();
  return (cache ??= readFromStorage(trackedKey));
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
    if (e.key === null || e.key === trackedKey) {
      cache = readFromStorage(trackedKey);
      notify();
    }
  });
}

type PinJumper = (target: PinJumpTarget) => void | Promise<unknown>;
export const pinJumpers = new Map<string, PinJumper[]>();
export const pinJumperListeners = new Set<() => void>();

/** Register the mounted chat view's scroll-and-highlight handler so the side panel can locate the original message. */
export function registerPinJumper(mid: string, sid: string, jump: PinJumper): () => void {
  if (!mid || !sid) return () => {};
  const key = pinChatKey(mid, sid);
  pinJumpers.set(key, [...(pinJumpers.get(key) ?? []), jump]);
  emit(pinJumperListeners);
  return () => {
    const rest = (pinJumpers.get(key) ?? []).filter((fn) => fn !== jump);
    if (rest.length) pinJumpers.set(key, rest);
    else pinJumpers.delete(key);
    emit(pinJumperListeners);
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
  const [base, hub] = readScope();
  trackedOwner = owner;
  trackedBase = base || null;
  trackedKey = keyFor(base, hub, owner);
  notify();
  emit(pinJumperListeners);
}
