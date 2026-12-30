/**
 * Pure-TS tokenless `/file?...` and same-origin hub `/api/v1/...` link parser aligned with
 * `web/src/views/FileOpenPage.tsx`, `web/src/lib/url-sign.ts`, and Android `HubLinks.kt` (#32180).
 *
 * Recognizes tokenless `/file?machine=<mid>&path=<path>[&cwd=...]` and `/file?target=/api/v1/...` links
 * (relative, same-origin hub URLs, or `persona://open/file?...`) without expecting `?token=` in query parameters.
 */

import { decodeCredentialKey, stripHubUrlCredentials } from './HubUrlScrub.ts';
import { parseStrictOriginUrl, URL_SIGN_MAX_URL_LENGTH } from './HubUrlSigner.ts';
import { canonicalPersonaLink } from './WireCompatibility.ts';

export interface ParsedHubFileLink {
  readonly kind: 'machine_file' | 'api_target';
  readonly machineId: string;
  readonly path: string;
  readonly cwd: string;
  readonly targetApiPath: string;
  readonly download: boolean;
  readonly inline: boolean;
  readonly fileName: string;
  readonly manager: string;
}

export interface TokenlessFileLinkOptions {
  readonly download?: boolean;
  readonly name?: string;
}

const REMOTE_IMAGE_PATH: string = '/api/v1/remote-image';

const ALLOWED_FILE_TARGET_DIR_PREFIXES: readonly string[] = [
  '/api/v1/machines/',
  '/api/v1/sessions/',
  '/api/v1/mail/',
  '/api/v1/lark/',
  '/api/v1/connectors/',
  '/api/v1/messaging/',
  '/api/v1/review-shares/',
  '/api/v1/extensions/',
  '/api/v1/agents/',
  '/api/v1/avatars/',
  '/api/v1/personas/'
];

const MACHINE_FILE_DOWNLOAD_RE: RegExp = /^\/api\/v1\/machines\/([^/?#]+)\/file\/download$/;

function hasUnsafeControl(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) return true;
  }
  return false;
}

function isUnsafeSegment(value: string): boolean {
  return !value || hasUnsafeControl(value) || value.indexOf('\\') >= 0;
}

function decodeQueryPart(raw: string): string | undefined {
  try {
    return decodeURIComponent(raw.replace(/\+/g, '%20'));
  } catch (_) {
    return undefined;
  }
}

function parseQueryMap(rawQuery: string): Map<string, string> | undefined {
  const map: Map<string, string> = new Map<string, string>();
  if (!rawQuery) return map;
  const parts = rawQuery.split('&');
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (!part) continue;
    const eq = part.indexOf('=');
    const rawKey = eq >= 0 ? part.slice(0, eq) : part;
    const rawVal = eq >= 0 ? part.slice(eq + 1) : '';
    const key = decodeQueryPart(rawKey);
    const val = decodeQueryPart(rawVal);
    if (key === undefined || val === undefined) return undefined;
    if (!map.has(key)) map.set(key, val);
  }
  return map;
}

function isAllowedFileTargetPath(rawPath: string): boolean {
  if (rawPath === REMOTE_IMAGE_PATH || rawPath.startsWith(REMOTE_IMAGE_PATH + '/')) return true;
  for (let i = 0; i < ALLOWED_FILE_TARGET_DIR_PREFIXES.length; i++) {
    if (rawPath.startsWith(ALLOWED_FILE_TARGET_DIR_PREFIXES[i])) return true;
  }
  return false;
}

