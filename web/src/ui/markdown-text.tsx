import type { Ref } from "react";
import { assistantCardText } from "../lib/assistant-blocks";

/** The readable reply while its renderer loads, or when the reply is too long to parse. */
export function MarkdownText({ text, small, compact, ref }: { text: string; small?: boolean; compact?: boolean; ref?: Ref<HTMLDivElement> }) {
  return <div ref={ref} className={`prose-j whitespace-pre-wrap break-words select-text ${small ? "prose-sm" : ""} ${compact ? "prose-compact" : ""}`}>{assistantCardText(text)}</div>;
}
