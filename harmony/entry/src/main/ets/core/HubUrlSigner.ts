/**
 * Short-lived, single-resource-scoped URL signer (`POST /api/v1/auth/url-sign`, capability `url_sign`)
 * aligned with `server/internal/hub/url_sign.go`, `web/src/lib/url-sign.ts`, and Android `HubUrlSigner.kt` (#32180).
 *
 * Pure TypeScript (zero ArkUI dependencies) so Node host tests and ArkTS runtime share one implementation.
 * Never falls back to appending long-lived device tokens to URLs.
 */

import { decodeCredentialKey } from './HubUrlScrub.ts';

/** Hub hello capability advertising `POST /api/v1/auth/url-sign` (`server/internal/proto/features_url_sign.go`). */
export const URL_SIGN_FEATURE: string = 'url_sign';
export const URL_SIGN_ENDPOINT: string = '/api/v1/auth/url-sign';
export const URL_SIGN_MAX_BATCH: number = 64;
export const URL_SIGN_MAX_URL_LENGTH: number = 4096;
export const DEMO_HUB_BASE_URL: string = 'http://127.0.0.1:1/';

const API_PREFIX: string = '/api/v1/';
const FALLBACK_TTL_MS: number = 5 * 60 * 1000;
const MIN_CACHE_MS: number = 10 * 1000;
const MAX_CACHE_ENTRIES: number = 256;
const HAS_SIG_PARAM_RE: RegExp = /[?&]sig=/;

export interface HubSignedUrlSuccess {
  readonly kind: 'signed';
  readonly url: string;
  readonly apiPath: string;
  readonly expiresAtMs: number;
}

export interface HubSignedUrlUnsupported {
  readonly kind: 'unsupported';
}

export interface HubSignedUrlInvalidTarget {
  readonly kind: 'invalid_target';
}

export type HubSignedUrlOutcome =
  | HubSignedUrlSuccess
  | HubSignedUrlUnsupported
  | HubSignedUrlInvalidTarget;

export interface HubUrlSignHttpResult {
  readonly status: number;
  readonly body: string;
}

export interface HubUrlSignerHost {
  readonly features: () => readonly string[];
  readonly activeBaseUrl: () => string;
  readonly extraHubUrls?: () => readonly string[];
  readonly ownerScope: () => string;
  readonly postSign: (path: string, bodyJson: string) => Promise<HubUrlSignHttpResult>;
  readonly clockMs?: () => number;
}

export interface ClientUrlSignBridge {
  readonly features: () => readonly string[];
  readonly activeBaseUrl: () => string;
  readonly extraHubUrls: () => readonly string[];
  readonly ownerScope: () => string;
  readonly isConnected: () => boolean;
  readonly isDemo: () => boolean;
  readonly callDemo: (path: string, bodyJson: string) => Promise<Record<string, Object>>;
  readonly requestLive: (path: string, bodyJson: string) => Promise<HubUrlSignHttpResult>;
}

/**
 * Builds a `HubUrlSigner` wired to a client transport/demo bridge so HTTP status errors from
 * `HttpFailure` are classified uniformly without duplicating transport glue in `ClientModel`.
 */
export function createClientUrlSigner(bridge: ClientUrlSignBridge): HubUrlSigner {
  return new HubUrlSigner({
    features: bridge.features,
    activeBaseUrl: bridge.activeBaseUrl,
    extraHubUrls: bridge.extraHubUrls,
    ownerScope: bridge.ownerScope,
    postSign: async (endpointPath: string, bodyJson: string): Promise<HubUrlSignHttpResult> => {
      if (!bridge.isConnected()) throw new Error('not_connected');
      const signPath = endpointPath || URL_SIGN_ENDPOINT;
      if (bridge.isDemo()) {
        try {
          const payload = await bridge.callDemo(signPath, bodyJson);
          return { status: 200, body: JSON.stringify(payload) };
        } catch (err) {
          const status = extractFailureStatus(err as Object);
          if (status > 0) return { status: status, body: '' };
          throw err as Error;
        }
      }
      try {
        return await bridge.requestLive(signPath, bodyJson);
      } catch (err) {
        const status = extractFailureStatus(err as Object);
        if (status > 0) return { status: status, body: '' };
        throw err as Error;
      }
    }
  });
}