function validateSafeApiTarget(rawTarget: string, stripCredentials: boolean): string | undefined {
  const trimmed = (rawTarget || '').trim();
  if (!trimmed || trimmed.length > URL_SIGN_MAX_URL_LENGTH || hasUnsafeControl(trimmed)) return undefined;
  if (!trimmed.startsWith('/api/v1/') || trimmed.startsWith('//') || trimmed.indexOf('#') >= 0 || trimmed.indexOf('\\') >= 0) {
    return undefined;
  }
  const qIdx = trimmed.indexOf('?');
  const rawPath = qIdx >= 0 ? trimmed.slice(0, qIdx) : trimmed;
  const rawQuery = qIdx >= 0 ? trimmed.slice(qIdx + 1) : '';

  if (!isAllowedFileTargetPath(rawPath)) return undefined;
  const lowerRaw = rawPath.toLowerCase();
  if (rawPath.indexOf('//') >= 0 || lowerRaw.indexOf('%2f') >= 0 || lowerRaw.indexOf('%5c') >= 0) return undefined;

  const rawSegments = rawPath.split('/');
  for (let i = 1; i < rawSegments.length; i++) {
    let seg = '';
    try {
      seg = decodeURIComponent(rawSegments[i]);
    } catch (_) {
      return undefined;
    }
    if (!seg || seg === '.' || seg === '..' || hasUnsafeControl(seg) || seg.indexOf('/') >= 0 || seg.indexOf('\\') >= 0) {
      return undefined;
    }
  }

  if (!rawQuery) return rawPath;
  const parts = rawQuery.split('&');
  const kept: string[] = [];
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (!part) continue;
    const eq = part.indexOf('=');
    const rawKey = eq >= 0 ? part.slice(0, eq) : part;
    const decodedKey = decodeCredentialKey(rawKey);
    if (decodedKey === undefined) return undefined;
    if (decodedKey === 'token' || decodedKey === 'sig') {
      if (!stripCredentials) return undefined;
      continue;
    }
    kept.push(part);
  }
  return kept.length > 0 ? rawPath + '?' + kept.join('&') : rawPath;
}

function buildMachineDownloadApiPath(machineId: string, path: string, cwd: string, inline: boolean): string {
  const parts: string[] = ['path=' + encodeURIComponent(path)];
  if (cwd) parts.push('cwd=' + encodeURIComponent(cwd));
  if (inline) parts.push('inline=1');
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/file/download?' + parts.join('&');
}

function extractMachineFileFromApiTarget(
  safeTarget: string,
  download: boolean,
  inline: boolean,
  fileName: string,
  manager: string
): ParsedHubFileLink {
  const qIdx = safeTarget.indexOf('?');
  const rawPath = qIdx >= 0 ? safeTarget.slice(0, qIdx) : safeTarget;
  const rawQuery = qIdx >= 0 ? safeTarget.slice(qIdx + 1) : '';
  const targetQuery = parseQueryMap(rawQuery) || new Map<string, string>();
  const targetInline = !download && (inline || targetQuery.get('inline') === '1');
  const targetManager = manager || (targetQuery.get('manager') || '').trim();

  const match = MACHINE_FILE_DOWNLOAD_RE.exec(rawPath);
  if (match) {
    let mid = '';
    try {
      mid = decodeURIComponent(match[1]);
    } catch (_) {
      mid = '';
    }
    const targetPath = targetQuery.get('path') || '';
    if (mid && !isUnsafeSegment(mid) && mid.indexOf('/') < 0 && targetPath && !isUnsafeSegment(targetPath)) {
      const targetCwdRaw = targetQuery.get('cwd') || '';
      const targetCwd = targetCwdRaw && !isUnsafeSegment(targetCwdRaw) ? targetCwdRaw : '';
      return {
        kind: 'machine_file',
        machineId: mid,
        path: targetPath,
        cwd: targetCwd,
        targetApiPath: safeTarget,
        download,
        inline: targetInline,
        fileName,
        manager: targetManager
      };
    }
  }

  return {
    kind: 'api_target',
    machineId: '',
    path: '',
    cwd: '',
    targetApiPath: safeTarget,
    download,
    inline: targetInline,
    fileName,
    manager: targetManager
  };
}

function parseFileQuery(rawQuery: string): ParsedHubFileLink | undefined {
  const query = parseQueryMap(rawQuery);
  if (!query) return undefined;

  const download = query.get('download') === '1';
  const inline = query.get('inline') === '1';
  const rawName = query.get('name') || '';
  const fileName = rawName && !isUnsafeSegment(rawName) ? rawName : '';
  const rawManager = (query.get('manager') || '').trim();
  const manager = rawManager && !hasUnsafeControl(rawManager) ? rawManager : '';

  const machine = query.get('machine') || '';
  const path = query.get('path') || '';
  if (machine && path) {
    if (isUnsafeSegment(machine) || machine.indexOf('/') >= 0 || isUnsafeSegment(path)) return undefined;
    const rawCwd = query.get('cwd') || '';
    const cwd = rawCwd && !isUnsafeSegment(rawCwd) ? rawCwd : '';
    const effectiveInline = inline && !download;
    return {
      kind: 'machine_file',
      machineId: machine,
      path,
      cwd,
      targetApiPath: buildMachineDownloadApiPath(machine, path, cwd, effectiveInline),
      download,
      inline: effectiveInline,
      fileName,
      manager
    };
  }

  const rawTarget = (query.get('target') || '').trim();
  if (!rawTarget) return undefined;
  const safeTarget = validateSafeApiTarget(rawTarget, false);
  if (!safeTarget) return undefined;
  return extractMachineFileFromApiTarget(safeTarget, download, inline, fileName, manager);
}

