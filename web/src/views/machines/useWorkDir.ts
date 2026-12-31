// Per-computer work directory setting state and fencing (Issue #51147).
// Reads and writes GET/PUT /api/v1/machines/{mid}/work-dir relayed by the manager to the node
// (capability work_dir_v1). The node is the sole source of truth (<state>/work-dir.json);
// PERSONA_WORK_DIR takes precedence and makes the setting read-only. Changes take effect on the
// next node restart and never switch live.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { ApiError, api, credentialOwner, enc, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { ownerHeaders } from "../../lib/manager-choice";
import { onHello } from "../../lib/store";
import { t } from "../../i18n";

export type WorkDirSource = "default" | "setting" | "environment";

export type WorkDirErrorCode =
  | ""
  | "env_override"
  | "unc_not_allowed"
  | "invalid_path"
  | "not_found"
  | "not_directory"
  | "not_empty"
  | "invalid_config"
  | "write_failed";

export interface WorkDirState {
  effective: string;
  pending: string;
  source: WorkDirSource;
  error_code: WorkDirErrorCode;
}

export type WorkDirProblemKind =
  | "offline"
  | "manager_offline"
  | "unknown_machine"
  | "unsupported"
  | "read_only"
  | "deadline"
  | "env_override"
  | "unc_not_allowed"
  | "invalid_path"
  | "not_found"
  | "not_directory"
  | "not_empty"
  | "invalid_config"
  | "write_failed"
  | "bad_request"
  | "generic";

export interface WorkDirProblem {
  kind: WorkDirProblemKind;
  message: string;
}

export type WorkDirSaveKind = "save" | "reset" | null;

export interface WorkDirSaveResult {
  ok: boolean;
  state?: WorkDirState;
  problem?: WorkDirProblem;
}

export function classifyWorkDirError(err: unknown): WorkDirProblemKind {
  if (err instanceof ApiError) {
    const code = err.code ?? "";
    if (code === "assistant_offline") return "manager_offline";
    if (code === "machine_offline" || err.status === 503) return "offline";
    if (code === "unknown_machine") return "unknown_machine";
    // A hub or manager without this route answers a generic JSON 404 not_found; the node's
    // missing-folder not_found is relayed as 400, so only the status tells them apart.
    if (
      code === "node_outdated" ||
      (code === "not_found" && err.status === 404) ||
      (!code && (err.status === 404 || err.status === 405 || err.status === 501))
    ) {
      return "unsupported";
    }
    if (code === "read_only" || err.status === 403) return "read_only";
    if (code === "deadline" || err.status === 504) return "deadline";
    switch (code) {
      case "env_override":
      case "unc_not_allowed":
      case "invalid_path":
      case "not_found":
      case "not_directory":
      case "not_empty":
      case "invalid_config":
      case "write_failed":
      case "bad_request":
        return code;
      default:
        return "generic";
    }
  }
  return "generic";
}

export function workDirConfigErrorMessage(code: WorkDirErrorCode): string {
  switch (code) {
    case "env_override":
      return t("machines-machinedetail.work_dir_err_env_override");
    case "unc_not_allowed":
      return t("machines-machinedetail.work_dir_err_unc_not_allowed");
    case "invalid_path":
      return t("machines-machinedetail.work_dir_err_invalid_path");
    case "not_found":
      return t("machines-machinedetail.work_dir_err_not_found");
    case "not_directory":
      return t("machines-machinedetail.work_dir_err_not_directory");
    case "not_empty":
      return t("machines-machinedetail.work_dir_err_not_empty");
    case "invalid_config":
      return t("machines-machinedetail.work_dir_err_invalid_config");
    case "write_failed":
      return t("machines-machinedetail.work_dir_err_write_failed");
    default:
      return "";
  }
}

