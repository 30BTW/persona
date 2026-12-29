// Per-computer file transfer switch (docs/protocol/file-transfer.md "The switch: off until turned on"):
// off by default; turning it on shows this computer's receive folder (`inbox`, e.g. ~/Downloads/Persona).
// Reads initial display from machine.file_transfer when present, reconciles with authoritative
// GET /api/v1/machines/{mid}/file-transfer/settings, and saves via PUT {"enabled": bool}.
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, api, credentialOwner, enc, errorText, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { applyMachine, onHello } from "../../lib/store";
import type { Machine, MachineFileTransfer } from "../../lib/types";
import { Spinner, Switch, toast } from "../../ui/atoms";
import { Row, RowFailed } from "../settings/SettingsParts";

interface FileTransferSettings {
  enabled: boolean;
  inbox?: string;
}

interface SwitchState {
  scope: string;
  value: FileTransferSettings | null;
  seen: FileTransferSettings | null;
  pending: boolean | null;
  unsupported: boolean;
  readOnly: boolean;
  loadError: string;
  saveError: string;
}

// Latest in-flight PUT sequence per (credential owner, machine ID) so a superseded write never overwrites a newer one.
const latestSaveSeq = new Map<string, number>();
let nextSaveSeq = 0;
onCredentialChange(() => {
  latestSaveSeq.clear();
});

function normalizeInbox(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  const trimmed = raw.trim();
  return trimmed || undefined;
}

function normalizeSnapshot(raw?: MachineFileTransfer | null): FileTransferSettings | null {
  if (!raw || typeof raw !== "object") return null;
  const enabled = Boolean(raw.enabled);
  const inbox = enabled ? normalizeInbox(raw.inbox) : undefined;
  return inbox ? { enabled, inbox } : { enabled };
}

function parseSettings(raw: unknown): FileTransferSettings | null {
  if (!raw || typeof raw !== "object") return null;
  const data = raw as { enabled?: unknown; inbox?: unknown };
  if (typeof data.enabled !== "boolean") return null;
  const enabled = data.enabled;
  const inbox = enabled ? normalizeInbox(data.inbox) : undefined;
  return inbox ? { enabled, inbox } : { enabled };
}

function sameSettings(a: FileTransferSettings | null, b: FileTransferSettings | null): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return a.enabled === b.enabled && (a.inbox ?? "") === (b.inbox ?? "");
}

function isMissingRoute(e: unknown): boolean {
  return e instanceof ApiError && (e.status === 404 || e.status === 405);
}

function isReadOnlyError(e: unknown): boolean {
  return e instanceof ApiError && (e.status === 403 || e.code === "read_only" || e.code === "forbidden");
}

function initialState(scope: string, snapshot: FileTransferSettings | null): SwitchState {
  return {
    scope,
    value: snapshot,
    seen: snapshot,
    pending: null,
    unsupported: false,
    readOnly: false,
    loadError: "",
    saveError: "",
  };
}