type UrlSignSupportState = 'supported' | 'unsupported' | 'unknown';

interface SignedUrlCacheEntry {
  readonly signedApiPath: string;
  readonly resolvedUrl: string;
  readonly refreshAtMs: number;
  readonly expiresAtMs: number;
}

interface ParsedOriginUrl {
  readonly scheme: string;
  readonly host: string;
  readonly port: number;
  readonly pathname: string;
  readonly query: string;
  readonly fragment: string;
}

function defaultPortForScheme(scheme: string): number {
  if (scheme === 'https' || scheme === 'wss') return 443;
  if (scheme === 'http' || scheme === 'ws') return 80;
  return -1;
}

function hasControlOrBackslash(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f || code === 0x5c) return true;
  }
  return false;
}

/**
 * Strictly parses an `http://`, `https://`, `ws://`, or `wss://` URL (including IPv6 `[::1]:8443`),
 * rejecting embedded credentials, control characters, backslashes, and invalid ports.
 */
export function parseStrictOriginUrl(raw: string): ParsedOriginUrl | undefined {
  const trimmed = (raw || '').trim();
  if (!trimmed || trimmed.length > URL_SIGN_MAX_URL_LENGTH || hasControlOrBackslash(trimmed)) return undefined;
  const sep = trimmed.indexOf('://');
  if (sep <= 0) return undefined;
  const scheme = trimmed.slice(0, sep).toLowerCase();
  const defaultPort = defaultPortForScheme(scheme);
  if (defaultPort < 0) return undefined;

  const rest = trimmed.slice(sep + 3);
  if (!rest) return undefined;

  let authorityEnd = rest.length;
  for (let i = 0; i < rest.length; i++) {
    const c = rest.charAt(i);
    if (c === '/' || c === '?' || c === '#') {
      authorityEnd = i;
      break;
    }
  }
  const authority = rest.slice(0, authorityEnd);
  if (!authority || authority.indexOf('@') >= 0 || /\s/.test(authority)) return undefined;

  let host = '';
  let port = defaultPort;
  if (authority.startsWith('[')) {
    const closeBracket = authority.indexOf(']');
    if (closeBracket <= 1) return undefined;
    host = authority.slice(0, closeBracket + 1).toLowerCase();
    const after = authority.slice(closeBracket + 1);
    if (after.length > 0) {
      if (!after.startsWith(':')) return undefined;
      const portStr = after.slice(1);
      if (!/^\d{1,5}$/.test(portStr)) return undefined;
      const parsedPort = Number(portStr);
      if (!Number.isInteger(parsedPort) || parsedPort < 1 || parsedPort > 65535) return undefined;
      port = parsedPort;
    }
  } else {
    const colonIdx = authority.indexOf(':');
    if (colonIdx >= 0) {
      if (authority.indexOf(':', colonIdx + 1) >= 0) return undefined;
      host = authority.slice(0, colonIdx).toLowerCase();
      const portStr = authority.slice(colonIdx + 1);
      if (!/^\d{1,5}$/.test(portStr)) return undefined;
      const parsedPort = Number(portStr);
      if (!Number.isInteger(parsedPort) || parsedPort < 1 || parsedPort > 65535) return undefined;
      port = parsedPort;
    } else {
      host = authority.toLowerCase();
    }
  }
  if (!host) return undefined;

  const tail = rest.slice(authorityEnd);
  const hashIdx = tail.indexOf('#');
  const beforeHash = hashIdx >= 0 ? tail.slice(0, hashIdx) : tail;
  const fragment = hashIdx >= 0 ? tail.slice(hashIdx + 1) : '';
  const qIdx = beforeHash.indexOf('?');
  const rawPath = qIdx >= 0 ? beforeHash.slice(0, qIdx) : beforeHash;
  const query = qIdx >= 0 ? beforeHash.slice(qIdx + 1) : '';
  const pathname = rawPath || '/';

  return { scheme, host, port, pathname, query, fragment };
}

