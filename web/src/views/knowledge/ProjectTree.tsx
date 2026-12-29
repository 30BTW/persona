// The knowledge map's "Project tree" view (#12927; lib/kb-tree.ts): the data, the moves (drag, Move to…) with their
// Undo, the node menu (Move to…, Rename, Milestone) and the side panel, which is the project's home: where it sits, the
// projects under it, its milestones and its own yesterday's notes (a parent's are not inherited).
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { formatDate, t } from "../../i18n";
import { api, credentialOwner, enc, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { chosenManager, confirmedDefaultManager, defaultManager, shownManager, stampedHeaders, useShownManager } from "../../lib/manager-choice";
import { type KBDetailResponse } from "../../lib/kb";
import { personaLine, type MapNode } from "../../lib/kb-map";
import {
  canMove, depthOf, MILESTONE_STATES, milestoneStateLabel, moved, SUGGESTED_DEPTH, treeOf, treeStatus,
  type Milestone, type MilestoneState, type ProjectTree, type TreeEntry,
} from "../../lib/kb-tree";
import { navigate } from "../../lib/router";
import { plainErrorText } from "./plain-error";
import { Button, cx, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { type MenuItem } from "../../ui/menu-model";
import { SectionTitle, TonePill } from "./KBParts";

// ── data ────────────────────────────────────────────────

/** A parent or milestone change's answer: the update that undoes it, and where the project now sits. */
interface TreeAnswer {
  id: string;
  undo?: { parent?: string; milestones?: Milestone[] };
  tree?: ProjectTree;
}

export interface ProjectScope {
  owner: string;
  /** Confirmed or chosen assistant ID to lock in X-Persona-Manager; undefined on a legacy rosterless hub. */
  manager: string | undefined;
  /** Effective shown assistant at capture time. */
  shown: string;
  /** Roster default at capture time, used when manager is undefined on a legacy hub. */
  fallback: string;
}

function confirmedManager(): string | undefined {
  return chosenManager() ?? confirmedDefaultManager();
}

export function captureProjectScope(): ProjectScope {
  return {
    owner: credentialOwner(),
    manager: confirmedManager(),
    shown: shownManager(),
    fallback: defaultManager(),
  };
}

export function isSameProjectScope(scope: ProjectScope): boolean {
  if (credentialOwner() !== scope.owner || shownManager() !== scope.shown) return false;
  const current = confirmedManager();
  if (scope.manager !== undefined) return current === scope.manager;
  return defaultManager() === scope.fallback && (current === undefined || current === scope.fallback);
}

function pinProjectScope(scope: ProjectScope): ProjectScope {
  if (scope.manager !== undefined) return scope;
  const current = confirmedManager();
  return current !== undefined ? { ...scope, manager: current } : scope;
}

export interface PutProjectOptions {
  /** Confirmed assistant ID to lock in X-Persona-Manager; undefined omits the header for legacy rosterless hubs. */
  manager?: string;
}

export function putProject(
  id: string,
  body: Record<string, unknown>,
  options?: PutProjectOptions,
): Promise<TreeAnswer> {
  const manager = options ? options.manager : confirmedManager();
  return api<TreeAnswer>(`/kb/projects/${enc(id)}`, {
    method: "PUT",
    json: body,
    headers: stampedHeaders(manager),
    skipManagerSelection: true,
  });
}

export interface TreeData {
  list: TreeEntry[] | null;
  /** child → parent, as drawn: the hub's, with a move in flight already applied */
  parents: Map<string, string>;
  error: string;
  /** reads again, quietly: what is drawn stays */
  refresh: () => void;
  /** where the tree shows a project before the hub confirms it (a drag or Move to…) */
  place: (id: string, parent: string | null) => void;
}

interface TreeState {
  owner: string;
  list: TreeEntry[] | null;
  parents: Map<string, string>;
  error: string;
}

const emptyTreeState = (owner: string): TreeState => ({
  owner,
  list: null,
  parents: new Map<string, string>(),
  error: "",
});

/** The project list with parents and milestones, read when the view opens and again on refresh(). */
export function useTreeData(active: boolean, reload: number): TreeData {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const shown = useShownManager();
  const scopeKey = `${owner}\0${shown}`;
  const [state, setState] = useState<TreeState>(() => emptyTreeState(scopeKey));
  const [n, setN] = useState(0);
  const scopeRef = useRef(scopeKey);
  scopeRef.current = scopeKey;
  const mountedRef = useRef(true);
  const seqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      seqRef.current += 1;
      abortRef.current?.abort();
      abortRef.current = null;
    };
  }, []);

  useEffect(() => {
    const reqScope = captureProjectScope();
    const reqKey = `${reqScope.owner}\0${reqScope.shown}`;
    if (!active || reqKey !== scopeKey) return;
    const seq = ++seqRef.current;
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    setState((cur) => (cur.owner === reqKey ? cur : emptyTreeState(reqKey)));
    const isCurrent = () =>
      mountedRef.current &&
      !ac.signal.aborted &&
      seqRef.current === seq &&
      isSameProjectScope(reqScope);
    api<{ items: TreeEntry[] | null }>("/kb/projects", {
      signal: ac.signal,
      headers: stampedHeaders(reqScope.manager),
      skipManagerSelection: true,
    })
      .then((r) => {
        if (abortRef.current === ac) abortRef.current = null;
        if (!isCurrent()) return;
        const items = r.items ?? [];
        setState({ owner: reqKey, list: items, parents: treeOf(items).parents, error: "" });
      })
      .catch((e) => {
        if (abortRef.current === ac) abortRef.current = null;
        if (!isCurrent() || isAbort(e)) return;
        setState((cur) => ({ ...(cur.owner === reqKey ? cur : emptyTreeState(reqKey)), error: plainErrorText(e) }));
      });
    return () => {
      ac.abort();
      if (abortRef.current === ac) abortRef.current = null;
      if (seqRef.current === seq) seqRef.current += 1;
    };
  }, [active, reload, n, scopeKey]);

  const current = state.owner === scopeKey ? state : emptyTreeState(scopeKey);
  const refresh = useCallback(() => setN((x) => x + 1), []);
  const place = useCallback((id: string, parent: string | null) => {
    const activeScope = scopeRef.current;
    setState((cur) => {
      const base = cur.owner === activeScope ? cur : emptyTreeState(activeScope);
      return { ...base, parents: moved(base.parents, id, parent) };
    });
  }, []);
  return { list: current.list, parents: current.parents, error: current.error, refresh, place };
}

