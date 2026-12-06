import { request as httpRequest } from "node:http";
import { request as httpsRequest } from "node:https";
import type { TLSSocket } from "node:tls";
import { MAX_ALT_CANDIDATES, MAX_VIA_CANDIDATES, usesViaPairing, validateCandidateURL } from "./connect-input.js";
import type { HubConnectInput, ParseConnectOptions } from "./connect-input.js";
import { allowPinnedSessionRequest, isValidPin, verifyPinnedCertificate } from "./tls-pin.js";
import type { HubPin } from "./tls-pin.js";
import { parseHubAddress } from "./urls.js";
import type { HubAddress } from "./urls.js";

/** Timeout for each concurrent `GET /api/v1/health` probe (docs/protocol/multi-hub.md). */
export const PROBE_TIMEOUT_MS = 3_000;
/** Grace window to prefer the primary hub (or an earlier address) when a member responds first. */
export const CENTER_GRACE_MS = 1_500;
/** Interval for checking whether the primary hub has recovered while connected through a member. */
export const CENTER_RECHECK_MS = 5 * 60 * 1_000;
/** Minimum interval between automatic active-failure failover probes. */
export const FAILOVER_COOLDOWN_MS = 10_000;
/** Maximum bytes accepted from unauthenticated `GET /api/v1/health`. */
export const MAX_HEALTH_BYTES = 64 * 1024;

export interface SavedHubRoute {
  readonly primary: string;
  readonly hubId?: string;
  readonly alt?: readonly string[];
  readonly via?: readonly string[];
}

export interface RouteCandidate {
  readonly hub: HubAddress;
  readonly center: boolean;
  /** Address rank within center candidates: 0 for primary `url`, 1..N for `alt`; 0 for `via` members. */
  readonly address: number;
  readonly hubId?: string;
  /** Accept a member whose `/api/v1/health` reports `center.hub_id == hubId` (#19592). */
  readonly allowCenter: boolean;
  /** SPKI pin for direct-TLS center endpoints; never set on `via` member candidates. */
  readonly pin?: HubPin;
}

export interface HealthIdentity {
  readonly hubId?: string;
  readonly hubName?: string;
  readonly centerHubId?: string;
}

export type ProbeOutcome = "answers" | "not_your_hub" | "unreachable" | "tls_error";

export interface ProbeResult {
  readonly outcome: ProbeOutcome;
  readonly identity?: HealthIdentity;
  readonly error?: unknown;
}

export interface TriedCandidate {
  readonly candidate: RouteCandidate;
  readonly outcome: ProbeOutcome;
  readonly identity?: HealthIdentity;
  readonly error?: unknown;
}

export interface RaceResult {
  readonly winner?: RouteCandidate;
  readonly identity?: HealthIdentity;
  readonly tried: readonly TriedCandidate[];
}

export type CandidateInspector = (candidate: RouteCandidate, signal: AbortSignal) => Promise<ProbeResult>;

function nonEmptyString(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  return trimmed || undefined;
}

function compareRank(a: RouteCandidate, b: RouteCandidate): number {
  const ac = a.center ? 0 : 1;
  const bc = b.center ? 0 : 1;
  if (ac !== bc) return ac - bc;
  return a.address - b.address;
}

function derToPem(raw: Buffer): string {
  const b64 = raw.toString("base64").match(/.{1,64}/g)?.join("\n") ?? "";
  return `-----BEGIN CERTIFICATE-----\n${b64}\n-----END CERTIFICATE-----\n`;
}

function isTLSError(error: unknown): boolean {
  if (!error || typeof error !== "object") return false;
  const code = String((error as { code?: unknown }).code ?? "");
  const message = String((error as { message?: unknown }).message ?? "");
  const haystack = `${code} ${message}`;
  return /ERR_CERT_|ERR_SSL_|ERR_TLS_|DEPTH_ZERO_SELF_SIGNED_CERT|SELF_SIGNED_CERT_IN_CHAIN|UNABLE_TO_VERIFY_LEAF_SIGNATURE|CERT_HAS_EXPIRED|CERT_NOT_YET_VALID|HOSTNAME_MISMATCH|ERR_TLS_CERT_ALTNAME_INVALID/.test(haystack);
}

