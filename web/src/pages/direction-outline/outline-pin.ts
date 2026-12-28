// Whether a conversation's pinned outline is open (#38708; drawn only with the Labs switch on). Until the owner
// chooses, it is "auto": it opens only when the conversation's outline has items, so an empty outline never pushes a
// large blank panel over the messages. The owner's open or close is kept per conversation in this browser, and the
// slim bar's reopen button, the panel's close and a message's "In outline" read and write the same value.
import { useSyncExternalStore } from "react";
import { credentialOwner, getToken, onCredentialChange } from "../../lib/api";
import { BASE } from "../../lib/base";
import { storedCredentials } from "../../lib/compatibility";
import { credentialEpoch } from "../../lib/credential-epoch";
import { fingerprint } from "../../lib/feed-cache";
import { navigate } from "../../lib/router";
import { openOutlineDirection } from "./outline-routes";

/** "auto" until the owner opens or closes it in this conversation. */
export type OutlinePin = "auto" | "open" | "closed";

const PREFIX = "persona.outline.pin.";
// The close kept before the pin had an "auto" state: a conversation the owner closed then stays closed.
const CLOSED_PREFIX = "persona.outline.closed.";
/** Non-secret fingerprint of the credential that persisted the outline pin keys, isolating accounts across switches. */
const OWNER_KEY = "persona.outline.pin.owner";
const listeners = new Set<() => void>();
const memory = new Map<string, OutlinePin>();
// The conversations whose pinned outline is on screen now: "In outline" opens it there instead of leaving the page.
const pinned = new Map<string, number>();
// Each conversation's refresh count: bumped when its pinned outline is opened and when one of its messages is added,
// so an outline drawn (or kept hidden) since an earlier read is read again rather than opened on stale rows.
const versions = new Map<string, number>();
let stateOwner = credentialOwner();
let authBound = false;
let storageBound = false;

function storage(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}

function persistedPinOwner(): string {
  const token = getToken();
  const epoch = credentialEpoch();
  const hub = (globalThis.location?.origin ?? "") + BASE;
  const deviceId = storedCredentials().tokenId;
  return fingerprint(JSON.stringify([hub, token, deviceId, epoch]));
}

function clearStaleStoredPins(currentPersistedOwner: string): void {
  const s = storage();
  if (!s) return;
  try {
    const savedOwner = s.getItem(OWNER_KEY);
    if (savedOwner === currentPersistedOwner) return;
    const toRemove: string[] = [];
    for (let i = 0; i < s.length; i++) {
      const k = s.key(i);
      if (k && (k === OWNER_KEY || k.startsWith(PREFIX) || k.startsWith(CLOSED_PREFIX))) {
        toRemove.push(k);
      }
    }
    for (const k of toRemove) s.removeItem(k);
  } catch {
    // Blocked storage still resets in-memory pin state cleanly.
  }
}

function resetForOwner(nextOwner: string, notify: boolean): void {
  if (nextOwner === stateOwner) return;
  stateOwner = nextOwner;
  memory.clear();
  versions.clear();
  clearStaleStoredPins(persistedPinOwner());
  if (notify) {
    for (const l of listeners) l();
  }
}

function ensureAuthSubscription(): void {
  if (!authBound) {
    authBound = true;
    onCredentialChange((owner) => resetForOwner(owner, true));
  }
  if (!storageBound && typeof window !== "undefined" && typeof window.addEventListener === "function") {
    storageBound = true;
    window.addEventListener("storage", () => {
      credentialOwner();
    });
  }
}

function syncOwner(notify = false): void {
  ensureAuthSubscription();
  const current = credentialOwner();
  if (current !== stateOwner) resetForOwner(current, notify);
}

ensureAuthSubscription();

function stored(key: string): OutlinePin {
  try {
    const s = storage();
    if (!s) return "auto";
    const savedOwner = s.getItem(OWNER_KEY);
    if (savedOwner !== null && savedOwner !== persistedPinOwner()) return "auto";
    const v = s.getItem(PREFIX + key);
    if (v === "open" || v === "closed") return v;
    return s.getItem(CLOSED_PREFIX + key) === "1" ? "closed" : "auto";
  } catch {
    return "auto";
  }
}

export function outlinePin(key: string): OutlinePin {
  syncOwner();
  return memory.get(key) ?? stored(key);
}

export function setOutlineOpen(key: string, open: boolean): void {
  syncOwner();
  const pin: OutlinePin = open ? "open" : "closed";
  memory.set(key, pin);
  if (open) versions.set(key, (versions.get(key) ?? 0) + 1);
  try {
    const s = storage();
    if (s) {
      const currentOwner = persistedPinOwner();
      const savedOwner = s.getItem(OWNER_KEY);
      if (savedOwner !== null && savedOwner !== currentOwner) clearStaleStoredPins(currentOwner);
      s.setItem(OWNER_KEY, currentOwner);
      s.setItem(PREFIX + key, pin);
    }
  } catch {
    // A full or blocked storage keeps the choice for this page only.
  }
  for (const l of listeners) l();
}

function subscribe(fn: () => void): () => void {
  ensureAuthSubscription();
  listeners.add(fn);
  return () => listeners.delete(fn);
}

/** A message of this conversation went into its outline: its pinned outline, hidden or open, reads it again. */
export function outlineChanged(key: string): void {
  syncOwner();
  versions.set(key, (versions.get(key) ?? 0) + 1);
  for (const l of listeners) l();
}

/** How often this conversation's pinned outline was asked to read again (see `versions`). */
export function useOutlineRefresh(key: string): number {
  return useSyncExternalStore(
    subscribe,
    () => {
      syncOwner();
      return versions.get(key) ?? 0;
    },
    () => 0,
  );
}

/** One conversation's pin, and the owner's open/close. */
export function useOutlinePin(key: string): [OutlinePin, (open: boolean) => void] {
  const pin = useSyncExternalStore(subscribe, () => outlinePin(key), () => "auto" as const);
  return [pin, (v: boolean) => setOutlineOpen(key, v)];
}

/** Marks a conversation's pinned outline as on screen until the returned function runs. */
export function markOutlinePinned(conversation: string): () => void {
  pinned.set(conversation, (pinned.get(conversation) ?? 0) + 1);
  return () => {
    const n = (pinned.get(conversation) ?? 1) - 1;
    if (n > 0) pinned.set(conversation, n);
    else pinned.delete(conversation);
  };
}

export function isOutlinePinned(conversation: string): boolean {
  return pinned.has(conversation);
}

/** "✓ In outline": opens the conversation's pinned outline when it is on screen; otherwise the direction's page, or
 *  the Overview for the main conversation (direction ""). */
export function openMessageOutline(conversation: string | undefined, direction: string, manager?: string): void {
  syncOwner();
  if (conversation && isOutlinePinned(conversation)) {
    setOutlineOpen(conversation, true);
    return;
  }
  if (direction) openOutlineDirection(direction, undefined, manager);
  else navigate({ name: "home" });
}

/** Tests only. */
export function resetOutlinePinForTest(): void {
  stateOwner = credentialOwner();
  memory.clear();
  listeners.clear();
  pinned.clear();
  versions.clear();
}
