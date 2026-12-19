// What the Sentry SDK sends, cut to code-chosen words before it leaves (docs/web/web.md "Sentry SDK"): errors, spans and
// breadcrumbs keep no text the user wrote or sees, no element selector, no URL but a route template, no host, query,
// fragment, user, IP or user agent. The rules of lib/error-reports.ts and lib/rum/ apply: an API path is its pattern
// (`:id` for every segment that is not one of the API's words), a page is its type, a control its listed
// `data-testid`'s operation or its region. The Persona server forwards what is left as it is; the backend scrubs again.
import type { Breadcrumb, BreadcrumbHint, BrowserOptions, ErrorEvent } from "@sentry/react";

/** A span as the SDK streams it (the argument of beforeSendSpan). */
export type StreamedSpan = Parameters<NonNullable<BrowserOptions["beforeSendSpan"]>>[0];

export interface Scrubbers {
  /** An API path as a pattern (lib/error-reports.ts pathPattern). */
  pathPattern(path: string): string;
  /** Free text with every URL cut to its path, queries, fragments and e-mail addresses out (lib/error-reports.ts). */
  scrubText(text: string): string;
  /** A page's type from its URL (lib/rum/names.ts pageType of its route). */
  page(url: string): string;
  /** A control by its listed data-testid's operation or its region (lib/rum/names.ts). */
  control(el: Element): string;
  /** The page's origin and the path the app is served under. */
  origin: string;
  base: string;
}

/** A URL the SDK recorded, as it may leave: the app's API under its pattern (`/api/v1/sessions/:id/:id/messages`), the
 *  app's own script files by their path, any other path of the app's origin by its pattern, and `other` for anything
 *  on another origin. Never a host, a query or a fragment. */
export function urlTemplate(raw: string, s: Scrubbers): string {
  let u: URL;
  try {
    u = new URL(raw, s.origin);
  } catch {
    return "other";
  }
  if (u.origin !== s.origin) return "other";
  let path = u.pathname;
  if (s.base && (path === s.base || path.startsWith(s.base + "/"))) path = path.slice(s.base.length) || "/";
  if (path === "/api/v1" || path.startsWith("/api/v1/")) return "/api/v1" + s.pathPattern(path).replace(/^\/$/, "");
  if (/^\/assets\/[A-Za-z0-9_.-]+$/.test(path)) return path;
  return s.pathPattern(path);
}

/** A stack frame's file as it may leave: the app's own scripts as `app:///assets/<file>` (the path the uploaded source
 *  maps are found by), anything else `other`. */
export function frameFile(raw: string | undefined, s: Scrubbers): string | undefined {
  if (!raw) return raw;
  try {
    const u = new URL(raw, s.origin);
    let path = u.pathname;
    if (s.base && path.startsWith(s.base + "/")) path = path.slice(s.base.length);
    if (u.origin === s.origin && /^\/assets\/[A-Za-z0-9_.-]+$/.test(path)) return `app://${path}`;
  } catch {
    // "<anonymous>", "native"
  }
  return "other";
}

/** The breadcrumb categories that may leave, and what of them. */
const OWN_REPORTS = /\/api\/v1\/(?:telemetry\/|error-reports)/;

/** A breadcrumb as it may be kept (beforeBreadcrumb): a click or a key press names its control, a request its method,
 *  pattern and status, a navigation the pages' types; console output and the page's own reports are dropped, and any
 *  other breadcrumb keeps only its category, level and scrubbed message. */
export function scrubBreadcrumb(crumb: Breadcrumb, hint: BreadcrumbHint | undefined, s: Scrubbers): Breadcrumb | null {
  const base: Breadcrumb = { type: crumb.type, category: crumb.category, level: crumb.level, timestamp: crumb.timestamp };
  switch (crumb.category) {
    case "console":
      return null;
    case "ui.click":
    case "ui.input": {
      const target = (hint?.event as Event | undefined)?.target;
      return { ...base, message: target instanceof Element ? s.control(target) : "other" };
    }
    case "fetch":
    case "xhr": {
      const data = crumb.data ?? {};
      const url = typeof data.url === "string" ? data.url : "";
      if (OWN_REPORTS.test(url)) return null;
      const out: Record<string, unknown> = { url: urlTemplate(url, s) };
      if (typeof data.method === "string") out.method = data.method.toUpperCase();
      if (typeof data.status_code === "number") out.status_code = data.status_code;
      return { ...base, data: out };
    }
    case "navigation": {
      const data = crumb.data ?? {};
      const out: Record<string, unknown> = {};
      if (typeof data.from === "string") out.from = s.page(data.from);
      if (typeof data.to === "string") out.to = s.page(data.to);
      return { ...base, data: out };
    }
  }
  return typeof crumb.message === "string" ? { ...base, message: s.scrubText(crumb.message) } : base;
}

