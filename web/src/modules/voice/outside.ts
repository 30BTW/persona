// What shows a live voice call outside its tab (#20700, docs/web/web.md "Voice chat"): the tab title's lead ("● On call
// 03:12"), the system's media controls (Media Session: who, Hang up, the microphone), and a small always-on-top window
// (Document Picture-in-Picture, Chrome and Edge 116+) that the call bar's ⋯ opens, and the browser may open as the tab is
// left (the `enterpictureinpicture` action). calls.ts tells it the live call each time the call changes; all of it goes
// when no call is live. Each browser API is used only where it is there: an action a browser does not know is skipped.
// The desktop app is told too (its tray's Mute and Hang Up, lib/desktop-live.ts, #21379).
import { t } from "../../i18n";
import { credentialOwner, onCredentialChange } from "../../lib/api";
import { setTitleLead } from "../../lib/attention-signals";
import { setDesktopCall } from "../../lib/desktop-live";
import { avatarAspect, pipAvatarWindow } from "./avatar-layout";
import type { VoiceConversation } from "./conversation";
import { liveClock } from "./live-clock";

/** The live call as the outside shows it. */
export interface Outside {
  call: VoiceConversation;
  /** Who it talks to (the live strip's words). */
  label: string;
  /** When it started (ms). */
  since: number;
  /** Hangs up, as the bar's End. */
  end: () => void;
  /** Credential owner that started this call, when known; mismatched calls are ignored instead of republished. */
  authOwner?: string;
}

const ACTIONS = ["hangup", "togglemicrophone", "enterpictureinpicture"] as const;
type Action = (typeof ACTIONS)[number];

const PIP_COMPACT_SIZE = { width: 340, height: 96 } as const;

let shown: Outside | null = null;
let shownOwner: string | null = null;
let tick: ReturnType<typeof setInterval> | null = null;
let micActive: boolean | null = null;
let pipWindow: Window | null = null;
let pipUnmount: (() => void) | null = null;
/** The size the window was opened at or last asked for ("WxH"), so it is asked again only on a change. */
let pipAvatarMode: string | null = null;
let pipOpening = false;
let pipGen = 0;
const callOwners = new WeakMap<VoiceConversation, string>();
let authBound = false;
let storageBound = false;
let authChangeCount = 0;

function hasOutsideState(): boolean {
  return shown !== null || pipOpening || pipWindow !== null || tick !== null || pipUnmount !== null;
}

function ensureAuthSubscription(): void {
  if (!authBound) {
    authBound = true;
    onCredentialChange(() => {
      authChangeCount++;
      if (hasOutsideState()) {
        clearOutside();
      }
    });
  }
  if (!storageBound && typeof window !== "undefined" && typeof window.addEventListener === "function") {
    storageBound = true;
    window.addEventListener("storage", () => {
      credentialOwner();
    });
  }
}

function clearOutside(): void {
  const hadShown = shown !== null;
  shown = null;
  shownOwner = null;
  setDesktopCall(null);
  if (tick !== null) clearInterval(tick);
  tick = null;
  setTitleLead("");
  if (hadShown) clearMediaSession();
  micActive = null;
  closeCallPip();
}

function activeShown(): Outside | null {
  const current = shown;
  const currentOwner = shownOwner;
  if (!current || !currentOwner) return null;
  const owner = credentialOwner();
  if (shown !== current || shownOwner !== owner || currentOwner !== owner) {
    if (shown === current) clearOutside();
    return null;
  }
  return current;
}

ensureAuthSubscription();

/** The PiP window's size: a portrait window of the avatar's shape when it shows the avatar (the same rule as PipCall's
 *  picture: under Reduce Motion only with a poster, which it shows still; docs/assistant/voice.md 5.13 "Poster"), else
 *  the one-row strip; so the window opens at, and resizes to, the size of the layout it will hold. */
