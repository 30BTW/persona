// A request to start a voice call in a conversation from outside its page (#20818's web side): answering an urgent call
// opens its conversation and talks there, and a missed call's Call back talks in its conversation. The voice module's
// composer entry (modules/voice/chat/slots.tsx) takes the request when its page shows that conversation and can call;
// the core never imports the module. The click that asked has already happened: the call starts on the page's sticky
// user activation, as a browser allows after any earlier gesture.

/** How long a request waits for its page to show the conversation, unless it says otherwise. */
const REQUEST_MS = 20_000;

let pending: { mid: string; sid: string; until: number } | null = null;
const listeners = new Set<() => void>();

/** Asks for a voice call in conversation sid on computer mid (one at a time: a newer request replaces it), for `within`
 *  ms from now (a call pressed where its conversation was still to be opened asks once it is open, for longer). */
export function requestVoiceCall(mid: string, sid: string, within = REQUEST_MS): void {
  pending = { mid, sid, until: Date.now() + within };
  listeners.forEach((l) => l());
}

/** The request for this conversation, taken (true once): false when there is none, or it is too old. */
export function takeVoiceCall(mid: string, sid: string): boolean {
  const p = pending;
  if (!p || p.mid !== mid || p.sid !== sid) return false;
  pending = null;
  return Date.now() <= p.until;
}

/** Tells l of each new request; returns the stop. */
export function onVoiceRequest(l: () => void): () => void {
  listeners.add(l);
  return () => void listeners.delete(l);
}
