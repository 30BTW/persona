import assert from 'node:assert/strict';
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import path from 'node:path';
import test from 'node:test';

import {
  HIDDEN_CREDENTIAL_VALUE,
  containsHubUrlCredential,
  decodeCredentialKey,
  isPairingProtocolUrl,
  redactHubUrlCredentialsInText,
  stripHubUrlCredentials,
  stripHubUrlCredentialsInText
} from '../entry/src/main/ets/core/HubUrlScrub.ts';
import {
  HubUrlSigner,
  URL_SIGN_ENDPOINT,
  URL_SIGN_FEATURE,
  URL_SIGN_MAX_BATCH,
  isUrlSignUnsupportedStatus,
  normalizeSignableHubApiPath,
  parseStrictOriginUrl,
  resolveSignedHubUrl
} from '../entry/src/main/ets/core/HubUrlSigner.ts';
import {
  buildTokenlessFileLink,
  parseHubFileLink,
  parseSameOriginHubApiLink,
  resolveHubReaderLink
} from '../entry/src/main/ets/core/HubFileLinks.ts';
import {
  containsSensitiveShareData,
  sanitizeShareText,
  sanitizeShareUrl,
  buildMultiRecordShareBundle
} from '../entry/src/main/ets/core/HarmonySharePayload.ts';
import { exportChatToMarkdown } from '../entry/src/main/ets/core/ChatExport.ts';
import { buildChatExportCard } from '../entry/src/main/ets/core/ChatExportCard.ts';
import { EXTERNAL_REVIEW_MODULE_FEATURE, isOptInHubModuleAllowed } from '../entry/src/main/ets/core/HubModules.ts';

const ETS_ROOT = path.resolve(new URL('../entry/src/main/ets', import.meta.url).pathname);

// ---------------------------------------------------------------------------
// 1. HubUrlScrub
// ---------------------------------------------------------------------------

test('HubUrlScrub strips query and fragment token/sig including percent-encoded and mixed-case keys', () => {
  assert.equal(decodeCredentialKey('token'), 'token');
  assert.equal(decodeCredentialKey('%54%4f%4b%45%4e'), 'token');
  assert.equal(decodeCredentialKey('%73ig'), 'sig');
  assert.equal(decodeCredentialKey('%E0%A4'), undefined);

  assert.equal(
    stripHubUrlCredentials('https://hub.example/api/v1/machines/m1/file/download?path=a.md&token=secret-dev-tok&inline=1'),
    'https://hub.example/api/v1/machines/m1/file/download?path=a.md&inline=1'
  );
  assert.equal(
    stripHubUrlCredentials('https://hub.example/api/v1/remote-image?path=x.png&%73ig=v1.abc.def#foo=1&%74oken=tok-frag'),
    'https://hub.example/api/v1/remote-image?path=x.png#foo=1'
  );
  assert.equal(
    stripHubUrlCredentials('https://hub.example/api/v1/remote-image?path=x.png&sig=v1.abc.def&token=bad', { preserveSig: true }),
    'https://hub.example/api/v1/remote-image?path=x.png&sig=v1.abc.def'
  );
  assert.equal(
    stripHubUrlCredentials('https://hub.example/file?machine=m1&path=a.md#token=secret'),
    'https://hub.example/file?machine=m1&path=a.md'
  );
  assert.equal(containsHubUrlCredential('https://hub.example/file?machine=m1&path=a.md'), false);
  assert.equal(containsHubUrlCredential('https://hub.example/file?machine=m1&sig=v1.a.b'), true);
  assert.equal(containsHubUrlCredential('https://hub.example/file#token=abc'), true);
  assert.equal(containsHubUrlCredential('https://hub.example/file?%74oken=abc'), true);
});

test('HubUrlScrub preserves one-time pairing protocol URLs by default and strips when preservePairingLinks is false', () => {
  const pairUrl = 'persona://pair?url=https%3A%2F%2Fhub.example&token=PAIR-123456';
  assert.equal(isPairingProtocolUrl(pairUrl), true);
  assert.equal(stripHubUrlCredentials(pairUrl), pairUrl);
  assert.equal(stripHubUrlCredentials(pairUrl, { preservePairingLinks: false }), 'persona://pair?url=https%3A%2F%2Fhub.example');
  assert.equal(containsHubUrlCredential(pairUrl), false);
  assert.equal(containsHubUrlCredential(pairUrl, { preservePairingLinks: false }), true);
});

test('HubUrlScrub strips and redacts hub credentials embedded in prose and Markdown links', () => {
  const input = 'See [report](https://hub.example/api/v1/machines/m1/file/download?path=r.pdf&token=dev-secret-1) and /api/v1/remote-image?path=a.png&sig=v1.x.y#token=frag-tok.';
  const stripped = stripHubUrlCredentialsInText(input);
  assert.equal(stripped.includes('dev-secret-1'), false);
  assert.equal(stripped.includes('v1.x.y'), false);
  assert.equal(stripped.includes('frag-tok'), false);
  assert.equal(stripped.includes('https://hub.example/api/v1/machines/m1/file/download?path=r.pdf'), true);
  assert.equal(stripped.includes('/api/v1/remote-image?path=a.png'), true);

  const redacted = redactHubUrlCredentialsInText('Open https://hub.example/file?machine=m1&token=abc123&sig=v1.p.q');
  assert.equal(redacted.includes('abc123'), false);
  assert.equal(redacted.includes('v1.p.q'), false);
  assert.equal(redacted.includes(HIDDEN_CREDENTIAL_VALUE), true);
});