export function pipWindowSize(o: Outside): { width: number; height: number } {
  const snap = o.call.getSnapshot();
  const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
  const poster = snap.avatarPosterState === "ready" && Boolean(snap.avatarPoster);
  const avatar = Boolean(snap.avatarNegotiated && snap.avatarEnabled && (!reduced || poster));
  return avatar ? pipAvatarWindow(avatarAspect(snap.avatarFrameSize, snap.avatarVideoSize)) : { ...PIP_COMPACT_SIZE };
}

const sizeKey = (s: { width: number; height: number }) => `${s.width}x${s.height}`;

/** Asks Document PiP to resize when its layout's size changes after opening (safe no-op when the browser disallows resize). */
function resizePipWindow(w: Window, target: { width: number; height: number }): void {
  const dw = typeof w.outerWidth === "number" && typeof w.innerWidth === "number" && w.outerWidth >= w.innerWidth ? w.outerWidth - w.innerWidth : 0;
  const dh = typeof w.outerHeight === "number" && typeof w.innerHeight === "number" && w.outerHeight >= w.innerHeight ? w.outerHeight - w.innerHeight : 0;
  try {
    w.resizeTo?.(target.width + dw, target.height + dh);
  } catch {
    // Document PiP may ignore or refuse resize without user activation; PipCall adapts to actual window size.
  }
}

/** Shows `o`, the live call, outside the tab; null takes it all away. Cheap to call on every change of the call. */
export function showOutside(o: Outside | null): void {
  ensureAuthSubscription();
  if (!o) {
    clearOutside();
    return;
  }
  const hadShown = shown !== null;
  const authBefore = authChangeCount;
  const owner = credentialOwner();
  const priorCallOwner = callOwners.get(o.call);
  // Drop stale calls instead of republishing them under the new owner when credentialOwner() just
  // invalidated an active call synchronously or when this call belongs to a different owner.
  if (
    (o.authOwner !== undefined && o.authOwner !== owner) ||
    (priorCallOwner !== undefined && priorCallOwner !== owner) ||
    (hadShown && authChangeCount !== authBefore)
  ) {
    if (shownOwner !== owner && hasOutsideState()) clearOutside();
    return;
  }
  callOwners.set(o.call, owner);
  const changed = o.call !== shown?.call || shownOwner !== owner;
  shown = o;
  shownOwner = owner;
  // the desktop app's tray: who, muted, and Mute / Unmute / Hang Up (#21379; sent only on a change)
  setDesktopCall({ name: o.label, muted: o.call.getSnapshot().muted, since: o.since }, {
    mute: () => activeShown()?.call.setMuted(true),
    unmute: () => activeShown()?.call.setMuted(false),
    "hang-up": () => activeShown()?.end(),
  });
  if (changed) {
    closeCallPip();
    setMediaSession(o);
    if (tick === null) tick = setInterval(lead, 1000);
  }
  syncMicrophone(!o.call.getSnapshot().muted);
  if (pipWindow && !pipWindow.closed) {
    const want = pipWindowSize(o);
    if (pipAvatarMode !== sizeKey(want)) {
      pipAvatarMode = sizeKey(want);
      resizePipWindow(pipWindow, want);
    }
  }
  lead();
}

function lead() {
  const current = activeShown();
  if (current) setTitleLead(`● ${t("voice.live_on_call", { time: liveClock(Date.now() - current.since) })}`);
}

function session(): MediaSession | undefined {
  return typeof navigator === "undefined" ? undefined : navigator.mediaSession;
}

function setAction(ms: MediaSession, action: Action, handler: (() => void) | null) {
  try {
    ms.setActionHandler(action as never, handler);
  } catch {
    // not an action this browser has
  }
}

function setMediaSession(o: Outside) {
  const ms = session();
  if (!ms) return;
  try {
    ms.metadata = new MediaMetadata({ title: o.label, artist: t("voice.on_call") });
  } catch {
    // no MediaMetadata here
  }
  setAction(ms, "hangup", () => activeShown()?.end());
  setAction(ms, "togglemicrophone", () => {
    const current = activeShown();
    if (current) current.call.setMuted(!current.call.getSnapshot().muted);
  });
  if (pipSupported()) setAction(ms, "enterpictureinpicture", openCallPip);
}

