import { useEffect } from "react";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { conversationSwitchState } from "../../lib/conversation-switch";
import type { DisplayLine } from "../../lib/feed";
import { listenSession } from "../../lib/store";
import type { ChatLine } from "../../lib/turns";

const retryDelays = [2_000, 4_000, 8_000, 16_000] as const;

type SectionBoundary = { ordinal: number; afterSeq: number };
export type AutoFreshSection = SectionBoundary & { scope: string; insertDivider: typeof insertDivider };

function SectionDivider({ ordinal }: { ordinal: number }) {
  const label = t("assistant-assistantchat.fresh_section_notice", { number: ordinal });
  return (
    <div role="separator" aria-label={label} className="flex min-w-0 items-center gap-3 py-1 text-label text-ink-2" data-auto-fresh-section>
      <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
      <span className="min-w-0 text-center">{label}</span>
      <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
    </div>
  );
}

function firstLineSeq(line: ChatLine): number {
  if (line.kind === "supervision") return line.lines.length ? firstLineSeq(line.lines[0]!) : Infinity;
  if (line.kind === "recaps") return line.items[0]?.seq ?? Infinity;
  if (line.kind !== "segment") return line.item.seq;
  const first = line.seg.steps[0];
  const stepSeq = first?.kind === "tool" ? first.use.seq : first?.item.seq;
  return Math.min(line.seg.user?.rawInput?.[0]?.seq ?? Infinity, stepSeq ?? Infinity, line.seg.answer?.seq ?? Infinity);
}

// On a partial page, wait until it reaches the boundary or starts with the first possible item after it.
// Keep the divider at the end while the new section is empty. Insert before grouping so folds respect the boundary.
function insertDivider(lines: DisplayLine[], oldestSeq: number, { ordinal, afterSeq }: SectionBoundary): DisplayLine[] {
  if (oldestSeq > afterSeq + 1) return lines;
  const next = lines.findIndex((row) => row.kind === "chat" && firstLineSeq(row.line) > afterSeq);
  const at = next < 0 ? lines.length : next;
  const divider = <SectionDivider key={`auto-section:${ordinal}`} ordinal={ordinal} />;
  return [...lines.slice(0, at), { kind: "auto_section", id: `auto-section:${ordinal}`, divider }, ...lines.slice(at)];
}

export function watchAutoFreshSegment({ mid, sid, manager, scope }: {
  mid: string; sid: string; manager: string; scope: string;
}, signal: AbortSignal, set: (section?: AutoFreshSection) => void) {
  if (signal.aborted) return;
  let request: AbortController | undefined;
  let retry: ReturnType<typeof setTimeout> | undefined;
  const read = async (requestSignal: AbortSignal, attempt: number) => {
    try {
      const state = await conversationSwitchState({ session_id: sid, machine_id: mid }, requestSignal, manager);
      if (requestSignal.aborted) return;
      const ordinal = state.last_auto_fresh_segment;
      const afterSeq = state.last_auto_fresh_segment_after_seq;
      const known = state.enabled && ordinal !== undefined && Number.isSafeInteger(ordinal) && ordinal >= 2 &&
        afterSeq !== undefined && Number.isSafeInteger(afterSeq) && afterSeq >= 0;
      set(known ? { scope, ordinal, afterSeq, insertDivider } : undefined);
      if (!state.enabled || state.switch?.phase !== "active") return;
    } catch (error) {
      if (requestSignal.aborted) return;
      if (error instanceof ApiError && error.status < 500 && error.status !== 408 && error.status !== 429) {
        set(undefined);
        return;
      }
    }
    // The bridge can arrive before acceptance. A stalled switch or failed read shares the same retry limit.
    const delay = retryDelays[attempt];
    if (delay !== undefined) retry = setTimeout(() => void read(requestSignal, attempt + 1), delay);
  };
  const refresh = () => {
    request?.abort();
    clearTimeout(retry);
    request = new AbortController();
    void read(request.signal, 0);
  };
  const unlisten = listenSession(mid, sid, {
    items: (event) => {
      // An idle switch can keep the logical history token and start with no messages.
      if (event.history && event.items.length === 0 && event.from_seq !== undefined && event.from_seq === event.to_seq &&
        event.has_more === undefined && !event.fallback) refresh();
    },
    reconnected: refresh,
  });
  signal.addEventListener("abort", () => {
    request?.abort();
    clearTimeout(retry);
    unlisten();
  }, { once: true });
  refresh();
}

export function AutoFreshSegmentNotice({ mid, sid, manager, scope, history, onSection }: {
  mid: string; sid: string; manager: string; scope: string; history?: string;
  onSection: (section?: AutoFreshSection) => void;
}) {
  useEffect(() => {
    const controller = new AbortController();
    watchAutoFreshSegment({ mid, sid, manager, scope }, controller.signal, onSection);
    return () => controller.abort();
  }, [mid, sid, manager, scope, history, onSection]);
  return null;
}