/** Pure classification of one `GET /api/v1/health` HTTP response against an optional expected `hub_id`
 *  (and `center.hub_id` on a member hub when `allowCenter` is true), matching iOS `HubRoute.healthOutcome`. */
export function classifyHealthResponse(
  status: number,
  body: string,
  expectedHubId?: string,
  allowCenter = false,
): ProbeResult {
  if (status !== 200) return { outcome: "unreachable" };
  let decoded: unknown;
  try { decoded = JSON.parse(body); } catch { return { outcome: "unreachable" }; }
  if (!decoded || typeof decoded !== "object" || Array.isArray(decoded)) {
    return { outcome: "unreachable" };
  }
  const obj = decoded as Record<string, unknown>;
  const gotHubId = nonEmptyString(obj.hub_id);
  const gotHubName = nonEmptyString(obj.hub_name);
  const centerObj = obj.center && typeof obj.center === "object" && !Array.isArray(obj.center)
    ? obj.center as Record<string, unknown>
    : undefined;
  const gotCenterHubId = nonEmptyString(centerObj?.hub_id);

  const identity: HealthIdentity = {
    ...(gotHubId ? { hubId: gotHubId } : {}),
    ...(gotHubName ? { hubName: gotHubName } : {}),
    ...(gotCenterHubId ? { centerHubId: gotCenterHubId } : {}),
  };

  const want = nonEmptyString(expectedHubId);
  if (want) {
    const matchesHub = gotHubId === want;
    const matchesCenter = allowCenter && gotCenterHubId === want;
    if (!matchesHub && !matchesCenter) {
      if (gotHubId || (allowCenter && gotCenterHubId)) {
        return { outcome: "not_your_hub", identity };
      }
      return { outcome: "unreachable", identity };
    }
  }
  return { outcome: obj.ok === true ? "answers" : "unreachable", identity };
}

/** Run an unauthenticated `GET /api/v1/health` probe against one candidate (no redirects, 64 KB cap, bounded timeout).
 *  Unpinned candidates (including all `via` members) enforce system CA trust; pinned direct-TLS center candidates verify
 *  the leaf certificate's SPKI SHA-256 hash against `candidate.pin`. */
