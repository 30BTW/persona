// Which files beside an HTML page its preview reads when the page's scripts and network are both on (docs/web/web.md
// "HTML preview", spec/fixtures/html-preview-reads; the iPhone's HTMLReadScope keeps the same rule): files below one of
// the roots with no folder or file name below that root starting with a dot, of a kind a web page loads. The roots are
// the page's folder and the conversation's folder. The page's folder reaches only the files directly in it when it is
// `/`, the home folder or above it. The conversation's folder counts only when it is absolute (`~` read against the
// home folder), the computer's home folder is known, and it is none of those. The computer checks the same read again
// with links followed (file/download's `within`, given the roots' folders). Pure; html-read-scope.test.ts.
// With no read scope, unscopedPageFolder and unscopedRef say where a page reads, a page named from an unknown home folder
// as written (`~/…`).

/** The file extensions a page may load, lower case: the iPhone's HTMLPageSite.types. */
export const PAGE_FILE_TYPES: ReadonlySet<string> = new Set([
  "html", "htm", "css", "js", "mjs", "json", "map", "txt", "csv", "tsv", "md", "xml", "wasm",
  "svg", "png", "jpg", "jpeg", "gif", "webp", "avif", "bmp", "ico",
  "woff", "woff2", "ttf", "otf",
  "mp3", "wav", "ogg", "oga", "m4a", "aac", "mp4", "m4v", "webm", "mov",
]);

/** A folder the page may read in, absolute and clean, and whether its subfolders too. */
export interface HtmlReadRoot {
  folder: string;
  subfolders: boolean;
}

export interface HtmlReadScope {
  /** The page's folder first. */
  roots: HtmlReadRoot[];
}

/** A computer's path, absolute and clean with `/` between names, or null when it is refused: the verbatim and device
 * forms (`\\?\`, `\\.\`), a drive with no slash after it (`C:foo`), a network path with no share, a colon in a
 * name, or a relative path. Backslashes separate names; a drive (`C:/…`) or a share (`//server/share/…`) is never
 * climbed above, and its root ends in `/` as `/` does. */
export function normalizeComputerPath(path: string | null | undefined): string | null {
  if (path == null) return null;
  const head = path.slice(0, 4);
  if (head === "\\\\?\\" || head === "\\\\.\\" || head === "//?/" || head === "//./") return null;
  const p = path.replace(/\\/g, "/");
  let prefix: string;
  let segs: string[];
  if (p.startsWith("//")) {
    const rest = p.slice(2).split("/");
    if (rest.length < 2 || !rest[0] || !rest[1] || rest[0].includes(":") || rest[1].includes(":")) return null;
    prefix = `//${rest[0]}/${rest[1]}`;
    segs = rest.slice(2);
  } else {
    const drive = /^([A-Za-z]):(.*)$/s.exec(p);
    if (drive) {
      if (drive[2] && !drive[2].startsWith("/")) return null;
      prefix = `${drive[1]}:`;
      segs = drive[2].split("/");
    } else if (p.startsWith("/")) {
      prefix = "";
      segs = p.split("/");
    } else return null;
  }
  const parts: string[] = [];
  for (const seg of segs) {
    if (seg === "" || seg === ".") continue;
    if (seg.includes(":")) return null;
    if (seg === "..") parts.pop();
    else parts.push(seg);
  }
  return `${prefix}/${parts.join("/")}`;
}

/** A Windows path (a drive or a share): its names compare in any letter case. */
function windowsPath(path: string): boolean {
  return path.startsWith("//") || /^[A-Za-z]:\//.test(path);
}

/** `path` as names compare on its computer. */
function pathKey(path: string): string {
  return windowsPath(path) ? path.toLowerCase() : path;
}

/** `path` with a leading `~` written as `home`. */
export function expandHome(path: string, home?: string | null): string {
  if (!home || !(path === "~" || path.startsWith("~/"))) return path;
  // A home folder that ends in a separator (`/`, `C:\`) is not doubled: `~/a` under `/` is `/a`, never `//a`, a share.
  return path === "~" ? home : home.replace(/[\\/]+$/, "") + path.slice(1);
}

/** The folder a page is in on its computer, normalized (normalizeComputerPath), or null when its path is refused. */
export function pageFolder(page: string, home?: string | null): string | null {
  const p = normalizeComputerPath(expandHome(page, home));
  if (p == null || p.endsWith("/")) return null;
  const cut = p.lastIndexOf("/");
  return normalizeComputerPath(p.slice(0, cut).endsWith(":") || cut === 0 ? p.slice(0, cut + 1) : p.slice(0, cut));
}