// ---------------------------------------------------------------------------
// 2. HubUrlSigner
// ---------------------------------------------------------------------------

test('normalizeSignableHubApiPath accepts same-origin, IPv6, and reverse-proxy paths and rejects unsafe targets', () => {
  assert.equal(
    normalizeSignableHubApiPath('/api/v1/machines/m1/file/download?path=README.md', 'https://hub.example'),
    '/api/v1/machines/m1/file/download?path=README.md'
  );
  assert.equal(
    normalizeSignableHubApiPath(
      'https://hub.example/persona/api/v1/remote-image?path=shot.png',
      'https://hub.example/persona'
    ),
    '/api/v1/remote-image?path=shot.png'
  );
  assert.equal(
    normalizeSignableHubApiPath(
      'https://[2001:db8::1]:8443/api/v1/sessions/m1/s1/audio?id=1',
      'https://[2001:db8::1]:8443'
    ),
    '/api/v1/sessions/m1/s1/audio?id=1'
  );
  assert.equal(
    resolveSignedHubUrl('https://hub.example/persona/', '/api/v1/remote-image?path=shot.png&sig=v1.a.b'),
    'https://hub.example/persona/api/v1/remote-image?path=shot.png&sig=v1.a.b'
  );
  assert.equal(parseStrictOriginUrl('https://user:pass@hub.example/api/v1/x'), undefined);

  // Strips existing token/sig query params before signing and rejects cross-origin/auth/admin/traversal/fragments/overlong URLs
  assert.equal(normalizeSignableHubApiPath('https://evil.example/api/v1/remote-image?path=a.png', 'https://hub.example'), undefined);
  assert.equal(normalizeSignableHubApiPath('/api/v1/auth/tokens', 'https://hub.example'), undefined);
  assert.equal(normalizeSignableHubApiPath('/api/v1/admin/restart', 'https://hub.example'), undefined);
  assert.equal(normalizeSignableHubApiPath('/api/v1/machines/m1/../auth/tokens', 'https://hub.example'), undefined);
  assert.equal(
    normalizeSignableHubApiPath('/api/v1/remote-image?path=a.png&token=devtok', 'https://hub.example'),
    '/api/v1/remote-image?path=a.png'
  );
  assert.equal(
    normalizeSignableHubApiPath('/api/v1/remote-image?path=a.png&%73ig=v1.a.b', 'https://hub.example'),
    '/api/v1/remote-image?path=a.png'
  );
  assert.equal(normalizeSignableHubApiPath('/api/v1/remote-image?path=a.png#frag', 'https://hub.example'), undefined);
  assert.equal(normalizeSignableHubApiPath('/api/v1/' + 'a'.repeat(4100), 'https://hub.example'), undefined);
});

test('HubUrlSigner caches for half-TTL, refreshes on expiry or fresh:true, and supports invalidate/clearCache', async () => {
  let nowMs = 1_700_000_000_000;
  let calls = 0;
  const signer = new HubUrlSigner({
    features: () => [URL_SIGN_FEATURE],
    activeBaseUrl: () => 'https://hub.example/sub',
    ownerScope: () => 'hub-1|gen-1',
    clockMs: () => nowMs,
    postSign: async (_endpointPath, bodyJson) => {
      calls++;
      const parsed = JSON.parse(bodyJson);
      const urls = parsed.urls.map((u) => `${u}${u.includes('?') ? '&' : '?'}sig=v1.call${calls}.mac`);
      return {
        status: 200,
        body: JSON.stringify({ urls, expires_at: new Date(nowMs + 300_000).toISOString() })
      };
    }
  });

  const target = '/api/v1/machines/m1/file/download?path=report.pdf';
  const first = await signer.sign(target);
  assert.equal(first.kind, 'signed');
  assert.equal(first.url, 'https://hub.example/sub/api/v1/machines/m1/file/download?path=report.pdf&sig=v1.call1.mac');
  assert.equal(calls, 1);

  // Within half-TTL (140s < 150s): cache hit
  nowMs += 140_000;
  const cached = await signer.sign(target);
  assert.equal(cached.kind, 'signed');
  assert.equal(cached.url, first.url);
  assert.equal(calls, 1);

  // Past half-TTL (160s > 150s): refreshes
  nowMs += 20_000;
  const refreshed = await signer.sign(target);
  assert.equal(refreshed.kind, 'signed');
  assert.equal(refreshed.url, 'https://hub.example/sub/api/v1/machines/m1/file/download?path=report.pdf&sig=v1.call2.mac');
  assert.equal(calls, 2);

  // fresh: true bypasses cache even immediately
  const forced = await signer.sign(target, true);
  assert.equal(forced.kind, 'signed');
  assert.equal(forced.url, 'https://hub.example/sub/api/v1/machines/m1/file/download?path=report.pdf&sig=v1.call3.mac');
  assert.equal(calls, 3);

  // invalidate drops only that entry
  signer.invalidate(target);
  assert.equal(signer.peekSignedUrl(target), undefined);
  const afterInvalidate = await signer.sign(target);
  assert.equal(afterInvalidate.kind, 'signed');
  assert.equal(calls, 4);

  signer.clearCache();
  assert.equal(signer.peekSignedUrl(target), undefined);
});