function clearMediaSession() {
  const ms = session();
  if (!ms) return;
  ms.metadata = null;
  for (const action of ACTIONS) setAction(ms, action, null);
}

function syncMicrophone(active: boolean) {
  if (micActive === active) return;
  micActive = active;
  try {
    (session() as (MediaSession & { setMicrophoneActive?: (on: boolean) => void }) | undefined)?.setMicrophoneActive?.(active);
  } catch {
    // not this browser's
  }
}

interface PictureInPicture {
  requestWindow(o: { width: number; height: number }): Promise<Window>;
}

/** Whether this browser has a picture-in-picture window for a page (Document Picture-in-Picture). */
export function pipSupported(): boolean {
  return typeof window !== "undefined" && "documentPictureInPicture" in window;
}

/** Opens the small call window (inside a click, or the browser's own enterpictureinpicture); once is enough. */
export function openCallPip(): void {
  ensureAuthSubscription();
  const o = activeShown();
  if (!o || !pipSupported() || pipOpening || (pipWindow && !pipWindow.closed)) return;
  const requestOwner = shownOwner;
  if (!requestOwner) return;
  const opened = pipWindowSize(o);
  let request: Promise<Window>;
  try {
    request = (window as unknown as { documentPictureInPicture: PictureInPicture }).documentPictureInPicture.requestWindow({ ...opened });
  } catch {
    return;
  }
  const gen = ++pipGen;
  pipOpening = true;
  void request.then(
    async (w) => {
      const isStale = () =>
        gen !== pipGen || w.closed || shown?.call !== o.call || shownOwner !== requestOwner || credentialOwner() !== requestOwner;
      if (isStale()) {
        if (gen === pipGen) pipOpening = false;
        if (!w.closed) w.close();
        return;
      }
      let unmount: (() => void) | null = null;
      let unmounted = false;
      const runUnmount = () => {
        if (unmounted) return;
        unmounted = true;
        const fn = unmount;
        unmount = null;
        if (pipUnmount === runUnmount) pipUnmount = null;
        try {
          fn?.();
        } catch {
          // Ignore teardown errors when the PiP document is already closing.
        }
      };
      try {
        copyLook(w.document, o.label);
        const { mountPipCall } = await import("./chat/PipCall");
        if (isStale()) {
          if (gen === pipGen) pipOpening = false;
          if (!w.closed) w.close();
          return;
        }
        unmount = mountPipCall(w, o);
        if (isStale()) {
          runUnmount();
          if (gen === pipGen) pipOpening = false;
          if (!w.closed) w.close();
          return;
        }
        pipUnmount = runUnmount;
        w.addEventListener(
          "pagehide",
          () => {
            runUnmount();
            if (pipWindow === w) {
              pipWindow = null;
              pipAvatarMode = null;
            }
          },
          { once: true },
        );
        pipOpening = false;
        pipWindow = w;
        const now = pipWindowSize(o);
        pipAvatarMode = sizeKey(now);
        if (sizeKey(now) !== sizeKey(opened)) resizePipWindow(w, now);
      } catch {
        runUnmount();
        if (gen === pipGen) {
          pipOpening = false;
          if (pipWindow === w) {
            pipWindow = null;
            pipAvatarMode = null;
          }
        }
        if (!w.closed) w.close();
      }
    },
    () => {
      if (gen === pipGen) pipOpening = false;
    },
  );
}

function closeCallPip() {
  pipGen++;
  pipOpening = false;
  pipAvatarMode = null;
  const stop = pipUnmount;
  pipUnmount = null;
  const w = pipWindow;
  pipWindow = null;
  stop?.();
  if (w && !w.closed) w.close();
}

/** The window is a document of its own: it takes the page's styles, theme and text size, and the call's name. */
function copyLook(doc: Document, title: string) {
  for (const node of document.head.querySelectorAll('link[rel="stylesheet"], style')) doc.head.append(node.cloneNode(true));
  for (const { name, value } of Array.from(document.documentElement.attributes)) doc.documentElement.setAttribute(name, value);
  doc.title = title;
}