const nameOf = (list: TreeEntry[], id: string | null | undefined) => (id ? list.find((e) => e.id === id)?.name ?? id : "");
const inFlightMoves = new WeakMap<object, Set<string>>();

/** Moves a project (null: to the top level) as the user: at once on the map, then on the hub; an Undo toast, or back
 *  where it was with the hub's reason. */
export async function moveProject(data: TreeData, id: string, target: string | null, quiet = false, capturedScope?: ProjectScope) {
  const reqScope = capturedScope ?? captureProjectScope();
  if (!isSameProjectScope(reqScope)) return;
  const pinnedScope = pinProjectScope(reqScope);
  let locks = inFlightMoves.get(data.refresh);
  if (!locks) {
    locks = new Set<string>();
    inFlightMoves.set(data.refresh, locks);
  }
  const lockKey = `${pinnedScope.owner}\0${pinnedScope.shown}\0${id}`;
  if (locks.has(lockKey)) return;
  locks.add(lockKey);
  const list = data.list ?? [];
  const was = data.parents.get(id) ?? null;
  data.place(id, target);
  try {
    await putProject(id, { parent: target ?? "" }, { manager: pinnedScope.manager });
    if (!isSameProjectScope(pinnedScope)) return;
    if (!quiet) {
      const text = target ? t("knowledge-projecttree.moved_under", { name: nameOf(list, id), parent: nameOf(list, target) }) : t("knowledge-projecttree.moved_top", { name: nameOf(list, id) });
      let undone = false;
      toast(text, "ok", {
        label: t("knowledge-projecttree.undo"),
        run: () => {
          if (undone || !isSameProjectScope(pinnedScope)) return;
          undone = true;
          void moveProject(data, id, was, true, pinnedScope);
        },
      });
    }
    data.refresh();
  } catch (e) {
    if (!isSameProjectScope(pinnedScope)) return;
    data.place(id, was);
    toast(t("knowledge-projecttree.move_failed", { reason: plainErrorText(e) }), "error");
    data.refresh();
  } finally {
    locks.delete(lockKey);
  }
}

