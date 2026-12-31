import { posix } from "node:path";

export interface HubAddress {
  readonly url: URL;
  /** Path prefix, including a trailing slash; empty at the root. */
  readonly prefix: string;
}

function authorityOf(raw: string): string {
  const match = /^[a-z][a-z\d+.-]*:[/\\]+/i.exec(raw);
  if (!match) return "";
  const rest = raw.slice(match[0].length);
  const end = rest.search(/[/?#\\]/);
  return end === -1 ? rest : rest.slice(0, end);
}

function rawPathOf(raw: string): string {
  const match = /^[a-z][a-z\d+.-]*:[/\\]+/i.exec(raw);
  if (!match) return "";
  const rest = raw.slice(match[0].length);
  const pathStart = rest.search(/[/?#]/);
  if (pathStart === -1 || rest[pathStart] !== "/") return "";
  const pathAndTail = rest.slice(pathStart);
  const tail = pathAndTail.search(/[?#]/);
  return tail === -1 ? pathAndTail : pathAndTail.slice(0, tail);
}

/** The hub address a person entered. Never accepts a credential, fragment, non-network scheme or opaque URL. */
export function parseHubAddress(input: string): HubAddress {
  const trimmed = input.trim();
  if (!trimmed || trimmed.length > 2048 || /[\u0000- \u007f\\]/.test(trimmed)) throw new Error("Enter the hub's web address.");
  if (trimmed.includes("#")) throw new Error("The hub address cannot contain credentials or a fragment.");
  const hasScheme = /^[a-z][a-z\d+.-]*:\/\//i.test(trimmed)
    || (/^[a-z][a-z\d+.-]*:/i.test(trimmed) && !/^[a-z][a-z\d.-]*:\d{1,5}(?:[/?#]|$)/i.test(trimmed));
  const withScheme = hasScheme ? trimmed : `https://${trimmed}`;
  if (authorityOf(withScheme).includes("@")) throw new Error("The hub address cannot contain credentials or a fragment.");
  const rawPath = rawPathOf(withScheme);
  if (rawPath && !hasSafeHubPrefix(rawPath)) throw new Error("Enter the hub's web address.");
  const url = new URL(withScheme);
  if (url.protocol !== "https:" && url.protocol !== "http:") throw new Error("The hub address must use HTTP or HTTPS.");
  if (!url.hostname || url.username || url.password || url.hash) throw new Error("The hub address cannot contain credentials or a fragment.");
  if (url.port === "0") throw new Error("Enter the hub's web address.");
  url.pathname = `${url.pathname.replace(/\/+$/, "")}/`;
  url.search = "";
  const hub: HubAddress = { url, prefix: url.pathname === "/" ? "" : url.pathname };
  if (!hasSafeHubPrefix(hub.prefix) || !inHub(hub, hub.url)) throw new Error("Enter the hub's web address.");
  return hub;
}

const MAX_PATH_DECODE_PASSES = 8;
const PERCENT_ESCAPE_RUN = /(?:%[0-9a-fA-F]{2})+/g;
const ROUTE_CONFINEMENT_PREFIX = "/_persona_route/";

function hasSafeHubPrefix(prefix: string): boolean {
  if (prefix === "") return true;
  let current = prefix;
  if (current.includes("\0") || current.includes("\\")) return false;
  for (let pass = 0; pass < MAX_PATH_DECODE_PASSES; pass++) {
    if (current.split("/").some(seg => seg === "." || seg === "..")) return false;
    const next = decodePathStep(current, pass === 0);
    if (next === undefined || next.includes("\0") || next.includes("\\")) return false;
    if (next === current) return true;
    current = next;
  }
  return decodePathStep(current, false) === current
    && !current.split("/").some(seg => seg === "." || seg === "..");
}

function pathStaysWithinPrefix(candidatePath: string, prefix: string): boolean {
  let current = candidatePath;
  let curPrefix = prefix;
  if (current.includes("\0") || curPrefix.includes("\0")) return false;
  if (!matchesHubPrefix(current, curPrefix)) return false;

  const rawPrefix = normalizeHubPrefix(curPrefix);
  if (!rawPrefix || !matchesHubPrefix(normalizeHubPath(current), rawPrefix)) return false;

  let stabilized = false;
  for (let pass = 0; pass < MAX_PATH_DECODE_PASSES; pass++) {
    const strict = pass === 0;
    const next = decodePathStep(current, strict);
    const nextPrefix = decodePathStep(curPrefix, strict);
    if (next === undefined || nextPrefix === undefined || next.includes("\0") || nextPrefix.includes("\0")) {
      return false;
    }
    if (next === current && nextPrefix === curPrefix) {
      stabilized = true;
      break;
    }
    current = next;
    curPrefix = nextPrefix;
    const normalizedPrefix = normalizeHubPrefix(curPrefix);
    if (!normalizedPrefix || !matchesHubPrefix(normalizeHubPath(current), normalizedPrefix)) {
      return false;
    }
  }
  return stabilized || (decodePathStep(current, false) === current && decodePathStep(curPrefix, false) === curPrefix);
}

function normalizeHubPath(pathname: string): string {
  const slashed = pathname.replace(/\\/g, "/");
  const normalized = posix.normalize(slashed.startsWith("/") ? slashed : `/${slashed}`);
  return normalized.startsWith("/") ? normalized : `/${normalized}`;
}

function normalizeHubPrefix(prefix: string): string | undefined {
  const normalized = normalizeHubPath(prefix);
  const withTrailingSlash = normalized.endsWith("/") ? normalized : `${normalized}/`;
  return withTrailingSlash === "/" ? undefined : withTrailingSlash;
}

function matchesHubPrefix(pathname: string, prefix: string): boolean {
  if (!prefix.endsWith("/") || prefix === "/") return false;
  return pathname.startsWith(prefix) || pathname === prefix.slice(0, -1);
}

function decodePathStep(value: string, strict: boolean): string | undefined {
  if (!value.includes("%")) return value;
  if (strict) {
    try { return decodeURIComponent(value); } catch { return undefined; }
  }
  try {
    return value.replace(PERCENT_ESCAPE_RUN, match => decodeURIComponent(match));
  } catch {
    return undefined;
  }
}

/** A page of the configured hub, including when a reverse proxy mounts it below the origin root. */
export function inHub(hub: HubAddress, candidate: string | URL): boolean {
  let url: URL;
  try { url = typeof candidate === "string" ? new URL(candidate) : candidate; } catch { return false; }
  if (url.username || url.password || url.origin !== hub.url.origin) return false;
  if (hub.prefix === "") return url.pathname.startsWith(hub.url.pathname);
  return pathStaysWithinPrefix(url.pathname, hub.prefix);
}

// display-capture: the page's screen share (display-capture.ts, #21411), the hub's top document only
const HUB_MAIN_FRAME_PERMISSIONS = new Set(["media", "local-fonts", "display-capture", "clipboard-sanitized-write"]);

/** Hub session permissions: notifications resolve for the web preference (OS notifications come from Electron),
 *  while device access, local fonts and async clipboard writes are limited to the configured hub's main document. */
export function allowHubPermission(
  hub: HubAddress | undefined,
  permission: string,
  mainFrame: boolean,
  requestingURL: string | undefined,
): boolean {
  if (permission === "notifications") return true;
  if (!HUB_MAIN_FRAME_PERMISSIONS.has(permission)) return false;
  return !!hub && mainFrame && !!requestingURL && inHub(hub, requestingURL);
}

/** An external link is opened only by the system browser, never given a new Electron window. */
export function externalBrowserURL(candidate: string): string | undefined {
  try {
    const trimmed = candidate.trim();
    if (!trimmed || /[\u0000-\u001f\u007f]/.test(trimmed)) return undefined;
    if (/^[a-z][a-z\d+.-]*:[/\\]*\\/i.test(trimmed)) return undefined;
    if (authorityOf(trimmed).includes("@")) return undefined;
    const url = new URL(trimmed);
    return (url.protocol === "https:" || url.protocol === "http:") && !url.username && !url.password && url.port !== "0" ? url.href : undefined;
  } catch { return undefined; }
}

export interface DesktopDeepLink {
  readonly kind: "open" | "pair-link" | "pair-app";
  readonly url: string;
  readonly route?: string;
}

/** The query keys a page of the route table reads (docs/protocol/deep-links.md); an app link's others (`hub`, and
 *  anything that would act, such as a token) are not handed on. */
const ROUTE_KEYS = new Set(["at", "view", "work", "machine", "manager", "id", "mode", "date", "range", "tab", "purpose", "channel", "extension", "connector", "plugin", "state"]);

/** A route to hand to the web app: one leading "/", never "//", no backslash or control character, staying on the hub. */
function safeRoute(route: string): boolean {
  if (!route.startsWith("/") || route.startsWith("//") || route.includes("\\") || /[\u0000-\u001f\u007f]/.test(route)) return false;
  try {
    if (new URL(route, "https://desktop.invalid/").origin !== "https://desktop.invalid") return false;
    const pathEnd = route.search(/[?#]/);
    const rawPath = pathEnd === -1 ? route : route.slice(0, pathEnd);
    return pathStaysWithinPrefix(`/_persona_route${rawPath}`, ROUTE_CONFINEMENT_PREFIX);
  } catch { return false; }
}

/** The pages whose message box a link's `text` fills (docs/protocol/deep-links.md, "Prefilled text"): Persona's main
 *  conversation, a new one and one by id. The web app applies it (bounded, never sent); elsewhere it is dropped. */
const PREFILL_PAGE = /^\/persona(?:\/[^/]+)?$/;

/** A ceiling on what is handed on at all; the web app's own limit (LINK_TEXT_MAX) is lower and says when it is passed. */
export const LINK_TEXT_CARRY_MAX = 8192;

/** A ceiling on a shared template parameter handed to Settings for preview (never applied automatically). */
export const TEMPLATE_CARRY_MAX = 32768;

function linkText(path: string, value: string): boolean {
  if (value.length > LINK_TEXT_CARRY_MAX || !PREFILL_PAGE.test(path)) return false;
  const slash = path.indexOf("/", 1);
  if (slash === -1) return true;
  const rawSegment = path.slice(slash + 1);
  if (!validSegment(rawSegment)) return false;
  let current = rawSegment;
  for (let pass = 0; pass < MAX_PATH_DECODE_PASSES; pass++) {
    const next = decodePathStep(current, pass === 0);
    if (next === undefined || !validSegment(next)) return false;
    if (next === current) return true;
    current = next;
  }
  return decodePathStep(current, false) === current && validSegment(current);
}

function linkTemplate(path: string, value: string): boolean {
  return (path === "/settings" || path === "/settings/") && value.length <= TEMPLATE_CARRY_MAX;
}

/** The path with only the query keys a page reads, or undefined when it is no route to hand on. */
function pageRoute(path: string, query: URLSearchParams): string | undefined {
  const kept = new URLSearchParams();
  for (const [key, value] of query) {
    if (!value) continue;
    if (
      ROUTE_KEYS.has(key)
      || (key === "text" && !kept.has("text") && linkText(path, value))
      || (key === "template" && !kept.has("template") && linkTemplate(path, value))
    ) kept.append(key, value);
  }
  const route = path + (kept.size ? `?${kept}` : "");
  return safeRoute(route) ? route : undefined;
}

function validSegment(value: string | null): value is string {
  return !!value && value.trim() !== "" && value !== "." && value !== ".." && !/[\u0000-\u001f\u007f\\/]/.test(value);
}

/** Deep links are data, never automatic pairing or navigation to an arbitrary web origin. A page link is
 *  persona://open<path> (the route table's app link: the hub's web path after persona://open) or the first form,
 *  persona://open?route=<path>; the web app in the window opens the path (and refuses what is no page of it). */
export function parseDeepLink(raw: string): DesktopDeepLink | undefined {
  if (!raw || /[\u0000-\u001f\u007f\s#]/.test(raw)) return undefined;
  const authority = authorityOf(raw);
  if (authority.includes("@") || authority.includes(":")) return undefined;
  let url: URL;
  try { url = new URL(raw); } catch { return undefined; }
  if (url.protocol !== "persona:" && url.protocol !== "jarvis:") return undefined;
  if (url.username || url.password || url.port || url.hash) return undefined;
  const host = url.host.toLowerCase();
  if (host === "link") return (!url.pathname || url.pathname === "/") && url.search ? { kind: "pair-link", url: raw } : undefined;
  if (host === "pair") return (!url.pathname || url.pathname === "/") && url.search ? { kind: "pair-app", url: raw } : undefined;
  if (host === "template") {
    if (url.pathname && url.pathname !== "/") return undefined;
    const tpl = url.searchParams.get("template");
    if (!tpl || tpl.length > TEMPLATE_CARRY_MAX) return undefined;
    const route = pageRoute("/settings", new URLSearchParams({ tab: "general", template: tpl }));
    return route ? { kind: "open", url: raw, route } : undefined;
  }
  if (host !== "open") return undefined;
  const rawPath = rawPathOf(raw);
  if (rawPath && !safeRoute(rawPath)) return undefined;
  if (url.pathname && url.pathname !== "/") {
    const route = pageRoute(url.pathname, url.searchParams);
    return route ? { kind: "open", url: raw, route } : undefined;
  }
  if (url.searchParams.has("route")) {
    if (url.searchParams.size !== 1) return undefined;
    // The first form carries a whole path with its query: the same keys go on as from the path form, so no `add=1`
    // or token gets through it either (#10281). Its fragment is ignored, as the web's reading of it does.
    const carried = url.searchParams.get("route");
    if (!carried || !safeRoute(carried)) return undefined;
    const inner = new URL(carried, "https://desktop.invalid/");
    const route = pageRoute(inner.pathname, inner.searchParams);
    return route ? { kind: "open", url: raw, route } : undefined;
  }
  const machine = url.searchParams.get("machine");
  const session = url.searchParams.get("session");
  if (machine !== null || session !== null) {
    if (!validSegment(machine) || !validSegment(session)) return undefined;
    const rest = new URLSearchParams(url.searchParams);
    rest.delete("machine");
    rest.delete("session");
    const route = pageRoute(`/s/${encodeURIComponent(machine)}/${encodeURIComponent(session)}`, rest);
    return route ? { kind: "open", url: raw, route } : undefined;
  }
  if (url.pathname === "/") {
    const route = pageRoute("/", url.searchParams);
    return route ? { kind: "open", url: raw, route } : undefined;
  }
  return undefined;
}

export function hubRoute(hub: HubAddress, route: string): string {
  const normalized = route.startsWith("/") ? route : `/${route}`;
  if (!safeRoute(normalized)) throw new Error("Unsafe hub route.");
  const inner = new URL(normalized, "https://desktop.invalid/");
  const target = new URL(hub.url);
  target.pathname = `${target.pathname}${inner.pathname.replace(/^\/+/, "")}`;
  target.search = inner.search;
  target.hash = inner.hash;
  if (!inHub(hub, target)) throw new Error("Unsafe hub route.");
  return target.href;
}