function matchHubPrefixPath(pathname: string, hubUrls: readonly string[], suffix: string): boolean {
  const cleanPath = pathname.replace(/\/+$/, '');
  if (cleanPath === suffix) return true;
  for (let i = 0; i < hubUrls.length; i++) {
    const hub = parseStrictOriginUrl(hubUrls[i]);
    if (!hub || (hub.scheme !== 'http' && hub.scheme !== 'https')) continue;
    const prefix = hub.pathname.replace(/\/+$/, '');
    if (cleanPath === prefix + suffix) return true;
  }
  return false;
}

/**
 * Parses tokenless `/file?...` links (relative, same-origin hub URL, or `persona://open/file?...`)
 * without expecting `?token=` in query parameters.
 */
export function parseHubFileLink(address: string, hubUrls: readonly string[]): ParsedHubFileLink | undefined {
  const clean = (address || '').trim();
  if (!clean || clean.length > URL_SIGN_MAX_URL_LENGTH || hasUnsafeControl(clean) || clean.indexOf('\\') >= 0) {
    return undefined;
  }
  if (clean.startsWith('//')) return undefined;

  const canonical = canonicalPersonaLink(clean);
  if (canonical) {
    const deepMatch = /^persona:\/\/open\/file(?:\?([^#]*))?(?:#.*)?$/i.exec(canonical);
    if (!deepMatch || !deepMatch[1]) return undefined;
    return parseFileQuery(deepMatch[1]);
  }

  if (clean.startsWith('/')) {
    const hashIdx = clean.indexOf('#');
    const beforeHash = hashIdx >= 0 ? clean.slice(0, hashIdx) : clean;
    const qIdx = beforeHash.indexOf('?');
    if (qIdx < 0) return undefined;
    const pathname = beforeHash.slice(0, qIdx);
    const rawQuery = beforeHash.slice(qIdx + 1);
    if (!matchHubPrefixPath(pathname, hubUrls, '/file')) return undefined;
    return parseFileQuery(rawQuery);
  }

  if (/^https?:\/\//i.test(clean)) {
    const target = parseStrictOriginUrl(clean);
    if (!target || (target.scheme !== 'http' && target.scheme !== 'https') || !target.query) return undefined;
    const targetPath = target.pathname.replace(/\/+$/, '');
    let matched = false;
    for (let i = 0; i < hubUrls.length; i++) {
      const hub = parseStrictOriginUrl(hubUrls[i]);
      if (!hub || (hub.scheme !== 'http' && hub.scheme !== 'https')) continue;
      if (hub.scheme !== target.scheme || hub.host !== target.host || hub.port !== target.port) continue;
      const prefix = hub.pathname.replace(/\/+$/, '');
      if (targetPath === prefix + '/file') {
        matched = true;
        break;
      }
    }
    if (!matched) return undefined;
    return parseFileQuery(target.query);
  }

  return undefined;
}

/**
 * Recognizes direct same-origin hub `/api/v1/...` resource links (relative or matching `hubUrls`).
 * Strips any incoming `token`/`sig` query parameters so credentials are never forwarded or exposed,
 * returning either a native `machine_file` route or a clean `api_target` ready for `POST /api/v1/auth/url-sign`.
 */
export function parseSameOriginHubApiLink(address: string, hubUrls: readonly string[]): ParsedHubFileLink | undefined {
  const clean = (address || '').trim();
  if (!clean || clean.length > URL_SIGN_MAX_URL_LENGTH || hasUnsafeControl(clean) || clean.indexOf('\\') >= 0) {
    return undefined;
  }
  if (clean.startsWith('//')) return undefined;

  let relativeApi = '';
  if (clean.startsWith('/')) {
    const hashIdx = clean.indexOf('#');
    const beforeHash = hashIdx >= 0 ? clean.slice(0, hashIdx) : clean;
    const qIdx = beforeHash.indexOf('?');
    const pathname = qIdx >= 0 ? beforeHash.slice(0, qIdx) : beforeHash;
    const query = qIdx >= 0 ? beforeHash.slice(qIdx + 1) : '';
    if (pathname.startsWith('/api/v1/')) {
      relativeApi = query ? pathname + '?' + query : pathname;
    } else {
      for (let i = 0; i < hubUrls.length; i++) {
        const hub = parseStrictOriginUrl(hubUrls[i]);
        if (!hub || (hub.scheme !== 'http' && hub.scheme !== 'https')) continue;
        const prefix = hub.pathname.replace(/\/+$/, '');
        if (prefix && pathname.startsWith(prefix + '/api/v1/')) {
          const stripped = pathname.slice(prefix.length);
          relativeApi = query ? stripped + '?' + query : stripped;
          break;
        }
      }
    }
  } else if (/^https?:\/\//i.test(clean)) {
    const target = parseStrictOriginUrl(clean);
    if (!target || (target.scheme !== 'http' && target.scheme !== 'https')) return undefined;
    for (let i = 0; i < hubUrls.length; i++) {
      const hub = parseStrictOriginUrl(hubUrls[i]);
      if (!hub || (hub.scheme !== 'http' && hub.scheme !== 'https')) continue;
      if (hub.scheme !== target.scheme || hub.host !== target.host || hub.port !== target.port) continue;
      const prefix = hub.pathname.replace(/\/+$/, '');
      if (prefix && target.pathname.startsWith(prefix + '/api/v1/')) {
        const stripped = target.pathname.slice(prefix.length);
        relativeApi = target.query ? stripped + '?' + target.query : stripped;
        break;
      }
      if (!prefix && target.pathname.startsWith('/api/v1/')) {
        relativeApi = target.query ? target.pathname + '?' + target.query : target.pathname;
        break;
      }
    }
  }

  if (!relativeApi) return undefined;
  const safeTarget = validateSafeApiTarget(relativeApi, true);
  if (!safeTarget) return undefined;
  return extractMachineFileFromApiTarget(safeTarget, false, false, '', '');
}

/**
 * Resolves either a tokenless `/file?...` / `persona://open/file?...` link or a direct same-origin
 * `/api/v1/...` hub resource link into a normalized `ParsedHubFileLink`.
 */
export function resolveHubReaderLink(address: string, hubUrls: readonly string[]): ParsedHubFileLink | undefined {
  return parseHubFileLink(address, hubUrls) || parseSameOriginHubApiLink(address, hubUrls);
}

/**
 * Builds a tokenless `/file?...` link for a hub `/api/v1/...` target, aligned with `web/src/lib/url-sign.ts`
 * `fileOpenRoutePath`. Never embeds device tokens or `?sig=` credentials in the resulting link.
 */
export function buildTokenlessFileLink(
  hubBaseUrl: string,
  apiPath: string,
  opts?: TokenlessFileLinkOptions
): string {
  const cleanApi = stripHubUrlCredentials((apiPath || '').trim());
  const safeTarget = validateSafeApiTarget(cleanApi, true);
  if (!safeTarget) return '';
  const base = (hubBaseUrl || '').trim().split(/[?#]/)[0].replace(/\/+$/, '');
  const prefix = base ? base + '/file?' : '/file?';

  const qIdx = safeTarget.indexOf('?');
  const rawPath = qIdx >= 0 ? safeTarget.slice(0, qIdx) : safeTarget;
  const rawQuery = qIdx >= 0 ? safeTarget.slice(qIdx + 1) : '';
  const match = MACHINE_FILE_DOWNLOAD_RE.exec(rawPath);
  if (match && !opts?.download) {
    let mid = '';
    try {
      mid = decodeURIComponent(match[1]);
    } catch (_) {
      mid = '';
    }
    const q = parseQueryMap(rawQuery);
    const path = q ? q.get('path') || '' : '';
    const cwd = q ? q.get('cwd') || '' : '';
    const inline = q ? q.get('inline') === '1' : false;
    if (mid && path) {
      const parts: string[] = [
        'machine=' + encodeURIComponent(mid),
        'path=' + encodeURIComponent(path)
      ];
      if (cwd) parts.push('cwd=' + encodeURIComponent(cwd));
      if (inline) parts.push('inline=1');
      if (opts?.name) parts.push('name=' + encodeURIComponent(opts.name));
      return prefix + parts.join('&');
    }
  }

  const parts: string[] = ['target=' + encodeURIComponent(safeTarget)];
  if (opts?.download) parts.push('download=1');
  if (opts?.name) parts.push('name=' + encodeURIComponent(opts.name));
  return prefix + parts.join('&');
}
