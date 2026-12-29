// Opt-in toggle for deterministic PR/Issue Inbox auto-forwarding (#12492) surfaced on Settings › Inbox Sources.
import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { t } from "../../../i18n";
import { credentialOwner, errorText, isAbort } from "../../../lib/api";
import { currentAssistant, ownedAssistant, type ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { toast } from "../../../ui/atoms";
import { useScopedAssistant } from "../../../lib/useScopedAssistant";

type Settings = { inbox_todo_forward?: boolean };
export type RenderForwarding = (enabled: boolean, busy: boolean, toggle: (next: boolean) => void) => ReactNode;

export function InboxForwardController({ manager, render }: { manager?: string; render: RenderForwarding }) {
  const { client, routing } = useScopedAssistant(manager === undefined ? currentAssistant : ownedAssistant(manager), "assistant-settings", "inbox-forward");
  return <ForwardingState key={client.key} client={client} routing={routing} render={render} />;
}

function ForwardingState({ client, routing, render }: { client: ScopedAssistantClient; routing: string; render: RenderForwarding }) {
  const [enabled, setEnabled] = useState<boolean | null>(null);
  const [busy, setBusy] = useState(false);

  const mountedRef = useRef(true);
  const busyRef = useRef(false);
  const readSeqRef = useRef(0);
  const writeEpochRef = useRef(0);
  const readCtrlRef = useRef<AbortController | null>(null);
  const loadRef = useRef<() => void>(() => {});
  const reloadRequestedRef = useRef(false);
  const enabledRef = useRef<boolean | null>(enabled);
  enabledRef.current = enabled;
  const mountOwnerRef = useRef(credentialOwner());

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      busyRef.current = false;
      readSeqRef.current += 1;
      writeEpochRef.current += 1;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    };
  }, []);

  useEffect(() => {
    const reqOwner = mountOwnerRef.current;
    const isScopeLive = () => mountedRef.current && credentialOwner() === reqOwner;
    const load = () => {
      if (!isScopeLive()) return;
      if (busyRef.current) {
        reloadRequestedRef.current = true;
        return;
      }
      reloadRequestedRef.current = false;
      const seq = ++readSeqRef.current;
      readCtrlRef.current?.abort();
      const ctrl = new AbortController();
      readCtrlRef.current = ctrl;
      void client.read<Settings>("/assistant", { signal: ctrl.signal }).then(
        (r) => {
          if (readCtrlRef.current === ctrl) readCtrlRef.current = null;
          if (!isScopeLive() || readSeqRef.current !== seq || busyRef.current) return;
          setEnabled(typeof r.inbox_todo_forward === "boolean" ? r.inbox_todo_forward : null);
        },
        (e: unknown) => {
          if (readCtrlRef.current === ctrl) readCtrlRef.current = null;
          if (!isScopeLive() || readSeqRef.current !== seq || busyRef.current || ctrl.signal.aborted || isAbort(e)) return;
          setEnabled(null);
        },
      );
    };
    loadRef.current = load;
    load();
    const stop = client.subscribe(load);
    return () => {
      readSeqRef.current += 1;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
      stop();
    };
  }, [client, routing]);

  if (enabled === null) return null;

  const toggle = async (next: boolean) => {
    const reqOwner = mountOwnerRef.current;
    if (busyRef.current || !mountedRef.current || credentialOwner() !== reqOwner) return;
    const before = enabledRef.current;
    if (before === null) return;
    const epoch = writeEpochRef.current;
    busyRef.current = true;
    // Supersede any in-flight GET so stale read responses cannot overwrite the optimistic or settled toggle.
    readSeqRef.current += 1;
    readCtrlRef.current?.abort();
    readCtrlRef.current = null;
    setEnabled(next);
    setBusy(true);
    const isLocalCurrent = () =>
      mountedRef.current &&
      writeEpochRef.current === epoch &&
      credentialOwner() === reqOwner;
    try {
      const r = await client.request<Settings>("/assistant", { method: "PUT", json: { inbox_todo_forward: next } });
      if (isLocalCurrent()) {
        setEnabled(typeof r.inbox_todo_forward === "boolean" ? r.inbox_todo_forward : next);
      }
    } catch (e) {
      if (isLocalCurrent()) {
        setEnabled(before);
        if (!isAbort(e)) toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      }
    } finally {
      if (writeEpochRef.current === epoch && credentialOwner() === reqOwner) {
        busyRef.current = false;
      }
      if (isLocalCurrent()) {
        setBusy(false);
        if (reloadRequestedRef.current) loadRef.current();
      }
    }
  };

  return render(enabled, busy, (on) => void toggle(on));
}
