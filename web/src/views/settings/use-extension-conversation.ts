import { useLayoutEffect, useMemo, useSyncExternalStore } from "react";
import { captureReturnTarget, ExtensionConversation, type ConversationReturnTarget } from "../../lib/extension-conversation";
import { connectExtensionConversation } from "../../lib/extension-conversation-api";
import type { ConversationIntent } from "../../lib/extension-wire";
import { openPanel, releaseExtensionConversation, useSidePanelHosted } from "../../lib/panel";
import { subscribeRoute } from "../../lib/router";
import { useStore } from "../../lib/store";

const address = () => globalThis.location?.href;

export function useExtensionConversation(manager: string | undefined, extension: string, ui: string, pageKey: string, active: boolean, bindingReady = false) {
  const supported = useStore((state) => state.features.includes("extension_ui_conversation_v1"));
  const hosted = useSidePanelHosted() && supported && bindingReady && active;
  const route = useSyncExternalStore(subscribeRoute, address, address);
  const visit = useMemo(() => {
    if (!hosted || !manager) return;
    let conversation: ExtensionConversation | undefined;
    let live = false;
    let request: AbortController | undefined;

    function open(intent: ConversationIntent, returnTarget?: ConversationReturnTarget) {
      if (!live || !manager || address() !== route) return;
      const target = returnTarget ?? captureReturnTarget();
      const next = new ExtensionConversation({ manager, extension, ui }, intent, conversation, {
        returnTarget: target, binding: { status: "loading" },
      });
      const prior = conversation?.getSnapshot().binding;
      // Closing and reopening while a first send is unsettled must not create another writer.
      if (conversation?.key === next.key && (prior?.status === "processing" || prior?.status === "sending" ||
        (prior?.status === "unsupported" && prior.turn_id))) {
        conversation.setReturnTarget(target);
        openPanel({ kind: "extension-conversation", conversation }, { push: false });
        return;
      }
      request?.abort();
      request = new AbortController();
      conversation = next;
      openPanel({ kind: "extension-conversation", conversation }, { push: false });
      void connectExtensionConversation(next, request.signal);
    }

    return {
      mount() {
        live = true;
        return () => {
          live = false;
          request?.abort();
          if (conversation) releaseExtensionConversation(conversation);
        };
      },
      open,
    };
  }, [hosted, manager, extension, ui, pageKey, route]);
  useLayoutEffect(() => visit?.mount(), [visit]);
  return visit?.open;
}
