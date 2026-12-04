import { useEffect, useState } from "react";
import { api, ApiError } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";

const path = "/settings/inbox-twin";

type TwinView = { enabled?: boolean; writable?: boolean };
type TwinState = { kind: "ready"; enabled: boolean; writable: boolean } | { kind: "legacy" } | { kind: "unavailable" };

export function inboxTwinReadOnly(error: unknown): boolean {
  return error instanceof ApiError &&
    (error.status === 404 || error.status === 405 || error.code === "inbox_twin_read_only");
}

function twinState(view: TwinView): TwinState {
  return typeof view?.enabled === "boolean"
    ? { kind: "ready", enabled: view.enabled, writable: view.writable === true }
    : { kind: "legacy" };
}

export function useInboxTwin(manager: string) {
  const [result, setResult] = useState<{ manager: string; state: TwinState }>();
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    if (!manager) return;
    const abort = new AbortController();
    api<TwinView>(path, { headers: { [MANAGER_HEADER]: manager }, signal: abort.signal }).then(
      (view) => { if (!abort.signal.aborted) setResult({ manager, state: twinState(view) }); },
      (error) => {
        if (!abort.signal.aborted) setResult({ manager, state: { kind: inboxTwinReadOnly(error) ? "legacy" : "unavailable" } });
      },
    );
    return () => abort.abort();
  }, [manager, revision]);
  return {
    state: result?.manager === manager ? result.state : undefined,
    retry: () => { setResult(undefined); setRevision((n) => n + 1); },
    save: async (enabled: boolean) => {
      const view = await api<TwinView>(path, { method: "PUT", headers: { [MANAGER_HEADER]: manager }, json: { enabled } });
      const state = twinState(view);
      setResult({ manager, state });
    },
    readOnly: (enabled: boolean) => setResult({ manager, state: { kind: "ready", enabled, writable: false } }),
  };
}
