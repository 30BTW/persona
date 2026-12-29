// Conversation & direction notes (#10086, #40579, docs/assistant/unified-entry.md "Direction notes"): what the owner
// writes for each pinned conversation or current direction — its rules, the readings that prove progress, its terms.
// The hub gives them to that conversation as part of its own instructions and to the Agents newly started for it; no
// other chat sees them. The list combines GET /api/v1/assistant/leaders with pinned ordinary conversations
// (`pinned_conversations`), deduplicated, reading each pinned chat's notes via GET /assistant/directions/{id} (falling
// back to empty notes on legacy 404); a save PUTs …/directions/{id}/notes, one conversation at a time.
import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, enc, errorText, isAbort } from "../../lib/api";
import { parseConversationPins } from "../../lib/assistant-conversation-pins";
import { isBackgroundSupervisor } from "../../lib/background-supervisor";
import { conversationGroups } from "../../lib/conversation-groups";
import { ago } from "../../lib/format";
import type { AssistantInfo } from "../../lib/types";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { Group, Row, RowFailed, settingsFieldClass } from "./SettingsParts";
import { textareaClass } from "../assistant/parts";

/** The hub keeps at most this many characters (directionNotesMost). */
export const DIRECTION_NOTES_MAX = 4000;

export type DirectionAutoReviewPolicy = "" | "off" | "on_demand" | "before_leader";

export interface DirectionNotesEntry {
  id: string;
  name?: string;
  title?: string;
  project?: string;
  ended?: boolean;
  notes?: string;
  notes_at?: string;
  auto_review_policy?: DirectionAutoReviewPolicy;
  /** Non-empty when reading this entry's notes failed with a transient error (not 404/405); disables saving until reloaded. */
  load_error?: string;
}

export interface DirectionNotesListResult {
  entries: DirectionNotesEntry[];
  error?: string;
}

/** The hub calls; tests swap them. */
export interface DirectionNotesDeps {
  list: (opts?: { signal?: AbortSignal }) => Promise<DirectionNotesEntry[]>;
  /** Optional structured list preserving loaded leaders alongside an /assistant read failure so the UI can show Retry without dropping loaded rows. */
  listDetailed?: (opts?: { signal?: AbortSignal }) => Promise<DirectionNotesListResult>;
  save: (id: string, notes: string) => Promise<string>;
  savePolicy?: (id: string, policy: DirectionAutoReviewPolicy) => Promise<DirectionAutoReviewPolicy>;
  /** Reloads a single pinned conversation's notes after a transient load failure. */
  reload?: (id: string, fallbackTitle?: string, opts?: { signal?: AbortSignal }) => Promise<DirectionNotesEntry>;
}

function abortError(): DOMException {
  return new DOMException("The operation was aborted.", "AbortError");
}

async function readPinnedConversationNotes(
  scoped: typeof api,
  id: string,
  fallbackTitle?: string,
  signal?: AbortSignal,
): Promise<DirectionNotesEntry> {
  try {
    const detail = await scoped<{
      name?: string;
      project?: string;
      notes?: string;
      notes_at?: string | null;
      auto_review_policy?: DirectionAutoReviewPolicy;
    }>(`/assistant/directions/${enc(id)}`, signal ? { signal } : undefined);
    return {
      id,
      name: detail?.name?.trim() || undefined,
      title: fallbackTitle,
      project: detail?.project?.trim() || undefined,
      notes: typeof detail?.notes === "string" ? detail.notes : "",
      notes_at: typeof detail?.notes_at === "string" && detail.notes_at ? detail.notes_at : undefined,
      auto_review_policy: detail?.auto_review_policy ?? "",
    };
  } catch (e) {
    if (signal?.aborted || isAbort(e)) throw e;
    if (e instanceof ApiError && (e.status === 404 || e.status === 405)) {
      return { id, title: fallbackTitle, notes: "" };
    }
    return { id, title: fallbackTitle, load_error: errorText(e) };
  }
}

