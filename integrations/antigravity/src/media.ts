import { constants, type BigIntStats } from "node:fs";
import { lstat, open, readlink, realpath } from "node:fs/promises";
import { basename, dirname, isAbsolute, join, posix, relative, sep, win32 } from "node:path";
import { fileURLToPath } from "node:url";

const MAX_IMAGE_BYTES = 1152 * 1024;
const MAX_IMAGE_BASE64 = (MAX_IMAGE_BYTES / 3) * 4;
const WINDOWS = process.platform === "win32";
const WINDOWS_DEVICE = /^(?:con(?:in\$|out\$)?|prn|aux|nul|(?:com|lpt)[1-9¹²³])[ ]*(?:\.|$)/i;

type SignatureGroup = readonly [offset: number, ...signatures: Buffer[]];

const IMAGE_SIGNATURES = new Map<string, readonly SignatureGroup[]>([
  ["image/png", [[0, Buffer.from("89504e470d0a1a0a", "hex")]]],
  ["image/jpeg", [[0, Buffer.from("ffd8ff", "hex")]]],
  ["image/gif", [[0, Buffer.from("GIF87a"), Buffer.from("GIF89a")]]],
  ["image/webp", [[0, Buffer.from("RIFF")], [8, Buffer.from("WEBPVP8")]]],
]);

export interface MediaReference {
  mime_type: string;
  uri?: string | null;
  data?: string | null;
}

export interface DecodedMediaImage {
  mime: string;
  data: string;
}

export function isImageReference(media: unknown): media is MediaReference {
  if (!media || typeof media !== "object") return false;
  const candidate = media as Partial<MediaReference>;
  return (
    typeof candidate.mime_type === "string" &&
    IMAGE_SIGNATURES.has(candidate.mime_type) &&
    (candidate.uri == null || typeof candidate.uri === "string") &&
    (candidate.data == null || typeof candidate.data === "string") &&
    Boolean(candidate.uri || candidate.data)
  );
}

export function localMediaPath(uri: string, windows: boolean = WINDOWS): string {
  const paths = windows ? win32 : posix;
  let path = uri;
  if (/^file:\/\//i.test(uri)) {
    if (!/^file:\/\/(?:localhost)?\//i.test(uri) || /[?#\x00-\x1f\x7f\\]/.test(uri)) return "";
    try {
      path = fileURLToPath(uri, { windows });
    } catch {
      return "";
    }
    if (!paths.isAbsolute(path)) return "";
  }
  const drive = windows && /^[a-z]:[\\/]/i.test(path);
  if (
    /^[\\/]{2}/.test(path) ||
    path.includes("\0") ||
    (windows
      ? (paths.isAbsolute(path) && !drive) || (drive ? path.slice(2) : path).includes(":")
      : !paths.isAbsolute(path) && /^[a-z][a-z\d+.-]*:/i.test(path))
  ) {
    return "";
  }
  path = paths.normalize(path);
  if (
    escapes(path, paths.sep) ||
    (windows && path.split(paths.sep).some((part) => WINDOWS_DEVICE.test(part)))
  ) {
    return "";
  }
  return path;
}

function escapes(path: string, separator: string = sep): boolean {
  return path === ".." || path.startsWith(`..${separator}`);
}

function inside(brain: string, path: string): boolean {
  const rest = relative(brain, path);
  return !isAbsolute(rest) && !escapes(rest);
}

function validFile(stat: BigIntStats): boolean {
  return stat.isFile() && stat.size > 0n && stat.size <= BigInt(MAX_IMAGE_BYTES);
}

function sameFile(before: BigIntStats, after: BigIntStats): boolean {
  return before.dev === after.dev && before.ino === after.ino;
}

async function readImageFile(uri: string, brainDir: string): Promise<Buffer | undefined> {
  let path = localMediaPath(uri);
  if (!path || (!WINDOWS && (!constants.O_NOFOLLOW || !constants.O_NONBLOCK))) return undefined;
  const flags = WINDOWS
    ? constants.O_RDONLY
    : constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK;
  let brain: string | undefined;
  if (!isAbsolute(path)) {
    brain = join(await realpath(dirname(brainDir)), basename(brainDir));
    if (!(await lstat(brain)).isDirectory()) return undefined;
    const parent = await realpath(join(brain, dirname(path)));
    if (!inside(brain, parent)) return undefined;
    path = join(parent, basename(path));
  }
  const before = await lstat(path, { bigint: true });
  if (!validFile(before)) return undefined;
  const file = await open(path, flags);
  try {
    const after = await file.stat({ bigint: true });
    if (!sameFile(before, after) || !validFile(after)) return undefined;
    if (brain || WINDOWS) {
      const openedPath =
        process.platform === "linux" ? await readlink(`/proc/self/fd/${file.fd}`) : await realpath(path);
      if (
        (brain && !inside(brain, openedPath)) ||
        (WINDOWS && !isAbsolute(localMediaPath(openedPath))) ||
        !sameFile(after, await lstat(openedPath, { bigint: true }))
      ) {
        return undefined;
      }
    }
    const size = Number(after.size);
    const buffer = Buffer.allocUnsafe(size + 1);
    let length = 0;
    while (length < buffer.length) {
      const { bytesRead } = await file.read(buffer, length, buffer.length - length, length);
      if (!bytesRead) break;
      length += bytesRead;
    }
    if (length === size) return buffer.subarray(0, size);
    return undefined;
  } finally {
    await file.close();
  }
}

export async function readMediaImage(
  media: MediaReference,
  brainDir: string,
): Promise<DecodedMediaImage | undefined> {
  const mime = media.mime_type;
  const signatureGroups = IMAGE_SIGNATURES.get(mime);
  if (!signatureGroups) return undefined;
  let bytes: Buffer | undefined;
  let data: string | undefined;
  if (media.uri) {
    try {
      bytes = await readImageFile(media.uri, brainDir);
    } catch {
      return undefined;
    }
  } else if (typeof media.data === "string" && media.data.length <= MAX_IMAGE_BASE64) {
    data = media.data;
    bytes = Buffer.from(data, "base64");
    if (bytes.toString("base64") !== data) return undefined;
  }
  if (!bytes?.length || bytes.length > MAX_IMAGE_BYTES) return undefined;
  const matched = signatureGroups.every(([offset, ...signatures]) =>
    signatures.some((signature) => bytes.subarray(offset, offset + signature.length).equals(signature)),
  );
  if (!matched) return undefined;
  return { mime, data: data ?? bytes.toString("base64") };
}
