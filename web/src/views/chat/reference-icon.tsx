import type { ContextRef } from "../../lib/links";
import { Icon, type IconName } from "../../ui/icons";
import { FileGlyph } from "../session/files/file-glyph";

const ICONS: Partial<Record<ContextRef["kind"], IconName>> = { skill: "sparkles", workspace: "folder", repository: "git" };

/** The icon of an `@` reference in the words of a message: a file's own (views/session/files/file-kinds.ts), else its kind's. */
export function ReferenceIcon({ of }: { of: Pick<ContextRef, "kind" | "title" | "attrs"> }) {
  const path = of.attrs?.path ?? of.title;
  if (of.kind === "file") return <FileGlyph name={path} dir={path.endsWith("/")} size={14} className="inline-reference-icon" />;
  return <Icon name={ICONS[of.kind] ?? "chat"} size={14} className="inline-reference-icon" />;
}