test('HubUrlSigner falls back safely on missing capability or 404/405/501 without ever appending device tokens', async () => {
  assert.equal(isUrlSignUnsupportedStatus(404), true);
  assert.equal(isUrlSignUnsupportedStatus(405), true);
  assert.equal(isUrlSignUnsupportedStatus(501), true);
  assert.equal(isUrlSignUnsupportedStatus(401), false);

  // Missing url_sign capability -> unsupported without HTTP call
  let calls = 0;
  const noCapSigner = new HubUrlSigner({
    features: () => ['managers', 'file_download'],
    activeBaseUrl: () => 'https://hub.example',
    ownerScope: () => 'hub-old',
    postSign: async () => { calls++; return { status: 200, body: '{}' }; }
  });
  const outcomeNoCap = await noCapSigner.sign('/api/v1/remote-image?path=a.png');
  assert.equal(outcomeNoCap.kind, 'unsupported');
  assert.equal(calls, 0);

  // Advertised feature list empty (pre-hello) -> tries once, 404 marks scope unsupported
  let probeCalls = 0;
  const oldHubSigner = new HubUrlSigner({
    features: () => [],
    activeBaseUrl: () => 'https://hub.example',
    ownerScope: () => 'hub-404',
    postSign: async () => {
      probeCalls++;
      return { status: 404, body: '{"error":"not_found"}' };
    }
  });
  const r1 = await oldHubSigner.sign('/api/v1/remote-image?path=a.png');
  assert.equal(r1.kind, 'unsupported');
  const r2 = await oldHubSigner.sign('/api/v1/remote-image?path=b.png');
  assert.equal(r2.kind, 'unsupported');
  assert.equal(probeCalls, 1, 'subsequent calls in same scope must reuse unsupported state');
});

test('HubUrlSigner chunks batches of 64, retries individually on batch 400/403, fences owner changes, and refuses ws downgrade', async () => {
  let nowMs = 1_700_000_000_000;
  const batchSizes = [];
  let scope = 'hub-a|gen-1';
  let onMidFlight;

  const signer = new HubUrlSigner({
    features: () => [URL_SIGN_FEATURE],
    activeBaseUrl: () => 'https://hub.example',
    ownerScope: () => scope,
    clockMs: () => nowMs,
    postSign: async (_endpointPath, bodyJson) => {
      const { urls } = JSON.parse(bodyJson);
      batchSizes.push(urls.length);
      if (onMidFlight) {
        const fn = onMidFlight;
        onMidFlight = undefined;
        fn();
      }
      if (urls.some((u) => u.includes('forbidden'))) {
        return { status: 403, body: '{"error":"forbidden"}' };
      }
      return {
        status: 200,
        body: JSON.stringify({
          urls: urls.map((u, idx) => `${u}${u.includes('?') ? '&' : '?'}sig=v1.b${idx}.m`),
          expires_at: new Date(nowMs + 300_000).toISOString()
        })
      };
    }
  });

  // 70 unique items -> chunked 64 + 6
  const seventy = Array.from({ length: URL_SIGN_MAX_BATCH + 6 }, (_, i) => `/api/v1/remote-image?path=img${i}.png`);
  const batchMap = await signer.signBatch(seventy);
  assert.equal(batchMap.size, 70);
  assert.equal(batchMap.get('/api/v1/remote-image?path=img0.png')?.kind, 'signed');
  assert.deepEqual(batchSizes, [64, 6]);

  // Mixed batch with one 403 forbidden item -> falls back to per-item signing
  const mixed = await signer.signBatch([
    '/api/v1/remote-image?path=ok1.png',
    '/api/v1/remote-image?path=forbidden.png',
    '/api/v1/remote-image?path=ok2.png'
  ], true);
  assert.equal(mixed.get('/api/v1/remote-image?path=ok1.png')?.kind, 'signed');
  assert.equal(mixed.get('/api/v1/remote-image?path=ok2.png')?.kind, 'signed');
  assert.equal(mixed.get('/api/v1/remote-image?path=forbidden.png')?.kind, 'invalid_target');

  // Stale owner fencing: hub switches mid-flight -> throws request_updated & never caches stale URL
  onMidFlight = () => { scope = 'hub-b|gen-2'; };
  await assert.rejects(() => signer.sign('/api/v1/remote-image?path=race.png', true), /request_updated/);
  assert.equal(signer.peekSignedUrl('/api/v1/remote-image?path=race.png'), undefined);

  // WebSocket signing preserves wss on https base and refuses ws:// downgrade on https base
  const wss = await signer.signWebSocketOrNull('wss://hub.example/api/v1/ws/media?id=1');
  assert.equal(wss, 'wss://hub.example/api/v1/ws/media?id=1&sig=v1.b0.m');
  assert.equal(await signer.signWebSocketOrNull('ws://hub.example/api/v1/ws/media?id=1'), undefined);
  assert.equal(await signer.signWebSocketOrNull('wss://evil.example/api/v1/ws/media?id=1'), undefined);
});