export function inspectCandidate(
  candidate: RouteCandidate,
  signal?: AbortSignal,
  options?: { readonly timeoutMs?: number },
): Promise<ProbeResult> {
  const timeoutMs = options?.timeoutMs ?? PROBE_TIMEOUT_MS;
  if (signal?.aborted) {
    return Promise.resolve({ outcome: "unreachable" });
  }

  let healthURL: URL;
  try {
    healthURL = new URL("api/v1/health", candidate.hub.url);
  } catch (error) {
    return Promise.resolve({ outcome: "unreachable", error });
  }

  const pin = candidate.pin;
  if (pin) {
    if (!isValidPin(pin.fp) || !allowPinnedSessionRequest(healthURL.href, pin)) {
      const error = Object.assign(new Error("ERR_CERT_AUTHORITY_INVALID"), { code: "ERR_CERT_AUTHORITY_INVALID" });
      return Promise.resolve({ outcome: "tls_error", error });
    }
  }

  return new Promise<ProbeResult>(resolve => {
    let settled = false;
    let pinVerified = !pin;
    let timeoutHandle: ReturnType<typeof setTimeout> | undefined;

    const finish = (result: ProbeResult) => {
      if (settled) return;
      settled = true;
      if (timeoutHandle) clearTimeout(timeoutHandle);
      signal?.removeEventListener("abort", onAbort);
      resolve(result);
    };

    const req = healthURL.protocol === "https:"
      ? httpsRequest(healthURL, {
          method: "GET",
          agent: false,
          rejectUnauthorized: !pin,
          headers: { accept: "application/json" },
        })
      : httpRequest(healthURL, {
          method: "GET",
          agent: false,
          headers: { accept: "application/json" },
        });

    const onAbort = () => {
      req.destroy();
      finish({ outcome: "unreachable" });
    };
    signal?.addEventListener("abort", onAbort, { once: true });

    timeoutHandle = setTimeout(() => {
      const error = Object.assign(new Error("ERR_CONNECTION_TIMED_OUT"), { code: "ERR_CONNECTION_TIMED_OUT" });
      req.destroy(error);
      finish({ outcome: "unreachable", error });
    }, timeoutMs);

    if (pin && healthURL.protocol === "https:") {
      req.on("socket", socket => {
        const tlsSocket = socket as TLSSocket;
        tlsSocket.once("secureConnect", () => {
          const peer = tlsSocket.getPeerCertificate(false);
          const verdict = peer && peer.raw && peer.raw.length > 0
            ? verifyPinnedCertificate({
                hostname: healthURL.hostname,
                certificateData: derToPem(peer.raw),
                verificationResult: tlsSocket.authorized ? "OK" : String(tlsSocket.authorizationError ?? "CERT_AUTHORITY_INVALID"),
              }, pin)
            : -2;
          if (verdict !== 0) {
            const error = Object.assign(new Error("ERR_CERT_AUTHORITY_INVALID"), { code: "ERR_CERT_AUTHORITY_INVALID" });
            req.destroy(error);
            finish({ outcome: "tls_error", error });
            return;
          }
          pinVerified = true;
        });
      });
    }

    req.on("response", res => {
      if (!pinVerified) {
        const error = Object.assign(new Error("ERR_CERT_AUTHORITY_INVALID"), { code: "ERR_CERT_AUTHORITY_INVALID" });
        res.destroy();
        req.destroy(error);
        finish({ outcome: "tls_error", error });
        return;
      }
      const chunks: Buffer[] = [];
      let totalBytes = 0;
      res.on("data", (chunk: Buffer | string) => {
        const buf = typeof chunk === "string" ? Buffer.from(chunk, "utf8") : chunk;
        totalBytes += buf.length;
        if (totalBytes > MAX_HEALTH_BYTES) {
          res.destroy();
          req.destroy();
          finish({ outcome: "unreachable" });
          return;
        }
        chunks.push(buf);
      });
      res.on("end", () => {
        const body = Buffer.concat(chunks).toString("utf8");
        finish(classifyHealthResponse(res.statusCode ?? 0, body, candidate.hubId, candidate.allowCenter));
      });
      res.on("error", error => {
        finish({ outcome: isTLSError(error) ? "tls_error" : "unreachable", error });
      });
    });

    req.on("error", error => {
      finish({ outcome: isTLSError(error) ? "tls_error" : "unreachable", error });
    });

    req.end();
  });
}

/** Build pairing probe candidates in priority order: `url` (center, 0), `alt` (center, 1+), then `via` members. */
export function pairingCandidates(input: HubConnectInput): readonly RouteCandidate[] {
  const via = usesViaPairing(input) ? input.via : undefined;
  const allowCenter = via !== undefined;
  const out: RouteCandidate[] = [
    {
      hub: input.hub,
      center: true,
      address: 0,
      ...(input.hubId ? { hubId: input.hubId } : {}),
      allowCenter,
      ...(input.pin ? { pin: input.pin } : {}),
    },
  ];
  const altList = input.alt ?? [];
  for (let i = 0; i < altList.length; i++) {
    const altHub = altList[i]!;
    const altFP = input.altPins?.[altHub.url.origin];
    const altPin = altFP && isValidPin(altFP) ? { origin: altHub.url.origin, fp: altFP } : undefined;
    out.push({
      hub: altHub,
      center: true,
      address: i + 1,
      ...(input.hubId ? { hubId: input.hubId } : {}),
      allowCenter,
      ...(altPin ? { pin: altPin } : {}),
    });
  }
  for (const viaHub of via ?? []) {
    out.push({
      hub: viaHub,
      center: false,
      address: 0,
      ...(input.hubId ? { hubId: input.hubId } : {}),
      allowCenter: true,
    });
  }
  return out;
}

