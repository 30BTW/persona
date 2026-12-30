import { flushSync } from "react-dom";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { BASE } from "../../lib/base";
import { ExtensionVisit } from "../../lib/extension-visit";
import { useContext, useLayoutEffect, useMemo, useSyncExternalStore } from "react";
import { captureReturnTarget, ExtensionConversation, type ConversationReturnTarget } from "../../lib/extension-conversation";
import { connectExtensionConversation } from "../../lib/extension-conversation-api";
import type { ConversationIntent } from "../../lib/extension-wire";
import { openPanel, releaseExtensionConversation, useSidePanelHosted } from "../../lib/panel";
import { subscribeRoute } from "../../lib/router";
import { onAppSocket, useStore } from "../../lib/store";

let sequence = 0;
const address = () => globalThis.location?.href;

export function useExtensionConversation(manager: string | undefined, extension: string, ui: string, pageKey: string, active: boolean, bindingReady = false) {
  const supported = useStore((state) => state.features.includes("extension_ui_conversation_v1"));
  const hosted = useSidePanelHosted() && supported && bindingReady && active;
  const route = useSyncExternalStore(subscribeRoute, address, address);
  const workspace = useContext(ExtensionVisit);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const hubId = useStore((s) => s.mesh?.find((h) => h.self)?.hub_id);
  const hub = JSON.stringify([globalThis.location?.origin, BASE, hubId]);
  const visit = useMemo(() => {
    if (!hosted || !manager) return;
    let conversation: ExtensionConversation | undefined;
    let live = false;
    // Only an operation id can survive closing and reopening the same object
    // in this page, so an unsettled first turn cannot create a second writer.
    let receipt: { scope: string; object: string; id: string } | undefined;

    function leave() {
      live = false;
      if (conversation) {
        conversation.dispose();
        releaseExtensionConversation(conversation);
        conversation = undefined;
      }
      receipt = undefined;
    }

    function revoke() {
      leave();
      workspace?.revoke();
    }

    function open(intent: ConversationIntent, returnTarget?: ConversationReturnTarget) {
      if (!live || !manager || address() !== route || credentialOwner() !== owner || !navigator.onLine) return;
      const same = conversation?.intent.scope === intent.scope && conversation.intent.object_ref === intent.object_ref;
      if (same && conversation && !conversation.signal.aborted && conversation.intent.context_ref === intent.context_ref &&
          conversation.intent.prompt_id === intent.prompt_id) return;
      if (receipt?.scope !== intent.scope || receipt.object !== intent.object_ref) receipt = undefined;
      const next = new ExtensionConversation({
        manager, extension, ui, owner, hub, installation: workspace?.installation, visit: ++sequence,
      }, intent, undefined, {
        returnTarget: returnTarget ?? captureReturnTarget(), binding: { status: "loading" }, onRevoked: revoke,
      });
      conversation = next;
      next.subscribe(() => {
        if (conversation !== next || next.signal.aborted) return;
        const { binding } = next.getSnapshot();
        if (binding.status !== "loading") receipt = binding.turn_id && binding.status !== "active"
          ? { scope: intent.scope, object: intent.object_ref, id: binding.turn_id } : undefined;
      });
      openPanel({ kind: "extension-conversation", conversation }, { push: false });
      void connectExtensionConversation(next, next.signal, receipt?.id);
    }

    function mount() {
      live = true;
      const end = () => flushSync(leave);
      const off = onAppSocket((connected) => { if (!connected) leave(); });
      const offRoute = subscribeRoute(() => { if (address() !== route) leave(); });
      window.addEventListener("offline", end);
      window.addEventListener("pagehide", end);
      return () => {
        off();
        offRoute();
        window.removeEventListener("offline", end);
        window.removeEventListener("pagehide", end);
        leave();
      };
    }

    return { mount, open };
  }, [hosted, manager, extension, ui, pageKey, route, workspace, owner, hub]);
  useLayoutEffect(() => visit?.mount(), [visit]);
  return visit?.open;
}
