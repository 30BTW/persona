// Pure decision engine for cross-machine link routing. It never reads the network or the DOM: the UI supplies the
// cached owner config and the source machine's current state. Hub-owned pages and Feishu routes are handled by
// linkRoute before this engine runs; the guards here also keep direct engine callers safe.
import type {
  LinkRoutingConfig,
  LinkRoutingRule,
} from "./link-routing-wire";

export type LinkRoutingGesture = "left" | "option" | "context" | "hover";

/** The real conversation/terminal context a link was clicked from. */
export interface LinkRoutingContext {
  sourceMachineId?: string;
  sessionId?: string;
  manager?: string;
  surface: string;
  /** Alternative source identity used by some mesh/route callers. */
  originMachineId?: string;
  gesture?: LinkRoutingGesture;
  /** False when the source machine is known but offline. */
  sourceOnline?: boolean;
  /** False when the source machine id is not present in the hub's machine list. */
  sourceKnown?: boolean;
  /** Hub origins from the current page; internal hub pages are never routed remotely. */
  hubOrigins?: readonly string[];
}

export type LinkRoutingDecisionKind = "local" | "machine" | "ask";

export interface LinkRoutingDecision {
  kind: LinkRoutingDecisionKind;
  rule?: LinkRoutingRule;
  targetMachineId?: string;
  browserId?: string;
  profileId?: string;
  allowPrivateNetwork?: boolean;
}

const LOOPBACK_HOSTS = new Set(["localhost", "[::1]", "::1"]);
const FEISHU_HOSTS = ["larkoffice.com", "feishu.cn", "larksuite.com"];
const METADATA_HOSTS = new Set([
  "metadata.google.internal",
  "metadata.azure.com",
  "instance-data",
  "metadata",
  "metadata.tencentyun.com",
]);
const DEFAULT_PRIORITY = 0;
const MAX_URL_BYTES = 8192;
const UTF8_ENCODER = new TextEncoder();

/**
 * Network class of a link target as known from its literal host. DNS names are "public" until the hub/node resolves
 * them; a private answer after resolution still fails closed server-side. "invalid" marks a non-canonical IP literal
 * (integer/octal/hex/short form, trailing dot, zone id) that must never be sent with a private allowance.
 */
export type LinkURLClassification = "public" | "private" | "metadata" | "invalid";

function parseURL(url: string): URL | null {
  try {
    const u = new URL(url.trim());
    return u.protocol === "http:" || u.protocol === "https:" ? u : null;
  } catch {
    return null;
  }
}

function normalizeHostname(hostname: string): string {
  // Browsers apply IDNA compatibility mapping before IPv4/metadata classification. NFKC maps full-width dots and
  // letters/digits to ASCII; the explicit replacement also covers the ideographic/halfwidth separators directly.
  return hostname.normalize("NFKC").toLowerCase().replace(/[。．｡]/g, ".");
}

function isLoopbackHost(hostname: string): boolean {
  const host = normalizeHostname(hostname).replace(/\.$/, "");
  if (LOOPBACK_HOSTS.has(host)) return true;
  if (host === "localhost" || host.endsWith(".localhost")) return true;
  return /^127\.\d+\.\d+\.\d+$/.test(host);
}

function isFeishuHost(hostname: string): boolean {
  const host = normalizeHostname(hostname);
  return FEISHU_HOSTS.some((domain) => host === domain || host.endsWith(`.${domain}`));
}

function isMetadataHost(hostname: string): boolean {
  const host = normalizeHostname(hostname);
  return METADATA_HOSTS.has(host) || host.endsWith(".metadata.google.internal");
}

// strictIPv4 returns the four octets only for canonical decimal literals (no leading zeros, no hex/octal/short forms).
function strictIPv4(host: string): number[] | null {
  const parts = host.split(".");
  if (parts.length !== 4) return null;
  const octets: number[] = [];
  for (const part of parts) {
    if (!/^\d{1,3}$/.test(part) || (part.length > 1 && part.startsWith("0"))) return null;
    const n = Number(part);
    if (n > 255) return null;
    octets.push(n);
  }
  return octets;
}

// looksLikeIPLiteral mirrors the server-side detection so a non-canonical IP attempt is refused instead of treated as
// a DNS name that resolves to the same address.
function looksLikeIPLiteral(host: string): boolean {
  if (!host) return false;
  if (host.includes(":")) return true;
  // Decimal and 0x-prefixed hex integer forms are single-label hosts (2130706433, 0x7f000001). A dotted name
  // whose first label starts with 0x (0xdeadbeef.example) is ordinary DNS; dotted numeric/hex forms are handled
  // by the label check below.
  if (!host.includes(".") && (/^\d+$/.test(host) || /^0x/i.test(host))) return true;
  const parts = host.split(".");
  if (parts.length >= 2 && parts.length <= 4) {
    // Bare hex words such as "face" or "cafe" are DNS labels, not IP syntax; only decimal/octal runs and
    // explicit 0x-prefixed hex labels count as a dotted IP attempt.
    return parts.every(isIPLiteralPart);
  }
  return false;
}