async function readDirectionsAndPinnedConversations(
  scoped: typeof api,
  signal: AbortSignal | undefined,
  allowPartialOnAssistantError: boolean,
): Promise<DirectionNotesListResult> {
  const init = signal ? { signal } : undefined;
  const leadersRes = await scoped<{ leaders?: DirectionNotesEntry[] }>("/assistant/leaders", init);
  if (signal?.aborted) throw abortError();
  const leaders = leadersRes.leaders ?? [];
  const seen = new Set(leaders.filter((d) => d.id && !d.ended).map((d) => d.id));

  let assistant: AssistantInfo;
  try {
    assistant = await scoped<AssistantInfo>("/assistant", init);
  } catch (e) {
    if (!allowPartialOnAssistantError || signal?.aborted || isAbort(e)) throw e;
    return { entries: leaders, error: errorText(e) };
  }
  if (signal?.aborted) throw abortError();
  const extraIds: string[] = [];
  const pushExtra = (id: string) => {
    if (!id || id === assistant?.main || isBackgroundSupervisor(assistant, id) || seen.has(id)) return;
    seen.add(id);
    extraIds.push(id);
  };
  for (const pin of parseConversationPins(assistant?.pinned_conversations)) {
    pushExtra(pin.conversation_id);
  }
  const groupTagSet = new Set(conversationGroups(assistant).map((g) => g.tag));
  const titleById = new Map<string, string>();
  for (const conv of assistant?.conversations ?? []) {
    if (!conv.session_id || conv.deleted || conv.archived) continue;
    if (conv.title?.trim()) {
      titleById.set(conv.session_id, conv.title.trim());
    }
    if (groupTagSet.size > 0 && conv.tags?.some((tag) => groupTagSet.has(tag))) {
      pushExtra(conv.session_id);
    }
  }
  if (!extraIds.length) return { entries: leaders };

  const extraEntries = await Promise.all(
    extraIds.map((id) => readPinnedConversationNotes(scoped, id, titleById.get(id), signal)),
  );
  return { entries: [...leaders, ...extraEntries] };
}

export function directionNotesDeps(scoped: typeof api = api): DirectionNotesDeps {
  return {
    list: async (opts) => (await readDirectionsAndPinnedConversations(scoped, opts?.signal, false)).entries,
    listDetailed: (opts) => readDirectionsAndPinnedConversations(scoped, opts?.signal, true),
    save: async (id, notes) => (await scoped<{ notes?: string }>(`/assistant/directions/${enc(id)}/notes`, { method: "PUT", json: { notes } })).notes ?? "",
    savePolicy: async (id, policy) =>
      (await scoped<{ auto_review_policy?: DirectionAutoReviewPolicy }>(`/assistant/directions/${enc(id)}/auto-review-policy`, {
        method: "PUT",
        json: { auto_review_policy: policy },
      })).auto_review_policy ?? "",
    reload: (id, fallbackTitle, opts) => readPinnedConversationNotes(scoped, id, fallbackTitle, opts?.signal),
  };
}

