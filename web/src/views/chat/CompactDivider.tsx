// Where the context was compacted (lib/compaction.ts): a hairline across the chat, what is known about it in the middle;
// the notices folded into it show on hover.
import { compactionLabel, compactionNoteText } from "../../lib/compaction";
import { clock } from "../../lib/format";
import type { Item } from "../../lib/types";

export function CompactDivider({ item }: { item: Item }) {
  const label = compactionLabel(item.compact);
  const notes = [...(item.compact?.notes ?? []).map(compactionNoteText), item.ts ? clock(item.ts) : ""].filter(Boolean).join("\n");
  return (
    <div role="separator" aria-label={label} title={notes || undefined} className="flex min-w-0 items-center gap-3 py-1 text-submeta text-ink-3" data-compact-divider>
      <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
      <span className="min-w-0 truncate whitespace-nowrap">{label}</span>
      <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
    </div>
  );
}