// ---------------------------------------------------------------------------
// 3. HubFileLinks
// ---------------------------------------------------------------------------

test('HubFileLinks parses tokenless /file links, persona://open/file, target API links, and direct same-origin /api/v1/ links', () => {
  const hubUrls = ['https://hub.example/sub', 'https://[2001:db8::9]:8443'];

  // Relative /file?machine=&path=&cwd=
  const rel = parseHubFileLink('/file?machine=mac-1&path=docs%2Fguide.md&cwd=%2Frepo&inline=1&name=guide.md&manager=work', hubUrls);
  assert.deepEqual(rel, {
    kind: 'machine_file',
    machineId: 'mac-1',
    path: 'docs/guide.md',
    cwd: '/repo',
    inline: true,
    download: false,
    fileName: 'guide.md',
    manager: 'work',
    targetApiPath: '/api/v1/machines/mac-1/file/download?path=docs%2Fguide.md&cwd=%2Frepo&inline=1'
  });

  // Reverse-proxy absolute /sub/file?...
  const proxy = parseHubFileLink('https://hub.example/sub/file?machine=mac-1&path=README.md', hubUrls);
  assert.equal(proxy?.kind, 'machine_file');
  assert.equal(proxy?.machineId, 'mac-1');
  assert.equal(proxy?.path, 'README.md');

  // Deep link persona://open/file?...
  const deep = parseHubFileLink('persona://open/file?machine=mac-2&path=notes.txt&download=1', hubUrls);
  assert.equal(deep?.kind, 'machine_file');
  assert.equal(deep?.download, true);

  // /file?target=/api/v1/machines/<m>/file/download?path=... -> resolves to machine_file
  const targetMachine = parseHubFileLink('/file?target=%2Fapi%2Fv1%2Fmachines%2Fmac-3%2Ffile%2Fdownload%3Fpath%3Da.pdf%26cwd%3D%252Ftmp', hubUrls);
  assert.equal(targetMachine?.kind, 'machine_file');
  assert.equal(targetMachine?.machineId, 'mac-3');
  assert.equal(targetMachine?.path, 'a.pdf');
  assert.equal(targetMachine?.cwd, '/tmp');

  // /file?target=/api/v1/remote-image?path=chart.png -> api_target (needs url-sign)
  const targetApi = parseHubFileLink('https://hub.example/sub/file?target=%2Fapi%2Fv1%2Fremote-image%3Fpath%3Dchart.png', hubUrls);
  assert.equal(targetApi?.kind, 'api_target');
  assert.equal(targetApi?.targetApiPath, '/api/v1/remote-image?path=chart.png');

  // Direct same-origin /api/v1/... with legacy ?token= or ?sig= stripped before signing
  const directMachine = parseSameOriginHubApiLink('https://hub.example/sub/api/v1/machines/m1/file/download?path=a.md&token=legacy-secret', hubUrls);
  assert.equal(directMachine?.kind, 'machine_file');
  assert.equal(directMachine?.machineId, 'm1');
  assert.equal(directMachine?.path, 'a.md');

  const directApi = parseSameOriginHubApiLink('https://[2001:db8::9]:8443/api/v1/remote-image?path=p.png&sig=v1.stale.mac#token=frag', hubUrls);
  assert.equal(directApi?.kind, 'api_target');
  assert.equal(directApi?.targetApiPath, '/api/v1/remote-image?path=p.png');

  // Rejects lookalike prefixes, auth/admin, traversal, credentialed target, foreign origins
  assert.equal(parseHubFileLink('/file?target=%2Fapi%2Fv1%2Fremote-image-evil%3Fpath%3Da', hubUrls), undefined);
  assert.equal(parseHubFileLink('/file?target=%2Fapi%2Fv1%2Fauth%2Ftokens', hubUrls), undefined);
  assert.equal(parseHubFileLink('/file?target=%2Fapi%2Fv1%2Fsessions%2F..%2Fauth%2Ftokens', hubUrls), undefined);
  assert.equal(parseHubFileLink('/file?target=%2Fapi%2Fv1%2Fremote-image%3Fpath%3Da%26token%3Dbad', hubUrls), undefined);
  assert.equal(parseHubFileLink('https://evil.example/file?machine=m1&path=a.md', hubUrls), undefined);
  assert.equal(parseSameOriginHubApiLink('https://evil.example/api/v1/remote-image?path=a.png', hubUrls), undefined);

  // buildTokenlessFileLink never emits token or sig
  const built = buildTokenlessFileLink(
    'https://hub.example/sub',
    '/api/v1/machines/m1/file/download?path=dir%2Ffile.md&cwd=%2Fwork&inline=1&token=leaked'
  );
  assert.equal(built, 'https://hub.example/sub/file?machine=m1&path=dir%2Ffile.md&cwd=%2Fwork&inline=1');
  assert.equal(containsHubUrlCredential(built), false);

  const builtTarget = buildTokenlessFileLink(
    'https://hub.example/sub',
    '/api/v1/remote-image?path=shot.png&sig=v1.stale.mac',
    { download: true, name: 'shot.png' }
  );
  assert.equal(
    builtTarget,
    'https://hub.example/sub/file?target=%2Fapi%2Fv1%2Fremote-image%3Fpath%3Dshot.png&download=1&name=shot.png'
  );
  assert.equal(containsHubUrlCredential(builtTarget), false);
});