export function DirectionNotes({
  deps,
  onOpenPermissions,
  readOnly = false,
}: {
  deps: DirectionNotesDeps;
  onOpenPermissions?: () => void;
  readOnly?: boolean;
}) {
  const [state, setState] = useState<{
    deps: DirectionNotesDeps;
    tick: number;
    seq: number;
    snapshotEpoch: number;
    list: DirectionNotesEntry[] | null;
    error: string;
  }>({
    deps,
    tick: 0,
    seq: 0,
    snapshotEpoch: 0,
    list: null,
    error: "",
  });
  const [reloadTick, setReloadTick] = useState(0);
  const loadingRef = useRef(false);
  const loadSeqRef = useRef(0);
  const writeEpochRef = useRef(0);
  const recordWriteCompleted = useCallback(() => ++writeEpochRef.current, []);
  const sameScope = state.deps === deps;
  const list = sameScope ? state.list : null;
  const error = sameScope ? state.error : "";
  const retrying = sameScope && state.list !== null && state.tick !== reloadTick;
  const retryList = () => {
    if (loadingRef.current) return;
    loadingRef.current = true;
    setReloadTick((n) => n + 1);
  };
  useEffect(() => {
    const controller = new AbortController();
    const seq = ++loadSeqRef.current;
    const snapshotEpoch = writeEpochRef.current;
    let live = true;
    loadingRef.current = true;
    const load = deps.listDetailed
      ? deps.listDetailed({ signal: controller.signal })
      : deps.list({ signal: controller.signal }).then((entries) => ({ entries, error: "" }));
    load.then(
      ({ entries, error: partialError }) => {
        if (!live || controller.signal.aborted || seq !== loadSeqRef.current) return;
        loadingRef.current = false;
        setState({
          deps,
          tick: reloadTick,
          seq,
          snapshotEpoch,
          list: entries.filter((d) => d.id && !d.ended),
          error: partialError ?? "",
        });
      },
      (e) => {
        if (!live || controller.signal.aborted || seq !== loadSeqRef.current) return;
        loadingRef.current = false;
        setState((prev) => ({
          deps,
          tick: reloadTick,
          seq: prev.deps === deps && prev.list !== null ? prev.seq : seq,
          snapshotEpoch: prev.deps === deps && prev.list !== null ? prev.snapshotEpoch : snapshotEpoch,
          list: prev.deps === deps && prev.list !== null ? prev.list : [],
          error: errorText(e),
        }));
      },
    );
    return () => {
      live = false;
      controller.abort();
      if (seq === loadSeqRef.current) {
        loadingRef.current = false;
      }
    };
  }, [deps, reloadTick]);
  return (
    <Group anchor="direction-notes" title={t("settings-directionnotes.title")} footer={t("settings-directionnotes.footer")}>
      {onOpenPermissions && (
        <Row anchor="direction-permissions" label={t("settings-directionnotes.permissions")} hint={<span className="whitespace-normal">{t("settings-directionnotes.permissions_hint")}</span>} wrapHint onClick={onOpenPermissions} />
      )}
      {list === null ? (
        <div className="px-4 py-4"><Loading /></div>
      ) : (
        <>
          {error && (
            <RowFailed
              text={t("settings-directionnotes.load_failed", { error })}
              retry={t("sidebar.retry")}
              busy={retrying}
              onRetry={retryList}
            />
          )}
          {list.length === 0 ? (
            !error && (
              <p className="px-4 py-4 text-label leading-relaxed text-ink-3">
                {t("settings-directionnotes.empty")}
              </p>
            )
          ) : (
            list.map((d) => (
              <DirectionNotesRow
                key={d.id}
                entry={d}
                loadSeq={state.seq}
                snapshotEpoch={state.snapshotEpoch}
                deps={deps}
                readOnly={readOnly}
                listRetrying={retrying}
                onRetryAll={retryList}
                onWriteCompleted={recordWriteCompleted}
              />
            ))
          )}
        </>
      )}
    </Group>
  );
}

