// Verified local bundle image assets for Tier 1 extension Web pages (#22675): the trusted host builds an immutable
// path -> data:image/(png|webp|jpeg);base64,... table from the extension's sealed snapshot before handing operations
// to the display frame. Zero network fetches, zero external URLs, zero SVG/HTML smuggling: every asset's path is
// normalized fail-closed and its decoded magic bytes must match its declared media type.
import { BUNDLE_ASSETS_BYTES_MOST, BUNDLE_ASSETS_COUNT_MOST, BUNDLE_IMAGE_BYTES_MOST } from "./limits";

export type VerifiedImageMediaType = "image/png" | "image/webp" | "image/jpeg";

const DATA_IMAGE_RE = /^data:(image\/(?:png|webp|jpeg));base64,([a-z0-9+/=\s]+)$/i;
const SAFE_SEGMENT_RE = /^[A-Za-z0-9._-]+$/;

/**
 * Normalizes a relative bundle asset path (for example "./assets/tiles/1m.png" -> "assets/tiles/1m.png").
 * Rejects absolute paths, path traversal (".."), schemes ("https:", "data:", "javascript:"), backslashes,
 * query strings, fragments, and control characters.
 */
export function normalizeBundleAssetPath(raw: string): string | null {
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 256) return null;
  if (trimmed.startsWith("/") || trimmed.startsWith("\\") || trimmed.includes("\\")) return null;
  if (/[?#\u0000-\u001f\u007f]/.test(trimmed)) return null;
  if (/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(trimmed)) return null;

  const rawParts = trimmed.split("/");
  const out: string[] = [];
  for (const part of rawParts) {
    if (!part || part === ".") continue;
    if (part === ".." || part.length > 128 || !SAFE_SEGMENT_RE.test(part)) return null;
    out.push(part);
  }
  return out.length > 0 ? out.join("/") : null;
}

/** Decodes the first `maxBytes` of a base64 payload to inspect file signatures without decoding huge blobs twice. */
function decodeBase64Prefix(cleanBase64: string, maxBytes = 16): Uint8Array | null {
  if (!cleanBase64 || cleanBase64.length % 4 === 1) return null;
  const paddedLen = Math.min(cleanBase64.length, Math.ceil(maxBytes / 3) * 4);
  let slice = cleanBase64.slice(0, paddedLen);
  while (slice.length % 4 !== 0) slice += "=";
  try {
    const bin = atob(slice);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  } catch {
    return null;
  }
}

/** Detects verified raster image type strictly from file magic bytes (PNG, JPEG, WebP). */
export function detectImageMediaType(bytes: Uint8Array): VerifiedImageMediaType | null {
  if (bytes.length >= 8 &&
    bytes[0] === 0x89 && bytes[1] === 0x50 && bytes[2] === 0x4e && bytes[3] === 0x47 &&
    bytes[4] === 0x0d && bytes[5] === 0x0a && bytes[6] === 0x1a && bytes[7] === 0x0a) {
    return "image/png";
  }
  if (bytes.length >= 3 && bytes[0] === 0xff && bytes[1] === 0xd8 && bytes[2] === 0xff) {
    return "image/jpeg";
  }
  if (bytes.length >= 12 &&
    bytes[0] === 0x52 && bytes[1] === 0x49 && bytes[2] === 0x46 && bytes[3] === 0x46 &&
    bytes[8] === 0x57 && bytes[9] === 0x45 && bytes[10] === 0x42 && bytes[11] === 0x50) {
    return "image/webp";
  }
  return null;
}

/**
 * Verifies a host-supplied image data URL: strictly image/png, image/webp, or image/jpeg with valid base64,
 * matching magic bytes, and length within `maxBytes`. Returns a canonical whitespace-free data URL or null.
 */
export function verifyBundleImageDataUrl(raw: string, maxBytes = BUNDLE_IMAGE_BYTES_MOST): string | null {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > maxBytes) return null;
  const m = DATA_IMAGE_RE.exec(raw.trim());
  if (!m) return null;
  const mediaType = m[1].toLowerCase() as VerifiedImageMediaType;
  const payload = m[2].replace(/\s+/g, "");
  if (!payload || !/^[A-Za-z0-9+/]+={0,2}$/.test(payload) || payload.length % 4 !== 0) return null;
  const header = decodeBase64Prefix(payload, 16);
  if (!header || detectImageMediaType(header) !== mediaType) return null;
  const canonical = `data:${mediaType};base64,${payload}`;
  return canonical.length <= maxBytes ? canonical : null;
}

export interface BundleAssetLimits {
  maxImageBytes?: number;
  maxTotalBytes?: number;
  maxCount?: number;
}

/**
 * Builds an immutable map of normalized relative bundle paths -> verified raster data URLs.
 * Unverified, oversized, traversal, or non-raster entries are dropped fail-closed.
 */
export function buildVerifiedBundleAssets(
  rawAssets: Readonly<Record<string, string>> | null | undefined,
  limits: BundleAssetLimits = {},
): ReadonlyMap<string, string> {
  const out = new Map<string, string>();
  if (!rawAssets || typeof rawAssets !== "object") return out;
  const maxImageBytes = limits.maxImageBytes ?? BUNDLE_IMAGE_BYTES_MOST;
  const maxTotalBytes = limits.maxTotalBytes ?? BUNDLE_ASSETS_BYTES_MOST;
  const maxCount = limits.maxCount ?? BUNDLE_ASSETS_COUNT_MOST;
  let totalBytes = 0;

  for (const [rawPath, rawUrl] of Object.entries(rawAssets)) {
    if (out.size >= maxCount) break;
    const path = normalizeBundleAssetPath(rawPath);
    if (!path) continue;
    const verified = verifyBundleImageDataUrl(rawUrl, maxImageBytes);
    if (!verified) continue;
    if (totalBytes + verified.length > maxTotalBytes) continue;
    totalBytes += verified.length;
    out.set(path, verified);
  }
  return out;
}