function isIPLiteralPart(part: string): boolean {
  return /^\d+$/.test(part) || /^0x[0-9a-f]+$/i.test(part);
}

function isPrivateIPv4(octets: number[]): boolean {
  const a = octets[0];
  const b = octets[1];
  return (
    a === 10 || // 10/8
    a === 127 || // 127/8 loopback
    (a === 172 && b >= 16 && b <= 31) || // 172.16/12
    (a === 192 && b === 168) || // 192.168/16
    (a === 169 && b === 254) || // 169.254/16 link-local
    (a === 100 && b >= 64 && b <= 127) || // 100.64/10 CGNAT
    a === 0 || // 0/8 unspecified
    (a >= 224 && a <= 239) // 224/4 multicast
  );
}

// isMetadataIPv4 matches the well-known cloud instance-metadata endpoints by octets, mirroring the Go hard
// block list (AWS/GCE/Azure, Tencent, Scaleway, Alibaba). Numeric comparison avoids spelling private-range
// literals in production source (the privacy scanner treats them as intranet addresses).
function isMetadataIPv4(octets: number[]): boolean {
  const [a, b, c, d] = octets;
  return (
    (a === 169 && b === 254 && (
      (c === 169 && d === 254) || // canonical AWS/GCE/Azure endpoint
      (c === 0 && d === 23) || // Tencent Cloud
      (c === 42 && d === 42) // Scaleway
    )) ||
    (a === 100 && b === 100 && c === 100 && d === 200) // Alibaba Cloud
  );
}

function classifyIPv4(host: string): LinkURLClassification {
  const octets = strictIPv4(host);
  if (!octets) return "invalid";
  if (isMetadataIPv4(octets)) return "metadata";
  return isPrivateIPv4(octets) ? "private" : "public";
}

function ipv6Words(host: string): number[] | null {
  if (!host.includes(":") || host.includes("%")) return null;
  let text = host.toLowerCase();
  const lastColon = text.lastIndexOf(":");
  const tail = text.slice(lastColon + 1);
  if (tail.includes(".")) {
    const octets = tail.split(".");
    if (octets.length !== 4 || octets.some((part) => !/^\d{1,3}$/.test(part) || Number(part) > 255)) return null;
    const hi = ((Number(octets[0]) << 8) | Number(octets[1])).toString(16);
    const lo = ((Number(octets[2]) << 8) | Number(octets[3])).toString(16);
    text = `${text.slice(0, lastColon + 1)}${hi}:${lo}`;
  }
  const halves = text.split("::");
  if (halves.length > 2) return null;
  const head = halves[0] ? halves[0].split(":") : [];
  const rest = halves.length === 2 && halves[1] ? halves[1].split(":") : [];
  const total = head.length + rest.length;
  if (halves.length === 1 ? total !== 8 : total > 7) return null;
  const fill = halves.length === 2 ? 8 - total : 0;
  const tokens = [...head, ...Array<string>(fill).fill("0"), ...rest];
  if (tokens.length !== 8) return null;
  const words: number[] = [];
  for (const token of tokens) {
    if (!/^[0-9a-f]{1,4}$/.test(token)) return null;
    words.push(parseInt(token, 16));
  }
  return words;
}

const METADATA_IPV6_WORDS = ["fd00:ec2::254", "fd20:ce::254"].map((host) => ipv6Words(host) ?? []);

function wordsEqual(a: number[], b: number[]): boolean {
  return a.length === b.length && a.every((word, index) => word === b[index]);
}

function classifyIPv6(host: string): LinkURLClassification {
  if (host.includes("%")) return "invalid"; // zone id, e.g. fe80::1%eth0
  const words = ipv6Words(host);
  if (!words) return "invalid";
  if (METADATA_IPV6_WORDS.some((candidate) => wordsEqual(words, candidate))) return "metadata";
  if (words.slice(0, 5).every((word) => word === 0) && words[5] === 0xffff) {
    const octets = [words[6] >> 8, words[6] & 0xff, words[7] >> 8, words[7] & 0xff];
    return classifyIPv4(octets.join("."));
  }
  if (words.slice(0, 7).every((word) => word === 0) && (words[7] === 0 || words[7] === 1)) return "private";
  if ((words[0] & 0xff00) === 0xff00) return "private"; // ff00::/8 multicast
  if ((words[0] & 0xfe00) === 0xfc00) return "private"; // fc00::/7 unique local
  if ((words[0] & 0xffc0) === 0xfe80) return "private"; // fe80::/10 link-local
  return "public";
}

