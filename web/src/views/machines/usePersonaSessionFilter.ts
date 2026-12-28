// The Persona-only session filter's state for one computer, shared by the Management tab switch
// (PersonaSessionFilter) and the Work tab filter chip (PersonaSessionFilterChip). It reads and writes
// /api/v1/machines/{mid}/persona-session-filter, scopes live event refreshes to the matching computer (or manager on
// legacy events), and falls back to the legacy manager-wide route when an older hub answers 404/405. The machine
// route may carry the node's hidden/total session counts for the Work chip.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { ApiError, api, credentialOwner, errorText, enc, subscribeCredentialOwner } from "../../lib/api";
import { defaultManager, messageManager, withManager } from "../../lib/manager-choice";
import { onHello, onHubEvent } from "../../lib/store";
import { toast } from "../../ui/atoms";
import { t } from "../../i18n";

const LEGACY_PATH = "/machines/persona-session-filter";

// While the chip is mounted and the page is visible, re-read the count at most this often. Session events and
// focus/visibility also trigger a (debounced) refresh; the poll is the bounded backstop for hidden-count changes
// that do not produce a visible-list push on the node.
const COUNT_POLL_MS = 30_000;
const COUNT_REFRESH_DEBOUNCE_MS = 500;

export type PersonaFilterScope = "machine" | "hub";
export type PersonaFilterSource = "machine" | "default";

export interface PersonaFilterValue {
  scope: PersonaFilterScope;
  on: boolean;
  /** Machine route: where the effective switch came from. */
  source?: PersonaFilterSource;
  /** Legacy hub-wide route: whether the default was ever saved. */
  configured?: boolean;
  /** Machine route only: sessions the node's inventory hides under the filter (newer nodes). */
  hiddenCount?: number;
  totalCount?: number;
}

interface MachineFilterState {
  on: boolean;
  source: PersonaFilterSource;
  hidden_count?: number;
  total_count?: number;
}

interface LegacyFilterState {
  on: boolean;
  configured: boolean;
}

interface FilterState {
  scope: string;
  value: PersonaFilterValue | null;
  pending: boolean | null;
  error: string;
}

const emptyFilterState = (scope: string): FilterState => ({
  scope,
  value: null,
  pending: null,
  error: "",
});

function isMissingRoute(e: unknown): boolean {
  return e instanceof ApiError && (e.status === 404 || e.status === 405);
}

