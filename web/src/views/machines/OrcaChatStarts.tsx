// "Start new Agents as Orca chats" under a computer's Engine (#17650, docs/integrations/engines.md "Orca chats as New
// Agent's default"): off by default; the hub sends the switch on the machine (`orca_chat_starts`) only while Orca is in its
// engine set, so it shows exactly there. It flips at once and settles on the hub's answer (PUT …/orca-chat-starts {"on"});
// a failed save goes back and says why. Where a start goes is the hub's to decide; New Agent says it (lib/orca-chat.ts).
import { useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, enc, errorText, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { orcaChatSwitch } from "../../lib/orca-chat";
import { applyMachine } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { EASE, Spinner, Switch, toast } from "../../ui/atoms";
import { t } from "../../i18n";

// Latest in-flight write sequence per (credential owner, machine ID) so a superseded save never overwrites a newer one.
const latestSaveSeq = new Map<string, number>();
let nextSaveSeq = 0;
onCredentialChange(() => {
  latestSaveSeq.clear();
});

export function OrcaChatStarts({ machine }: { machine: Machine }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const saved = orcaChatSwitch(machine);
  const scopeKey = `${owner}\0${machine.id}`;
  const [state, setState] = useState<{ scope: string; on: boolean; seen: boolean | null; saving: boolean }>({
    scope: scopeKey,
    on: saved ?? false,
    seen: saved,
    saving: false,
  });
  const hintID = useId();

  const mountedRef = useRef(true);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const savingRef = useRef(false);
  const latestSavedRef = useRef(saved);
  latestSavedRef.current = saved;

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      savingRef.current = false;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      savingRef.current = false;
    }
  }, [scopeKey]);

  const active = state.scope === scopeKey
    ? state
    : { scope: scopeKey, on: saved ?? false, seen: saved, saving: false };

  // Reset immediately on scope change, or follow hub pushes when idle.
  if (state.scope !== scopeKey) {
    setState(active);
  } else if (!state.saving && state.seen !== saved) {
    setState({ scope: scopeKey, on: saved ?? false, seen: saved, saving: false });
  }
  if (saved === null) return null;

  const change = async (next: boolean) => {
    const reqOwner = credentialOwner();
    const reqMachineId = machine.id;
    const reqScope = `${reqOwner}\0${reqMachineId}`;
    if (savingRef.current || active.saving || reqOwner !== owner || prevScopeRef.current !== reqScope) return;
    const reqEpoch = scopeEpochRef.current;
    const saveSeq = ++nextSaveSeq;
    latestSaveSeq.set(reqScope, saveSeq);
    savingRef.current = true;
    setState({ scope: reqScope, on: next, seen: saved, saving: true });
    const isLocalCurrent = () =>
      mountedRef.current &&
      prevScopeRef.current === reqScope &&
      scopeEpochRef.current === reqEpoch &&
      credentialOwner() === reqOwner;
    try {
      const r = await api<{ on: boolean }>(`/machines/${enc(reqMachineId)}/orca-chat-starts`, { method: "PUT", json: { on: next } });
      // Local unmount or navigating to another machine is not a credential switch: still reconcile the store
      // for the same owner unless a newer save for this machine superseded it.
      if (credentialOwner() === reqOwner && latestSaveSeq.get(reqScope) === saveSeq) {
        applyMachine({ id: reqMachineId, orca_chat_starts: r.on ? "on" : "off" } as Machine);
      }
      if (isLocalCurrent()) {
        // Keep seen aligned with the latest rendered prop so the switch holds r.on until the machine push arrives.
        setState({ scope: reqScope, on: r.on, seen: latestSavedRef.current, saving: false });
      }
    } catch (e) {
      if (isLocalCurrent()) {
        setState({ scope: reqScope, on: latestSavedRef.current ?? !next, seen: latestSavedRef.current, saving: false });
        toast(t("machines-orcachatstarts.save_failed", { error: errorText(e) }), "error");
      }
    } finally {
      if (latestSaveSeq.get(reqScope) === saveSeq) latestSaveSeq.delete(reqScope);
      if (prevScopeRef.current === reqScope && scopeEpochRef.current === reqEpoch && credentialOwner() === reqOwner) {
        savingRef.current = false;
      }
      if (isLocalCurrent()) {
        setState((cur) => (cur.scope === reqScope && cur.saving ? { ...cur, saving: false } : cur));
      }
    }
  };

  return (
    <div data-testid="orca-chat-starts" className="mt-3 overflow-hidden rounded-card bg-surface shadow-card" style={{ animation: `fade-up 420ms ${EASE} both` }}>
      <div className="flex items-center gap-3 px-4 py-3">
        <div className="min-w-0 flex-1">
          <div className="text-meta text-ink">{t("machines-orcachatstarts.title")}</div>
          <p id={hintID} className="mt-0.5 text-submeta leading-relaxed text-ink-3">{t("machines-orcachatstarts.detail")}</p>
        </div>
        {active.saving && <Spinner />}
        <Switch on={active.on} onChange={(v) => void change(v)} disabled={active.saving} label={t("machines-orcachatstarts.title")} describedBy={hintID} />
      </div>
    </div>
  );
}