export function FileTransferSection({ machine }: { machine: Machine }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const snapshot = normalizeSnapshot(machine.file_transfer);
  const endpoint = `/machines/${enc(machine.id)}/file-transfer/settings`;
  const scopeKey = `${owner}\0${machine.id}`;
  const hintID = useId();

  const [state, setState] = useState<SwitchState>(() => initialState(scopeKey, snapshot));
  const [retry, setRetry] = useState(0);
  const refresh = useCallback(() => setRetry((attempt) => attempt + 1), []);

  const mountedRef = useRef(true);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const readSeqRef = useRef(0);
  const savingRef = useRef(false);
  const readCtrlRef = useRef<AbortController | null>(null);
  const latestSnapshotRef = useRef<FileTransferSettings | null>(snapshot);
  latestSnapshotRef.current = snapshot;

  const active = state.scope === scopeKey ? state : initialState(scopeKey, snapshot);
  const valueRef = useRef<FileTransferSettings | null>(active.value);
  valueRef.current = active.value;
  const readOnlyRef = useRef(active.readOnly);
  readOnlyRef.current = active.readOnly;

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      readSeqRef.current += 1;
      savingRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      readSeqRef.current += 1;
      savingRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    }
  }, [scopeKey]);

  // Synchronously reset on machine / credential owner switch, or follow hub pushes when idle.
  if (state.scope !== scopeKey) {
    setState(initialState(scopeKey, snapshot));
  } else if (state.pending === null && !sameSettings(state.seen, snapshot)) {
    setState((cur) => ({
      ...cur,
      value: snapshot ?? cur.value,
      seen: snapshot,
      ...(snapshot ? { unsupported: false, loadError: "", saveError: "" } : {}),
    }));
  }

  useEffect(() => onHello(refresh), [refresh]);

  // Fetch authoritative settings on open, scope switch, retry, or reconnect.
  useEffect(() => {
    if (savingRef.current) return;
    const reqOwner = credentialOwner();
    if (reqOwner !== owner) return;
    const reqMachineId = machine.id;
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
      !savingRef.current &&
      credentialOwner() === reqOwner;

    api<unknown>(endpoint, { signal: controller.signal, dedupe: false })
      .then((res) => {
        if (!isReadCurrent()) return;
        const parsed = parseSettings(res);
        if (!parsed) {
          setState((cur) =>
            cur.scope !== reqScope
              ? cur
              : cur.value
                ? cur
                : { ...cur, unsupported: true, loadError: "" },
          );
          return;
        }
        if (!sameSettings(latestSnapshotRef.current, parsed) && !latestSaveSeq.has(reqScope)) {
          applyMachine({ id: reqMachineId, file_transfer: parsed } as Machine);
        }
        setState((cur) =>
          cur.scope !== reqScope
            ? cur
            : {
                ...cur,
                value: parsed,
                seen: latestSnapshotRef.current,
                unsupported: false,
                loadError: "",
                saveError: "",
              },
        );
      })
      .catch((e) => {
        if (!isReadCurrent()) return;
        if (isMissingRoute(e)) {
          setState((cur) =>
            cur.scope !== reqScope
              ? cur
              : { ...cur, value: null, unsupported: true, loadError: "", saveError: "" },
          );
          return;
        }
        if (isReadOnlyError(e)) {
          setState((cur) =>
            cur.scope !== reqScope
              ? cur
              : { ...cur, readOnly: true, loadError: "", saveError: "" },
          );
          return;
        }
        setState((cur) =>
          cur.scope !== reqScope
            ? cur
            : cur.value
              ? cur
              : { ...cur, loadError: errorText(e) },
        );
      })
      .finally(() => {
        if (readCtrlRef.current === controller) readCtrlRef.current = null;
      });

    return () => {
      controller.abort();
      if (readCtrlRef.current === controller) readCtrlRef.current = null;
    };
  }, [machine.id, endpoint, owner, scopeKey, retry]);

  const change = useCallback(
    async (next: boolean) => {
      const reqOwner = credentialOwner();
      const reqMachineId = machine.id;
      const reqScope = `${reqOwner}\0${reqMachineId}`;
      const currentValue = valueRef.current;
      if (!currentValue || savingRef.current || readOnlyRef.current || reqOwner !== owner || prevScopeRef.current !== reqScope) return;
      const reqEpoch = scopeEpochRef.current;
      const saveSeq = ++nextSaveSeq;
      latestSaveSeq.set(reqScope, saveSeq);
      savingRef.current = true;
      // Supersede any in-flight GET so a stale read cannot overwrite this mutation.
      readSeqRef.current += 1;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
      setState((cur) => (cur.scope === reqScope ? { ...cur, pending: next, saveError: "" } : cur));

      const isScopeCurrent = () =>
        prevScopeRef.current === reqScope &&
        scopeEpochRef.current === reqEpoch &&
        credentialOwner() === reqOwner;
      const isLocalCurrent = () => mountedRef.current && isScopeCurrent();

      try {
        const res = await api<unknown>(endpoint, { method: "PUT", json: { enabled: next } });
        const updated = parseSettings(res);
        if (!updated) {
          throw new ApiError(502, "HTTP 502", {}, false);
        }
        if (credentialOwner() === reqOwner && latestSaveSeq.get(reqScope) === saveSeq) {
          applyMachine({ id: reqMachineId, file_transfer: updated } as Machine);
        }
        if (isLocalCurrent()) {
          setState((cur) =>
            cur.scope !== reqScope
              ? cur
              : {
                  ...cur,
                  value: updated,
                  seen: latestSnapshotRef.current,
                  pending: null,
                  unsupported: false,
                  readOnly: false,
                  loadError: "",
                  saveError: "",
                },
          );
        }
      } catch (e) {
        if (isLocalCurrent()) {
          const msg = t("machines-filetransfer.save_failed", { error: errorText(e) });
          toast(msg, "error");
          if (isMissingRoute(e)) {
            setState((cur) =>
              cur.scope !== reqScope
                ? cur
                : { ...cur, value: null, pending: null, unsupported: true, loadError: "", saveError: "" },
            );
          } else {
            setState((cur) =>
              cur.scope !== reqScope
                ? cur
                : {
                    ...cur,
                    pending: null,
                    readOnly: cur.readOnly || isReadOnlyError(e),
                    saveError: msg,
                  },
            );
          }
        }
      } finally {
        if (latestSaveSeq.get(reqScope) === saveSeq) latestSaveSeq.delete(reqScope);
        if (isScopeCurrent()) savingRef.current = false;
        if (isLocalCurrent()) {
          setState((cur) => (cur.scope === reqScope && cur.pending !== null ? { ...cur, pending: null } : cur));
        }
      }
    },
    [machine.id, endpoint, owner],
  );

  if (active.unsupported || (!active.value && !active.loadError && !active.readOnly)) return null;

  const title = t("machines-filetransfer.title");
  const label = t("machines-filetransfer.allow");
  const saving = active.pending !== null;
  const checked = active.value ? (active.pending ?? active.value.enabled) : false;
  const inbox = checked ? active.value?.inbox : undefined;

  return (
    <section data-testid="file-transfer-section">
      <div className="mb-2.5 flex min-h-7 items-center gap-2 px-1">
        <h2 className="text-meta font-medium text-ink">{title}</h2>
      </div>
      <div
        data-testid="file-transfer-switch"
        className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card"
      >
        {active.value ? (
          <>
            <Row
              label={label}
              wrapHint
              hintId={hintID}
              hint={
                active.readOnly
                  ? t("machines-filetransfer.read_only")
                  : t(checked ? "machines-filetransfer.hint_on" : "machines-filetransfer.hint_off")
              }
            >
              {saving && <Spinner />}
              <Switch
                on={checked}
                disabled={saving || active.readOnly}
                label={label}
                describedBy={hintID}
                testId="file-transfer-toggle"
                onChange={(next) => void change(next)}
              />
            </Row>
            {checked && inbox && (
              <Row label={t("machines-filetransfer.receive_folder")} mono wrapValue>
                <span className="select-text" data-testid="file-transfer-inbox" title={inbox}>
                  {inbox}
                </span>
              </Row>
            )}
            {active.saveError && (
              <p role="alert" data-testid="file-transfer-error" className="px-4 py-2.5 text-submeta text-red">
                {active.saveError}
              </p>
            )}
          </>
        ) : active.readOnly ? (
          <Row label={label} wrapHint hintId={hintID} hint={t("machines-filetransfer.read_only")}>
            <Switch on={false} disabled label={label} describedBy={hintID} testId="file-transfer-toggle" onChange={() => {}} />
          </Row>
        ) : (
          <RowFailed
            text={t("machines-filetransfer.load_failed", { error: active.loadError })}
            retry={t("app.retry")}
            onRetry={refresh}
          />
        )}
      </div>
    </section>
  );
}
