import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, enc, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { conversationHeaders, type TaskPlan } from "../../lib/feed";
import type { WorkspaceList } from "../../lib/workspace-board";
import { fieldClass } from "./parts";
import type { TaskWorkspaceEditorProps } from "./TaskWorkspace";

const EMPTY_WORKSPACES: WorkspaceList = { workspaces: [] };

/** No paths are synthesized in the browser: machine/cwd/branch changes ask the
 * engine-backed preview, and Start sends only the editable policy. */
export function TaskWorkspaceControls({ plan, index, disabled, onChange, mode }: TaskWorkspaceEditorProps & {
  mode: "new" | "existing" | "none";
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const task = plan.tasks[index];
  const id = useId();
  const listScope = JSON.stringify([owner, plan.conversation, task.machine]);
  const targetScope = JSON.stringify([owner, plan.id, plan.conversation, index]);
  const key = JSON.stringify([targetScope, task.machine, task.cwd, task.workspace]);
  const [listState, setListState] = useState<{ scope: string; data: WorkspaceList }>({ scope: listScope, data: EMPTY_WORKSPACES });
  const [previewState, setPreviewState] = useState<{ scope: string; key: string; path: string; error: string } | null>(null);
  const headers = conversationHeaders(plan.conversation);

  const mountedRef = useRef(true);
  const listSeqRef = useRef(0);
  const previewSeqRef = useRef(0);
  const listCtrlRef = useRef<AbortController | null>(null);
  const previewCtrlRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      listSeqRef.current += 1;
      previewSeqRef.current += 1;
      listCtrlRef.current?.abort();
      listCtrlRef.current = null;
      previewCtrlRef.current?.abort();
      previewCtrlRef.current = null;
    };
  }, []);

  useEffect(() => {
    const reqOwner = credentialOwner();
    listCtrlRef.current?.abort();
    listCtrlRef.current = null;
    const seq = ++listSeqRef.current;
    if (mode !== "existing" || reqOwner !== owner) return;
    const ac = new AbortController();
    listCtrlRef.current = ac;
    const isCurrent = () =>
      mountedRef.current &&
      !ac.signal.aborted &&
      listSeqRef.current === seq &&
      credentialOwner() === reqOwner;
    void api<WorkspaceList>("/workspaces", { headers: conversationHeaders(plan.conversation), signal: ac.signal }).then((r) => {
      if (listCtrlRef.current === ac) listCtrlRef.current = null;
      if (isCurrent()) setListState({ scope: listScope, data: r });
    }).catch((e) => {
      if (listCtrlRef.current === ac) listCtrlRef.current = null;
      if (isCurrent() && !isAbort(e)) setListState({ scope: listScope, data: EMPTY_WORKSPACES });
    });
    return () => {
      ac.abort();
      if (listCtrlRef.current === ac) listCtrlRef.current = null;
      if (listSeqRef.current === seq) listSeqRef.current += 1;
    };
  }, [mode, owner, listScope, task.machine, plan.conversation]);

  useEffect(() => {
    const reqOwner = credentialOwner();
    previewCtrlRef.current?.abort();
    previewCtrlRef.current = null;
    const seq = ++previewSeqRef.current;
    if (!task.workspace || reqOwner !== owner) {
      if (!task.workspace) setPreviewState((cur) => (cur?.scope === targetScope ? null : cur));
      return;
    }
    const ac = new AbortController();
    previewCtrlRef.current = ac;
    const isCurrent = () =>
      mountedRef.current &&
      !ac.signal.aborted &&
      previewSeqRef.current === seq &&
      credentialOwner() === reqOwner;
    const timer = window.setTimeout(() => {
      if (!isCurrent()) return;
      void api<{ plan?: TaskPlan }>(`/task-plans/${enc(plan.id)}/workspace-preview`, {
        method: "POST",
        headers,
        signal: ac.signal,
        json: { tasks: plan.tasks.map((t, i) => i === index ? { machine: t.machine, cwd: t.cwd, workspace: t.workspace } : {}) },
      }).then((r) => {
        if (previewCtrlRef.current === ac) previewCtrlRef.current = null;
        if (!isCurrent()) return;
        setPreviewState({ scope: targetScope, key, path: r.plan?.tasks?.[index]?.workspace_resolved?.path ?? "", error: "" });
      }).catch((e) => {
        if (previewCtrlRef.current === ac) previewCtrlRef.current = null;
        if (!isCurrent() || isAbort(e)) return;
        setPreviewState({ scope: targetScope, key, path: "", error: errorText(e) });
      });
    }, 200);
    return () => {
      window.clearTimeout(timer);
      ac.abort();
      if (previewCtrlRef.current === ac) previewCtrlRef.current = null;
      if (previewSeqRef.current === seq) previewSeqRef.current += 1;
    };
    // The key is the complete editable resolution input; other task changes are irrelevant.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, targetScope, owner, plan.id, plan.conversation, index]);

  const list = mode === "existing" && listState.scope === listScope ? listState.data : EMPTY_WORKSPACES;
  const scopedPreview = previewState?.scope === targetScope ? previewState : null;
  const current = scopedPreview?.key === key ? scopedPreview : null;
  const original = task.workspace_resolved?.machine === task.machine && task.workspace_resolved?.path;
  const pathText = current?.path || (!scopedPreview && original) || "";
  const existing = typeof task.workspace === "object" && "existing" in task.workspace ? task.workspace.existing : task.cwd;
  const branch = typeof task.workspace === "object" && "new" in task.workspace ? task.workspace.new.branch ?? "" : "";
  const field = `${fieldClass} min-w-0 max-w-full [@media(pointer:coarse)]:min-h-11`;
  return <fieldset disabled={disabled} className="flex min-w-0 flex-col gap-1.5" data-task-workspace-editor>
    <div className="flex flex-wrap items-center gap-2">
      <label htmlFor={`${id}-policy`} className="text-[12px] text-ink-2">{t("assistant-tasks.workspace")}</label>
      <select id={`${id}-policy`} value={mode} className={field} onChange={(e) => onChange(e.target.value === "existing" ? { existing: task.cwd } : e.target.value as "new" | "none")}>
        <option value="new">{t("assistant-tasks.workspace_new")}</option>
        <option value="existing">{t("assistant-tasks.workspace_existing")}</option>
        <option value="none">{t("assistant-tasks.workspace_none")}</option>
      </select>
      {mode === "existing" && <select aria-label={t("assistant-tasks.workspace_select")} value={list.workspaces.some((w) => w.id === existing) ? existing : ""} className={`${field} flex-1`}
        onChange={(e) => { if (e.target.value) onChange({ existing: e.target.value }); }}>
        <option value="">{t("assistant-tasks.workspace_manual")}</option>
        {list.workspaces.filter((w) => w.machine_id === task.machine && w.available).map((w) => <option key={w.id} value={w.id}>{[w.title, w.branch, w.cwd].filter(Boolean).join(" · ")}</option>)}
      </select>}
    </div>
    {mode === "existing" && <input aria-label={t("assistant-tasks.workspace_path")} className={`${field} w-full font-mono`} value={existing}
      spellCheck={false} autoCapitalize="off" autoCorrect="off" onChange={(e) => onChange({ existing: e.target.value })} />}
    {mode === "new" && <input aria-label={t("assistant-tasks.workspace_branch")} className={`${field} w-full font-mono`} value={branch}
      placeholder={task.workspace_resolved?.branch || t("assistant-tasks.workspace_branch_default")}
      spellCheck={false} autoCapitalize="off" autoCorrect="off" onChange={(e) => onChange({ new: { branch: e.target.value } })} />}
    <div className="text-[12px] break-all text-ink-2" aria-live="polite" data-workspace-path>
      {current?.error ? <span role="alert" className="text-red">{current.error}</span> : pathText || t("assistant-tasks.workspace_resolving")}
    </div>
    {mode === "new" && <div className="text-[11px] text-ink-3">{t("assistant-tasks.workspace_engine_path")}</div>}
  </fieldset>;
}