/** An error event as it may leave (beforeSend): no user, server name, extra data or request but its URL's template;
 *  messages scrubbed; frames by the app's own file paths; the page's breadcrumbs as beforeBreadcrumb kept them. */
export function scrubEvent(event: ErrorEvent, s: Scrubbers): ErrorEvent {
  delete event.user;
  delete event.server_name;
  delete event.extra;
  delete event.modules;
  event.request = event.request?.url ? { url: urlTemplate(event.request.url, s) } : undefined;
  if (event.message) event.message = s.scrubText(event.message);
  if (event.transaction) event.transaction = s.scrubText(event.transaction);
  for (const ex of event.exception?.values ?? []) {
    if (ex.value) ex.value = s.scrubText(ex.value);
    for (const f of ex.stacktrace?.frames ?? []) {
      f.filename = frameFile(f.filename, s);
      f.abs_path = frameFile(f.abs_path, s);
      delete f.vars;
      delete f.pre_context;
      delete f.context_line;
      delete f.post_context;
    }
  }
  const contexts = event.contexts;
  if (contexts) {
    for (const name of Object.keys(contexts)) if (!KEPT_CONTEXTS.has(name)) delete contexts[name];
    const react = contexts.react as { componentStack?: unknown } | undefined;
    if (react && typeof react.componentStack === "string") react.componentStack = s.scrubText(react.componentStack);
  }
  return event;
}

const KEPT_CONTEXTS = new Set(["trace", "react", "os", "browser", "runtime"]);

/** Span attributes that never leave: who and where the user is, an element's selector, the server's address. */
const DROPPED_ATTRIBUTE = /^(?:user\.|client\.|http\.user_agent$|user_agent\.|browser\.script\.invoker$|url\.(?:query|fragment|domain|port|scheme)$|http\.(?:query|fragment|host|flavor)$|server\.(?:address|port)$|net\.|network\.peer|sentry\.replay_id$)/;
/** Span attributes that are URLs: they leave as their template. */
const URL_ATTRIBUTE = /^(?:url\.full|url\.path|url|http\.url|http\.target|browser\.script\.source_url|url\.template)$/;

/** A span as it may leave (beforeSendSpan): a request is its method and its URL's template, an interaction its kind
 *  (never the element), a resource its file's template, a page load or navigation the page's type; attributes that say
 *  who or where the user is go, URLs become their templates and any other text is scrubbed. */
export function scrubSpan(span: StreamedSpan, s: Scrubbers): StreamedSpan {
  const attrs = span.attributes as Record<string, unknown>;
  const text = (key: string) => (typeof attrs[key] === "string" ? (attrs[key] as string) : "");
  const op = text("sentry.op");
  const [nameMethod = "", ...nameUrl] = span.name.split(" ");
  const method = (text("http.request.method") || text("http.method") || nameMethod).toUpperCase();
  const url = text("url.full") || text("http.url") || nameUrl.join(" ");
  for (const key of Object.keys(attrs)) {
    const v = attrs[key];
    if (DROPPED_ATTRIBUTE.test(key)) delete attrs[key];
    else if (typeof v === "string") attrs[key] = URL_ATTRIBUTE.test(key) ? urlTemplate(v, s) : hostless(s.scrubText(v), s);
  }
  if (op === "http.client") span.name = `${method} ${urlTemplate(url, s)}`;
  else if (op === "pageload" || op === "navigation") span.name = PAGE.test(span.name) ? span.name : s.page(span.name);
  else if (op.startsWith("ui.interaction") || op.startsWith("ui.action")) span.name = op;
  else if (op.startsWith("resource.")) span.name = urlTemplate(url || span.name, s);
  else span.name = hostless(s.scrubText(span.name), s);
  // a segment is named as its root span now is (the SDK names a request's by its method and the server's host)
  if (span.is_segment && "sentry.segment.name" in attrs) attrs["sentry.segment.name"] = span.name;
  return span;
}

/** text without the page's own host or any IPv4 address in it. */
function hostless(text: string, s: Scrubbers): string {
  let host = "";
  let hostname = "";
  try {
    ({ host, hostname } = new URL(s.origin));
  } catch {
    // no origin: only addresses go
  }
  for (const h of [host, hostname]) if (h) text = text.split(h).join("<host>");
  return text.replace(/\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b/g, "<host>");
}

/** A page's type as lib/rum/names.ts names it ("assistant", "session.chat", "settings/labs"). */
const PAGE = /^[a-z][a-z0-9-]*(?:[./][a-z0-9-]+)?$/;
