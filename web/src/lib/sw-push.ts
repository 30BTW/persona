// What the service worker shows for a Web Push (#7459, docs/web/web.md "Web Push"): the hub's message
// (server/internal/hub/webpush.go webPushMessage), already decrypted by the browser, as one notification. Only sw.ts
// (and tests) import this: a module the page imports too would become a chunk the classic worker can't load
// (docs/lessons/web.md "Service workers and pages must not share modules with runtime values").

/** The hub's message. Every field is optional: a hub may send less, never something the worker must understand. */
export interface PushMessage {
  v?: number;
  /** interaction | reply | done | assistant | alert | test | call (an urgent call ringing, #20818) */
  kind?: string;
  title?: string;
  subtitle?: string;
  body?: string;
  machine_id?: string;
  session_id?: string;
  interaction_id?: string;
  /** A notify API alert's own id. */
  id?: string;
  todo_id?: string;
  /** The app page a click opens (hub assistantwire.PushLinkOK): an app path such as `/reviews/2026-W49` (#19126). */
  link?: string;
  /** Inside the browser's quiet hours: shown without a sound. */
  quiet?: boolean;
  /** Optional authoritative pending "Needs you" count when supplied by the hub. */
  needs?: number;
  /** Optional explicit badge count alias when supplied by the hub. */
  badge?: number;
}

/** What the notification's click reads (sw-click.ts takes `url`); `pushed` tells the page it came by Web Push. */
export interface PushedData {
  url: string;
  pushed: true;
  kind: string;
}

export interface PushedNotification {
  title: string;
  options: { body: string; tag?: string; icon: string; silent: boolean; requireInteraction?: boolean; data: PushedData };
}

const str = (v: unknown) => (typeof v === "string" ? v : "");
const nonNegInt = (v: unknown): number | undefined =>
  typeof v === "number" && Number.isFinite(v) && v >= 0 ? Math.floor(v) : undefined;

/** The message out of whatever the push carried; an empty one for anything that isn't one. */
export function readPushMessage(raw: unknown): PushMessage {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return {};
  const m = raw as Record<string, unknown>;
  const needs = nonNegInt(m.needs);
  const badge = nonNegInt(m.badge);
  return {
    kind: str(m.kind),
    title: str(m.title),
    subtitle: str(m.subtitle),
    body: str(m.body),
    machine_id: str(m.machine_id),
    session_id: str(m.session_id),
    interaction_id: str(m.interaction_id),
    id: str(m.id),
    todo_id: str(m.todo_id),
    link: str(m.link),
    quiet: m.quiet === true,
    ...(needs !== undefined ? { needs } : {}),
    ...(badge !== undefined ? { badge } : {}),
  };
}

/**
 * The tag the page gives the same event (lib/attention-signals.ts notify), so a later one replaces it and the page can
 * take it back once the event is over: `<machine>/<session>#needs` or `#finished`, `card:<id>#needs` for a card of no
 * session, `todo:<id>`, `alert:<id>`. The hub's Topic is made from the same tag (webPushTag).
 */
export function pushTag(m: PushMessage): string | undefined {
  const { kind, machine_id: mid = "", session_id: sid = "", interaction_id: ix = "" } = m;
  if (kind === "interaction" || kind === "reply") {
    if (sid) return `${mid}/${sid}#needs`;
    if (ix) return `card:${ix}#needs`;
  }
  if (kind === "done" && sid) return `${mid}/${sid}#finished`;
  if (kind === "assistant" && m.todo_id) return `todo:${m.todo_id}`;
  if (kind === "test") return "webpush-test";
  if (kind === "call" && m.id) return `call:${m.id}`;
  if (m.id) return `alert:${m.id}`;
  return undefined;
}

const PUSH_LINK_MAX = 200;

function validPushLink(link: string): boolean {
  if (link.length < 2 || link.length > PUSH_LINK_MAX || !/^\/(?!\/)[\w/.~-]+$/.test(link)) return false;
  if (link.includes("//")) return false;
  return !link.split("/").slice(1).some((seg) => seg === "." || seg === "..");
}

/** Where a click opens, under the worker's scope (the app's root): the agent's conversation, the card of no session,
 *  the to-do, or the app. The paths are lib/router.ts routePath's. */