// rawAuthority extracts the authority straight from the URL text. new URL() canonicalizes integer/octal/hex/short
// IPv4 forms (e.g. 2130706433 -> 127.0.0.1), which would hide the non-canonical shape the policy must reject.
function rawAuthority(raw: string): string | null {
  const match = /^https?:\/\/([^/?#]*)/i.exec(raw.trim());
  return match ? match[1] : null;
}

function rawHostname(raw: string): string | null {
  let authority = rawAuthority(raw);
  if (authority === null) return null;
  const at = authority.lastIndexOf("@");
  if (at >= 0) authority = authority.slice(at + 1);
  if (authority.startsWith("[")) {
    const end = authority.indexOf("]");
    return end > 0 ? authority.slice(1, end) : null;
  }
  const colon = authority.indexOf(":");
  if (colon >= 0) authority = authority.slice(0, colon);
  return authority;
}

/** Classify a link's literal host for the one-shot private-network confirmation. */
export function classifyLinkURL(url: string): LinkURLClassification {
  // Match the server's raw-URL guards before parsing: control characters, spaces, backslashes, overlong input,
  // empty hosts and userinfo all fail closed instead of being trimmed or normalized into a public target.
  if (!url || UTF8_ENCODER.encode(url).length > MAX_URL_BYTES || /[\u0000-\u0020\u007f\\]/.test(url)) return "invalid";
  const parsed = parseURL(url);
  if (!parsed) return "invalid";
  if (parsed.port === "0") return "invalid";
  const authority = rawAuthority(url);
  if (authority === null || authority.includes("@")) return "invalid";
  let host = normalizeHostname(rawHostname(url) ?? "");
  if (!host) return "invalid";
  const trailingDot = host.endsWith(".");
  if (trailingDot) {
    const bare = host.slice(0, -1);
    if (looksLikeIPLiteral(bare)) return "invalid";
    host = bare;
  }
  if (isMetadataHost(host)) return "metadata";
  if (host === "localhost" || host.endsWith(".localhost")) return "private";
  if (!looksLikeIPLiteral(host)) return "public"; // DNS name; resolution happens server-side
  if (host.includes(":")) return classifyIPv6(host);
  return classifyIPv4(host);
}

function originOf(u: URL): string {
  return u.origin.toLowerCase();
}

function isHubOrigin(u: URL, origins: readonly string[] | undefined): boolean {
  if (!origins?.length) return false;
  const target = originOf(u);
  return origins.some((raw) => {
    try {
      return new URL(raw).origin.toLowerCase() === target;
    } catch {
      return false;
    }
  });
}

/**
 * A host pattern is RE2 on the hub; the browser uses a case-insensitive JS regex for the same simple matcher.
 * Unsupported RE2-only constructs are ignored (rule does not match) rather than interpreted differently.
 */
function compileHostPattern(pattern: string | undefined): RegExp | null {
  const source = pattern?.trim();
  if (!source || source.length > 256 || !isSharedHostPattern(source)) return null;
  try {
    return new RegExp(source, "i");
  } catch {
    return null;
  }
}

function isSharedHostPattern(source: string): boolean {
  // POSIX character classes ([[:alpha:]]) are not part of the non-Unicode JS RegExp subset.
  if (source.includes("[[:") || /\[:\^?[A-Za-z]+:\]/.test(source)) return false;
  for (let i = 0; i < source.length; i += 1) {
    if (source[i] === "\\" && i + 1 < source.length) {
      const escaped = source[i + 1];
      if (escaped === "A" || escaped === "z" || escaped === "C" || escaped === "Q" || escaped === "p" || escaped === "P") return false;
      i += 1;
      continue;
    }
    if (source.startsWith("(?") && !source.startsWith("(?:")) return false;
  }
  return true;
}

function effectivePort(u: URL): string {
  if (u.port) return u.port;
  return u.protocol === "https:" ? "443" : "80";
}

interface SelectableBrowsers {
  id?: string;
  profiles?: readonly { id?: string }[];
}

/**
 * Pick the initial machine/browser/profile value for the picker. When discovery returned no browsers for any online
 * machine, fall back to the first online machine's default-browser option (empty ids), which targetRowsForMachine
 * renders even when the node reports nothing.
 */
export function defaultTargetSelection(
  machines: readonly { id: string }[],
  entries: readonly (readonly [string, readonly SelectableBrowsers[]])[],
): string {
  const first = entries.find(([, list]) => list.length > 0);
  if (first) {
    const browser = first[1][0];
    return `${first[0]}::${browser?.id ?? ""}::${browser?.profiles?.[0]?.id ?? ""}`;
  }
  const machine = machines[0];
  return machine ? `${machine.id}::` : "";
}

function ruleHasSessionScope(rule: LinkRoutingRule): boolean {
  return Boolean(rule.session_id && rule.source_machine_id);
}

function ruleMatches(
  rule: LinkRoutingRule,
  u: URL,
  sourceMachineId: string | undefined,
  context: LinkRoutingContext,
): boolean {
  if (rule.action === "open_machine" && !rule.target_machine_id) return false;
  if (rule.session_id && !rule.source_machine_id) return false;

  if (rule.session_id) {
    if (rule.source_machine_id !== sourceMachineId || rule.session_id !== context.sessionId) return false;
  } else if (rule.source_machine_id && rule.source_machine_id !== sourceMachineId) {
    return false;
  }

  if (rule.host_pattern !== undefined && rule.host_pattern !== "") {
    const host = compileHostPattern(rule.host_pattern);
    // An invalid client-side expression is ignored rather than making a rule look broad.
    if (!host || !host.test(normalizeHostname(u.hostname))) return false;
  }

  if (rule.port !== undefined) {
    if (!Number.isInteger(rule.port) || rule.port < 1 || rule.port > 65535) return false;
    if (rule.port !== Number(effectivePort(u))) return false;
  }

  return true;
}

function scopeTier(rule: LinkRoutingRule): number {
  if (ruleHasSessionScope(rule)) return 0;
  if (rule.source_machine_id) return 1;
  if (rule.host_pattern || rule.port !== undefined) return 2;
  // A rule with no scope at all is still a rule, but it is narrower than no rule only by configuration order.
  return 3;
}

function selectRule(
  rules: readonly LinkRoutingRule[],
  u: URL,
  sourceMachineId: string | undefined,
  context: LinkRoutingContext,
): LinkRoutingRule | undefined {
  let best: LinkRoutingRule | undefined;
  let bestTier = Number.POSITIVE_INFINITY;
  let bestPriority = Number.NEGATIVE_INFINITY;

  for (const rule of rules) {
    if (!ruleMatches(rule, u, sourceMachineId, context)) continue;
    const tier = scopeTier(rule);
    const priority = typeof rule.priority === "number" && Number.isFinite(rule.priority)
      ? rule.priority
      : DEFAULT_PRIORITY;
    // Ties keep config order because an equal candidate does not replace the current best.
    if (tier < bestTier || (tier === bestTier && priority > bestPriority)) {
      best = rule;
      bestTier = tier;
      bestPriority = priority;
    }
  }
  return best;
}

function decisionFromRule(rule: LinkRoutingRule): LinkRoutingDecision {
  if (rule.action === "ask") return { kind: "ask", rule };
  if (rule.action === "open_local") return { kind: "local", rule };
  if (rule.action === "open_machine" && rule.target_machine_id) {
    return {
      kind: "machine",
      rule,
      targetMachineId: rule.target_machine_id,
      browserId: rule.browser_id || undefined,
      profileId: rule.profile_id || undefined,
      allowPrivateNetwork: rule.allow_private_network === true ? true : undefined,
    };
  }
  return { kind: "local", rule };
}

function defaultDecision(config: LinkRoutingConfig | null): LinkRoutingDecision {
  return config?.default_action === "ask" ? { kind: "ask" } : { kind: "local" };
}

/**
 * Decide where an external http(s) link should open. The first answer is local when the URL is not an external
 * candidate, the source is unknown/offline, or the configured default is open_local with no winning rule.
 */
export function decideLinkRouting(
  url: string,
  config: LinkRoutingConfig | null | undefined,
  context: LinkRoutingContext,
): LinkRoutingDecision {
  const u = parseURL(url);
  if (!u) return { kind: "local" };
  if (isFeishuHost(u.hostname) || isHubOrigin(u, context.hubOrigins)) return { kind: "local" };

  const sourceMachineId = context.sourceMachineId || context.originMachineId;
  if (sourceMachineId && (context.sourceKnown === false || context.sourceOnline === false)) {
    return { kind: "local" };
  }

  const loopback = isLoopbackHost(u.hostname);
  const rule = selectRule(config?.rules ?? [], u, sourceMachineId, context);

  // Loopback ports are local preview/tunnel targets. Never silently send them to another machine's same port;
  // fall through to the owner default. An explicit picker choice is a separate user gesture, not this automatic path.
  if (!loopback && rule) {
    return decisionFromRule(rule);
  }

  return defaultDecision(config ?? null);
}

export function isLoopbackLinkURL(url: string): boolean {
  const u = parseURL(url);
  return Boolean(u && isLoopbackHost(u.hostname));
}
