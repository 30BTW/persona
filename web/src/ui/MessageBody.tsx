import type { Ref } from "react";
import { MarkdownOnDemand } from "./MarkdownOnDemand";

/** Keep the measured answer and its Markdown together. Actions and card ownership live in the transcript. */
export function MessageBody({ ref, text, mid, cwd, itemId, fingerprint, live, fade }: {
  ref: Ref<HTMLDivElement>;
  text: string;
  mid?: string;
  cwd?: string;
  itemId?: string;
  fingerprint?: string;
  live: boolean;
  fade?: boolean;
}) {
  return (
    <div ref={ref} className="[&_.prose-j]:text-[length:var(--chat-body)]! [&_.prose-j]:leading-[1.6]!" data-answer={live ? "streaming" : true} data-source-fingerprint={fingerprint} data-items={itemId}>
      <MarkdownOnDemand text={text} mid={mid} cwd={cwd} replyItem={itemId} streaming={live || undefined} fade={fade || undefined} lineBreaks />
    </div>
  );
}
