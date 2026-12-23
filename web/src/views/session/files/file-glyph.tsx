// Chat links, the files panel and the palette share these glyphs. Keep them apart from parts.tsx (#17321).
import { onDemand } from "../../../lib/on-demand";
import { Icon } from "../../../ui/icons";

/** The table of icons by file type, off the first screen: it loads with the first file drawn. */
export const fileKinds = onDemand(() => import("./file-kinds"));

/** A file's icon, or a folder's. Until the table is in, and when it cannot load, a file has the plain file icon at the same
 *  size, so nothing moves when its own comes.
 *  Listings use the base file families. Inline marks inherit the link color and distinguish common languages. */
export function FileGlyph({ name, dir, size = 16, inline }: { name: string; dir?: boolean; size?: number; inline?: boolean }) {
  const kinds = fileKinds.useModule(!dir);
  return <Icon name={dir ? "folder" : (kinds?.fileIcon(name, inline) ?? "file")} size={size} className={inline ? "path-link-glyph" : "shrink-0 text-ink-3"} />;
}
