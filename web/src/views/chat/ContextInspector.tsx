import { useState } from "react";
import { t } from "../../i18n";
import { INSPECTOR_BUCKETS, segmentPreview, type buildContextInspector, type ContextSegment, type InspectorBucketKey } from "../../lib/context-inspector";
import { formatTokens, USAGE_COLOR } from "../../lib/tokens";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export const INSPECTOR_COLORS: Record<InspectorBucketKey, string> = {
  system_and_rules: USAGE_COLOR.cache_write, tools_and_mcp: USAGE_COLOR.cache_read,
  persona_context: USAGE_COLOR.in, turns_and_outputs: USAGE_COLOR.out,
};
export const inspectorLabel = (key: InspectorBucketKey) => t(`chat-sessioninsights.inspector_${key}`);
const segmentLabel = (segment: ContextSegment) => segment.label || t(`chat-sessioninsights.inspector_kind_${segment.kind}`);

function Segment({ segment, total, assistant, onJumpToItem }: {
  segment: ContextSegment; total: number; assistant?: boolean; onJumpToItem?: (id: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const preview = open ? segmentPreview(segment) : null;
  return (
    <div className="min-w-0 border-b border-line last:border-b-0" data-inspector-segment={segment.kind}>
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}
        className="flex min-h-11 w-full items-center gap-2 rounded px-2 py-2 text-left hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent">
        <Icon name="chevron" size={12} className={cx("shrink-0 text-ink-3", !open && "-rotate-90")} />
        <span className="min-w-0 flex-1 break-words">{segmentLabel(segment)}</span>
        <span className="shrink-0 rounded-chip bg-hover-2 px-1.5 py-0.5 text-submeta text-ink-3" title={t(`chat-sessioninsights.inspector_flag_${segment.flag}`)}>{segment.flag === "estimated" ? t("chat-sessioninsights.breakdown_source_estimated") : assistant ? t(`chat-sessioninsights.inspector_label_${segment.flag}`) : segment.flag}</span>
        <span className="shrink-0 text-right text-submeta tabular-nums text-ink-3">
          {segment.weight === 0 ? t("chat-sessioninsights.inspector_unmeasured") : t("chat-sessioninsights.inspector_size", { tokens: formatTokens(segment.tokens) })}
          {segment.weight > 0 && <span className="block">{total > 0 ? Math.round(segment.tokens / total * 100) : 0}%</span>}
        </span>
      </button>
      {preview && <div className="min-w-0 space-y-2 px-2 pb-3" data-inspector-payload>
        <p className="text-submeta text-ink-3">{t(`chat-sessioninsights.inspector_flag_${segment.flag}`)}</p>
        {segment.kind === "runtime" && <p className="text-ink-3">{t("chat-sessioninsights.inspector_runtime_missing")}</p>}
        {segment.kind === "tools" && <p className="text-ink-3">{t("chat-sessioninsights.inspector_tools_missing")}</p>}
        {preview.text ? <pre className="max-h-48 overflow-y-auto whitespace-pre-wrap break-words rounded-lg bg-inset p-2 font-mono text-submeta text-ink [overflow-wrap:anywhere]">{preview.text}</pre>
          : segment.kind !== "runtime" && <p className="text-ink-3">{t("chat-sessioninsights.inspector_payload_missing")}</p>}
        {preview.truncated && <p className="text-submeta text-ink-3">{t("chat-sessioninsights.inspector_truncated")}</p>}
        {segment.itemId && onJumpToItem && <button type="button" onClick={() => onJumpToItem(segment.itemId!)}
          className="min-h-9 rounded px-2 text-accent hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent">{t("chat-sessioninsights.inspector_jump")}</button>}
      </div>}
    </div>
  );
}

export function ContextInspector({ data, selected, assistant, onSelect, onBack, onJumpToItem }: {
  data: ReturnType<typeof buildContextInspector>; selected: InspectorBucketKey; assistant?: boolean;
  onSelect: (key: InspectorBucketKey) => void; onBack: () => void; onJumpToItem?: (id: string) => void;
}) {
  const bucket = data.buckets.find(b => b.key === selected)!;
  return <div className="flex min-h-0 flex-1 flex-col" data-context-inspector>
    <div className="shrink-0 space-y-2 border-b border-line px-4 py-3">
      <button type="button" onClick={onBack} className="min-h-9 rounded px-2 text-ink-3 hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent">{t("chat-sessioninsights.inspector_back")}</button>
      <div className="grid grid-cols-2 gap-1" role="group" aria-label={t("chat-sessioninsights.breakdown_section")}>
        {INSPECTOR_BUCKETS.map(key => <button type="button" key={key} aria-pressed={key === selected} onClick={() => onSelect(key)}
          className={cx("flex min-h-11 items-center gap-1.5 rounded-lg px-2 py-1 text-left focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent", key === selected ? "bg-hover-2 font-medium" : "text-ink-3 hover:bg-hover")}>
          <span aria-hidden className="size-2 shrink-0 rounded-full" style={{ backgroundColor: INSPECTOR_COLORS[key] }} /><span className="min-w-0 truncate" title={inspectorLabel(key)}>{inspectorLabel(key)}</span>
        </button>)}
      </div>
    </div>
    <div className="min-h-0 overflow-y-auto overscroll-contain px-4 py-3" key={selected}>
      <h3 className="font-medium">{inspectorLabel(selected)}</h3>
      <p className="my-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_scope")}</p>
      {selected === "turns_and_outputs" && data.top.length > 0 && <section className="mb-3 rounded-lg bg-inset p-2" data-inspector-top>
        <h4 className="mb-1 font-medium">{t("chat-sessioninsights.inspector_top")}</h4>
        {data.top.map(segment => <Segment key={segment.id} segment={segment} total={bucket.tokens} assistant={assistant} onJumpToItem={onJumpToItem} />)}
      </section>}
      <div className="border-l-2 border-line pl-2" data-inspector-map>
        {bucket.segments.map(segment => <Segment key={segment.id} segment={segment} total={bucket.tokens} assistant={assistant} />)}
      </div>
      {!bucket.segments.length && <p className="py-3 text-ink-3">{t("chat-sessioninsights.inspector_empty")}</p>}
      {data.limited && <p className="mt-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_limited")}</p>}
    </div>
  </div>;
}
