// What the page tells the error reporter (lib/error-reports.ts) as it goes: the pages shown, the requests that failed,
// what an error boundary caught. Kept apart from the reporter so the first screen carries these few lines, not the
// reporter (#23420): the reporter loads with lib/error-reports-start.ts and registers itself here. Until it has, and
// whenever reporting is off, these do nothing, as the reporter's own calls did before it started.

/** The reporter's side of these calls (lib/error-reports.ts). */
export interface ErrorSink {
  navigation(name: string): void;
  request(method: string, path: string, status: number): void;
  boundary(error: unknown, boundary: string, chunk: boolean, componentStack?: string | null): void;
  error(error: unknown, mechanism?: string): void;
}

let sink: ErrorSink | null = null;

/** Called once by lib/error-reports.ts when it loads. */
export function setErrorSink(s: ErrorSink | null) {
  sink = s;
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
  sink?.boundary(error, boundary, chunk, componentStack);
}

export function reportError(error: unknown, mechanism?: string) {
  sink?.error(error, mechanism);
}
