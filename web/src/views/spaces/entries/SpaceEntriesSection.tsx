// The four space core entries (#24958) on a domain space home: Quick Capture (#13530), Attention Modes (#13531),
// space scheduled tasks and space recordings (#13529). The cards are the entries; each opens a dialog with the working
// panel. Panels load as their own chunks on first open (the Space route chunk stays small; IDLE_TIER_BUDGET is untouched
// because this is an intent-loaded route, not an idle lazy entry).
import { lazy, Suspense, useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../../lib/api";
import { Dialog, Loading, cx } from "../../../ui/atoms";
import { Icon, type IconName } from "../../../ui/icons";
import { Tag } from "../../assistant/parts";
import {
  attentionActive,
  enabledTaskCount,
  listAssistantTasks,
  listCaptures,
  listRecordings,
  getAttention,
  pendingCaptureCount,
  recordingsForSpace,
  tasksForSpace,
  type AttentionState,
} from "../../../lib/space-entries";
import { attentionModeLabel } from "./labels";

const CaptureEntryPanel = lazy(() => import("./CaptureEntryPanel").then((m) => ({ default: m.CaptureEntryPanel })));
const AttentionEntryPanel = lazy(() => import("./AttentionEntryPanel").then((m) => ({ default: m.AttentionEntryPanel })));
const SpaceTasksEntryPanel = lazy(() => import("./SpaceTasksEntryPanel").then((m) => ({ default: m.SpaceTasksEntryPanel })));
const SpaceRecordingsEntryPanel = lazy(() => import("./SpaceRecordingsEntryPanel").then((m) => ({ default: m.SpaceRecordingsEntryPanel })));

type EntryKind = "captures" | "attention" | "tasks" | "recordings";

interface EntryCounts {
  captureNew: number;
  attention: AttentionState | null;
  tasksOn: number;
  recordings: number;
}

const EMPTY_COUNTS: EntryCounts = { captureNew: 0, attention: null, tasksOn: 0, recordings: 0 };

const ENTRY_META: { kind: EntryKind; icon: IconName; titleKey: string; descKey: string; testId: string }[] = [
  { kind: "captures", icon: "write", titleKey: "space-entries.card_captures_title", descKey: "space-entries.card_captures_desc", testId: "space-entry-card-captures" },
  { kind: "attention", icon: "bell", titleKey: "space-entries.card_attention_title", descKey: "space-entries.card_attention_desc", testId: "space-entry-card-attention" },
  { kind: "tasks", icon: "calendar", titleKey: "space-entries.card_tasks_title", descKey: "space-entries.card_tasks_desc", testId: "space-entry-card-tasks" },
  { kind: "recordings", icon: "mic", titleKey: "space-entries.card_recordings_title", descKey: "space-entries.card_recordings_desc", testId: "space-entry-card-recordings" },
];

const DIALOG_TITLE_KEY: Record<EntryKind, string> = {
  captures: "space-entries.captures_title",
  attention: "space-entries.attention_title",
  tasks: "space-entries.tasks_title",
  recordings: "space-entries.recordings_title",
};

export function SpaceEntriesSection({ slug, spaceTitle, readOnly, captureTarget = true }: {
  slug: string;
  spaceTitle: string;
  readOnly?: boolean;
  /** Whether this track accepts capture space_hint (non-health, not archived, config.capture_target). */
  captureTarget?: boolean;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([owner, slug]);
  const [openState, setOpenState] = useState<{ scope: string; kind: EntryKind | null }>(() => ({ scope: scopeKey, kind: null }));
  const [countsState, setCountsState] = useState<{ scope: string; counts: EntryCounts }>(() => ({ scope: scopeKey, counts: EMPTY_COUNTS }));
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const reloadSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const reloadCounts = useCallback(async () => {
    const epoch = scopeEpochRef.current;
    if (!mountedRef.current || credentialOwner() !== owner) return;
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    const seq = ++reloadSeqRef.current;
    const [captures, attention, tasks, recordings] = await Promise.allSettled([
      listCaptures(undefined, ac.signal),
      getAttention(ac.signal),
      listAssistantTasks(ac.signal),
      listRecordings(ac.signal),
    ]);
    if (
      !mountedRef.current ||
      epoch !== scopeEpochRef.current ||
      seq !== reloadSeqRef.current ||
      ac.signal.aborted ||
      credentialOwner() !== owner
    ) {
      return;
    }
    setCountsState({
      scope: scopeKey,
      counts: {
        captureNew: captures.status === "fulfilled" ? pendingCaptureCount(captures.value) : 0,
        attention: attention.status === "fulfilled" ? attention.value.attention ?? null : null,
        tasksOn: tasks.status === "fulfilled" ? enabledTaskCount(tasksForSpace(tasks.value, slug)) : 0,
        recordings: recordings.status === "fulfilled" ? recordingsForSpace(recordings.value, slug).length : 0,
      },
    });
  }, [owner, scopeKey, slug]);

  useEffect(() => {
    scopeEpochRef.current += 1;
    setOpenState((prev) => (prev.scope === scopeKey && prev.kind === null ? prev : { scope: scopeKey, kind: null }));
    setCountsState((prev) => (prev.scope === scopeKey && prev.counts === EMPTY_COUNTS ? prev : { scope: scopeKey, counts: EMPTY_COUNTS }));
    void reloadCounts();
    return () => {
      scopeEpochRef.current += 1;
      reloadSeqRef.current += 1;
      abortRef.current?.abort();
      abortRef.current = null;
    };
  }, [reloadCounts, scopeKey]);

  const open = openState.scope === scopeKey ? openState.kind : null;
  const counts = countsState.scope === scopeKey ? countsState.counts : EMPTY_COUNTS;
  const setOpen = (kind: EntryKind | null) => setOpenState({ scope: scopeKey, kind });

  const attentionOn = attentionActive(counts.attention);

  const badgeFor = (kind: EntryKind): React.ReactNode => {
    if (kind === "captures" && counts.captureNew > 0) {
      return <CountBadge label={t("space-entries.aria_captures_count", { count: String(counts.captureNew) })}>{counts.captureNew}</CountBadge>;
    }
    if (kind === "tasks" && counts.tasksOn > 0) {
      return <CountBadge label={t("space-entries.aria_tasks_count", { count: String(counts.tasksOn) })}>{counts.tasksOn}</CountBadge>;
    }
    if (kind === "recordings" && counts.recordings > 0) {
      return <CountBadge label={t("space-entries.aria_recordings_count", { count: String(counts.recordings) })}>{counts.recordings}</CountBadge>;
    }
    if (kind === "attention" && attentionOn && counts.attention) {
      return <Tag tone="accent">{attentionModeLabel(counts.attention.mode)}</Tag>;
    }
    return null;
  };

  return (
    <section className="mt-7" data-testid="space-entries-section" aria-label={t("space-entries.section_title")}>
      <h2 className="mb-1.5 px-1 text-label font-medium text-ink-3">{t("space-entries.section_title")}</h2>
      <p className="mb-3 px-1 text-label leading-relaxed text-ink-3">{t("space-entries.section_hint")}</p>
      <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
        {ENTRY_META.map((entry) => {
          const descKey = entry.kind === "captures" && !captureTarget
            ? "space-entries.card_captures_desc_generic"
            : entry.descKey;
          return (
          <button
            key={entry.kind}
            type="button"
            data-testid={entry.testId}
            onClick={() => setOpen(entry.kind)}
            className="group flex w-full items-start gap-3 rounded-card border border-line bg-surface p-4 text-left shadow-card transition-colors hover:border-accent/40 hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-[var(--accent)]"
          >
            <span className="flex size-9 shrink-0 items-center justify-center rounded-control bg-accent-tint text-accent-ink">
              <Icon name={entry.icon} size={17} />
            </span>
            <span className="min-w-0 flex-1">
              <span className="flex items-center gap-2">
                <span className="truncate text-card-title font-semibold text-ink">{t(entry.titleKey)}</span>
                {badgeFor(entry.kind)}
              </span>
              <span className="mt-0.5 block text-label leading-relaxed text-ink-3">{t(descKey)}</span>
            </span>
            <Icon name="chevronRight" size={15} className="mt-1 shrink-0 text-ink-3 transition-transform group-hover:translate-x-0.5" />
          </button>
          );
        })}
      </div>

      <Dialog
        open={open !== null}
        onClose={() => setOpen(null)}
        title={open ? t(DIALOG_TITLE_KEY[open]) : undefined}
        width={580}
      >
        {open && (
          <Suspense fallback={<div className="flex justify-center py-10" data-testid="space-entry-panel-suspense"><Loading /></div>}>
            {open === "captures" && <CaptureEntryPanel slug={slug} spaceTitle={spaceTitle} readOnly={readOnly} captureTarget={captureTarget} onMutated={() => void reloadCounts()} />}
            {open === "attention" && <AttentionEntryPanel slug={slug} spaceTitle={spaceTitle} readOnly={readOnly} onMutated={() => void reloadCounts()} />}
            {open === "tasks" && <SpaceTasksEntryPanel slug={slug} spaceTitle={spaceTitle} readOnly={readOnly} onMutated={() => void reloadCounts()} />}
            {open === "recordings" && <SpaceRecordingsEntryPanel slug={slug} spaceTitle={spaceTitle} onMutated={() => void reloadCounts()} />}
          </Suspense>
        )}
      </Dialog>
    </section>
  );
}

function CountBadge({ children, label }: { children: React.ReactNode; label: string }) {
  return (
    <span
      aria-label={label}
      className={cx(
        "inline-flex h-5 min-w-5 shrink-0 items-center justify-center rounded-full bg-accent-tint px-1.5 text-label font-semibold text-accent-ink",
      )}
    >
      {children}
    </span>
  );
}