// ---------------------------------------------------------------------------
// 4. HarmonySharePayload, ChatExport, ChatExportCard scrubbers
// ---------------------------------------------------------------------------

test('HarmonySharePayload blocks query, fragment, and percent-encoded token and sig URLs', () => {
  assert.equal(containsSensitiveShareData('https://hub.example/file?machine=m1&token=dev-secret'), true);
  assert.equal(containsSensitiveShareData('https://hub.example/file?machine=m1&sig=v1.abc.def'), true);
  assert.equal(containsSensitiveShareData('https://hub.example/file#token=dev-secret'), true);
  assert.equal(containsSensitiveShareData('https://hub.example/file#view=1&sig=v1.abc.def'), true);
  assert.equal(containsSensitiveShareData('https://hub.example/file#%74oken=dev-secret'), true);
  assert.equal(containsSensitiveShareData('https://hub.example/file?%73ig=v1.abc.def'), true);

  assert.equal(sanitizeShareUrl('https://hub.example/file#token=dev-secret'), '');
  assert.equal(sanitizeShareUrl('https://hub.example/file?machine=m1&path=a.md&sig=v1.abc.def'), '');
  assert.equal(sanitizeShareUrl('https://hub.example/file?machine=m1&path=a.md'), 'https://hub.example/file?machine=m1&path=a.md');
  assert.equal(sanitizeShareText('Check https://hub.example/file#sig=v1.abc.def'), '');

  const bundle = buildMultiRecordShareBundle(
    false,
    'Doc link',
    '',
    'https://hub.example/file#token=dev-secret',
    []
  );
  assert.equal(bundle.blockedReason, 'sensitive');
  assert.equal(bundle.records.length, 0);
});

test('ChatExport and ChatExportCard strip hub token and sig credentials from messages, work steps, and titles', () => {
  const messages = [
    {
      id: 'm1',
      role: 'assistant',
      text: 'Download: https://hub.example/api/v1/machines/mac1/file/download?path=a.pdf&token=secret-dev-tok&sig=v1.a.b#token=frag-tok',
      at: 1_700_000_000_000
    },
    {
      id: 'w1',
      role: 'work',
      text: 'Fetched /api/v1/remote-image?path=img.png&sig=v1.work.mac',
      work: 'Fetched /api/v1/remote-image?path=img.png&sig=v1.work.mac&token=work-tok',
      at: 1_700_000_060_000
    }
  ];

  const md = exportChatToMarkdown(messages, {
    title: 'Review https://hub.example/file?machine=mac1&token=title-tok',
    includeWorkSteps: true
  });
  assert.equal(md.markdown.includes('secret-dev-tok'), false);
  assert.equal(md.markdown.includes('v1.a.b'), false);
  assert.equal(md.markdown.includes('frag-tok'), false);
  assert.equal(md.markdown.includes('v1.work.mac'), false);
  assert.equal(md.markdown.includes('work-tok'), false);
  assert.equal(md.markdown.includes('title-tok'), false);
  assert.equal(md.markdown.includes('https://hub.example/api/v1/machines/mac1/file/download?path=a.pdf'), true);

  const card = buildChatExportCard(messages, {
    title: 'Card https://hub.example/file#sig=v1.title.sig'
  });
  assert.equal(card.title.includes('v1.title.sig'), false);
  assert.equal(card.messages[0].text.includes('secret-dev-tok'), false);
  assert.equal(card.messages[0].text.includes('v1.a.b'), false);
});

// ---------------------------------------------------------------------------
// 5. ReaderLink & LinkReader (signed URL load, intercept, 401/403 auto-resign)
// ---------------------------------------------------------------------------

function loadReaderLinkModule() {
  const src = readFileSync(path.join(ETS_ROOT, 'platform/ReaderLink.ets'), 'utf8')
    .replace(/^import[^\n]*\n/gm, '');
  const js = stripTypeScriptTypes(src);
  const exports = {};
  const wrapped = js.replace(/^export\s+/gm, '') +
    '\nexports.readerLink = readerLink; exports.readerAllowsNavigation = readerAllowsNavigation; exports.readerHost = readerHost;';
  new Function('exports', 'url', 'containsHubUrlCredential', 'stripHubUrlCredentials', wrapped)(
    exports,
    { URL: { parseURL: (v) => new URL(v) } },
    containsHubUrlCredential,
    stripHubUrlCredentials
  );
  return exports;
}