/** Saves a milestone change, with an Undo that puts the list back as it was. Refreshing the data is separate from
 *  closing the editor, so a late answer never closes an editor opened for another project or milestone. */
export async function saveMilestone(
  data: TreeData,
  id: string,
  body: Record<string, unknown>,
  done: string,
  closeEditor?: () => void,
  refresh?: () => void,
  capturedScope?: ProjectScope,
) {
  const reqScope = capturedScope ?? captureProjectScope();
  if (!isSameProjectScope(reqScope)) return;
  const pinnedScope = pinProjectScope(reqScope);
  let saved = false;
  try {
    const r = await putProject(id, body, { manager: pinnedScope.manager });
    if (!isSameProjectScope(pinnedScope)) return;
    saved = true;
    const undo = r.undo;
    let undone = false;
    toast(done, "ok", undo?.milestones ? {
      label: t("knowledge-projecttree.undo"),
      run: () => {
        if (undone || !isSameProjectScope(pinnedScope)) return;
        undone = true;
        const undoScope = pinProjectScope(pinnedScope);
        void putProject(id, { milestones: undo.milestones }, { manager: undoScope.manager }).then(
          () => {
            if (!isSameProjectScope(undoScope)) return;
            data.refresh();
            refresh?.();
          },
          (e) => {
            if (isSameProjectScope(undoScope)) toast(plainErrorText(e), "error");
          },
        );
      },
    } : undefined);
  } catch (e) {
    if (!isSameProjectScope(pinnedScope)) return;
    toast(plainErrorText(e), "error");
  }
  if (!isSameProjectScope(pinnedScope)) return;
  data.refresh();
  refresh?.();
  if (saved) closeEditor?.();
}

export type MilestonePending = "save" | "remove";

/** In-flight milestone mutations, shared above the side panel/sheet so closing and reopening the form (or the narrow
 *  screen sheet) keeps the lock, and switching projects keeps each project's lock separate. */
export interface MilestoneControl {
  pending: (projectId: string, target: string) => MilestonePending | null;
  run: (projectId: string, target: string, kind: MilestonePending, action: () => Promise<void>) => Promise<void>;
}

export function useMilestoneControl(): MilestoneControl {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const shown = useShownManager();
  const scopeKey = `${owner}\0${shown}`;
  const scopeRef = useRef(scopeKey);
  scopeRef.current = scopeKey;
  const [pending, setPending] = useState<ReadonlyMap<string, MilestonePending>>(() => new Map());
  const inflight = useRef(new Map<string, Promise<void>>());
  const alive = useRef(true);
  useLayoutEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  const pendingFor = useCallback((projectId: string, target: string) => pending.get(`${scopeKey}\0${projectId}:${target}`) ?? null, [scopeKey, pending]);
  const run = useCallback((projectId: string, target: string, kind: MilestonePending, action: () => Promise<void>): Promise<void> => {
    const key = `${scopeRef.current}\0${projectId}:${target}`;
    const existing = inflight.current.get(key);
    if (existing) return existing;
    setPending((prev) => { const next = new Map(prev); next.set(key, kind); return next; });
    let task: Promise<void>;
    task = Promise.resolve().then(action).finally(() => {
      if (inflight.current.get(key) === task) inflight.current.delete(key);
      if (alive.current) setPending((prev) => { if (!prev.has(key)) return prev; const next = new Map(prev); next.delete(key); return next; });
    });
    inflight.current.set(key, task);
    return task;
  }, []);
  return useMemo(() => ({ pending: pendingFor, run }), [pendingFor, run]);
}

// ── node menu ───────────────────────────────────────────

