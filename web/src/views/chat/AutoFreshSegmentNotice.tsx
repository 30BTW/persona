import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { conversationSwitchState } from "../../lib/conversation-switch";

export function AutoFreshSegmentNotice({ mid, sid, manager, history }: { mid: string; sid: string; manager: string; history?: string }) {
  const scope = JSON.stringify([manager, mid, sid, history]);
  const [result, setResult] = useState<{ scope: string; ordinal?: number }>();
  useEffect(() => {
    const controller = new AbortController();
    let retry: ReturnType<typeof setTimeout> | undefined;
    const read = async () => {
      const state = await conversationSwitchState({ session_id: sid, machine_id: mid }, controller.signal, manager).catch(() => undefined);
      if (controller.signal.aborted) return;
      setResult({ scope, ordinal: state?.enabled ? state.last_auto_fresh_segment : undefined });
      // The history bridge can arrive before acceptance. Recheck that operation until it settles.
      if (state?.enabled && state.switch?.phase === "active") retry = setTimeout(read, 2000);
    };
    void read();
    return () => {
      controller.abort();
      clearTimeout(retry);
    };
  }, [scope, manager, mid, sid]);

  const ordinal = result?.scope === scope ? result.ordinal : undefined;
  if (!ordinal || !Number.isSafeInteger(ordinal) || ordinal < 2) return null;
  return (
    <div role="status" className="shrink-0 px-4 py-2 text-center text-label text-ink-2">
      {t("assistant-assistantchat.fresh_section_notice", { number: ordinal })}
    </div>
  );
}