/** A path named from the home folder (`~`, `~/…`). */
const fromHome = (p: string) => p === "~" || p.startsWith("~/");

/** `path` (normalized) under the stand-in home folder `h`, written from `~` again; null when it is not under it. */
const underHome = (path: string | null, h: string) => (path === h ? "~" : path?.startsWith(h + "/") ? "~" + path.slice(h.length) : null);

/** What `at` gives under two different stand-in home folders, written from `~`; null when it is refused or climbs out
 *  of the home folder (it then lands apart under the two, and cannot come back into both). */
function asWritten(at: (stand: string) => string | null): string | null {
  const path = underHome(at("/~"), "/~");
  return path != null && path === underHome(at("/~~"), "/~~") ? path : null;
}

/** The folder of a file read with no read scope: as `pageFolder`, and with the home folder unknown, the folder of a
 *  file named from it (`~/…`) as written (`~/…`, its computer resolving `~`), refused as for any file and never above
 *  the home folder. */
export function unscopedPageFolder(page: string, home?: string | null): string | null {
  return home || !fromHome(page) ? pageFolder(page, home) : asWritten((stand) => pageFolder(page, stand));
}

/** Where a reference points with no read scope: as `localRef`, and from a folder written from `~` the same way under
 *  stand-in home folders, as written and never out of the home folder. */
export function unscopedRef(dir: string | null, ref: string): string | null {
  return dir == null || !fromHome(dir) ? localRef(dir, ref) : asWritten((stand) => localRef(stand + dir.slice(1), ref));
}

/** Where a reference written in a page points from the folder `dir` (normalized), or null when it is no local file:
 * a URL, a network or absolute path, or one refused (normalizeComputerPath). The query and fragment go first, then
 * percent-escapes are decoded once, then backslashes separate names. */
export function localRef(dir: string | null, ref: string): string | null {
  if (dir == null) return null;
  let r = ref.trim().replace(/[?#].*$/s, "");
  try {
    r = decodeURIComponent(r);
  } catch {
    // not percent-encoded as a whole: as written
  }
  if (r === "" || r.startsWith("/") || r.startsWith("\\") || /^[A-Za-z][A-Za-z0-9+.-]*:/.test(r)) return null;
  return normalizeComputerPath(`${dir.endsWith("/") ? dir : `${dir}/`}${r.replace(/\\/g, "/")}`);
}

/** A root ends in `/` (`/`, `C:/`, `//server/share/`). */
function isRoot(folder: string): boolean {
  return folder.endsWith("/");
}

/** `/` (or a drive's or share's root), the home folder or a folder above it (only the roots when the home folder is
 * unknown). */
function wide(folder: string, home: string | null): boolean {
  if (isRoot(folder)) return true;
  if (home == null) return false;
  const f = pathKey(folder);
  const h = pathKey(home);
  return f === h || h.startsWith(`${f}/`);
}

/** `page`: the page's path on the computer; `cwd`: the conversation's folder; `home`: the computer's home folder. */
export function htmlReadScope(page: string, cwd?: string | null, home?: string | null): HtmlReadScope {
  const folder = pageFolder(page, home);
  if (folder == null) return { roots: [] };
  const h = home ? normalizeComputerPath(home) : null;
  const roots: HtmlReadRoot[] = [{ folder, subfolders: !wide(folder, h) }];
  if (h != null && cwd != null) {
    const c = normalizeComputerPath(expandHome(cwd, home));
    if (c != null && !wide(c, h) && pathKey(c) !== pathKey(folder)) roots.push({ folder: c, subfolders: true });
  }
  return { roots };
}

/** Whether the preview reads `path`, a local reference as localRef gives it. */
export function readsFile(scope: HtmlReadScope, path: string | null): boolean {
  const p = normalizeComputerPath(path);
  if (p == null) return false;
  const name = p.slice(p.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  if (dot <= 0 || !PAGE_FILE_TYPES.has(name.slice(dot + 1).toLowerCase())) return false;
  return scope.roots.some((root) => {
    const prefix = root.folder.endsWith("/") ? root.folder : `${root.folder}/`;
    if (!pathKey(p).startsWith(pathKey(prefix))) return false;
    const below = p.slice(prefix.length).split("/");
    if (!root.subfolders && below.length !== 1) return false;
    return below.every((seg) => seg !== "" && !seg.startsWith("."));
  });
}
