// Chat links, the files panel, file cards and the palette share these glyphs. Keep them apart from parts.tsx (#17321).
import { onDemand } from "../../../lib/on-demand";
import { Icon } from "../../../ui/icons";

/** The table of icons by file type, off the first screen: it loads with the first file drawn. */
export const fileKinds = onDemand(() => import("./file-kinds"));

/** A file's icon in the color of its kind, or a folder's. Until the table is in, and when it cannot load, a file has the
 *  plain file icon at the same size, so nothing moves when its own comes. An `inline` one goes before a link's words; a
 *  kind without a color, and a `quiet` icon (a deleted or viewed file's), takes the color of its place. */
export function FileGlyph({ name, dir, size = 16, inline, quiet, className = "shrink-0 text-ink-3" }: { name: string; dir?: boolean; size?: number; inline?: boolean; quiet?: boolean; className?: string }) {
  const kinds = fileKinds.useModule(!dir);
  const kind = dir ? undefined : kinds?.fileKind(name);
  return <Icon name={dir ? "folder" : (kind?.icon ?? "file")} size={size} className={inline ? "path-link-glyph" : className} style={kind?.color && !quiet ? { color: kind.color, opacity: 1 } : undefined} />;
}