function DirectionNotesRow({
  entry,
  loadSeq,
  snapshotEpoch,
  deps,
  readOnly = false,
  listRetrying = false,
  onRetryAll,
  onWriteCompleted,
}: {
  entry: DirectionNotesEntry;
  loadSeq: number;
  snapshotEpoch: number;
  deps: DirectionNotesDeps;
  readOnly?: boolean;
  listRetrying?: boolean;
  onRetryAll: () => void;
  onWriteCompleted: () => number;
}) {
  const [current, setCurrent] = useState(entry);
  const name = current.name?.trim() || current.title?.trim() || current.id;
  const [base, setBase] = useState(current.notes ?? "");
  const [text, setText] = useState(current.notes ?? "");
  const [at, setAt] = useState(current.notes_at);
  const [busy, setBusy] = useState(false);
  const [reloading, setReloading] = useState(false);
  const [policy, setPolicy] = useState<DirectionAutoReviewPolicy>(current.auto_review_policy ?? "");
  const [policyBusy, setPolicyBusy] = useState(false);
  const mountedRef = useRef(true);
  const readOnlyRef = useRef(readOnly);
  readOnlyRef.current = readOnly;
  const depsRef = useRef(deps);
  depsRef.current = deps;
  const prevLoadSeqRef = useRef(loadSeq);
  const prevEntryRef = useRef(entry);
  const currentRef = useRef(current);
  const baseRef = useRef(base);
  const textRef = useRef(text);
  const policyRef = useRef(policy);
  const busyRef = useRef(false);
  const policyBusyRef = useRef(false);
  const reloadingRef = useRef(false);
  const saveSeqRef = useRef(0);
  const policySeqRef = useRef(0);
  const reloadSeqRef = useRef(0);
  const noteWriteEpochRef = useRef(0);
  const policyWriteEpochRef = useRef(0);
  const reloadAbortRef = useRef<AbortController | null>(null);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      reloadAbortRef.current?.abort();
      reloadAbortRef.current = null;
      reloadingRef.current = false;
    };
  }, []);
  useEffect(() => {
    if (prevLoadSeqRef.current === loadSeq && prevEntryRef.current === entry) return;
    prevLoadSeqRef.current = loadSeq;
    prevEntryRef.current = entry;
    const prevLoadError = currentRef.current.load_error ?? "";
    const dirty = !prevLoadError && (busyRef.current || textRef.current !== baseRef.current);
    const noteFenced = busyRef.current || noteWriteEpochRef.current > snapshotEpoch;
    const policyFenced = policyBusyRef.current || policyWriteEpochRef.current > snapshotEpoch;
    if (entry.load_error && (dirty || noteFenced || policyFenced)) return;
    const nextCurrent: DirectionNotesEntry = {
      ...entry,
      ...(noteFenced ? { notes: baseRef.current, notes_at: currentRef.current.notes_at } : {}),
      ...(policyFenced ? { auto_review_policy: policyRef.current } : {}),
    };
    currentRef.current = nextCurrent;
    setCurrent(nextCurrent);
    if (entry.load_error) return;
    if (reloadAbortRef.current || reloadingRef.current) {
      reloadAbortRef.current?.abort();
      reloadAbortRef.current = null;
      reloadSeqRef.current += 1;
      reloadingRef.current = false;
      setReloading(false);
    }
    if (!noteFenced) {
      const loaded = entry.notes ?? "";
      baseRef.current = loaded;
      setBase(loaded);
      setAt(entry.notes_at);
      if (!dirty) {
        textRef.current = loaded;
        setText(loaded);
      }
    }
    if (!policyFenced) {
      const nextPolicy = entry.auto_review_policy ?? "";
      policyRef.current = nextPolicy;
      setPolicy(nextPolicy);
    }
  }, [entry, loadSeq, snapshotEpoch]);
  const loadError = current.load_error ?? "";
  const changed = !loadError && text !== base;
  const over = [...text].length > DIRECTION_NOTES_MAX;
  const rowReloading = reloading || (!deps.reload && listRetrying);
  const onRetry = async () => {
    if (reloadingRef.current) return;
    const reload = depsRef.current.reload;
    if (!reload) {
      onRetryAll();
      return;
    }
    const activeDeps = depsRef.current;
    const seq = ++reloadSeqRef.current;
    const controller = new AbortController();
    reloadAbortRef.current?.abort();
    reloadAbortRef.current = controller;
    reloadingRef.current = true;
    setReloading(true);
    try {
      const next = await reload(current.id, current.title, { signal: controller.signal });
      if (!mountedRef.current || controller.signal.aborted || depsRef.current !== activeDeps || seq !== reloadSeqRef.current) return;
      currentRef.current = next;
      setCurrent(next);
      if (!next.load_error) {
        const loaded = next.notes ?? "";
        baseRef.current = loaded;
        setBase(loaded);
        textRef.current = loaded;
        setText(loaded);
        setAt(next.notes_at);
        const nextPolicy = next.auto_review_policy ?? "";
        policyRef.current = nextPolicy;
        setPolicy(nextPolicy);
      }
    } catch (e) {
      if (!mountedRef.current || controller.signal.aborted || depsRef.current !== activeDeps || seq !== reloadSeqRef.current) return;
      setCurrent((prev) => {
        const failed = { ...prev, load_error: errorText(e) };
        currentRef.current = failed;
        return failed;
      });
    } finally {
      if (reloadAbortRef.current === controller) reloadAbortRef.current = null;
      if (seq === reloadSeqRef.current) {
        reloadingRef.current = false;
        if (mountedRef.current) setReloading(false);
      }
    }
  };
  const changePolicy = async (next: DirectionAutoReviewPolicy) => {
    const savePolicy = depsRef.current.savePolicy;
    if (readOnlyRef.current || !savePolicy || policyBusyRef.current || next === policyRef.current) return;
    const activeDeps = depsRef.current;
    const prev = policyRef.current;
    const seq = ++policySeqRef.current;
    policyBusyRef.current = true;
    policyRef.current = next;
    setPolicy(next);
    setPolicyBusy(true);
    try {
      const kept = await savePolicy(current.id, next);
      if (!mountedRef.current || depsRef.current !== activeDeps || seq !== policySeqRef.current) return;
      policyWriteEpochRef.current = onWriteCompleted();
      policyRef.current = kept;
      currentRef.current = { ...currentRef.current, auto_review_policy: kept };
      setPolicy(kept);
      toast(t("settings-directionnotes.policy_saved", { name }), "ok");
    } catch (e) {
      if (!mountedRef.current || depsRef.current !== activeDeps || seq !== policySeqRef.current) return;
      policyRef.current = prev;
      setPolicy(prev);
      toast(t("settings-directionnotes.policy_save_failed", { error: errorText(e) }), "error");
    } finally {
      if (seq === policySeqRef.current) {
        policyBusyRef.current = false;
        if (mountedRef.current) setPolicyBusy(false);
      }
    }
  };
  const save = async () => {
    const submitted = textRef.current;
    if (readOnlyRef.current || loadError || busyRef.current || submitted === baseRef.current || [...submitted].length > DIRECTION_NOTES_MAX) return;
    const activeDeps = depsRef.current;
    const seq = ++saveSeqRef.current;
    busyRef.current = true;
    setBusy(true);
    try {
      const kept = await activeDeps.save(current.id, submitted);
      if (!mountedRef.current || depsRef.current !== activeDeps || seq !== saveSeqRef.current) return;
      noteWriteEpochRef.current = onWriteCompleted();
      baseRef.current = kept;
      setBase(kept);
      if (textRef.current === submitted) {
        textRef.current = kept;
        setText(kept);
      }
      const nextAt = kept ? new Date().toISOString() : undefined;
      currentRef.current = { ...currentRef.current, notes: kept, notes_at: nextAt };
      setAt(nextAt);
      toast(t("settings-directionnotes.saved", { name }), "ok");
    } catch (e) {
      if (!mountedRef.current || depsRef.current !== activeDeps || seq !== saveSeqRef.current) return;
      toast(t("settings-directionnotes.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (seq === saveSeqRef.current) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };
  const meta = [current.project ? t("settings-directionnotes.project", { name: current.project }) : "", at && base ? t("settings-directionnotes.edited", { when: ago(at) }) : ""]
    .filter(Boolean).join(" · ");
  return (
    <div className="px-4 py-3" data-direction={current.id}>
      <div className="mb-2 flex items-center gap-2">
        <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{name}</span>
        {meta && <span className="shrink-0 truncate text-submeta text-ink-3">{meta}</span>}
      </div>
      {loadError ? (
        <div role="alert" data-direction-load-error={current.id} className="flex items-center gap-3 rounded-control border border-line bg-field px-3 py-2.5">
          <span className="min-w-0 flex-1 text-label text-red">
            {t("settings-directionnotes.load_failed", { error: loadError })}
          </span>
          <Button size="sm" tone="secondary" busy={rowReloading} disabled={rowReloading} data-direction-retry={current.id} onClick={() => void onRetry()}>
            {t("sidebar.retry")}
          </Button>
        </div>
      ) : (
        <>
          <textarea
            className={cx(textareaClass, "min-h-20")}
            rows={4}
            value={text}
            disabled={readOnly}
            aria-label={t("settings-directionnotes.title") + " · " + name}
            placeholder={t("settings-directionnotes.placeholder")}
            onChange={(e) => {
              if (readOnlyRef.current) return;
              const next = e.target.value;
              textRef.current = next;
              setText(next);
            }}
          />
          <div className="mt-2 flex items-center gap-3">
            <span className={cx("min-w-0 flex-1 text-submeta tabular-nums", over ? "text-red" : "text-ink-3")}>
              {changed || over ? t("settings-directionnotes.count", { count: [...text].length, max: DIRECTION_NOTES_MAX }) : ""}
            </span>
            {changed && <Button tone="quiet" disabled={busy || readOnly} onClick={() => { if (readOnlyRef.current || busyRef.current) return; textRef.current = baseRef.current; setText(baseRef.current); }}>{t("settings-assistantsettings.revert")}</Button>}
            <Button tone="primary" busy={busy} disabled={busy || readOnly || !changed || over} onClick={() => void save()}>{t("common.save")}</Button>
          </div>
          {deps.savePolicy && (
            <div className="mt-2 flex items-center gap-3">
              <span className="min-w-0 flex-1 text-submeta text-ink-3">{t("settings-directionnotes.auto_review_policy")}</span>
              <select
                className={settingsFieldClass}
                aria-label={t("settings-directionnotes.auto_review_policy") + " · " + name}
                value={policy}
                disabled={policyBusy || readOnly}
                onChange={(e) => void changePolicy(e.target.value as DirectionAutoReviewPolicy)}
              >
                <option value="">{t("settings-directionnotes.policy_inherit")}</option>
                <option value="off">{t("settings-directionnotes.policy_off")}</option>
                <option value="on_demand">{t("settings-directionnotes.policy_on_demand")}</option>
                <option value="before_leader">{t("settings-directionnotes.policy_before_leader")}</option>
              </select>
            </div>
          )}
        </>
      )}
    </div>
  );
}