function usePersonaSessionFilterState(machineID: string, manager?: string) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const machinePath = `/machines/${enc(machineID)}/persona-session-filter`;
  const legacyPath = withManager(LEGACY_PATH, manager);
  const scopeKey = `${owner}\0${machinePath}\0${legacyPath}`;

  const [state, setState] = useState<FilterState>(() => emptyFilterState(scopeKey));
  const [retry, setRetry] = useState(0);
  const refresh = useCallback(() => setRetry((attempt) => attempt + 1), []);

  const active = state.scope === scopeKey ? state : emptyFilterState(scopeKey);
  const { value, pending, error } = active;

  const mountedRef = useRef(true);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const readSeqRef = useRef(0);
  const busyRef = useRef(false);
  const readCtrlRef = useRef<AbortController | null>(null);
  const valueRef = useRef<PersonaFilterValue | null>(value);
  valueRef.current = value;

  // The bounded poll is only meaningful for the machine route while the filter is on; event-driven refreshes
  // (filter events, session hints, focus/visibility) still run for every scope.
  const pollActiveRef = useRef(false);
  pollActiveRef.current = value?.scope === "machine" && value.on === true;

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      busyRef.current = false;
      readSeqRef.current += 1;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      readSeqRef.current += 1;
      busyRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    }
  }, [scopeKey]);

  if (state.scope !== scopeKey) {
    setState(emptyFilterState(scopeKey));
  }

  useEffect(() => {
    const offEvent = onHubEvent("persona_session_filter", (msg) => {
      const eventMachine = typeof msg?.machine_id === "string" ? msg.machine_id : "";
      if (eventMachine) {
        if (eventMachine === machineID) refresh();
        return;
      }
      if (messageManager(msg) === (manager || defaultManager())) refresh();
    });
    const offHello = onHello(refresh);
    return () => {
      offEvent();
      offHello();
    };
  }, [machineID, manager, owner, refresh]);

  // Keep the hidden count fresh while the view is open: session-list change hints, window focus / tab visibility,
  // and a bounded visible-only poll. Bursts (a list refresh emits several hints) are debounced.
  useEffect(() => {
    let debounce: ReturnType<typeof setTimeout> | undefined;
    const schedule = () => {
      if (debounce) clearTimeout(debounce);
      debounce = setTimeout(() => refresh(), COUNT_REFRESH_DEBOUNCE_MS);
    };
    const onVisible = () => {
      if (document.visibilityState === "visible") schedule();
    };
    const offSessions = onHubEvent("sessions_list", schedule);
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("focus", schedule);
    const poll = setInterval(() => {
      if (document.visibilityState === "visible" && pollActiveRef.current) refresh();
    }, COUNT_POLL_MS);
    return () => {
      offSessions();
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("focus", schedule);
      clearInterval(poll);
      if (debounce) clearTimeout(debounce);
    };
  }, [refresh]);

  useEffect(() => {
    if (pending !== null || busyRef.current) return;
    const reqOwner = credentialOwner();
    if (reqOwner !== owner) return;
    const reqScope = scopeKey;
    const reqEpoch = scopeEpochRef.current;
    const reqSeq = ++readSeqRef.current;
    readCtrlRef.current?.abort();
    const controller = new AbortController();
    readCtrlRef.current = controller;
    const isReadCurrent = () =>
      mountedRef.current &&
      !controller.signal.aborted &&
      prevScopeRef.current === reqScope &&
      scopeEpochRef.current === reqEpoch &&
      readSeqRef.current === reqSeq &&
      !busyRef.current &&
      credentialOwner() === reqOwner;

    api<MachineFilterState>(machinePath, { signal: controller.signal })
      .then((res) => {
        if (!isReadCurrent()) return;
        setState({
          scope: reqScope,
          value: {
            scope: "machine",
            on: res.on,
            source: res.source,
            hiddenCount: res.hidden_count,
            totalCount: res.total_count,
          },
          pending: null,
          error: "",
        });
      })
      .catch((e) => {
        if (!isReadCurrent()) return;
        if (!isMissingRoute(e)) {
          setState({ scope: reqScope, value: null, pending: null, error: errorText(e) });
          return;
        }
        // Older hubs and managers expose only the manager-wide route; fall back and keep its hub-wide explanation.
        api<LegacyFilterState>(legacyPath, { signal: controller.signal })
          .then((res) => {
            if (!isReadCurrent()) return;
            setState({
              scope: reqScope,
              value: { scope: "hub", on: res.on, configured: res.configured },
              pending: null,
              error: "",
            });
          })
          .catch((legacyErr) => {
            if (!isReadCurrent()) return;
            // Hubs and managers from before either setting have neither route.
            setState({
              scope: reqScope,
              value: null,
              pending: null,
              error: isMissingRoute(legacyErr) ? "" : errorText(legacyErr),
            });
          });
      })
      .finally(() => {
        if (readCtrlRef.current === controller) readCtrlRef.current = null;
      });
    return () => {
      controller.abort();
      if (readCtrlRef.current === controller) readCtrlRef.current = null;
    };
  }, [owner, scopeKey, machinePath, legacyPath, retry, pending]);

  const change = useCallback(
    async (on: boolean) => {
      const reqOwner = credentialOwner();
      const reqScope = `${reqOwner}\0${machinePath}\0${legacyPath}`;
      const currentValue = valueRef.current;
      if (!currentValue || busyRef.current || reqOwner !== owner || prevScopeRef.current !== reqScope) return;
      const reqEpoch = scopeEpochRef.current;
      const scope = currentValue.scope;
      busyRef.current = true;
      // Supersede any in-flight GET so stale read responses cannot overwrite this mutation.
      readSeqRef.current += 1;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
      setState({ scope: reqScope, value: currentValue, pending: on, error: "" });
      const isScopeCurrent = () =>
        prevScopeRef.current === reqScope &&
        scopeEpochRef.current === reqEpoch &&
        credentialOwner() === reqOwner;
      const isLocalCurrent = () => mountedRef.current && isScopeCurrent();
      try {
        if (scope === "machine") {
          const next = await api<MachineFilterState>(machinePath, { method: "PUT", json: { on } });
          if (isLocalCurrent()) {
            setState({
              scope: reqScope,
              value: {
                scope: "machine",
                on: next.on,
                source: next.source,
                hiddenCount: next.hidden_count,
                totalCount: next.total_count,
              },
              pending: null,
              error: "",
            });
          }
        } else {
          const next = await api<LegacyFilterState>(legacyPath, { method: "PUT", json: { on } });
          if (isLocalCurrent()) {
            setState({
              scope: reqScope,
              value: { scope: "hub", on: next.on, configured: next.configured },
              pending: null,
              error: "",
            });
          }
        }
      } catch (e) {
        if (isLocalCurrent()) {
          toast(t("machines-machinedetail.persona_sessions_save_failed", { error: errorText(e) }), "error");
        }
      } finally {
        if (isScopeCurrent()) busyRef.current = false;
        if (isLocalCurrent()) {
          setState((cur) => (cur.scope === reqScope && cur.pending !== null ? { ...cur, pending: null } : cur));
        }
      }
    },
    [owner, machinePath, legacyPath],
  );

  return { value, pending, error, retry, refresh, change };
}

export function usePersonaSessionFilter(machineID: string, manager?: string) {
  return usePersonaSessionFilterState(machineID, manager);
}