/** Build a persisted route record when at least one `alt` or `via` candidate exists alongside the primary hub. */
export function buildSavedHubRoute(input: {
  readonly primary: HubAddress;
  readonly hubId?: string;
  readonly alt?: readonly HubAddress[];
  readonly via?: readonly HubAddress[];
  readonly answeredMember?: HubAddress;
}): SavedHubRoute | undefined {
  const seen = new Set<string>([input.primary.url.href]);
  const alt: string[] = [];
  for (const item of input.alt ?? []) {
    if (alt.length >= MAX_ALT_CANDIDATES) break;
    if (seen.has(item.url.href)) continue;
    seen.add(item.url.href);
    alt.push(item.url.href);
  }
  const via: string[] = [];
  for (const item of [...(input.via ?? []), ...(input.answeredMember ? [input.answeredMember] : [])]) {
    if (via.length >= MAX_VIA_CANDIDATES) break;
    if (seen.has(item.url.href)) continue;
    seen.add(item.url.href);
    via.push(item.url.href);
  }
  if (alt.length === 0 && via.length === 0) return undefined;
  const cleanHubId = nonEmptyString(input.hubId);
  return {
    primary: input.primary.url.href,
    ...(cleanHubId ? { hubId: cleanHubId } : {}),
    ...(alt.length > 0 ? { alt } : {}),
    ...(via.length > 0 ? { via } : {}),
  };
}

/** Restore and validate a persisted `SavedHubRoute` from `desktop-state.json`. */
export function parseSavedHubRoute(
  raw: unknown,
  options?: { readonly expectedPrimary?: HubAddress; readonly allowLoopbackHTTP?: boolean },
): SavedHubRoute | undefined {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return undefined;
  const record = raw as Record<string, unknown>;
  if (typeof record.primary !== "string") return undefined;
  let primary: HubAddress;
  try { primary = parseHubAddress(record.primary); } catch { return undefined; }
  if (options?.expectedPrimary && options.expectedPrimary.url.href !== primary.url.href) {
    return undefined;
  }
  const hubId = nonEmptyString(record.hubId);
  const seen = new Set<string>([primary.url.href]);
  const alt: string[] = [];
  if (Array.isArray(record.alt)) {
    for (const entry of record.alt) {
      if (alt.length >= MAX_ALT_CANDIDATES || typeof entry !== "string") continue;
      const valid = validateCandidateURL(entry, { allowHTTP: true, allowLoopbackHTTP: false });
      if (!valid || seen.has(valid.url.href)) continue;
      seen.add(valid.url.href);
      alt.push(valid.url.href);
    }
  }
  const via: string[] = [];
  if (Array.isArray(record.via)) {
    for (const entry of record.via) {
      if (via.length >= MAX_VIA_CANDIDATES || typeof entry !== "string") continue;
      const valid = validateCandidateURL(entry, {
        allowHTTP: false,
        allowLoopbackHTTP: options?.allowLoopbackHTTP ?? false,
      });
      if (!valid || seen.has(valid.url.href)) continue;
      seen.add(valid.url.href);
      via.push(valid.url.href);
    }
  }
  if (alt.length === 0 && via.length === 0) return undefined;
  return {
    primary: primary.url.href,
    ...(hubId ? { hubId } : {}),
    ...(alt.length > 0 ? { alt } : {}),
    ...(via.length > 0 ? { via } : {}),
  };
}

/** Build runtime routing candidates from a saved route: primary (center, 0), alt (center, 1+), via members (allowCenter). */
export function routeCandidates(
  route: SavedHubRoute,
  pins?: Readonly<Record<string, string>>,
  options?: ParseConnectOptions,
): readonly RouteCandidate[] {
  const primary = parseHubAddress(route.primary);
  const pinFor = (hub: HubAddress): HubPin | undefined => {
    const fp = pins?.[hub.url.origin];
    return fp && isValidPin(fp) && hub.url.protocol === "https:" ? { origin: hub.url.origin, fp } : undefined;
  };
  const seen = new Set<string>([primary.url.href]);
  const primaryPin = pinFor(primary);
  const out: RouteCandidate[] = [
    {
      hub: primary,
      center: true,
      address: 0,
      ...(route.hubId ? { hubId: route.hubId } : {}),
      allowCenter: false,
      ...(primaryPin ? { pin: primaryPin } : {}),
    },
  ];
  let addressIndex = 1;
  for (const rawAlt of route.alt ?? []) {
    if (addressIndex > MAX_ALT_CANDIDATES) break;
    const altHub = validateCandidateURL(rawAlt, { allowHTTP: true, allowLoopbackHTTP: false });
    if (!altHub || seen.has(altHub.url.href)) continue;
    seen.add(altHub.url.href);
    const altPin = pinFor(altHub);
    out.push({
      hub: altHub,
      center: true,
      address: addressIndex++,
      ...(route.hubId ? { hubId: route.hubId } : {}),
      allowCenter: false,
      ...(altPin ? { pin: altPin } : {}),
    });
  }
  let viaCount = 0;
  for (const rawVia of route.via ?? []) {
    if (viaCount >= MAX_VIA_CANDIDATES) break;
    const viaHub = validateCandidateURL(rawVia, {
      allowHTTP: false,
      allowLoopbackHTTP: options?.allowLoopbackHTTP ?? false,
    });
    if (!viaHub || seen.has(viaHub.url.href)) continue;
    seen.add(viaHub.url.href);
    viaCount++;
    out.push({
      hub: viaHub,
      center: false,
      address: 0,
      ...(route.hubId ? { hubId: route.hubId } : {}),
      allowCenter: true,
    });
  }
  return out;
}

