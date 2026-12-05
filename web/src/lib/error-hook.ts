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
