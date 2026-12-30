/**
 * Pure-TS hub credential URL scrubber & redactor aligned with
 * `web/src/lib/share-redact.ts`, Apple `#28021`, and Android `ShareRedact.kt` (#32180).
 *
 * Strips or masks both legacy `token` and short-lived `sig` parameters (case-insensitive,
 * percent-encoded key names, query strings, and key-value fragments) across absolute URLs,
 * relative hub routes (`/file?...`, `/api/v1/...`), and Markdown links, while optionally
 * preserving one-time pairing/link protocol inputs (`persona://pair?...`, `persona://link?...`).
 */

import { canonicalPersonaLink } from './WireCompatibility.ts';

export const HIDDEN_CREDENTIAL_VALUE: string = '••••';

export interface HubUrlScrubOptions {
  readonly preservePairingLinks?: boolean;
  readonly preserveSig?: boolean;
}

const HUB_CREDENTIAL_KEYS: ReadonlySet<string> = new Set<string>(['token', 'sig']);
const HUB_TOKEN_ONLY_KEYS: ReadonlySet<string> = new Set<string>(['token']);

const SENSITIVE_QUERY_KEYS: ReadonlySet<string> = new Set<string>([
  'apikey', 'api_key', 'api-key',
  'token', 'access_token', 'access-token', 'refresh_token', 'refresh-token',
  'id_token', 'id-token', 'session_token', 'session-token',
  'key', 'secret', 'client_secret', 'client-secret',
  'sig', 'signature', 'auth', 'password', 'passwd', 'pwd', 'passcode', 'ticket'
]);

