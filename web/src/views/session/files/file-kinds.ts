// Which icon a file's name gets: the one table behind FileGlyph (file-glyph.tsx), which loads it after the first screen.
import { DELIMITED_EXTS, extOf, IMAGE_EXTS, OFFICE_CONVERTED, OFFICE_RENDERED, WORKBOOK_EXTS } from "../../../lib/files";
import type { IconName } from "../../../ui/icons";

/** Extensions a listing gives an icon of their own family; any other extension is code, and a name without one a plain file. */
const LISTED = new Map<string, IconName>([
  ...IMAGE_EXTS.map((ext) => [ext, "image"] as const),
  ...["md", "markdown", "txt", "rst", "log", "rtf", ...OFFICE_RENDERED, ...OFFICE_CONVERTED].map((ext) => [ext, "book"] as const),
  ...["json", "jsonl", "yml", "yaml", "toml", "plist", "xml", "ini", "env", "lock"].map((ext) => [ext, "braces"] as const),
  ...[...DELIMITED_EXTS, ...WORKBOOK_EXTS].map((ext) => [ext, "sheet"] as const),
  // Archives, installers, binaries, media and fonts: a plain file, not code (#4883: a .zip drew the <> glyph).
  ...[
    "pdf",
    ...["zip", "gz", "tgz", "tar", "bz2", "xz", "zst", "7z", "rar", "dmg", "pkg", "iso", "deb", "rpm", "apk", "ipa", "jar", "whl"],
    ...["exe", "bin", "dll", "so", "dylib", "a", "o", "class", "wasm", "dat", "sqlite", "db"],
    ...["mp3", "wav", "flac", "m4a", "aac", "ogg", "opus", "mp4", "mov", "m4v", "webm", "mkv", "avi"],
    ...["woff", "woff2", "ttf", "otf"],
  ].map((ext) => [ext, "file"] as const),
]);

/** What a link in a message tells apart beyond a listing. A language is said by the file's name beside the icon, not by
 *  letters drawn in it: Go, Python, TypeScript and JavaScript share file-code. */
const INLINE = new Map<string, IconName>([
  ...["py", "go", "ts", "tsx", "js", "jsx"].map((ext) => [ext, "file-code"] as const),
  ...["md", "markdown"].map((ext) => [ext, "file-text"] as const),
  ...["sh", "bash", "zsh"].map((ext) => [ext, "terminal"] as const),
  ["sql", "database"],
]);

/** The icon of a file by its name, in a listing or (`inline`) before a link's words. */
export function fileIcon(name: string, inline?: boolean): IconName {
  const ext = extOf(name);
  return (inline && INLINE.get(ext)) || (ext ? (LISTED.get(ext) ?? "code") : "file");
}