export function pushUrl(m: PushMessage, scope: string): string {
  const enc = encodeURIComponent;
  const root = scope.endsWith("/") ? scope : `${scope}/`;
  const link = m.link ?? "";
  const named = validPushLink(link) ? root + link.slice(1) : "";
  // an urgent call: its conversation, where the page shows the incoming call (views/shell/overlays/IncomingCallHost.tsx)
  if (m.kind === "call" && m.id) return `${named || root}?call=${enc(m.id)}`;
  if (named) return named; // the page it names
  if (m.session_id && m.machine_id) {
    const needsAnswer = m.kind === "interaction" || m.kind === "reply" || (m.kind !== "done" && Boolean(m.interaction_id));
    return `${root}s/${enc(m.machine_id)}/${enc(m.session_id)}${needsAnswer ? "?view=chat" : ""}`;
  }
  if (m.interaction_id) return `${root}requests/${enc(m.interaction_id)}`;
  if (m.todo_id) return `${root}todos/${enc(m.todo_id)}`;
  return root;
}

/** The longest a notification's text gets: the hub shortened it to fit the push; a system notification shows less. */
const BODY_MAX = 400;

/**
 * The notification for a push: the hub's title, and its subtitle (the conversation and the computer) over its body, as
 * a phone shows the three. Always one: a push the worker doesn't show would cost the subscription (Safari revokes it).
 */
export function pushedNotification(raw: unknown, scope: string): PushedNotification {
  const m = readPushMessage(raw);
  const title = m.title || m.subtitle || "Persona";
  const lines = [m.title ? m.subtitle : "", m.body].map((s) => (s ?? "").trim()).filter(Boolean);
  const body = lines.join("\n");
  const root = scope.endsWith("/") ? scope : `${scope}/`;
  return {
    title,
    options: {
      body: body.length > BODY_MAX ? `${body.slice(0, BODY_MAX - 1)}…` : body,
      tag: pushTag(m),
      icon: `${root}app-icon-192.png`,
      silent: m.quiet === true,
      // a ringing call stays until it is handled, where the browser keeps notifications (Chrome, Edge)
      ...(m.kind === "call" ? { requireInteraction: true } : {}),
      data: { url: pushUrl(m, scope), pushed: true, kind: m.kind || "alert" },
    },
  };
}

/** PWA Badging API action decided from a background Web Push payload (#49156). */
export type PushBadgeAction =
  | { kind: "count"; count: number }
  | { kind: "dot" }
  | { kind: "clear" }
  | { kind: "none" };

const DOT_PUSH_KINDS = new Set(["done", "interaction", "reply", "assistant", "alert", "call"]);

/**
 * Decides how a background Web Push should update the installed PWA's Dock/app badge while no active window holds
 * authoritative state. Once the user opens Persona, the foreground runtime reconciles and overrides this badge.
 */
export function pushBadgeUpdate(raw: unknown): PushBadgeAction {
  const m = readPushMessage(raw);
  if (m.kind === "test") return { kind: "none" };
  const explicitCount = m.needs ?? m.badge;
  if (explicitCount !== undefined) {
    if (explicitCount > 0) return { kind: "count", count: explicitCount };
    return m.kind === "done" ? { kind: "dot" } : { kind: "clear" };
  }
  return m.kind && DOT_PUSH_KINDS.has(m.kind) ? { kind: "dot" } : { kind: "none" };
}

export interface WorkerBadgingNavigator {
  setAppBadge?: (contents?: number) => Promise<void> | void;
  clearAppBadge?: () => Promise<void> | void;
}

export interface PushBadgeClients {
  matchAll(o: { type: "window"; includeUncontrolled: boolean }): Promise<Array<{ focused?: boolean; visibilityState?: string; url?: string }>>;
}

function isActiveAppWindow(w: { focused?: boolean; visibilityState?: string; url?: string }): boolean {
  if (!w.focused && w.visibilityState !== "visible") return false;
  try {
    return !/^\/admin(\/|$)/.test(new URL(w.url ?? "/", "http://x").pathname);
  } catch {
    return true;
  }
}

/**
 * Best-effort Badging API update on incoming Web Push: skipped when an active foreground app window already owns the
 * authoritative badge or when the browser does not support Badging API in workers. Never rejects.
 */
export async function applyPushBadge(
  raw: unknown,
  nav: WorkerBadgingNavigator | undefined,
  clients?: PushBadgeClients,
): Promise<boolean> {
  const action = pushBadgeUpdate(raw);
  if (action.kind === "none" || !nav) return false;
  if (clients) {
    const wins = await clients.matchAll({ type: "window", includeUncontrolled: true }).catch(() => []);
    if (wins.some(isActiveAppWindow)) return false;
  }
  try {
    if (action.kind === "clear") {
      if (typeof nav.clearAppBadge !== "function") return false;
      await nav.clearAppBadge();
      return true;
    }
    if (typeof nav.setAppBadge !== "function") return false;
    await (action.kind === "count" ? nav.setAppBadge(action.count) : nav.setAppBadge());
    return true;
  } catch {
    return false;
  }
}