function loadLinkReaderHarness(readerLinkMod, { address, signedUrl = false, onResign } = {}) {
  const source = readFileSync(path.join(ETS_ROOT, 'components/LinkReader.ets'), 'utf8');
  const structStart = source.indexOf('@ComponentV2\nexport struct LinkReader {');
  const fieldsStart = source.indexOf('  private controller:', structStart);
  const buildStart = source.indexOf('  build() {', structStart);
  const methodsSrc = source
    .slice(fieldsStart, buildStart)
    .replace(/@Monitor\([^)]*\)\s*/g, '')
    .replace(/private controller:[^\n]+/, '  private controller: Object;');

  const extractHandler = (name) => {
    const marker = `.${name}(`;
    const idx = source.indexOf(marker);
    let depth = 1;
    let i = idx + marker.length;
    while (i < source.length && depth > 0) {
      if (source[i] === '(') depth++;
      else if (source[i] === ')') depth--;
      i++;
    }
    return source.slice(idx + marker.length, i - 1).trim();
  };

  const loadedUrls = [];
  let refreshed = 0;
  const controller = {
    loadUrl(u) { loadedUrls.push(u); },
    stop() {},
    accessBackward() { return false; },
    refresh() { refreshed++; },
    backward() {}
  };

  const wrapped = `class Harness {
  address;
  signedUrl;
  onResign;
  onHost = () => {};
  env = { isCompactSlab: false, fontScale: 1 };
  paneWidth = 400;
  loading = true;
  failed = false;
  progress = 0;
  backward = false;
  constructor(address, signedUrl, onResign, controller) {
    this.address = address;
    this.signedUrl = signedUrl;
    this.onResign = onResign;
    this.controller = controller;
  }
${methodsSrc}
  fireControllerAttached() { return (${extractHandler('onControllerAttached')})(); }
  fireLoadIntercept(u) { return (${extractHandler('onLoadIntercept')})({ data: { getRequestUrl: () => u } }); }
  fireHttpErrorReceive(isMainFrame, code) { return (${extractHandler('onHttpErrorReceive')})({ request: { isMainFrame: () => isMainFrame }, response: { getResponseCode: () => code } }); }
  triggerRetry() { return this.handleRetry(); }
}`;

  const Harness = new Function(
    'readerLink',
    'readerAllowsNavigation',
    'readerHost',
    'Tokens',
    stripTypeScriptTypes(wrapped) + '\nreturn Harness;'
  )(readerLinkMod.readerLink, readerLinkMod.readerAllowsNavigation, readerLinkMod.readerHost, { isCompactWidth: () => false });

  const h = new Harness(address, signedUrl, onResign, controller);
  h.aboutToAppear();
  h.fireControllerAttached();
  return { h, loadedUrls, getRefreshed: () => refreshed };
}

test('ReaderLink strips untrusted token/sig, keeps sig only when allowSigned=true, and LinkReader auto-resigns on 401/403', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const mod = loadReaderLinkModule();

  assert.equal(
    mod.readerLink('https://hub.example/api/v1/remote-image?path=a.png&token=devtok&sig=v1.a.b#token=frag'),
    'https://hub.example/api/v1/remote-image?path=a.png'
  );
  assert.equal(
    mod.readerLink('https://hub.example/api/v1/remote-image?path=a.png&token=devtok&sig=v1.a.b', true),
    'https://hub.example/api/v1/remote-image?path=a.png&sig=v1.a.b'
  );

  let resignCount = 0;
  const initialSigned = 'https://hub.example/api/v1/remote-image?path=a.png&sig=v1.expired.mac';
  const freshSigned = 'https://hub.example/api/v1/remote-image?path=a.png&sig=v1.fresh1.mac';
  const retrySigned = 'https://hub.example/api/v1/remote-image?path=a.png&sig=v1.fresh2.mac';
  const { h, loadedUrls } = loadLinkReaderHarness(mod, {
    address: initialSigned,
    signedUrl: true,
    onResign: async () => {
      resignCount++;
      return resignCount === 1 ? freshSigned : retrySigned;
    }
  });
  t.after(() => h.aboutToDisappear());

  // Exact current signed URL is allowed; navigated credentialed URLs are intercepted (blocked)
  assert.equal(h.fireLoadIntercept(initialSigned), false);
  assert.equal(h.fireLoadIntercept('https://other.example/page?token=leaked'), true);
  assert.equal(h.fireLoadIntercept('https://other.example/page?sig=v1.leaked.mac'), true);
  assert.equal(h.fireLoadIntercept('https://other.example/clean'), false);

  // Main-frame 401 triggers one automatic fresh re-sign and reloads
  h.fireHttpErrorReceive(true, 401);
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(resignCount, 1);
  assert.deepEqual(loadedUrls, [freshSigned]);
  assert.equal(h.failed, false);

  // Second 403 does not loop endlessly; falls back to failed state
  h.fireHttpErrorReceive(true, 403);
  assert.equal(resignCount, 1);
  assert.equal(h.failed, true);

  // Explicit user Retry mints a new signed URL and reloads
  h.triggerRetry();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(resignCount, 2);
  assert.deepEqual(loadedUrls, [freshSigned, retrySigned]);
  assert.equal(h.failed, false);
});

