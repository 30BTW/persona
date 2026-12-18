import { useEffect } from "react";
import { t } from "../../i18n";
import { ASSISTANT_MODEL_PICK_FEATURE, mainChatAgentMismatch } from "../../lib/assistant-models";
import { requestModelPicker } from "../../lib/model-switch";
import { launcherTitle } from "../../lib/provider-names";
import { executionMachineId } from "../../lib/mesh";
import { assistantCatalogScope, assistantLaunchers, readAssistantLaunchers, useModelLists } from "../../lib/session-models";
import { hubHas, useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { assistantPickerKey } from "../chat/ModelPill";

/** A direction changes engines through its own model picker. A new segment would keep the same engine. */
export function MainChatAgentNotice({ session, isMain, onNewMain }: { session: Session; isMain: boolean; onNewMain?: () => void }) {
  const assistant = useStore((s) => s.assistant);
  const kept = useStore((s) => hubHas(s.features, ASSISTANT_MODEL_PICK_FEATURE));
  const mid = executionMachineId(session);
  useModelLists();
  const scope = assistantCatalogScope();
  const { info } = assistantLaunchers(mid);
  // Share the pill's catalog even when the notice loads after the first answer. The pill refreshes launchers on
  // session revisions and panel opens, and the shared model lists refresh availability on launcher_health.
  useEffect(() => {
    if (mid && scope) void readAssistantLaunchers(mid);
  }, [mid, scope]);
  const mismatch = mainChatAgentMismatch({
    session, isMain, followsDefault: true, kept, config: assistant?.launcher,
  }, info);
  if (!mismatch) return null;
  const named = (launcher: string) => launcherTitle(launcher, info?.launchers);
  const recover = isMain ? onNewMain : () => requestModelPicker(assistantPickerKey(session.machine_id, session.session_id));
  const names = { configured: named(mismatch.configuredLauncher), actual: named(mismatch.actualLauncher) };
  return (
    <div data-main-chat-agent-notice role="status" className="flex min-h-9 items-center gap-2 rounded-[12px] bg-surface px-3 py-1.5 text-xs text-ink-2 shadow-card">
      <Icon name="info" size={13} className="shrink-0 text-ink-3" />
      <span className="min-w-0 flex-1 break-words">
        {isMain ? t("assistant-mainagentnotice.main_other_kind", names) : t("assistant-mainagentnotice.direction_other_kind", names)}
      </span>
      {recover && <Button tone="quiet" className="touch-hit shrink-0" onClick={recover}>
        {isMain ? t("assistant-assistantchat.new_main_ellipsis") : t("lib-readiness.turn_upstream_invalid_argument_switch")}
      </Button>}
    </div>
  );
}
