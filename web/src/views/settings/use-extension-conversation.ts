import { useLayoutEffect, useMemo, useSyncExternalStore } from "react";
import { captureReturnTarget, ExtensionConversation, type ConversationReturnTarget } from "../../lib/extension-conversation";
import type { ConversationIntent } from "../../lib/extension-wire";
import { openPanel, releaseExtensionConversation, useSidePanelHosted } from "../../lib/panel";
import { subscribeRoute } from "../../lib/router";

const address = () => globalThis.location?.href;

export function useExtensionConversation(manager: string | undefined, extension: string, ui: string, pageKey: string, active: boolean) {
  const hosted = useSidePanelHosted();
  const route = useSyncExternalStore(subscribeRoute, address, address);
  const visit = useMemo(() => {
    if (!hosted || !manager) return;
    let conversation: ExtensionConversation | undefined;
    let live = false;
    return {
      mount() {
        live = true;
        return () => {
          live = false;
          if (conversation) releaseExtensionConversation(conversation);
        };
      },
      open(intent: ConversationIntent, returnTarget?: ConversationReturnTarget) {
        if (!live || !active || address() !== route) return;
        const target = returnTarget ?? captureReturnTarget();
        conversation = new ExtensionConversation({ manager, extension, ui }, intent, conversation, { returnTarget: target });
        openPanel({ kind: "extension-conversation", conversation }, { push: false });
      },
    };
  }, [hosted, active, manager, extension, ui, pageKey, route]);
  useLayoutEffect(() => visit?.mount(), [visit]);
  return visit?.open;
}
