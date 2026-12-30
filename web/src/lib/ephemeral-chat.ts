// Visit keys cannot collide with machine/session keys (which always contain a slash).
// A retired key stays non-persistent forever, including in debounced and late callbacks.
export interface EphemeralChat {
  draftKey: string;
  signal: AbortSignal;
  request: typeof import("./api").api;
  send: (mid: string, sid: string, id: string, payload: object) => Promise<boolean>;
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
