import { url } from '@kit.ArkTS';
import { containsHubUrlCredential, stripHubUrlCredentials } from '../core/HubUrlScrub';

// Reader navigation has no Hub authorization headers or native application bridge.
// Untrusted links always strip `token` and `sig` query/fragment credentials.
// Freshly minted short-lived Hub signed URLs set `allowSigned = true`, which still strips
// any `token` parameter while keeping the single-use `sig` parameter for that load.
export function readerLink(value: string, allowSigned: boolean = false): string {
  if (!value || value.length > 8192 || /[\r\n\\]/.test(value)) return '';
  try {
    const parsed = url.URL.parseURL(value);
    if (!['https:', 'http:'].includes(parsed.protocol.toLowerCase()) || !parsed.hostname || parsed.username || parsed.password) return '';
    return stripHubUrlCredentials(parsed.toString(), { preserveSig: allowSigned });
  } catch (_) { return ''; }
}
export function readerAllowsNavigation(requestUrl: string, currentSignedUrl: string = ''): boolean {
  if (!requestUrl) return false;
  if (currentSignedUrl && requestUrl === currentSignedUrl) return !!readerLink(requestUrl, true);
  if (containsHubUrlCredential(requestUrl)) return false;
  return !!readerLink(requestUrl, false);
}
export function readerHost(value: string): string {
  try { return url.URL.parseURL(readerLink(value)).hostname; } catch (_) { return ''; }
}