/** Higher-ranked candidates preferred over `active` (e.g. primary/alt while currently connected through a member). */
export function preferredCandidates(
  candidates: readonly RouteCandidate[],
  active: HubAddress,
): readonly RouteCandidate[] {
  const current = candidates.find(c => c.hub.url.href === active.url.href);
  if (!current) return [];
  return candidates.filter(c => compareRank(c, current) < 0);
}

export function isOnFallbackRoute(
  candidates: readonly RouteCandidate[],
  active: HubAddress,
): boolean {
  return preferredCandidates(candidates, active).length > 0;
}

/** Concurrent candidate race with center grace window (matching iOS `HubRoute.race` & docs/protocol/multi-hub.md). */
export function raceCandidates(
  candidates: readonly RouteCandidate[],
  options?: {
    readonly graceMs?: number;
    readonly inspect?: CandidateInspector;
    readonly signal?: AbortSignal;
  },
): Promise<RaceResult> {
  if (candidates.length === 0) return Promise.resolve({ tried: [] });
  const graceMs = options?.graceMs ?? CENTER_GRACE_MS;
  const inspect = options?.inspect ?? ((c: RouteCandidate, signal: AbortSignal) => inspectCandidate(c, signal));

  return new Promise<RaceResult>(resolve => {
    const controller = new AbortController();
    const onParentAbort = () => {
      controller.abort();
      finish();
    };
    if (options?.signal?.aborted) {
      controller.abort();
      resolve({ tried: candidates.map(candidate => ({ candidate, outcome: "unreachable" })) });
      return;
    }
    options?.signal?.addEventListener("abort", onParentAbort, { once: true });

    const pending = new Set<number>(candidates.map((_, i) => i));
    const results = new Map<number, ProbeResult>();
    let best: { readonly candidate: RouteCandidate; readonly identity?: HealthIdentity } | undefined;
    let graceTimer: ReturnType<typeof setTimeout> | undefined;
    let settled = false;

    const finish = () => {
      if (settled) return;
      settled = true;
      if (graceTimer) clearTimeout(graceTimer);
      options?.signal?.removeEventListener("abort", onParentAbort);
      controller.abort();
      const tried: TriedCandidate[] = candidates.map((candidate, i) => {
        const res = results.get(i);
        return {
          candidate,
          outcome: res?.outcome ?? "unreachable",
          ...(res?.identity ? { identity: res.identity } : {}),
          ...(res?.error !== undefined ? { error: res.error } : {}),
        };
      });
      resolve({
        ...(best ? { winner: best.candidate, ...(best.identity ? { identity: best.identity } : {}) } : {}),
        tried,
      });
    };

    const hasBetterPending = (currentBest: RouteCandidate): boolean => {
      for (const idx of pending) {
        if (compareRank(candidates[idx]!, currentBest) < 0) return true;
      }
      return false;
    };

    for (let i = 0; i < candidates.length; i++) {
      const candidate = candidates[i]!;
      void Promise.resolve()
        .then(() => inspect(candidate, controller.signal))
        .catch((error): ProbeResult => ({ outcome: isTLSError(error) ? "tls_error" : "unreachable", error }))
        .then(result => {
          if (settled) return;
          pending.delete(i);
          results.set(i, result);
          if (result.outcome === "answers") {
            const firstAnswer = best === undefined;
            if (!best || compareRank(candidate, best.candidate) < 0) {
              best = {
                candidate,
                ...(result.identity ? { identity: result.identity } : {}),
              };
            }
            if (!hasBetterPending(best.candidate)) {
              finish();
              return;
            }
            if (firstAnswer && !graceTimer) {
              graceTimer = setTimeout(() => finish(), graceMs);
            }
          }
          if (best && !hasBetterPending(best.candidate)) {
            finish();
            return;
          }
          if (pending.size === 0) {
            finish();
          }
        });
    }
  });
}

