// What the page tells the error reporter (lib/error-reports.ts) as it goes: the pages shown, the requests that failed,
// what an error boundary caught. Kept apart from the reporter so the first screen carries these few lines, not the
// reporter (#23420). While the app mounts and the reporter loads, only errors are buffered in memory.

/** The reporter's side of these calls (lib/error-reports.ts). */
export interface ErrorSink {
  navigation(name: string): void;
  request(method: string, path: string, status: number): void;
  boundary(error: unknown, boundary: string, chunk: boolean, componentStack?: string | null): void;
  error(error: unknown, mechanism?: string): void;
}

let sink: ErrorSink | null = null;
const MAX_EARLY_ERRORS = 20;
let pending: ((sink: ErrorSink) => void)[] | undefined;
let stopEarlyListeners: (() => void) | undefined;

/** The reporter is ready to accept the errors captured during startup. */
export function setErrorSink(s: ErrorSink | null) {
  const buffered = pending;
  discardEarlyErrors();
  sink = s;
  if (s) buffered?.forEach((report) => report(s));
}

export function bufferEarlyErrors() {
  if (sink || pending) return;
  pending = [];
  stopEarlyListeners = listenForWindowErrors();
}

export function discardEarlyErrors() {
  pending = undefined;
  stopEarlyListeners?.();
  stopEarlyListeners = undefined;
}

function buffer(report: (sink: ErrorSink) => void) {
  if (pending && pending.length < MAX_EARLY_ERRORS) pending.push(report);
}

/** Shared by the temporary and permanent listeners so they capture the same errors. */
export function listenForWindowErrors() {
  const onError = (e: ErrorEvent) => {
    // "Script error." with no error: another origin's script, nothing to say.
    if (!e.error && /^Script error\.?$/.test(e.message ?? "")) return;
    reportError(e.error ?? { name: "Error", message: e.message ?? "", stack: e.filename ? `@${e.filename}:${e.lineno}:${e.colno}` : undefined }, "onerror");
  };
  const onRejection = (e: PromiseRejectionEvent) => {
    const r = e.reason;
    if (r instanceof DOMException && r.name === "AbortError") return;
    reportError(r, "unhandledrejection");
  };
  window.addEventListener("error", onError);
  window.addEventListener("unhandledrejection", onRejection);
  return () => {
    window.removeEventListener("error", onError);
    window.removeEventListener("unhandledrejection", onRejection);
  };
}

/** Breadcrumb: the page shown (a route's name, never its ids or query). */
export function navigationCrumb(name: string) {
  sink?.navigation(name);
}

/** Breadcrumb: a request to the hub failed (status 0: it did not get there). */
export function requestCrumb(method: string, path: string, status: number) {
  sink?.request(method, path, status);
}

/** A URL (or a path) cut to its path: no scheme, host, query or fragment. Anything that isn't one stays as it is. */
export function urlPath(raw: string): string {
  const s = raw.trim();
  const m = /^[a-z][a-z0-9+.-]*:\/\/[^/?#\s]*([^?#\s]*)/i.exec(s);
  if (m) return m[1] || "/";
  return s.replace(/[?#].*$/s, "");
}

// The words of the hub's API paths; any other segment (a machine, session, item id, a name) becomes `:id`.
const API_WORDS = new Set(
  ("accounts agents archive assistant attach auth auto-upgrade before bind binding blob blocked botmux bots browser bulk catalog " +
    "channels chats check claude-dirs close code comments computer config connectors contributions conversations convert create " +
    "current data days decisions deploy diff dirs discover dismiss doc doctor documents done draft enabled engine error-reports " +
    "events extensions file files find fix flags fork fresh fs full git health herdr history hub image import inbox info install " +
    "interactions interrupt items kb kb-search lark launchers log login logout looks machines mail managers markets memory messages " +
    "metrics missing model-config modes moments move mutes notify oauth owner pair pair-codes panes people personas pinned pins posts " +
    "prefs prepare presets preview providers purposes queue quick quota raw reactions read reconnect refresh reject rename replies " +
    "reply resolve restore retry rewind route run runs screen secrets seen send sessions settings show skills spaces split start " +
    "status step suggestion tabs task-plans tasks thread thumb today todos token tokens translate trash tree triage ui unarchive " +
    "update upgrade upgrades usage windows workspace-board workspaces worktree").split(" "),
);

/** The media type of a Content-Type header without parameters (charset, boundary), lower-cased. */
export function contentTypeEssence(value: string | null | undefined): string {
  const essence = (value ?? "").split(";", 1)[0]?.trim().toLowerCase() ?? "";
  return /^[a-z0-9!#$&^_.+-]+\/[a-z0-9!#$&^_.+-]+$/.test(essence) ? essence : "";
}

/** An API path as a pattern: no query, every segment that isn't one of the API's own words `:id`. */
export function pathPattern(path: string): string {
  const p = urlPath(path).replace(/^\/api\/v1(?=\/|$)/, "");
  return p.split("/").map((seg) => (seg === "" || API_WORDS.has(seg) ? seg : ":id")).join("/") || "/";
}

/** What an error boundary caught, with its component stack. A chunk that would not load (a redeployed hub) is a
 *  warning, a render crash fatal. */
export function reportBoundary(error: unknown, boundary: string, chunk: boolean, componentStack?: string | null) {
  if (sink) sink.boundary(error, boundary, chunk, componentStack);
  else buffer((s) => s.boundary(error, boundary, chunk, componentStack));
}

export function reportError(error: unknown, mechanism?: string) {
  if (sink) sink.error(error, mechanism);
  else buffer((s) => s.error(error, mechanism));
}