// ---------------------------------------------------------------------------
// 6. ShellRoutes.openReader: tokenless /file links & signed API targets
// ---------------------------------------------------------------------------

function loadShellRoutesReaderSubject() {
  const src = readFileSync(path.join(ETS_ROOT, 'models/ShellRoutes.ets'), 'utf8');
  const start = src.indexOf('  private resolveReaderOwner(');
  const end = src.indexOf('  async restoreScope():', start);
  assert.ok(start > 0 && end > start);
  const methodsSrc = src.slice(start, end);

  class FakeResourceRow {
    id; title; kind; machine = ''; path = ''; group = ''; manager = ''; raw = '{}';
    constructor(id = '', title = '', kind = '') { this.id = id; this.title = title; this.kind = kind; }
    readData() { return JSON.parse(this.raw || '{}'); }
  }

  const mod = loadReaderLinkModule();
  const classSrc = `class Subject {
    constructor(model) {
      this._model = model;
      this.detailModel = model;
      this.detailOwner = model;
      this.shownName = '';
      this.shownParam = '';
      this.spacesShown = false;
      this.phoneSettingsShown = false;
      this.phoneSettingsDepth = -1;
      this.activityVisible = false;
      this.readerAddress = '';
      this.readerTitle = '';
      this.readerShown = false;
      this.readerSigned = false;
      this.readerSignTarget = '';
      this.readerSignOwner = undefined;
      this.readerSignGeneration = 0;
      this.readerSignScope = '';
      this.readerSignEpoch = 0;
      this.openedResources = [];
    }
    get model() { return this._model; }
    openPhoneConnectorSettings() {}
    openInboxHistory() {}
    openSpace() {}
    openSettings() {}
    openLinkedResource(row) { this.openedResources.push(row); return Promise.resolve(); }
${methodsSrc}
  }`;

  const env = {
    NavigationContext: { from: () => ({ scoped: false }), rowFrom: (s) => JSON.parse(s) },
    ResourceRow: FakeResourceRow,
    Wire: { payload: (keys, values) => Object.fromEntries(keys.map((k, i) => [k, values[i]])) },
    DemoRepository: { baseUrl: 'http://127.0.0.1:1/' },
    resolveSettingsRouteTarget: () => '',
    parseHubFileLink,
    parseSameOriginHubApiLink,
    isOptInHubModuleAllowed,
    EXTERNAL_REVIEW_MODULE_FEATURE,
    isPhoneConnectorSettingsLink: () => false,
    parseInboxHistoryRoute: () => null,
    parseXiaoYiUri: () => null,
    assistantCardResource: () => null,
    readerLink: mod.readerLink,
    readerHost: mod.readerHost,
    tr: (k) => k
  };

  return new Function(...Object.keys(env), stripTypeScriptTypes(classSrc) + '\nreturn Subject;')(...Object.values(env));
}