/** Move to…: the top level, then every other project as it sits in the tree; the ones it can't go to say why. */
export function moveTargets(data: TreeData, id: string, menuScope?: ProjectScope): MenuItem[] {
  const list = data.list ?? [];
  const { live } = treeOf(list);
  const order: { e: TreeEntry; depth: number }[] = [];
  const kids = new Map<string, TreeEntry[]>();
  for (const e of [...live].sort((a, b) => a.name.localeCompare(b.name))) {
    const p = data.parents.get(e.id) ?? "";
    kids.set(p, [...(kids.get(p) ?? []), e]);
  }
  const walk = (p: string, depth: number) => {
    for (const e of kids.get(p) ?? []) {
      order.push({ e, depth });
      walk(e.id, depth + 1);
    }
  };
  walk("", 0);
  const row = (target: string | null, label: string, depth: number): MenuItem => {
    const v = canMove(data.parents, id, target);
    return {
      key: target ?? "", label: `${" ".repeat(Math.min(depth, 4))}${label}`, disabled: !v.ok, detail: v.ok ? v.warn : v.why,
      onSelect: () => void moveProject(data, id, target, false, menuScope),
    };
  };
  return [row(null, t("knowledge-projecttree.top_level"), 0), ...order.filter((x) => x.e.id !== id).map((x) => row(x.e.id, x.e.name, x.depth + 1))];
}

/** A project node's menu (right click, long press, the panel's ⋯): Move to…, Rename, Add a milestone. */
export function nodeMenu(data: TreeData, e: TreeEntry, onMilestone: () => void, openingScope?: ProjectScope): MenuItem[] {
  const menuScope = openingScope ?? captureProjectScope();
  return [
    { key: "move", label: t("knowledge-projecttree.move_to"), icon: "arrowRight", submenu: true, children: moveTargets(data, e.id, menuScope), onSelect: () => {} },
    {
      key: "rename", label: t("knowledge-projecttree.rename"), icon: "pencil", onSelect: () => {},
      rename: {
        value: e.name,
        commit: async (name) => {
          if (!isSameProjectScope(menuScope)) return;
          const commitScope = pinProjectScope(menuScope);
          await putProject(e.id, { name }, { manager: commitScope.manager });
          if (isSameProjectScope(commitScope)) data.refresh();
        },
      },
    },
    { key: "milestone", label: t("knowledge-projecttree.add_milestone"), icon: "flag", onSelect: () => { if (isSameProjectScope(menuScope)) onMilestone(); } },
  ];
}

// ── panel: the project's home ───────────────────────────

/** Its own timeline notes from yesterday (the main chat's lines), never its parent's. */
export function yesterdayNotes(log: string[] | null | undefined, now = new Date()): string[] {
  const y = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  const day = `${y.getFullYear()}-${String(y.getMonth() + 1).padStart(2, "0")}-${String(y.getDate()).padStart(2, "0")}`;
  return (log ?? []).map(personaLine).filter((l) => l?.when.startsWith(day)).map((l) => l!.text);
}