const URL_IN_TEXT_RE: RegExp =
  /(?:(?<![A-Za-z0-9_+.-])(?:([A-Za-z][A-Za-z0-9+.-]*:\/\/)|www\.)|(?<![A-Za-z0-9_/])\/[A-Za-z0-9_.~%-][^\s<>"'`?#]*[?#])[^\s<>"'`]+/gi;

const PERCENT_RUN_RE: RegExp = /(?:%[0-9A-Fa-f]{2})+/g;

export function decodeCredentialKey(rawKey: string): string | undefined {
  let current = rawKey;
  for (let pass = 0; pass < 4; pass++) {
    let changed = false;
    let next = '';
    try {
      next = current.replace(PERCENT_RUN_RE, (chunk: string): string => {
        const decoded = decodeURIComponent(chunk);
        if (decoded !== chunk) changed = true;
        return decoded;
      });
    } catch (_) {
      return undefined;
    }
    current = next;
    if (!changed) break;
  }
  return current.trim().toLowerCase();
}

export function isPairingProtocolUrl(rawUrl: string): boolean {
  const canonical = canonicalPersonaLink((rawUrl || '').trim());
  if (!canonical) return false;
  const match = /^persona:\/\/([^/?#]+)/i.exec(canonical);
  if (!match) return false;
  const host = match[1].toLowerCase();
  return host === 'pair' || host === 'link';
}

function stripCredentialPairs(rawPairs: string, keys: ReadonlySet<string>): { value: string; changed: boolean } {
  if (!rawPairs) return { value: '', changed: false };
  const parts = rawPairs.split('&');
  const kept: string[] = [];
  let changed = false;
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (!part) continue;
    const eq = part.indexOf('=');
    const rawKey = eq >= 0 ? part.slice(0, eq) : part;
    const decodedKey = decodeCredentialKey(rawKey);
    if (decodedKey !== undefined && keys.has(decodedKey)) {
      changed = true;
      continue;
    }
    kept.push(part);
  }
  if (!changed) return { value: rawPairs, changed: false };
  return { value: kept.join('&'), changed: true };
}

function stripFragmentCredentials(rawFragment: string, keys: ReadonlySet<string>): { value: string; changed: boolean } {
  if (!rawFragment || rawFragment.indexOf('=') < 0) {
    return { value: rawFragment, changed: false };
  }
  // Support both `#token=...&name=x` and `#/path?token=...`.
  const qIdx = rawFragment.indexOf('?');
  if (qIdx >= 0 && rawFragment.startsWith('/')) {
    const fragPath = rawFragment.slice(0, qIdx);
    const fragQuery = rawFragment.slice(qIdx + 1);
    const stripped = stripCredentialPairs(fragQuery, keys);
    if (!stripped.changed) return { value: rawFragment, changed: false };
    return { value: stripped.value ? fragPath + '?' + stripped.value : fragPath, changed: true };
  }
  const stripped = stripCredentialPairs(rawFragment, keys);
  return stripped;
}

/**
 * Strips `token` and `sig` parameters (case-insensitive and percent-encoded keys) from a single URL's
 * query string and key-value fragment while preserving non-credential query params, path, and ordinary anchors.
 */
export function stripHubUrlCredentials(rawUrl: string, options?: HubUrlScrubOptions): string {
  if (!rawUrl) return rawUrl;
  const preservePairing = options?.preservePairingLinks !== false;
  if (preservePairing && isPairingProtocolUrl(rawUrl)) return rawUrl;
  const keys = options?.preserveSig === true ? HUB_TOKEN_ONLY_KEYS : HUB_CREDENTIAL_KEYS;

  const hashIdx = rawUrl.indexOf('#');
  const head = hashIdx >= 0 ? rawUrl.slice(0, hashIdx) : rawUrl;
  const rawFragment = hashIdx >= 0 ? rawUrl.slice(hashIdx + 1) : undefined;
  let changed = false;

  const qIdx = head.indexOf('?');
  let cleanedHead = head;
  if (qIdx >= 0) {
    const base = head.slice(0, qIdx);
    const rawQuery = head.slice(qIdx + 1);
    const strippedQuery = stripCredentialPairs(rawQuery, keys);
    if (strippedQuery.changed) {
      changed = true;
      cleanedHead = strippedQuery.value ? base + '?' + strippedQuery.value : base;
    }
  }

  let cleanedFragment = rawFragment;
  if (rawFragment !== undefined) {
    const strippedFrag = stripFragmentCredentials(rawFragment, keys);
    if (strippedFrag.changed) {
      changed = true;
      cleanedFragment = strippedFrag.value;
    }
  }

  if (!changed) return rawUrl;
  if (cleanedFragment === undefined || cleanedFragment.length === 0) return cleanedHead;
  return cleanedHead + '#' + cleanedFragment;
}

/**
 * Trims trailing sentence punctuation and unbalanced closing delimiters from a regex-matched URL candidate
 * so Markdown link closers (`[label](url)`) and sentence endings (`url.`) stay intact.
 */
function splitUrlAndTail(candidate: string): { url: string; tail: string } {
  let end = candidate.length;
  while (end > 0) {
    const ch = candidate.charAt(end - 1);
    if (ch === '.' || ch === ',' || ch === ';' || ch === ':' || ch === '!' || ch === '?') {
      end--;
      continue;
    }
    if (ch === ')' || ch === ']' || ch === '}') {
      const openCh = ch === ')' ? '(' : ch === ']' ? '[' : '{';
      let opens = 0;
      let closes = 0;
      for (let i = 0; i < end; i++) {
        if (candidate.charAt(i) === openCh) opens++;
        else if (candidate.charAt(i) === ch) closes++;
      }
      if (closes > opens) {
        end--;
        continue;
      }
    }
    break;
  }
  return { url: candidate.slice(0, end), tail: candidate.slice(end) };
}

/**
 * Strips `token` and `sig` parameters from every absolute URL, relative hub path (`/file?...`, `/api/v1/...`),
 * and Markdown link inside `text`.
 */
export function stripHubUrlCredentialsInText(text: string, options?: HubUrlScrubOptions): string {
  if (!text) return text;
  return text.replace(URL_IN_TEXT_RE, (matched: string): string => {
    const split = splitUrlAndTail(matched);
    const cleaned = stripHubUrlCredentials(split.url, options);
    return cleaned === split.url ? matched : cleaned + split.tail;
  });
}

function redactPairSegment(rawPairs: string): string {
  if (!rawPairs) return rawPairs;
  const parts = rawPairs.split('&');
  let changed = false;
  const out: string[] = [];
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    const eq = part.indexOf('=');
    if (eq > 0 && eq + 1 < part.length) {
      const rawKey = part.slice(0, eq);
      const decodedKey = decodeCredentialKey(rawKey);
      if (decodedKey !== undefined && SENSITIVE_QUERY_KEYS.has(decodedKey)) {
        out.push(rawKey + '=' + HIDDEN_CREDENTIAL_VALUE);
        changed = true;
        continue;
      }
    }
    out.push(part);
  }
  return changed ? out.join('&') : rawPairs;
}

function redactSingleUrl(rawUrl: string, options?: HubUrlScrubOptions): string {
  const preservePairing = options?.preservePairingLinks !== false;
  if (preservePairing && isPairingProtocolUrl(rawUrl)) return rawUrl;

  let working = rawUrl;
  const schemeSep = working.indexOf('://');
  if (schemeSep > 0) {
    const authStart = schemeSep + 3;
    let authEnd = working.length;
    for (let i = authStart; i < working.length; i++) {
      const c = working.charAt(i);
      if (c === '/' || c === '?' || c === '#') {
        authEnd = i;
        break;
      }
    }
    const authority = working.slice(authStart, authEnd);
    const atIdx = authority.lastIndexOf('@');
    if (atIdx > 0 && authority.slice(0, atIdx).indexOf(':') >= 0) {
      working = working.slice(0, authStart) + HIDDEN_CREDENTIAL_VALUE + working.slice(authStart + atIdx);
    }
  }

  const hashIdx = working.indexOf('#');
  const head = hashIdx >= 0 ? working.slice(0, hashIdx) : working;
  const rawFrag = hashIdx >= 0 ? working.slice(hashIdx + 1) : undefined;

  let nextHead = head;
  const qIdx = head.indexOf('?');
  if (qIdx >= 0 && qIdx + 1 < head.length) {
    nextHead = head.slice(0, qIdx + 1) + redactPairSegment(head.slice(qIdx + 1));
  }

  let nextFrag = rawFrag;
  if (rawFrag !== undefined && rawFrag.indexOf('=') >= 0) {
    const fqIdx = rawFrag.indexOf('?');
    if (fqIdx >= 0 && rawFrag.startsWith('/')) {
      nextFrag = rawFrag.slice(0, fqIdx + 1) + redactPairSegment(rawFrag.slice(fqIdx + 1));
    } else {
      nextFrag = redactPairSegment(rawFrag);
    }
  }

  return nextFrag !== undefined ? nextHead + '#' + nextFrag : nextHead;
}

/**
 * Redacts sensitive query/fragment parameter values (`token`, `sig`, `SIG`, `%73ig`, etc.) and URL userinfo
 * credentials in `text` with `••••`, keeping parameter names and surrounding copy readable.
 */
export function redactHubUrlCredentialsInText(text: string, options?: HubUrlScrubOptions): string {
  if (!text) return text;
  return text.replace(URL_IN_TEXT_RE, (matched: string): string => {
    const split = splitUrlAndTail(matched);
    const redacted = redactSingleUrl(split.url, options);
    return redacted === split.url ? matched : redacted + split.tail;
  });
}

/**
 * Returns true if `raw` contains any `token` or `sig` query/fragment parameter (raw, case-insensitive,
 * or percent-encoded key) in a URL or hub route.
 */
export function containsHubUrlCredential(raw: string, options?: HubUrlScrubOptions): boolean {
  if (!raw) return false;
  if (stripHubUrlCredentials(raw, options) !== raw) return true;
  return stripHubUrlCredentialsInText(raw, options) !== raw;
}