/** Concurrent pairing probe across `url`, `alt`, and `via` (matching iOS `HubRoute.probePairing`). */
export function probePairing(
  candidates: readonly RouteCandidate[],
  options?: {
    readonly graceMs?: number;
    readonly inspect?: CandidateInspector;
    readonly signal?: AbortSignal;
  },
): Promise<RaceResult> {
  return raceCandidates(candidates, options);
}

/** Choose which route to connect to: single candidate skips probing; multiple candidates race and fall back to primary. */
export async function pickRoute(
  candidates: readonly RouteCandidate[],
  options?: {
    readonly graceMs?: number;
    readonly inspect?: CandidateInspector;
    readonly signal?: AbortSignal;
  },
): Promise<RouteCandidate | undefined> {
  if (candidates.length === 0) return undefined;
  if (candidates.length === 1) return candidates[0];
  const result = await raceCandidates(candidates, options);
  return result.winner ?? candidates[0];
}

const CONNECTIVITY_ERRORS = new Set([
  "ERR_CONNECTION_REFUSED",
  "ERR_CONNECTION_RESET",
  "ERR_CONNECTION_TIMED_OUT",
  "ERR_CONNECTION_CLOSED",
  "ERR_CONNECTION_FAILED",
  "ERR_NAME_NOT_RESOLVED",
  "ERR_ADDRESS_UNREACHABLE",
  "ERR_NETWORK_CHANGED",
  "ERR_INTERNET_DISCONNECTED",
  "ERR_TIMED_OUT",
  "ERR_SOCKET_NOT_CONNECTED",
  "ERR_TUNNEL_CONNECTION_FAILED",
]);

/** Whether a Chromium `webRequest.onErrorOccurred` / `did-fail-load` error code indicates connectivity loss. */
export function isConnectivityFailureError(errorCode: string): boolean {
  const match = errorCode.match(/\bERR_[A-Z0-9_]+\b/);
  return match !== null && CONNECTIVITY_ERRORS.has(match[0]);
}

export interface HubRouteControllerOptions {
  readonly route: SavedHubRoute;
  readonly active: HubAddress;
  readonly pins?: Readonly<Record<string, string>>;
  readonly allowLoopbackHTTP?: boolean;
  readonly inspect?: CandidateInspector;
  readonly graceMs?: number;
  readonly recheckMs?: number;
  readonly failoverCooldownMs?: number;
  readonly canRecheck?: () => boolean;
  readonly onReroute: (target: RouteCandidate) => Promise<boolean>;
  readonly setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
  readonly clearTimer?: (handle: ReturnType<typeof setTimeout>) => void;
  readonly now?: () => number;
}

/**
 * Manages member fallback and primary-hub recovery for a multi-candidate route:
 * - While on a fallback candidate (member or later `alt`), probes higher-ranked candidates every 5 minutes
 *   (`CENTER_RECHECK_MS`) and on demand (`recheckPreferred`), switching back once when a preferred hub answers.
 * - On connectivity failure of the active hub (`handleActiveFailure`), probes all candidates and falls back to
 *   a reachable member (or recovers to center) if the active hub no longer answers.
 */
export class HubRouteController {
  private current: HubAddress;
  private readonly candidates: readonly RouteCandidate[];
  private readonly inspect: CandidateInspector;
  private readonly graceMs: number;
  private readonly recheckMs: number;
  private readonly failoverCooldownMs: number;
  private readonly canRecheck: () => boolean;
  private readonly onReroute: (target: RouteCandidate) => Promise<boolean>;
  private readonly setTimer: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
  private readonly clearTimer: (handle: ReturnType<typeof setTimeout>) => void;
  private readonly now: () => number;

  private recheckTimer: ReturnType<typeof setTimeout> | undefined;
  private inFlight: AbortController | undefined;
  private lastFailoverAt = -Infinity;
  private stopped = false;