export function ProjectHome({ node, data, onOpen, onMenu, milestoneAsk, milestoneControl }: {
  node: MapNode;
  data: TreeData;
  /** select a project on the map */
  onOpen: (id: string) => void;
  onMenu: (el: HTMLElement) => void;
  /** bumped to open the new-milestone form (the node menu's Add a milestone) */
  milestoneAsk: number;
  milestoneControl?: MilestoneControl;
}) {
  const e = node.project!;
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const shown = useShownManager();
  const scopeKey = `${owner}\0${shown}`;
  const detailScope = JSON.stringify([owner, shown, e.id]);
  const ownMilestoneControl = useMilestoneControl();
  const milestonesControl = milestoneControl ?? ownMilestoneControl;
  const [detailState, setDetailState] = useState<{ scope: string; tree?: ProjectTree; log: string[] } | null>(null);
  const [failedState, setFailedState] = useState<{ scope: string; error: string } | null>(null);
  const [n, setN] = useState(0);
  const change = useRef<HTMLButtonElement>(null);
  const mountedRef = useRef(true);
  const readSeqRef = useRef(0);
  const readAbortRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      readSeqRef.current += 1;
      readAbortRef.current?.abort();
      readAbortRef.current = null;
    };
  }, []);

  useEffect(() => {
    const reqScope = captureProjectScope();
    if (reqScope.owner !== owner || reqScope.shown !== shown) return;
    const seq = ++readSeqRef.current;
    readAbortRef.current?.abort();
    const ac = new AbortController();
    readAbortRef.current = ac;
    setFailedState((cur) => (cur?.scope === detailScope ? null : cur));
    const isCurrent = () =>
      mountedRef.current &&
      !ac.signal.aborted &&
      readSeqRef.current === seq &&
      isSameProjectScope(reqScope);
    api<KBDetailResponse & { tree?: ProjectTree }>(`/kb/projects/${enc(e.id)}`, {
      signal: ac.signal,
      headers: stampedHeaders(reqScope.manager),
      skipManagerSelection: true,
    })
      .then((r) => {
        if (readAbortRef.current === ac) readAbortRef.current = null;
        if (!isCurrent()) return;
        setDetailState({ scope: detailScope, tree: r.tree, log: r.detail.log ?? [] });
        setFailedState(null);
      })
      .catch((x) => {
        if (readAbortRef.current === ac) readAbortRef.current = null;
        if (!isCurrent() || isAbort(x)) return;
        setFailedState({ scope: detailScope, error: plainErrorText(x) });
      });
    return () => {
      ac.abort();
      if (readAbortRef.current === ac) readAbortRef.current = null;
      if (readSeqRef.current === seq) readSeqRef.current += 1;
    };
  }, [e.id, owner, shown, detailScope, n, data.list]);
  const detail = detailState?.scope === detailScope ? detailState : null;
  const failed = failedState?.scope === detailScope ? failedState.error : "";
  const again = () => setN((x) => x + 1);
  const list = data.list ?? [];
  const tree = detail?.tree;
  // Where it sits as drawn (a move in flight shows at once); the hub's tree for its milestones.
  const way: string[] = [];
  for (let at = data.parents.get(e.id); at && !way.includes(at) && way.length < 32; at = data.parents.get(at)) way.unshift(at);
  const depth = depthOf(data.parents, e.id);
  const children = list.filter((x) => data.parents.get(x.id) === e.id).sort((a, b) => a.name.localeCompare(b.name));
  const milestones = tree?.milestones ?? e.milestones ?? [];
  const notes = yesterdayNotes(detail?.log);
  const parent = data.parents.get(e.id) ?? null;
  return (
    <div className="p-5" data-project-home={e.id}>
      {way.length > 0 && (
        <nav aria-label={t("knowledge-projecttree.path")} className="mb-1 flex flex-wrap items-center gap-1 text-label text-ink-3">
          {way.map((id) => (
            <button key={id} type="button" onClick={() => onOpen(id)} className="hover:text-accent-ink">{nameOf(list, id)} ›</button>
          ))}
        </nav>
      )}
      <div className="flex items-start gap-2">
        <h2 className="min-w-0 flex-1 text-lg font-semibold leading-snug text-ink">{e.name}</h2>
        <IconButton icon="more" label={t("knowledge-projecttree.actions")} size={28} onClick={(ev) => onMenu(ev.currentTarget)} />
      </div>
      <div className="mt-2 mb-3 flex flex-wrap gap-1.5">
        <TonePill>{t(`knowledge-projecttree.status_${["done", "paused"].includes(treeStatus(e)) ? treeStatus(e) : "active"}`)}</TonePill>
        {e.importance && <TonePill>{e.importance}</TonePill>}
        {tree?.parent_locked && <TonePill title={t("knowledge-projecttree.locked_detail")}>{t("knowledge-projecttree.locked")}</TonePill>}
      </div>
      {e.one_line && <p className="mb-4 text-meta leading-relaxed text-ink">{e.one_line}</p>}
      <section className="mb-4">
        <SectionTitle title={t("knowledge-projecttree.parent")} />
        <div className="flex items-center gap-2 px-1 text-meta">
          {parent ? (
            <button type="button" onClick={() => onOpen(parent)} className="min-w-0 truncate text-ink hover:text-accent-ink">{nameOf(list, parent)}</button>
          ) : <span className="text-ink-3">{t("knowledge-projecttree.top_level")}</span>}
          <span className="flex-1" />
          <Button tone="secondary" size="sm" ref={change} onClick={() => change.current && onMenu(change.current)}>{t("knowledge-projecttree.change")}</Button>
        </div>
        {depth > SUGGESTED_DEPTH && <p className="mt-1.5 px-1 text-label text-attention">{t("knowledge-projecttree.deep_hint", { levels: depth, suggested: SUGGESTED_DEPTH })}</p>}
      </section>
      <section className="mb-4">
        <SectionTitle title={t("knowledge-projecttree.children")} count={children.length} />
        {children.length ? children.map((c) => (
          <div key={c.id} className="flex items-center gap-2 border-t border-line py-1.5 pl-1 text-meta">
            <button type="button" onClick={() => onOpen(c.id)} className="flex min-w-0 flex-1 items-center gap-2 text-left text-ink hover:text-accent-ink">
              <Icon name="folder" size={13} className="shrink-0 text-ink-3" /><span className="truncate">{c.name}</span>
            </button>
            <span className="shrink-0 text-submeta text-ink-3">{t(`knowledge-projecttree.status_${["done", "paused"].includes(treeStatus(c)) ? treeStatus(c) : "active"}`)}</span>
            <Button tone="quiet" size="sm" onClick={() => void moveProject(data, c.id, parent)}>{t("knowledge-projecttree.move_out")}</Button>
          </div>
        )) : <p className="px-1 text-label text-ink-3">{t("knowledge-projecttree.no_children")}</p>}
      </section>
      <Milestones id={e.id} owner={scopeKey} list={milestones} data={data} ask={milestoneAsk} onSaved={again} control={milestonesControl} />
      <section className="mb-4">
        <SectionTitle title={t("knowledge-projecttree.yesterday")} />
        {!detail && !failed ? <Loading /> : failed ? <p className="px-1 text-label text-orange">{failed}</p>
          : notes.length ? (
            <ul className="ml-5 list-disc space-y-1 text-meta leading-relaxed text-ink marker:text-ink-3">{notes.map((x, i) => <li key={i}>{x}</li>)}</ul>
          ) : <p className="px-1 text-label text-ink-3">{t("knowledge-projecttree.no_yesterday")}</p>}
      </section>
      <Button tone="secondary" icon="external" onClick={() => navigate({ name: "kb", kind: "projects", id: e.id })}>{t("knowledge-projecttree.open_page")}</Button>
    </div>
  );
}

