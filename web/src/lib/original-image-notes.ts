// Lazy-only parser and binding helpers for `<attached_images>` `original[<idx>]:<path>` metadata lines.
// Imported only by lazy photo/viewer chunks (AttachedPhotos, InlinePhotos, ImageViewer), keeping the first screen untouched.
import type { Item } from "./types";

// Matches POSIX absolute/home paths (`/...`, `~...`, `//server/share/...`), Windows drive absolute paths
// (`C:\...`, `C:/...`), and Windows UNC paths (`\\server\share\...`), while rejecting relative paths and
// ASCII control characters (0x00-0x1f, 0x7f) to mirror Go's `validOriginalPathValue`.
const ORIGINAL_LINE_RE = /^original\[(\d+)\]:((?:[/~]|[A-Za-z]:[\\/]|\\\\[^\\/\x00-\x1f\x7f]+[\\/][^\\/\x00-\x1f\x7f]+(?:[\\/]|$))[^\x00-\x1f\x7f]*)$/;
const ATTACHED_BLOCK_RE = /<attached_images>([\s\S]*?)<\/attached_images>/g;

/** Extract 0-based `original[<idx>]:<path>` mappings from any `<attached_images>` blocks inside `text`. */
export function parseOriginalImageLines(text: string): Record<number, string> | undefined {
  if (!text || !text.includes("<attached_images>")) return undefined;
  let out: Record<number, string> | undefined;
  for (const block of text.matchAll(ATTACHED_BLOCK_RE)) {
    for (const line of block[1].split("\n")) {
      const m = ORIGINAL_LINE_RE.exec(line.trim());
      if (!m) continue;
      out ??= {};
      const idx = +m[1];
      if (!(idx in out)) out[idx] = m[2];
    }
  }
  return out;
}

/** Extract `original[<idx>]:<path>` mappings from a user message's raw transcript items. */
export function parseAttachedImageOriginals(raw: readonly Item[]): Record<number, string> | undefined {
  let out: Record<number, string> | undefined;
  for (const it of raw) {
    if (it.role !== "user" || it.kind !== "text" || !it.text) continue;
    const found = parseOriginalImageLines(it.text);
    if (found) out = { ...found, ...out };
  }
  return out;
}

/** Bind parsed `original[<idx>]:<path>` metadata from text items onto matching user image items in the same entry.
 *  Pure: returns new item objects when binding is needed and never mutates inputs. */
export function bindOriginalImageItems(items: readonly Item[]): Item[] {
  const originalsByEntry = new Map<string, Record<number, string>>();
  for (const it of items) {
    if (it.role !== "user" || it.kind !== "text" || !it.text) continue;
    const found = parseOriginalImageLines(it.text);
    if (!found) continue;
    const entry = it.id.split("#")[0];
    originalsByEntry.set(entry, { ...found, ...originalsByEntry.get(entry) });
  }
  const indexByEntry = new Map<string, number>();
  const bound: Item[] = [];
  for (const it of items) {
    if (it.kind !== "image") continue;
    if (it.role === "user" && !it.tool_use_id) {
      const entry = it.id.split("#")[0];
      const idx = indexByEntry.get(entry) ?? 0;
      indexByEntry.set(entry, idx + 1);
      const orig = originalsByEntry.get(entry)?.[idx];
      if (orig && it.image && !it.image.original_path) {
        bound.push({ ...it, image: { ...it.image, original_path: orig } });
        continue;
      }
    }
    bound.push(it);
  }
  return bound;
}

/** Filter out any `<attached_images>` path that duplicates an inline user image's preserved `original_path`
 *  in the same message, preventing double-rendering in `MessagePictures` + `AttachedPhotos`. */
export function dedupeAttachedPhotoPaths(
  paths: readonly string[],
  raw: readonly Item[],
  originals?: Record<number, string>,
): string[] {
  if (!paths.length) return [];
  const inlineImages = raw.filter((it) => it.role === "user" && it.kind === "image" && !it.tool_use_id);
  if (!inlineImages.length) return [...paths];
  const bound = new Set<string>();
  inlineImages.forEach((im, idx) => {
    const p = im.image?.original_path || originals?.[idx];
    if (p) bound.add(p);
  });
  return bound.size ? paths.filter((p) => !bound.has(p)) : [...paths];
}
