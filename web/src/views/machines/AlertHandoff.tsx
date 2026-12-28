// Confirm the selected work and destination before asking the assistant to move it in the background.
import { useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { sessionTitle, stateOf } from "../../lib/format";
import { rankTargets } from "../../lib/machine-capabilities";
import { onToolsChange, requestTools, toolsOf } from "../../lib/machine-diagnosis";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { conversationPage } from "../../lib/conversation-page";
import { machineID, sessionID } from "../../lib/ids-wire";
import { defaultHandoff, MACHINE_HANDOFF_LIMIT, newMachineHandoffID, queueMachineHandoff } from "../../lib/machine-handoff";
import type { MachineHandoffRequest } from "../../lib/machine-handoff-wire";
import { navigate } from "../../lib/router";
import { getState } from "../../lib/store";
import type { Machine, MachineMetrics, Session } from "../../lib/types";
import { Button, cx, Dialog, StatePill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

interface HandoffState {
  scope: string;
  picked: Set<string>;
  target: string;
  asking: { target: Machine; agents: Session[] } | null;
  sending: boolean;
}

const initialHandoffState = (scope: string, agents: readonly Session[], best: string): HandoffState => ({
  scope,
  picked: new Set(defaultHandoff(agents).map((s) => s.session_id)),
  target: best,
  asking: null,
  sending: false,
});

function useToolsTick(): number {
  const [n, setN] = useState(0);
  useEffect(() => onToolsChange(() => setN((x) => x + 1)), []);
  return n;
}

export function HandoffStep({ source, agents, machines, metrics, launcherIssues, onBack, onDone }: {
  source: Machine;
  agents: readonly Session[];
  machines: readonly Machine[];
  metrics: readonly MachineMetrics[] | null;
  launcherIssues: (mid: string) => number;
  onBack: () => void;
  onDone: () => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = `${owner}\0${source.id}`;
  const tick = useToolsTick();
  // the tools of the online computers, for the ranking (asked lazily, at most three at a time, kept 10 minutes)
  useEffect(() => {
    for (const m of [source, ...machines]) if (m.online) requestTools(m.id);
  }, [source, machines]);
  const known = (mid: string) => {
    const s = toolsOf(mid);
    return s?.state === "ok" ? s.tools : undefined;
  };
  const ranked = useMemo(
    () => rankTargets(source, machines.map((m) => ({ machine: m, metrics: metrics?.find((x) => x.machine_id === m.id), launcherIssues: launcherIssues(m.id), tools: known(m.id) })), { sourceTools: known(source.id) }),
    // tick: a computer's tools came in
    [source, machines, metrics, launcherIssues, tick],
  );
  const best = ranked.find((r) => r.eligible)?.machine.id ?? "";

  const [state, setState] = useState<HandoffState>(() => initialHandoffState(scopeKey, agents, best));
  const active = state.scope === scopeKey ? state : initialHandoffState(scopeKey, agents, best);
  if (state.scope !== scopeKey) {
    setState(active);
  }
  const { picked, target, asking, sending } = active;

  const mountedRef = useRef(true);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const sendingRef = useRef(false);
  const lastSubmission = useRef<{ selection: string; request: MachineHandoffRequest } | null>(null);
  const onDoneRef = useRef(onDone);
  onDoneRef.current = onDone;

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      sendingRef.current = false;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      sendingRef.current = false;
      lastSubmission.current = null;
    }
  }, [scopeKey]);

  const patch = (next: Partial<HandoffState>) => {
    setState((cur) => ({
      ...(cur.scope === scopeKey ? cur : initialHandoffState(scopeKey, agents, best)),
      ...next,
    }));
  };

  useEffect(() => {
    // the pick goes away when that computer is no longer eligible; a first eligible one is picked when there was none
    if (!ranked.some((r) => r.eligible && r.machine.id === target)) {
      setState((cur) => (cur.scope === scopeKey && cur.target !== best ? { ...cur, target: best } : cur));
    }
  }, [ranked, target, best, scopeKey]);

  const chosen = agents.filter((s) => picked.has(s.session_id));
  const to = machines.find((m) => m.id === target);

  const toggle = (sid: string) => {
    const next = new Set(picked);
    if (next.has(sid)) next.delete(sid);
    else if (next.size < MACHINE_HANDOFF_LIMIT) next.add(sid);
    patch({ picked: next });
  };
  const send = async () => {
    const reqOwner = credentialOwner();
    const reqScope = scopeKey;
    const reqAsking = asking;
    if (!reqAsking || sendingRef.current || sending || reqOwner !== owner || prevScopeRef.current !== reqScope) return;
    const reqEpoch = scopeEpochRef.current;
    const assistant = getState().assistant;
    const manager = source.manager ?? assistant?.manager;
    const sessionIDs = reqAsking.agents.map((s) => sessionID(s.session_id));
    const selection = JSON.stringify([reqOwner, source.id, reqAsking.target.id, [...sessionIDs].sort()]);
    const request = lastSubmission.current?.selection === selection ? lastSubmission.current.request : {
      request_id: newMachineHandoffID(), source_machine_id: machineID(source.id), target_machine_id: machineID(reqAsking.target.id), session_ids: sessionIDs,
    };
    lastSubmission.current = { selection, request };
    sendingRef.current = true;
    patch({ sending: true });
    const isSameScope = () => scopeEpochRef.current === reqEpoch && credentialOwner() === reqOwner;
    const isLocalCurrent = () => mountedRef.current && prevScopeRef.current === reqScope && isSameScope();
    try {
      const item = await queueMachineHandoff(request, manager);
      if (prevScopeRef.current === reqScope && isSameScope()) {
        lastSubmission.current = null;
      }
      if (!isSameScope()) return;
      const targetMachineId = assistant?.main_machine_id ?? assistant?.machine_id;
      toast(t("machines-alerts.handoff_saved"), "ok", {
        label: t("machines-alerts.handoff_view_progress"),
        run: () => {
          if (credentialOwner() === reqOwner) {
            navigate(conversationPage(item.conversation, targetMachineId, manager));
          }
        },
      });
      if (isLocalCurrent()) {
        setState((cur) => (cur.scope === reqScope ? { ...cur, asking: null, sending: false } : cur));
        onDoneRef.current();
      }
    } catch (e) {
      if (isLocalCurrent()) {
        toast(errorText(e), "error");
      }
    } finally {
      if (prevScopeRef.current === reqScope && isSameScope()) {
        sendingRef.current = false;
      }
      if (isLocalCurrent()) {
        setState((cur) => (cur.scope === reqScope && cur.sending ? { ...cur, sending: false } : cur));
      }
    }
  };

  return (
    <div data-testid="handoff-step">
      <button type="button" onClick={onBack} className="mb-2 inline-flex items-center gap-1 rounded-control text-meta text-ink-2 hover:text-ink">
        <Icon name="chevron" size={12} className="rotate-90" />
        {t("machines-alerts.handoff_back")}
      </button>
      <p className="text-meta leading-relaxed text-ink-2">{t("machines-alerts.handoff_intro")}</p>

      <h3 className="mt-4 mb-1.5 text-label font-medium text-ink-3">{t("machines-alerts.handoff_which")}</h3>
      {agents.length ? (
        <ul className="space-y-0.5" data-testid="handoff-agents">
          {agents.map((s) => {
            const needs = stateOf(s) === "needs_you";
            return (
              <li key={s.session_id}>
                <label className="flex cursor-pointer items-center gap-2 rounded-control px-1 py-1.5 hover:bg-hover" data-session={s.session_id}>
                  <input type="checkbox" className="size-4 shrink-0 accent-accent" checked={picked.has(s.session_id)} disabled={!picked.has(s.session_id) && picked.size >= MACHINE_HANDOFF_LIMIT} onChange={() => toggle(s.session_id)} />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-meta text-ink">{sessionTitle(s)}</span>
                    <span className="block truncate text-submeta text-ink-3">{needs ? t("machines-alerts.handoff_needs_you") : s.todo && t("machines-alerts.handoff_todo", { title: s.todo.title })}</span>
                  </span>
                  <StatePill state={stateOf(s)} />
                </label>
              </li>
            );
          })}
        </ul>
      ) : (
        <p className="text-meta text-ink-3">{t("machines-alerts.agents_none")}</p>
      )}

      <h3 className="mt-4 mb-1.5 text-label font-medium text-ink-3">{t("machines-alerts.handoff_where")}</h3>
      <div role="radiogroup" aria-label={t("machines-alerts.handoff_where")} className="space-y-1" data-testid="handoff-targets">
        {ranked.map((r) => (
          <label
            key={r.machine.id}
            className={cx("flex items-center gap-2.5 rounded-control px-2.5 py-2", r.eligible ? "cursor-pointer hover:bg-hover" : "opacity-60", target === r.machine.id && "bg-field")}
            data-target={r.machine.id}
            data-eligible={r.eligible}
          >
            <input type="radio" name="handoff-target" className="size-4 shrink-0 accent-accent" disabled={!r.eligible} checked={target === r.machine.id} onChange={() => patch({ target: r.machine.id })} />
            <span className="min-w-0 flex-1">
              <span className="flex items-center gap-1.5">
                <span className="truncate text-meta font-medium text-ink">{r.machine.name}</span>
                {r.machine.id === best && <span className="shrink-0 rounded-chip bg-green-tint px-1.5 text-submeta text-green">{t("machines-alerts.handoff_best")}</span>}
              </span>
              <span className="block truncate text-submeta text-ink-3">{r.reason}</span>
            </span>
          </label>
        ))}
        {!ranked.length && <p className="text-meta text-ink-3">{t("machines-alerts.handoff_no_computers")}</p>}
        {ranked.length > 0 && !best && <p className="text-meta text-ink-2" role="status">{t("machines-alerts.handoff_none_eligible")}</p>}
      </div>

      {agents.length > MACHINE_HANDOFF_LIMIT && <p className="text-submeta text-ink-3">{t("machines-alerts.handoff_limit", { count: MACHINE_HANDOFF_LIMIT })}</p>}
      <div className="mt-4 flex flex-wrap items-center gap-2">
        <Button tone="primary" icon="forward" disabled={!to || !chosen.length} onClick={() => to && patch({ asking: { target: to, agents: chosen } })} testId="handoff-next">
          {t("machines-alerts.handoff_send")}
        </Button>
        <span className="text-submeta text-ink-3">{t("machines-alerts.handoff_note")}</span>
      </div>

      <Dialog
        open={!!asking}
        onClose={() => !sending && !sendingRef.current && patch({ asking: null })}
        title={t("machines-alerts.handoff_confirm_title")}
        footer={
          <>
            <Button tone="quiet" disabled={sending} onClick={() => patch({ asking: null })}>
              {t("common.cancel")}
            </Button>
            <Button tone="primary" busy={sending} onClick={() => void send()} testId="handoff-confirm">
              {sending ? t("machines-alerts.handoff_saving") : t("machines-alerts.handoff_confirm")}
            </Button>
          </>
        }
      >
        <p className="text-meta leading-relaxed text-ink-2">{t("machines-alerts.handoff_confirm_body", { source: source.name, target: asking?.target.name ?? "", count: asking?.agents.length ?? 0 })}</p>
        <ul className="mt-2 space-y-1" data-testid="handoff-confirm-list">
          {asking?.agents.map((s) => (
            <li key={s.session_id} className="flex items-center gap-2 text-meta">
              <span className="min-w-0 flex-1 truncate text-ink">{sessionTitle(s)}</span>
              {s.todo && <span className="max-w-[45%] shrink-0 truncate text-submeta text-ink-3">{s.todo.title}</span>}
            </li>
          ))}
        </ul>
        <p className="mt-2 text-submeta text-ink-3">{source.online ? t("machines-alerts.handoff_confirm_note") : t("machines-alerts.handoff_wait_for_source", { source: source.name })}</p>
      </Dialog>
    </div>
  );
}
