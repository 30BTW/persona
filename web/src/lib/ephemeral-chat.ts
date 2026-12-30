import { onCredentialChange } from "./api";

// Visit keys cannot collide with machine/session keys (which always contain a slash).
// A retired key stays non-persistent forever, including in debounced and late callbacks.
export interface EphemeralChat {
  draftKey: string;
  signal: AbortSignal;
  request: typeof import("./api").api;
  send: (mid: string, sid: string, id: string, payload: object) => Promise<boolean>;
}

export type EphemeralSession = Pick<EphemeralChat, "signal" | "request"> & { manager: string };

// A retired session still rejects unscoped pushes until the account changes.
const sessions = new Map<string, EphemeralSession | null>();
const sessionCleanups = new Set<(sid: string) => void>();

export const ephemeralSession = (sid: string) => sessions.get(sid);
export const currentEphemeralSession = (sid: string, visit: EphemeralSession | null | undefined) =>
  visit !== null && visit === ephemeralSession(sid);
export function onEphemeralSessionChange(clear: (sid: string) => void) {
  sessionCleanups.add(clear);
}
let credentialBound = false;
function bindCredentialReset() {
  if (credentialBound) return;
  try {
    if (typeof onCredentialChange === "function") {
      onCredentialChange(() => sessions.clear());
      credentialBound = true;
    }
  } catch {
    // api.ts may still be initializing in a circular import or partially mocked in tests.
  }
}

export function setEphemeralSession(sid: string, visit: EphemeralSession | null) {
  bindCredentialReset();
  sessions.set(sid, visit);
  sessionCleanups.forEach((clear) => clear(sid));
}

const prefix = "ephemeral:";
let next = 0;
const live = new Set<string>();
const cleanups = new Set<(key: string) => void>();

export const ephemeralChat = (key: string) => key.startsWith(prefix) && !key.includes("/");
export const expiredChat = (key: string) => ephemeralChat(key) && !live.has(key);

export function onEphemeralEnd(cleanup: (key: string) => void) {
  cleanups.add(cleanup);
}

export function beginEphemeralChat(signal: AbortSignal) {
  const key = prefix + ++next;
  if (!signal.aborted) {
    live.add(key);
    signal.addEventListener("abort", () => {
      live.delete(key);
      cleanups.forEach((cleanup) => cleanup(key));
    }, { once: true });
  }
  return key;
}