function isValidSignedTargetPath(rawPath: string): boolean {
  if (!rawPath.startsWith(API_PREFIX)) return false;
  if (rawPath.indexOf('//') >= 0 || rawPath.indexOf('\\') >= 0) return false;
  const lowerRaw = rawPath.toLowerCase();
  if (lowerRaw.indexOf('%2f') >= 0 || lowerRaw.indexOf('%5c') >= 0) return false;

  let decodedPath = '';
  try {
    decodedPath = decodeURIComponent(rawPath);
  } catch (_) {
    return false;
  }
  if (!decodedPath.startsWith(API_PREFIX)) return false;
  if (
    decodedPath === '/api/v1/auth' || decodedPath.startsWith('/api/v1/auth/') ||
    decodedPath === '/api/v1/admin' || decodedPath.startsWith('/api/v1/admin/')
  ) {
    return false;
  }
  if (decodedPath.indexOf('//') >= 0 || decodedPath.indexOf('\\') >= 0) return false;

  const segments = decodedPath.split('/');
  for (let i = 0; i < segments.length; i++) {
    if (segments[i] === '.' || segments[i] === '..') return false;
  }
  return true;
}

function stripCredentialQueryForSign(rawQuery: string): string | undefined {
  if (!rawQuery) return '';
  const parts = rawQuery.split('&');
  const kept: string[] = [];
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (!part) continue;
    const eq = part.indexOf('=');
    const rawKey = eq >= 0 ? part.slice(0, eq) : part;
    const key = decodeCredentialKey(rawKey);
    if (key === undefined) return undefined;
    if (key === 'token' || key === 'sig') continue;
    kept.push(part);
  }
  return kept.join('&');
}

function stripBasePrefix(pathname: string, basePathname: string): string | undefined {
  const prefix = basePathname.replace(/\/+$/, '');
  if (!prefix) return pathname.startsWith(API_PREFIX) ? pathname : undefined;
  if (pathname.startsWith(prefix + API_PREFIX)) {
    return pathname.slice(prefix.length);
  }
  if (pathname.startsWith(API_PREFIX)) return pathname;
  return undefined;
}

function collectCandidateHubOrigins(hubBaseUrl?: string, extraHubUrls?: readonly string[]): ParsedOriginUrl[] {
  const out: ParsedOriginUrl[] = [];
  if (hubBaseUrl) {
    const primary = parseStrictOriginUrl(hubBaseUrl);
    if (primary && (primary.scheme === 'http' || primary.scheme === 'https')) out.push(primary);
  }
  if (extraHubUrls) {
    for (let i = 0; i < extraHubUrls.length; i++) {
      const parsed = parseStrictOriginUrl(extraHubUrls[i]);
      if (parsed && (parsed.scheme === 'http' || parsed.scheme === 'https')) out.push(parsed);
    }
  }
  return out;
}

/**
 * Normalizes a relative `/api/v1/...` path or same-origin hub URL (including reverse-proxy sub-paths)
 * to a clean relative `/api/v1/...` path+query suitable for `POST /api/v1/auth/url-sign`.
 *
 * Rejects cross-origin hosts, userinfo, fragments, control characters, backslashes, dot-segments,
 * `/api/v1/auth*` and `/api/v1/admin*` routes, and strips any existing `token`/`sig` query parameters.
 */
export function normalizeSignableHubApiPath(
  rawTarget: string,
  hubBaseUrl?: string,
  extraHubUrls?: readonly string[]
): string | undefined {
  const trimmed = (rawTarget || '').trim();
  if (!trimmed || trimmed.length > URL_SIGN_MAX_URL_LENGTH || hasControlOrBackslash(trimmed)) return undefined;
  if (trimmed.indexOf('#') >= 0 || trimmed.startsWith('//')) return undefined;

  const origins = collectCandidateHubOrigins(hubBaseUrl, extraHubUrls);
  let rawPath = '';
  let rawQuery = '';

  if (trimmed.startsWith('/')) {
    const qIdx = trimmed.indexOf('?');
    const candidatePath = qIdx >= 0 ? trimmed.slice(0, qIdx) : trimmed;
    rawQuery = qIdx >= 0 ? trimmed.slice(qIdx + 1) : '';
    if (candidatePath.startsWith(API_PREFIX)) {
      rawPath = candidatePath;
    } else {
      for (let i = 0; i < origins.length; i++) {
        const stripped = stripBasePrefix(candidatePath, origins[i].pathname);
        if (stripped) {
          rawPath = stripped;
          break;
        }
      }
      if (!rawPath) return undefined;
    }
  } else {
    const candidate = parseStrictOriginUrl(trimmed);
    if (!candidate || (candidate.scheme !== 'http' && candidate.scheme !== 'https') || candidate.fragment) {
      return undefined;
    }
    let matchedPath: string | undefined = undefined;
    for (let i = 0; i < origins.length; i++) {
      const origin = origins[i];
      if (origin.scheme !== candidate.scheme || origin.host !== candidate.host || origin.port !== candidate.port) {
        continue;
      }
      const stripped = stripBasePrefix(candidate.pathname, origin.pathname);
      if (stripped) {
        matchedPath = stripped;
        break;
      }
    }
    if (!matchedPath) return undefined;
    rawPath = matchedPath;
    rawQuery = candidate.query;
  }

  if (!isValidSignedTargetPath(rawPath)) return undefined;
  const cleanedQuery = stripCredentialQueryForSign(rawQuery);
  if (cleanedQuery === undefined) return undefined;
  const result = cleanedQuery ? rawPath + '?' + cleanedQuery : rawPath;
  return result.length <= URL_SIGN_MAX_URL_LENGTH ? result : undefined;
}