test('ShellRoutes.openReader routes tokenless /file links to RemoteDocument, signs /file?target=, and fails closed when url-sign unsupported', async () => {
  const Subject = loadShellRoutesReaderSubject();
  const errors = [];
  const signCalls = [];
  let signOutcome = { kind: 'signed', url: 'https://hub.example/api/v1/remote-image?path=shot.png&sig=v1.ok.mac', expiresAtMs: Date.now() + 300_000 };

  const owner = {
    demo: false,
    connected: true,
    features: ['modules', URL_SIGN_FEATURE],
    profile: { id: 'hub-1', name: 'Hub', manager: 'default', baseUrl: 'https://hub.example', addresses: [], viaAddresses: [] },
    selected: { manager: 'default' },
    sessions: [],
    conversations: [],
    isDetached: () => false,
    activeRouteUrl: () => 'https://hub.example',
    connectionGeneration: () => 1,
    scope: () => 'hub-1|default',
    owns: () => true,
    isExternalReviewModuleAllowed: () => false,
    resolveHubReaderLink: (addr) => resolveHubReaderLink(addr, ['https://hub.example']),
    reportError: (e) => errors.push(e.message),
    invalidateSignedHubUrl: () => {},
    signHubUrl: async (target, fresh) => {
      signCalls.push({ target, fresh });
      return signOutcome;
    }
  };

  const routes = new Subject(owner);

  // 1. Tokenless /file?machine=&path=&cwd= opens native RemoteDocument ResourceRow
  routes.openReader('/file?machine=mac-1&path=docs%2Fspec.md&cwd=%2Frepo&name=spec.md');
  assert.equal(routes.openedResources.length, 1);
  assert.equal(routes.openedResources[0].kind, 'file');
  assert.equal(routes.openedResources[0].machine, 'mac-1');
  assert.equal(routes.openedResources[0].path, 'docs/spec.md');
  assert.equal(routes.openedResources[0].readData().cwd, '/repo');
  assert.equal(routes.readerShown, false);

  // 2. /file?target=/api/v1/remote-image?path=shot.png mints fresh signed URL and opens signed LinkReader
  routes.openReader('https://hub.example/file?target=%2Fapi%2Fv1%2Fremote-image%3Fpath%3Dshot.png');
  await Promise.resolve();
  assert.equal(signCalls.length, 1);
  assert.deepEqual(signCalls[0], { target: '/api/v1/remote-image?path=shot.png', fresh: true });
  assert.equal(routes.readerShown, true);
  assert.equal(routes.readerSigned, true);
  assert.equal(routes.readerAddress, signOutcome.url);

  // 3. /file?target=/api/v1/review-shares/... respects opt-in external-review module gate
  routes.clearReader();
  routes.openReader('/file?target=%2Fapi%2Fv1%2Freview-shares%2Fsnap-1%2Frender');
  assert.equal(signCalls.length, 1, 'blocked by opt-in module gate before signing');
  assert.equal(routes.readerShown, false);
  assert.equal(errors.includes('preview_unavailable'), true);

  // 4. Direct same-origin /api/v1/ link with legacy ?token= strips token and re-signs cleanly
  routes.openReader('https://hub.example/api/v1/remote-image?path=shot.png&token=leaked-dev-token');
  await Promise.resolve();
  assert.equal(signCalls.length, 2);
  assert.equal(signCalls[1].target, '/api/v1/remote-image?path=shot.png');
  assert.equal(routes.readerAddress.includes('leaked-dev-token'), false);

  // 5. Unsupported hub fails closed without ever appending ?token=
  routes.clearReader();
  errors.length = 0;
  signOutcome = { kind: 'unsupported' };
  routes.openReader('/file?target=%2Fapi%2Fv1%2Fremote-image%3Fpath%3Dother.png');
  await Promise.resolve();
  assert.equal(routes.readerShown, false);
  assert.equal(routes.readerAddress, '');
  assert.equal(errors.includes('preview_unavailable'), true);

  // 6. External non-hub link strips any token/sig before opening LinkReader
  routes.openReader('https://docs.example.test/guide?token=abc&sig=v1.x.y&page=2');
  assert.equal(routes.readerShown, true);
  assert.equal(routes.readerSigned, false);
  assert.equal(routes.readerAddress, 'https://docs.example.test/guide?page=2');
});

// ---------------------------------------------------------------------------
// 7. Security source assertions across harmony/entry/src/main/ets/
// ---------------------------------------------------------------------------

function walkFiles(dir) {
  const out = [];
  for (const name of readdirSync(dir)) {
    const full = path.join(dir, name);
    const st = statSync(full);
    if (st.isDirectory()) out.push(...walkFiles(full));
    else if (full.endsWith('.ets') || full.endsWith('.ts')) out.push(full);
  }
  return out;
}

test('HarmonyOS sources never append durable device tokens to HTTP/WS URLs and wire url_sign + scrubbing', () => {
  const files = walkFiles(ETS_ROOT);
  const offenders = [];
  const tokenInUrlRe = /[?&#]token=(?:['"`]\s*\+|\\\$\{)/;
  for (const file of files) {
    const rel = path.relative(ETS_ROOT, file);
    const content = readFileSync(file, 'utf8');
    // DemoRepository.ets pair-codes generates a one-time pairing code (not a durable device token).
    if (rel === 'models/DemoRepository.ets') {
      assert.match(content, /'url_sign'/);
      assert.match(content, /parts\[1\] === 'url-sign'/);
      continue;
    }
    if (rel === 'core/HubUrlScrub.ts') continue;
    if (tokenInUrlRe.test(content)) {
      offenders.push(rel);
    }
  }
  assert.deepEqual(offenders, [], `Found device-token-in-URL construction in: ${offenders.join(', ')}`);

  // Verify RemoteDocument forwards optional cwd from tokenless /file links
  const remoteDocSrc = readFileSync(path.join(ETS_ROOT, 'models/RemoteDocument.ets'), 'utf8');
  assert.match(remoteDocSrc, /Wire\.text\(row\.readData\(\),\s*'cwd'\)/);
  assert.match(remoteDocSrc, /&cwd='/);

  // Verify Conversation copy scrubs hub URL credentials
  const convSrc = readFileSync(path.join(ETS_ROOT, 'components/Conversation.ets'), 'utf8');
  assert.match(convSrc, /stripHubUrlCredentialsInText\(/);

  // Verify ClientModel exposes url-sign and clears cache on owner reset
  const clientSrc = readFileSync(path.join(ETS_ROOT, 'models/ClientModel.ets'), 'utf8');
  assert.match(clientSrc, /createClientUrlSigner\(/);
  assert.match(clientSrc, /this\.urlSigner\?\.clearCache\(\)/);
  assert.equal(URL_SIGN_ENDPOINT, '/api/v1/auth/url-sign');
});