  constructor(options: HubRouteControllerOptions) {
    this.current = options.active;
    this.candidates = routeCandidates(options.route, options.pins, {
      allowLoopbackHTTP: options.allowLoopbackHTTP ?? false,
    });
    this.inspect = options.inspect ?? ((c, signal) => inspectCandidate(c, signal));
    this.graceMs = options.graceMs ?? CENTER_GRACE_MS;
    this.recheckMs = options.recheckMs ?? CENTER_RECHECK_MS;
    this.failoverCooldownMs = options.failoverCooldownMs ?? FAILOVER_COOLDOWN_MS;
    this.canRecheck = options.canRecheck ?? (() => true);
    this.onReroute = options.onReroute;
    this.setTimer = options.setTimer ?? ((fn, ms) => setTimeout(fn, ms));
    this.clearTimer = options.clearTimer ?? (handle => clearTimeout(handle));
    this.now = options.now ?? (() => Date.now());
  }

  get active(): HubAddress { return this.current; }
  get onFallback(): boolean { return isOnFallbackRoute(this.candidates, this.current); }

  start(): void {
    if (this.stopped) return;
    this.syncTimer();
  }

  stop(): void {
    this.stopped = true;
    this.cancelTimer();
    this.inFlight?.abort();
    this.inFlight = undefined;
  }

  setActive(next: HubAddress): void {
    this.current = next;
    if (!this.stopped) this.syncTimer();
  }

  private cancelTimer(): void {
    if (this.recheckTimer !== undefined) {
      this.clearTimer(this.recheckTimer);
      this.recheckTimer = undefined;
    }
  }

  private syncTimer(): void {
    this.cancelTimer();
    if (this.stopped || !this.onFallback) return;
    this.recheckTimer = this.setTimer(() => {
      this.recheckTimer = undefined;
      void this.recheckPreferred().finally(() => {
        if (!this.stopped && this.onFallback && this.recheckTimer === undefined) {
          this.syncTimer();
        }
      });
    }, this.recheckMs);
  }

  /** Probe higher-ranked candidates (e.g. primary hub) and switch back if one answers. */
  async recheckPreferred(): Promise<RouteCandidate | undefined> {
    if (this.stopped || this.inFlight) return undefined;
    if (!this.canRecheck()) return undefined;
    const preferred = preferredCandidates(this.candidates, this.current);
    if (preferred.length === 0) return undefined;

    const ac = new AbortController();
    this.inFlight = ac;
    try {
      const result = await raceCandidates(preferred, {
        graceMs: this.graceMs,
        inspect: this.inspect,
        signal: ac.signal,
      });
      if (this.stopped || !result.winner || !this.canRecheck()) return undefined;
      const switched = await this.onReroute(result.winner);
      if (switched && !this.stopped) {
        this.current = result.winner.hub;
        this.syncTimer();
        return result.winner;
      }
      return undefined;
    } finally {
      if (this.inFlight === ac) this.inFlight = undefined;
    }
  }

  /** Probe all candidates after an active-hub connectivity failure; switch only if the active hub no longer answers. */
  async handleActiveFailure(): Promise<RouteCandidate | undefined> {
    if (this.stopped || this.inFlight || this.candidates.length <= 1) return undefined;
    const now = this.now();
    if (now - this.lastFailoverAt < this.failoverCooldownMs) return undefined;
    this.lastFailoverAt = now;

    const ac = new AbortController();
    this.inFlight = ac;
    try {
      const currentCandidate = this.candidates.find(c => c.hub.url.href === this.current.url.href);
      // Among equal-rank via members, prefer the currently active one so a transient error never flip-flops two healthy members.
      const failoverCandidates = currentCandidate && !currentCandidate.center
        ? this.candidates.map(c => (!c.center && c.hub.url.href !== currentCandidate.hub.url.href ? { ...c, address: 1 } : c))
        : this.candidates;
      const result = await raceCandidates(failoverCandidates, {
        graceMs: this.graceMs,
        inspect: this.inspect,
        signal: ac.signal,
      });
      if (this.stopped || !result.winner) return undefined;
      if (result.winner.hub.url.href === this.current.url.href) return undefined;
      const switched = await this.onReroute(result.winner);
      if (switched && !this.stopped) {
        this.current = result.winner.hub;
        this.syncTimer();
        return result.winner;
      }
      return undefined;
    } finally {
      if (this.inFlight === ac) this.inFlight = undefined;
    }
  }
}