/**
 * Joins a paired hub base URL (preserving any deployment sub-path prefix) with a signed `/api/v1/...` path.
 */
export function resolveSignedHubUrl(baseUrl: string, signedApiPath: string): string | undefined {
  const parsedBase = parseStrictOriginUrl(baseUrl);
  if (!parsedBase || (parsedBase.scheme !== 'http' && parsedBase.scheme !== 'https')) return undefined;
  if (!signedApiPath.startsWith(API_PREFIX) || hasControlOrBackslash(signedApiPath) || signedApiPath.indexOf('#') >= 0) {
    return undefined;
  }
  const cleanBase = baseUrl.trim().split(/[?#]/)[0].replace(/\/+$/, '');
  return cleanBase + signedApiPath;
}

export function isUrlSignUnsupportedStatus(status: number): boolean {
  return status === 404 || status === 405 || status === 501;
}

function extractFailureStatus(error: Object): number {
  if (!error || typeof error !== 'object') return 0;
  const rec = error as Record<string, Object>;
  const status = rec['status'];
  return typeof status === 'number' && Number.isFinite(status) ? status : 0;
}

export class HubUrlSigner {
  private readonly host: HubUrlSignerHost;
  private cacheOwner: string = '';
  private unsupportedOwner: string = '';
  private readonly cache: Map<string, SignedUrlCacheEntry> = new Map<string, SignedUrlCacheEntry>();

  constructor(host: HubUrlSignerHost) {
    this.host = host;
  }

  /** Whether the connected hub advertises `url_sign`. */
  isAdvertised(): boolean {
    const feats = this.host.features();
    for (let i = 0; i < feats.length; i++) {
      if (feats[i] === URL_SIGN_FEATURE) return true;
    }
    return false;
  }

  /** Clears all cached signatures and unsupported flags (for example on hub switch or logout). */
  clearCache(): void {
    this.cacheOwner = '';
    this.unsupportedOwner = '';
    this.cache.clear();
  }

  /** Evicts a cached signed URL so the next `sign()` mints a fresh signature (e.g. after 401/403 expiry). */
  invalidate(target: string): void {
    const baseUrl = this.trimmedBaseUrl();
    if (!baseUrl) return;
    const apiPath = normalizeSignableHubApiPath(target, baseUrl, this.extraUrls());
    if (!apiPath) return;
    this.cache.delete(apiPath);
  }

  /** Synchronously returns a warm cached signed URL when available and before its half-TTL refresh point. */
  peekSignedUrl(target: string): string | undefined {
    const baseUrl = this.trimmedBaseUrl();
    if (!baseUrl) return undefined;
    const apiPath = normalizeSignableHubApiPath(target, baseUrl, this.extraUrls());
    if (!apiPath) return undefined;
    const owner = this.currentOwner(baseUrl);
    if (this.cacheOwner !== owner) return undefined;
    const entry = this.cache.get(apiPath);
    if (!entry) return undefined;
    if (this.nowMs() >= entry.refreshAtMs) return undefined;
    return entry.resolvedUrl;
  }

  /**
   * Mints (or returns a cached) short-lived signed URL for a hub `/api/v1/...` target path or same-origin URL.
   * Set `fresh` to `true` for one-shot downloads, external handoffs, or expiry retries.
   */
  async sign(target: string, fresh: boolean = false): Promise<HubSignedUrlOutcome> {
    const baseUrl = this.trimmedBaseUrl();
    if (!baseUrl) return { kind: 'invalid_target' };
    const apiPath = normalizeSignableHubApiPath(target, baseUrl, this.extraUrls());
    if (!apiPath) return { kind: 'invalid_target' };
    const owner = this.currentOwner(baseUrl);
    this.ensureOwner(owner);

    if (this.supportState(owner) === 'unsupported') {
      return { kind: 'unsupported' };
    }
    if (!fresh) {
      const hit = this.cache.get(apiPath);
      if (hit && this.nowMs() < hit.refreshAtMs) {
        return { kind: 'signed', url: hit.resolvedUrl, apiPath: hit.signedApiPath, expiresAtMs: hit.expiresAtMs };
      }
    }
    const batch = await this.signBatch([target], fresh);
    return batch.get(target) || { kind: 'invalid_target' };
  }

  async signOrNull(target: string, fresh: boolean = false): Promise<string | undefined> {
    const outcome = await this.sign(target, fresh);
    return outcome.kind === 'signed' ? outcome.url : undefined;
  }

  /**
   * Mints short-lived signed URLs in batches of up to 64 targets.
   * If a multi-target batch fails with HTTP 400 or 403 (e.g. one restricted target), each target is retried
   * individually so valid targets still succeed.
   */
  async signBatch(targets: readonly string[], fresh: boolean = false): Promise<Map<string, HubSignedUrlOutcome>> {
    const results: Map<string, HubSignedUrlOutcome> = new Map<string, HubSignedUrlOutcome>();
    if (targets.length === 0) return results;

    const baseUrl = this.trimmedBaseUrl();
    const parsedBase = baseUrl ? parseStrictOriginUrl(baseUrl) : undefined;
    if (!baseUrl || !parsedBase || (parsedBase.scheme !== 'http' && parsedBase.scheme !== 'https')) {
      for (let i = 0; i < targets.length; i++) results.set(targets[i], { kind: 'invalid_target' });
      return results;
    }

    const owner = this.currentOwner(baseUrl);
    this.ensureOwner(owner);

    const extras = this.extraUrls();
    const normalizedByTarget: Map<string, string> = new Map<string, string>();
    for (let i = 0; i < targets.length; i++) {
      const target = targets[i];
      const apiPath = normalizeSignableHubApiPath(target, baseUrl, extras);
      if (!apiPath) {
        results.set(target, { kind: 'invalid_target' });
      } else {
        normalizedByTarget.set(target, apiPath);
      }
    }
    if (normalizedByTarget.size === 0) return results;

    if (this.supportState(owner) === 'unsupported') {
      normalizedByTarget.forEach((_apiPath: string, target: string): void => {
        results.set(target, { kind: 'unsupported' });
      });
      return results;
    }

    const now = this.nowMs();
    const missingPaths: string[] = [];
    const seenMissing: Set<string> = new Set<string>();
    normalizedByTarget.forEach((apiPath: string, target: string): void => {
      if (!fresh && this.cacheOwner === owner) {
        const cached = this.cache.get(apiPath);
        if (cached && now < cached.refreshAtMs) {
          results.set(target, {
            kind: 'signed',
            url: cached.resolvedUrl,
            apiPath: cached.signedApiPath,
            expiresAtMs: cached.expiresAtMs
          });
          return;
        }
      }
      if (!seenMissing.has(apiPath)) {
        seenMissing.add(apiPath);
        missingPaths.push(apiPath);
      }
    });
    if (missingPaths.length === 0) return results;

    const signedByPath: Map<string, HubSignedUrlOutcome> = new Map<string, HubSignedUrlOutcome>();
    for (let offset = 0; offset < missingPaths.length; offset += URL_SIGN_MAX_BATCH) {
      const chunk = missingPaths.slice(offset, offset + URL_SIGN_MAX_BATCH);
      if (this.supportState(owner) === 'unsupported') {
        for (let i = 0; i < chunk.length; i++) signedByPath.set(chunk[i], { kind: 'unsupported' });
        continue;
      }
      const chunkOutcome = await this.executeSignChunk(baseUrl, owner, chunk);
      if (chunkOutcome !== undefined) {
        chunkOutcome.forEach((outcome: HubSignedUrlOutcome, path: string): void => {
          signedByPath.set(path, outcome);
        });
      } else if (chunk.length > 1) {
        for (let i = 0; i < chunk.length; i++) {
          const single = chunk[i];
          if (this.supportState(owner) === 'unsupported') {
            signedByPath.set(single, { kind: 'unsupported' });
            continue;
          }
          const singleOutcome = await this.executeSignChunk(baseUrl, owner, [single]);
          if (singleOutcome !== undefined) {
            singleOutcome.forEach((outcome: HubSignedUrlOutcome, path: string): void => {
              signedByPath.set(path, outcome);
            });
          } else {
            signedByPath.set(single, { kind: 'invalid_target' });
          }
        }
      } else {
        signedByPath.set(chunk[0], { kind: 'invalid_target' });
      }
    }

    normalizedByTarget.forEach((apiPath: string, target: string): void => {
      if (!results.has(target)) {
        results.set(target, signedByPath.get(apiPath) || { kind: 'invalid_target' });
      }
    });
    return results;
  }

  /**
   * Signs a same-origin `ws://` or `wss://` hub WebSocket URL with a fresh short-lived `?sig=` parameter.
   * Refuses cross-origin hosts, embedded credentials, fragments, and `ws://` downgrades when the hub uses `https://`.
   */
  async signWebSocketOrNull(wsUrl: string): Promise<string | undefined> {
    const baseUrl = this.trimmedBaseUrl();
    const baseOrigin = baseUrl ? parseStrictOriginUrl(baseUrl) : undefined;
    if (!baseUrl || !baseOrigin || (baseOrigin.scheme !== 'http' && baseOrigin.scheme !== 'https')) {
      return undefined;
    }
    const trimmed = (wsUrl || '').trim();
    const targetOrigin = parseStrictOriginUrl(trimmed);
    if (!targetOrigin || (targetOrigin.scheme !== 'ws' && targetOrigin.scheme !== 'wss') || targetOrigin.fragment) {
      return undefined;
    }
    if (baseOrigin.scheme === 'https' && targetOrigin.scheme !== 'wss') return undefined;
    if (targetOrigin.host !== baseOrigin.host || targetOrigin.port !== baseOrigin.port) return undefined;

    const httpScheme = targetOrigin.scheme === 'wss' ? 'https' : 'http';
    const httpEquivalent = httpScheme + trimmed.slice(targetOrigin.scheme.length);
    const signed = await this.sign(httpEquivalent, true);
    if (signed.kind !== 'signed') return undefined;
    return targetOrigin.scheme + signed.url.slice(signed.url.indexOf('://'));
  }

  private async executeSignChunk(
    baseUrl: string,
    owner: string,
    apiPaths: readonly string[]
  ): Promise<Map<string, HubSignedUrlOutcome> | undefined> {
    const payload = JSON.stringify({ urls: apiPaths });
    let result: HubUrlSignHttpResult;
    try {
      result = await this.host.postSign(URL_SIGN_ENDPOINT, payload);
    } catch (error) {
      const status = extractFailureStatus(error as Object);
      if (isUrlSignUnsupportedStatus(status)) {
        this.markUnsupported(owner);
        const unsupported: Map<string, HubSignedUrlOutcome> = new Map<string, HubSignedUrlOutcome>();
        for (let i = 0; i < apiPaths.length; i++) unsupported.set(apiPaths[i], { kind: 'unsupported' });
        return unsupported;
      }
      if (status === 400 || status === 403) return undefined;
      throw error as Error;
    }

    // Fence against credential/hub/generation switches while the request was in flight.
    if (this.currentOwner(this.trimmedBaseUrl()) !== owner) {
      throw new Error('request_updated');
    }

    if (isUrlSignUnsupportedStatus(result.status)) {
      this.markUnsupported(owner);
      const unsupported: Map<string, HubSignedUrlOutcome> = new Map<string, HubSignedUrlOutcome>();
      for (let i = 0; i < apiPaths.length; i++) unsupported.set(apiPaths[i], { kind: 'unsupported' });
      return unsupported;
    }
    if (result.status === 400 || result.status === 403) return undefined;
    if (result.status < 200 || result.status >= 300) {
      throw new Error('url_sign_http_' + String(result.status));
    }

    let parsed: Record<string, Object>;
    try {
      const raw = JSON.parse(result.body) as Object;
      if (!raw || typeof raw !== 'object' || Array.isArray(raw)) throw new Error('url_sign_protocol');
      parsed = raw as Record<string, Object>;
    } catch (_) {
      throw new Error('url_sign_protocol');
    }

    const urlsRaw = parsed['urls'];
    if (!Array.isArray(urlsRaw) || urlsRaw.length !== apiPaths.length) {
      throw new Error('url_sign_protocol');
    }

    const now = this.nowMs();
    const expiresRaw = parsed['expires_at'];
    const parsedExpires = typeof expiresRaw === 'string' ? Date.parse(expiresRaw) : NaN;
    const expiresAtMs = Number.isFinite(parsedExpires) && parsedExpires > now ? parsedExpires : now + FALLBACK_TTL_MS;

    const out: Map<string, HubSignedUrlOutcome> = new Map<string, HubSignedUrlOutcome>();
    for (let i = 0; i < apiPaths.length; i++) {
      const inputPath = apiPaths[i];
      const signedPath = urlsRaw[i];
      if (typeof signedPath !== 'string' || !signedPath.startsWith(API_PREFIX) || !HAS_SIG_PARAM_RE.test(signedPath)) {
        throw new Error('url_sign_protocol');
      }
      const resolvedUrl = resolveSignedHubUrl(baseUrl, signedPath);
      if (!resolvedUrl) throw new Error('url_sign_protocol');
      this.putCache(owner, inputPath, signedPath, resolvedUrl, expiresAtMs, now);
      out.set(inputPath, { kind: 'signed', url: resolvedUrl, apiPath: signedPath, expiresAtMs });
    }
    return out;
  }

  private trimmedBaseUrl(): string {
    return (this.host.activeBaseUrl() || '').trim();
  }

  private extraUrls(): readonly string[] {
    return this.host.extraHubUrls ? this.host.extraHubUrls() : [];
  }

  private nowMs(): number {
    return this.host.clockMs ? this.host.clockMs() : Date.now();
  }

  private currentOwner(baseUrl: string): string {
    const parsed = parseStrictOriginUrl(baseUrl);
    const originKey = parsed ? `${parsed.scheme}://${parsed.host}:${parsed.port}${parsed.pathname.replace(/\/+$/, '')}` : baseUrl;
    return originKey + '\u0000' + (this.host.ownerScope() || '');
  }

  private ensureOwner(owner: string): void {
    if (this.cacheOwner !== owner) {
      this.cacheOwner = owner;
      this.cache.clear();
      if (this.unsupportedOwner !== owner) this.unsupportedOwner = '';
    }
  }

  private supportState(owner: string): UrlSignSupportState {
    if (this.unsupportedOwner === owner) return 'unsupported';
    const feats = this.host.features();
    for (let i = 0; i < feats.length; i++) {
      if (feats[i] === URL_SIGN_FEATURE) return 'supported';
    }
    if (feats.length > 0) return 'unsupported';
    return 'unknown';
  }

  private markUnsupported(owner: string): void {
    if (this.cacheOwner === owner) {
      this.unsupportedOwner = owner;
    }
  }

  private putCache(
    owner: string,
    apiPath: string,
    signedApiPath: string,
    resolvedUrl: string,
    expiresAtMs: number,
    nowMs: number
  ): void {
    if (this.cacheOwner !== owner) return;
    const ttl = Math.max(MIN_CACHE_MS, expiresAtMs - nowMs);
    const refreshAtMs = nowMs + Math.max(MIN_CACHE_MS, Math.floor(ttl / 2));
    if (this.cache.size >= MAX_CACHE_ENTRIES) {
      const expiredKeys: string[] = [];
      this.cache.forEach((entry: SignedUrlCacheEntry, key: string): void => {
        if (nowMs >= entry.refreshAtMs) expiredKeys.push(key);
      });
      for (let i = 0; i < expiredKeys.length; i++) this.cache.delete(expiredKeys[i]);
      if (this.cache.size >= MAX_CACHE_ENTRIES) this.cache.clear();
    }
    this.cache.set(apiPath, { signedApiPath, resolvedUrl, refreshAtMs, expiresAtMs });
  }
}
