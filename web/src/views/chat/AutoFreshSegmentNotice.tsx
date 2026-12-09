import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { conversationSwitchState } from "../../lib/conversation-switch";

const retryDelays = [2_000, 4_000, 8_000, 16_000] as const;

export function AutoFreshSegmentNotice({ mid, sid, manager, history, clearFloorSeq }: {
  mid: string; sid: string; manager: string; history?: string; clearFloorSeq?: number;
}) {
  const scope = JSON.stringify([manager, mid, sid, clearFloorSeq]);
  const [result, setResult] = useState<{ scope: string; ordinal?: number }>();
  useEffect(() => {
    const controller = new AbortController();
    let retry: ReturnType<typeof setTimeout> | undefined;
    let nextDelay = 0;
    const read = async () => {
      try {
        const state = await conversationSwitchState({ session_id: sid, machine_id: mid }, controller.signal, manager);
        if (controller.signal.aborted) return;
        setResult({ scope, ordinal: state.enabled ? state.last_auto_fresh_segment : undefined });
        if (!state.enabled || state.switch?.phase !== "active") return;
      } catch (error) {
        if (controller.signal.aborted) return;
        if (error instanceof ApiError && error.status < 500 && error.status !== 408 && error.status !== 429) {
          setResult({ scope });
          return;
        }
      }
      // The history bridge can arrive before acceptance. A stalled switch or failed read shares the same retry limit.
      const delay = retryDelays[nextDelay];
      if (delay === undefined) return;
      nextDelay += 1;
      retry = setTimeout(read, delay);
    };
    void read();
    return () => {
      controller.abort();
      clearTimeout(retry);
    };
  }, [scope, history, manager, mid, sid]);

  const ordinal = result?.scope === scope ? result.ordinal : undefined;
  if (!ordinal || !Number.isSafeInteger(ordinal) || ordinal < 2) return null;
  return (
    <div role="status" className="shrink-0 px-4 py-2 text-center text-label text-ink-2">
      {t("assistant-assistantchat.fresh_section_notice", { number: ordinal })}
    </div>
  );
}