const STATE_TONE: Record<MilestoneState, "neutral" | "accent" | "orange"> = { open: "neutral", accepted: "accent", not_accepted: "orange" };

function Milestones({ id, owner, list, data, ask, onSaved, control }: { id: string; owner: string; list: Milestone[]; data: TreeData; ask: number; onSaved: () => void; control: MilestoneControl }) {
  const [editing, setEditing] = useState<string | null>(null); // a milestone's id, "new", or none
  const editorToken = useRef(0);
  const first = useRef(ask);
  const openEditor = (key: string) => { editorToken.current += 1; setEditing(key); };
  const closeEditor = () => { editorToken.current += 1; setEditing(null); };
  useEffect(() => {
    if (ask !== first.current) {
      first.current = ask;
      openEditor("new");
    }
  }, [ask]);
  useEffect(() => {
    editorToken.current += 1;
    setEditing(null);
  }, [id, owner]);
  const submit = (target: string, kind: MilestonePending, body: Record<string, unknown>, done: string) => {
    const token = editorToken.current;
    const reqScope = captureProjectScope();
    return control.run(id, target, kind, async () => {
      await saveMilestone(data, id, body, done, () => { if (editorToken.current === token) closeEditor(); }, onSaved, reqScope);
    });
  };
  return (
    <section className="mb-4" data-milestones="">
      <SectionTitle title={t("knowledge-projecttree.milestones")} count={list.length}
        right={editing !== "new" && <Button tone="quiet" size="sm" icon="plus" onClick={() => openEditor("new")}>{t("knowledge-projecttree.add")}</Button>} />
      {list.map((m) => editing === m.id ? (
        <MilestoneForm key={m.id} start={m} busy={control.pending(id, m.id)} onCancel={closeEditor}
          onSave={(v) => submit(m.id, "save", { milestone: { id: m.id, ...v } }, t("knowledge-projecttree.milestone_saved"))}
          onRemove={() => submit(m.id, "remove", { milestone: { id: m.id, remove: true } }, t("knowledge-projecttree.milestone_removed"))} />
      ) : (
        <button key={m.id} type="button" onClick={() => openEditor(m.id)} className="flex w-full items-center gap-2 border-t border-line py-2 pl-1 text-left text-meta text-ink hover:bg-hover">
          <Icon name="flag" size={12} className={cx("shrink-0", m.state === "accepted" ? "text-green" : m.state === "not_accepted" ? "text-orange" : "text-accent-ink")} />
          <span className="min-w-0 flex-1 truncate">{m.title}</span>
          {m.target && <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{formatDate(`${m.target}T12:00:00`, { month: "short", day: "numeric" })}</span>}
          <TonePill tone={STATE_TONE[m.state] ?? "neutral"}>{milestoneStateLabel(m.state)}</TonePill>
        </button>
      ))}
      {!list.length && editing !== "new" && <p className="px-1 text-label text-ink-3">{t("knowledge-projecttree.no_milestones")}</p>}
      {editing === "new" && (
        <MilestoneForm start={{ id: "", title: "", state: "open" }} busy={control.pending(id, "new")} onCancel={closeEditor}
          onSave={(v) => submit("new", "save", { milestone: v }, t("knowledge-projecttree.milestone_added"))} />
      )}
    </section>
  );
}