export function workDirProblemMessage(
  kind: WorkDirProblemKind,
  err: unknown,
  machineName: string,
  op: "load" | "save" = "save",
): string {
  switch (kind) {
    case "offline":
      return t("machines-machinedetail.work_dir_reason_offline", { name: machineName });
    case "manager_offline":
      return t("lib-api.manager_offline");
    case "unknown_machine":
      return t("machines-machinedetail.work_dir_err_unknown_machine", { name: machineName });
    case "unsupported":
      return t("machines-machinedetail.work_dir_reason_unsupported");
    case "read_only":
      return t("machines-machinedetail.work_dir_err_read_only");
    case "deadline":
      return t("machines-machinedetail.work_dir_err_deadline", { name: machineName });
    case "env_override":
      return t("machines-machinedetail.work_dir_err_env_override");
    case "unc_not_allowed":
      return t("machines-machinedetail.work_dir_err_unc_not_allowed");
    case "invalid_path":
      return t("machines-machinedetail.work_dir_err_invalid_path");
    case "not_found":
      return t("machines-machinedetail.work_dir_err_not_found");
    case "not_directory":
      return t("machines-machinedetail.work_dir_err_not_directory");
    case "not_empty":
      return t("machines-machinedetail.work_dir_err_not_empty");
    case "invalid_config":
      return t("machines-machinedetail.work_dir_err_invalid_config");
    case "write_failed":
      return t("machines-machinedetail.work_dir_err_write_failed");
    case "bad_request":
      return t("machines-machinedetail.work_dir_err_bad_request");
    case "generic":
      return op === "load"
        ? t("machines-machinedetail.work_dir_err_load_generic", { error: errorText(err) })
        : t("machines-machinedetail.work_dir_err_generic", { error: errorText(err) });
  }
}

export function toWorkDirProblem(err: unknown, machineName: string, op: "load" | "save" = "save"): WorkDirProblem {
  const kind = classifyWorkDirError(err);
  return { kind, message: workDirProblemMessage(kind, err, machineName, op) };
}

export function isWorkDirDegraded(state: WorkDirState | null): boolean {
  return Boolean(state && state.effective === "" && state.error_code);
}

export function hasWorkDirPendingRestart(state: WorkDirState | null): boolean {
  return Boolean(state && state.pending && state.pending !== state.effective);
}

interface InternalState {
  scope: string;
  data: WorkDirState | null;
  loading: boolean;
  saving: WorkDirSaveKind;
  loadError: WorkDirProblem | null;
  saveError: WorkDirProblem | null;
}

const emptyState = (scope: string, online: boolean): InternalState => ({
  scope,
  data: null,
  loading: online,
  saving: null,
  loadError: null,
  saveError: null,
});

function normalizeState(raw: Partial<WorkDirState>): WorkDirState {
  const source: WorkDirSource =
    raw.source === "setting" || raw.source === "environment" || raw.source === "default"
      ? raw.source
      : "default";
  return {
    effective: typeof raw.effective === "string" ? raw.effective : "",
    pending: typeof raw.pending === "string" ? raw.pending : "",
    source,
    error_code: typeof raw.error_code === "string" ? (raw.error_code as WorkDirErrorCode) : "",
  };
}