function MilestoneForm({ start, busy, onSave, onCancel, onRemove }: { start: Milestone; busy: MilestonePending | null; onSave: (v: { title: string; target: string; state: MilestoneState }) => Promise<void> | void; onCancel: () => void; onRemove?: () => Promise<void> | void }) {
  const [title, setTitle] = useState(start.title);
  const [target, setTarget] = useState(start.target ?? "");
  const [state, setState] = useState<MilestoneState>(start.state);
  const locked = busy !== null;
  const field = "h-8 w-full rounded-control bg-field px-2.5 text-meta text-ink outline-none";
  return (
    <form className="mt-1 rounded-[12px] bg-inset p-3" data-milestone-form="" onSubmit={(ev) => { ev.preventDefault(); if (!locked && title.trim()) void onSave({ title: title.trim(), target, state }); }}>
      <div className="grid grid-cols-[88px_1fr] items-center gap-2 text-label text-ink-3">
        <label htmlFor="ms-title">{t("knowledge-projecttree.ms_title")}</label>
        <input id="ms-title" className={field} value={title} autoFocus onChange={(ev) => setTitle(ev.target.value)} />
        <label htmlFor="ms-target">{t("knowledge-projecttree.ms_target")}</label>
        <input id="ms-target" type="date" className={field} value={target} onChange={(ev) => setTarget(ev.target.value)} />
        <label htmlFor="ms-state">{t("knowledge-projecttree.ms_state")}</label>
        <select id="ms-state" className={field} value={state} onChange={(ev) => setState(ev.target.value as MilestoneState)}>
          {MILESTONE_STATES.map((s) => <option key={s} value={s}>{milestoneStateLabel(s)}</option>)}
        </select>
      </div>
      <div className="mt-3 flex items-center gap-2">
        {onRemove && <Button tone="quiet" size="sm" busy={busy === "remove"} disabled={locked} onClick={() => { if (!locked) void onRemove(); }}>{t("knowledge-projecttree.remove")}</Button>}
        <span className="flex-1" />
        <Button tone="secondary" size="sm" onClick={onCancel}>{t("knowledge-projecttree.cancel")}</Button>
        <Button tone="primary" size="sm" type="submit" busy={busy === "save"} disabled={locked || !title.trim()}>{t("knowledge-projecttree.save")}</Button>
      </div>
    </form>
  );
}

/** The tree view's root panel: what it is and how to use it. */
export function TreeRootPanel({ data }: { data: TreeData }) {
  const { live } = treeOf(data.list ?? []);
  const nested = live.filter((e) => data.parents.has(e.id)).length;
  const flagged = live.filter((e) => e.milestones?.length).length;
  return (
    <div className="p-5">
      <h2 className="text-lg font-semibold text-ink">{t("knowledge-projecttree.title")}</h2>
      <div className="my-4 grid grid-cols-3 gap-2">
        {([[live.length, t("knowledge-projecttree.kpi_projects")], [nested, t("knowledge-projecttree.kpi_nested")], [flagged, t("knowledge-projecttree.kpi_flagged")]] as const).map(([v, l]) => (
          <div key={l} className="rounded-[12px] bg-inset px-3 py-2.5">
            <div className="text-xl leading-tight font-semibold tabular-nums text-ink">{v}</div>
            <div className="mt-0.5 text-submeta text-ink-3">{l}</div>
          </div>
        ))}
      </div>
      <p className="text-meta leading-relaxed text-ink-2">{t("knowledge-projecttree.about")}</p>
    </div>
  );
}