export function useWorkDir(machineID: string, machineName: string, online: boolean, manager?: string) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const path = `/machines/${enc(machineID)}/work-dir`;
  const scopeKey = `${owner}\0${path}\0${manager ?? ""}`;

  const [state, setState] = useState<InternalState>(() => emptyState(scopeKey, online));
  const [reloadTick, setReloadTick] = useState(0);
  const refresh = useCallback(() => setReloadTick((n) => n + 1), []);

  const active = state.scope === scopeKey ? state : emptyState(scopeKey, online);
  const mountedRef = useRef(true);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const readSeqRef = useRef(0);
  const busyRef = useRef(false);
  const readCtrlRef = useRef<AbortController | null>(null);
  const onlineRef = useRef(online);
  onlineRef.current = online;
  const nameRef = useRef(machineName);
  nameRef.current = machineName;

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
    setState(emptyState(scopeKey, online));
  }

  useEffect(() => {
    const offHello = onHello(() => {
      if (onlineRef.current) refresh();
    });
    return () => {
      offHello();
    };
  }, [refresh]);

  useEffect(() => {
    if (!online) {
      readSeqRef.current += 1;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
      setState((cur) => {
        if (cur.scope !== scopeKey) return emptyState(scopeKey, false);
        if (!cur.loading && cur.loadError === null) return cur;
        return { ...cur, loading: false, loadError: null };
      });
      return;
    }
    if (busyRef.current) return;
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

    setState((cur) =>
      cur.scope === reqScope
        ? { ...cur, loading: true, loadError: null }
        : emptyState(reqScope, true),
    );

    api<WorkDirState>(path, {
      signal: controller.signal,
      headers: ownerHeaders(manager),
      dedupe: false,
    })
      .then((res) => {
        if (!isReadCurrent()) return;
        setState((cur) => ({
          scope: reqScope,
          data: normalizeState(res),
          loading: false,
          saving: null,
          loadError: null,
          saveError: cur.scope === reqScope && cur.saveError?.kind === "env_override" ? cur.saveError : null,
        }));
      })
      .catch((err) => {
        if (!isReadCurrent() || isAbort(err)) return;
        setState((cur) => ({
          scope: reqScope,
          data: cur.scope === reqScope ? cur.data : null,
          loading: false,
          saving: null,
          loadError: toWorkDirProblem(err, nameRef.current, "load"),
          saveError: cur.scope === reqScope ? cur.saveError : null,
        }));
      })
      .finally(() => {
        if (readCtrlRef.current === controller) readCtrlRef.current = null;
      });

    return () => {
      controller.abort();
      if (readCtrlRef.current === controller) readCtrlRef.current = null;
    };
  }, [owner, scopeKey, path, manager, online, reloadTick]);

  const submit = useCallback(
    async (nextPath: string, kind: "save" | "reset"): Promise<WorkDirSaveResult> => {
      const reqOwner = credentialOwner();
      const reqScope = `${reqOwner}\0${path}\0${manager ?? ""}`;
      if (
        !onlineRef.current ||
        busyRef.current ||
        reqOwner !== owner ||
        prevScopeRef.current !== reqScope
      ) {
        return { ok: false };
      }
      const reqEpoch = scopeEpochRef.current;
      busyRef.current = true;
      // Supersede any in-flight GET so stale read responses cannot overwrite this mutation.
      readSeqRef.current += 1;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;

      setState((cur) =>
        cur.scope === reqScope
          ? { ...cur, loading: false, saving: kind, saveError: null }
          : { ...emptyState(reqScope, true), loading: false, saving: kind },
      );

      const isScopeCurrent = () =>
        prevScopeRef.current === reqScope &&
        scopeEpochRef.current === reqEpoch &&
        credentialOwner() === reqOwner;
      const isLocalCurrent = () => mountedRef.current && isScopeCurrent();

      try {
        const res = await api<WorkDirState>(path, {
          method: "PUT",
          json: { path: nextPath },
          headers: ownerHeaders(manager),
        });
        const normalized = normalizeState(res);
        if (!isLocalCurrent()) {
          return { ok: false };
        }
        setState({
          scope: reqScope,
          data: normalized,
          loading: false,
          saving: null,
          loadError: null,
          saveError: null,
        });
        return { ok: true, state: normalized };
      } catch (err) {
        const problem = toWorkDirProblem(err, nameRef.current, "save");
        if (!isLocalCurrent()) {
          return { ok: false };
        }
        setState((cur) => {
          if (cur.scope !== reqScope) return cur;
          const loadError =
            problem.kind === "unsupported" || problem.kind === "offline"
              ? problem
              : cur.loadError;
          return {
            ...cur,
            loading: false,
            saving: null,
            loadError,
            saveError: problem,
          };
        });
        if (problem.kind === "env_override") {
          setReloadTick((n) => n + 1);
        }
        return { ok: false, problem };
      } finally {
        if (isScopeCurrent()) busyRef.current = false;
      }
    },
    [owner, path, manager],
  );

  const save = useCallback((nextPath: string) => submit(nextPath, "save"), [submit]);
  const reset = useCallback(() => submit("", "reset"), [submit]);
  const clearSaveError = useCallback(() => {
    setState((cur) =>
      cur.scope === scopeKey && cur.saveError !== null ? { ...cur, saveError: null } : cur,
    );
  }, [scopeKey]);

  return {
    data: active.data,
    loading: online ? active.loading : false,
    saving: active.saving,
    loadError: online ? active.loadError : null,
    saveError: active.saveError,
    refresh,
    save,
    reset,
    clearSaveError,
  };
}
