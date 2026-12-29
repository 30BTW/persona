// Standalone Health read-only history, reports and memory panel (#13430, #41609).
// Lives in the audited web/src/pages/ page_root and imports only neutral lib/, ui/ and i18n
// contracts — never shell implementations or web/src/modules/health/.
import { useCallback, useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { errorText, fileDownloadURL, isAbort } from "../lib/api";
import { bytes } from "../lib/format";
import {
  DEFAULT_HEALTH_HISTORY_LIMIT,
  downloadHealthHistoryExport,
  HEALTH_HISTORY_DATASETS,
  readHealthHistory,
  type HealthArchiveSampleHistoryRow,
  type HealthHistoryDataset,
  type HealthIntakeHistoryRow,
  type HealthStrengthHistoryRow,
} from "../lib/health-history";
import {
  deleteHealthMemory,
  deleteHealthReport,
  HealthScopeWriteQueue,
  listHealthMemory,
  listHealthReports,
  readHealthReportRecord,
  StaleHealthScopeError,
  type HealthReport,
} from "../lib/health-reports";
import { onDefaultManager } from "../lib/manager-choice";
import { memoryEntries, type MemoryEntry, type MemoryFile } from "../lib/memory";
import { onHubEvent } from "../lib/store";
import { fileOpenRoutePath } from "../lib/url-sign";
import { Button, Dialog, Loading, toast } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { Markdown } from "../ui/Markdown";
import { TabPanel, Tabs, type TabItem } from "../ui/Tabs";
import { formatDate, formatNumber, t } from "../i18n";

export interface HealthReadOnlyDataProps {
  mid?: string;
  unavailable?: string;
  /** Enables explicit two-step delete confirmations on stored reports and Health memory. Defaults to false (strict read-only). */
  allowDelete?: boolean;
}

export function HealthReadOnlyPanel({ mid, unavailable = "", allowDelete = false }: HealthReadOnlyDataProps) {
  return (
    <>
      <ReadOnlyHistory />
      <ReadOnlyReports mid={mid} unavailable={unavailable} allowDelete={allowDelete} />
      <ReadOnlyMemory allowDelete={allowDelete} />
    </>
  );
}

function PanelSectionTitle({ children, right }: { children: ReactNode; right?: ReactNode }) {
  return (
    <div className="mb-1.5 flex items-end gap-2 px-1">
      <h2 className="flex-1 text-label font-medium text-ink-3">{children}</h2>
      {right}
    </div>
  );
}

type HistoryRow = HealthIntakeHistoryRow | HealthStrengthHistoryRow | HealthArchiveSampleHistoryRow;

function rowKey(dataset: HealthHistoryDataset, row: HistoryRow): string {
  if (dataset === "samples") {
    const sample = row as HealthArchiveSampleHistoryRow;
    return `${sample.seq}:${sample.uuid}`;
  }
  const entry = row as HealthIntakeHistoryRow | HealthStrengthHistoryRow;
  return `${entry.seq}:${entry.id}`;
}

function appendUniqueRows(dataset: HealthHistoryDataset, prev: HistoryRow[], next: HistoryRow[]): HistoryRow[] {
  const seen = new Set(prev.map((row) => rowKey(dataset, row)));
  const merged = [...prev];
  for (const row of next) {
    const key = rowKey(dataset, row);
    if (!seen.has(key)) {
      seen.add(key);
      merged.push(row);
    }
  }
  return merged;
}

function formatHistoryTime(iso?: string): string {
  if (!iso) return "";
  return formatDate(iso, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

function formatSampleType(raw?: string): string {
  const s = (raw ?? "").replace(/_/g, " ").trim();
  return s ? s.charAt(0).toUpperCase() + s.slice(1) : (raw ?? "");
}

interface HistoryState {
  dataset: HealthHistoryDataset;
  rows: HistoryRow[];
}

function ReadOnlyHistory() {
  const tabsId = useId();
  const [dataset, setDataset] = useState<HealthHistoryDataset>("intake");
  const [historyState, setHistoryState] = useState<HistoryState | null>(null);
  const rows = historyState?.dataset === dataset ? historyState.rows : null;
  const [nextCursor, setNextCursor] = useState("0");
  const [hasMore, setHasMore] = useState(false);
  const [error, setError] = useState("");
  const [loadMoreError, setLoadMoreError] = useState("");
  const [loadingMore, setLoadingMore] = useState(false);
  const [exporting, setExporting] = useState(false);

  const seq = useRef(0);
  const exportSeq = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const exportAbortRef = useRef<AbortController | null>(null);
  const loadingMoreRef = useRef(false);
  const exportingRef = useRef(false);
  const datasetRef = useRef<HealthHistoryDataset>(dataset);
  datasetRef.current = dataset;

  const cancelExport = useCallback(() => {
    exportSeq.current++;
    exportingRef.current = false;
    exportAbortRef.current?.abort();
    exportAbortRef.current = null;
    setExporting(false);
  }, []);

  const loadFirst = useCallback(async (target: HealthHistoryDataset, opts?: { reset?: boolean }) => {
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    const n = ++seq.current;
    loadingMoreRef.current = false;
    setLoadingMore(false);
    if (opts?.reset) {
      setHistoryState(null);
      setNextCursor("0");
      setHasMore(false);
      setError("");
      setLoadMoreError("");
    }
    try {
      const page = await readHealthHistory(target, {
        limit: DEFAULT_HEALTH_HISTORY_LIMIT,
        signal: ac.signal,
        dedupe: false,
      });
      if (n !== seq.current) return;
      setHistoryState({ dataset: target, rows: page.changes });
      setNextCursor(page.next);
      setHasMore(page.has_more);
      setError("");
      setLoadMoreError("");
    } catch (e) {
      if (n !== seq.current || isAbort(e)) return;
      setError(errorText(e));
    }
  }, []);

  useEffect(() => {
    void loadFirst(dataset, { reset: true });
    return () => {
      seq.current++;
      loadingMoreRef.current = false;
      abortRef.current?.abort();
      abortRef.current = null;
    };
  }, [dataset, loadFirst]);

  useEffect(() => () => {
    exportSeq.current++;
    exportingRef.current = false;
    exportAbortRef.current?.abort();
    exportAbortRef.current = null;
  }, []);

  useEffect(() => {
    const stopHello = onHubEvent("hello", () => {
      void loadFirst(datasetRef.current);
    });
    const stopDefault = onDefaultManager((was) => {
      if (!was.settled) return;
      cancelExport();
      void loadFirst(datasetRef.current, { reset: true });
    });
    return () => {
      stopHello();
      stopDefault();
    };
  }, [loadFirst, cancelExport]);

  const loadMore = async () => {
    if (loadingMoreRef.current || !hasMore) return;
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    loadingMoreRef.current = true;
    const n = ++seq.current;
    const target = dataset;
    setLoadingMore(true);
    setLoadMoreError("");
    try {
      const page = await readHealthHistory(target, {
        after: nextCursor,
        limit: DEFAULT_HEALTH_HISTORY_LIMIT,
        signal: ac.signal,
        dedupe: false,
      });
      if (n !== seq.current || ac.signal.aborted) return;
      setHistoryState((prev) => ({
        dataset: target,
        rows: appendUniqueRows(target, prev?.dataset === target ? prev.rows : [], page.changes),
      }));
      setNextCursor(page.next);
      setHasMore(page.has_more);
    } catch (e) {
      if (n !== seq.current || ac.signal.aborted || isAbort(e)) return;
      setLoadMoreError(errorText(e));
    } finally {
      if (n === seq.current) {
        loadingMoreRef.current = false;
        if (abortRef.current === ac) abortRef.current = null;
        setLoadingMore(false);
      }
    }
  };

  const handleExport = async () => {
    if (exportingRef.current) return;
    exportAbortRef.current?.abort();
    const ac = new AbortController();
    exportAbortRef.current = ac;
    exportingRef.current = true;
    const n = ++exportSeq.current;
    const target = dataset;
    setExporting(true);
    try {
      const filename = await downloadHealthHistoryExport(target, { signal: ac.signal });
      if (n !== exportSeq.current || ac.signal.aborted) return;
      toast(t("spaces.history_exported", { name: filename }), "ok");
    } catch (e) {
      if (n !== exportSeq.current || ac.signal.aborted || isAbort(e)) return;
      toast(t("spaces.history_export_failed", { error: errorText(e) }), "error");
    } finally {
      if (n === exportSeq.current) {
        exportingRef.current = false;
        if (exportAbortRef.current === ac) exportAbortRef.current = null;
        setExporting(false);
      }
    }
  };

  const tabItems: TabItem<HealthHistoryDataset>[] = useMemo(
    () =>
      HEALTH_HISTORY_DATASETS.map((id) => ({
        id,
        label: t(`spaces.history_tab_${id}`),
        testId: `health-history-tab-${id}`,
      })),
    [],
  );

  return (
    <section className="mt-7" data-testid="health-readonly-history">
      <PanelSectionTitle
        right={
          <div className="flex items-center gap-2">
            {rows && rows.length > 0 && (
              <span className="text-submeta text-ink-3 tabular-nums" data-testid="health-history-count">
                {t("spaces.history_count", { count: rows.length })}
              </span>
            )}
            <Button
              tone="quiet"
              size="sm"
              icon="download"
              busy={exporting}
              onClick={() => void handleExport()}
              testId="health-history-export"
            >
              {exporting ? t("spaces.history_exporting") : t("spaces.history_export")}
            </Button>
          </div>
        }
      >
        {t("spaces.history_records")}
      </PanelSectionTitle>
      <div className="overflow-hidden rounded-card bg-surface shadow-card">
        <div className="px-4 pt-1">
          <Tabs
            items={tabItems}
            value={dataset}
            onChange={(next) => {
              cancelExport();
              setDataset(next);
            }}
            label={t("spaces.history_tabs_label")}
            idBase={tabsId}
          />
        </div>
        <TabPanel idBase={tabsId} id={dataset}>
          {rows === null && !error ? (
            <div className="flex justify-center py-6"><Loading /></div>
          ) : !rows?.length ? (
            <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-4">
              <p className="min-w-0 flex-1 text-meta leading-relaxed text-ink-3">
                {error ? t("spaces.history_load_failed", { error }) : t(`spaces.history_empty_${dataset}`)}
              </p>
              {error && (
                <Button tone="quiet" size="sm" icon="retry" onClick={() => void loadFirst(dataset, { reset: true })}>
                  {t("spaces.retry")}
                </Button>
              )}
            </div>
          ) : (
            <>
              <div className="divide-y divide-line" data-testid={`health-history-list-${dataset}`}>
                {rows.map((row) => (
                  <HistoryRowView key={rowKey(dataset, row)} dataset={dataset} row={row} />
                ))}
              </div>
              {loadMoreError && (
                <p role="alert" className="border-t border-line px-4 py-2.5 text-label text-red">
                  {t("spaces.history_load_failed", { error: loadMoreError })}
                </p>
              )}
              {hasMore && (
                <div className="flex justify-center border-t border-line px-4 py-2.5">
                  <Button
                    tone="quiet"
                    size="sm"
                    busy={loadingMore}
                    onClick={() => void loadMore()}
                    testId="health-history-load-more"
                  >
                    {loadingMore ? t("spaces.history_loading_more") : t("spaces.history_load_more")}
                  </Button>
                </div>
              )}
            </>
          )}
        </TabPanel>
      </div>
    </section>
  );
}

function HistoryRowView({ dataset, row }: { dataset: HealthHistoryDataset; row: HistoryRow }) {
  if (dataset === "intake") {
    const entry = row as HealthIntakeHistoryRow;
    const knownKind = entry.kind === "water" || entry.kind === "protein";
    const kindLabel = knownKind ? t(`spaces.history_kind_${entry.kind}`) : entry.kind;
    const unit = knownKind ? t(`spaces.history_unit_${entry.kind}`) : "";
    const amount = `${formatNumber(entry.amount, { maximumFractionDigits: 1 })}${unit ? ` ${unit}` : ""}`;
    const removed = Boolean(entry.deleted_at);
    return (
      <div className="flex min-w-0 items-center gap-3 px-4 py-2.5" data-testid="health-history-row">
        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
            <span className="truncate text-meta font-medium text-ink">{kindLabel}</span>
            <span className="text-meta text-ink-2 tabular-nums">{amount}</span>
            {removed && (
              <span className="rounded-full bg-inset px-2 py-0.5 text-submeta text-ink-3">{t("spaces.history_removed")}</span>
            )}
          </div>
          {entry.note && <p className="truncate text-label text-ink-3">{entry.note}</p>}
        </div>
        <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{formatHistoryTime(entry.at)}</span>
      </div>
    );
  }

  if (dataset === "strength") {
    const set = row as HealthStrengthHistoryRow;
    const title = set.exercise_name || set.exercise;
    const detail = t("spaces.history_strength_set", {
      weight: formatNumber(set.weight, { maximumFractionDigits: 1 }),
      reps: set.reps,
    });
    const removed = Boolean(set.deleted_at);
    return (
      <div className="flex min-w-0 items-center gap-3 px-4 py-2.5" data-testid="health-history-row">
        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
            <span className="truncate text-meta font-medium text-ink">{title}</span>
            {set.warmup && (
              <span className="rounded-full bg-inset px-2 py-0.5 text-submeta text-ink-3">{t("spaces.history_warmup")}</span>
            )}
            {removed && (
              <span className="rounded-full bg-inset px-2 py-0.5 text-submeta text-ink-3">{t("spaces.history_removed")}</span>
            )}
          </div>
          <p className="truncate text-label text-ink-3 tabular-nums">{detail}</p>
        </div>
        <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{formatHistoryTime(set.at)}</span>
      </div>
    );
  }

  const sample = row as HealthArchiveSampleHistoryRow;
  const removed = sample.op === "delete" || Boolean(sample.deleted_at);
  const valueText = sample.value_label
    || (sample.value !== null && sample.value !== undefined
      ? `${formatNumber(sample.value, { maximumFractionDigits: 2 })}${sample.unit ? ` ${sample.unit}` : ""}`
      : "");
  const meta = [valueText, sample.source_name].filter(Boolean).join(" · ");
  return (
    <div className="flex min-w-0 items-center gap-3 px-4 py-2.5" data-testid="health-history-row">
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
          <span className="truncate text-meta font-medium text-ink">{formatSampleType(sample.type)}</span>
          {removed && (
            <span className="rounded-full bg-inset px-2 py-0.5 text-submeta text-ink-3">{t("spaces.history_removed")}</span>
          )}
        </div>
        {meta && <p className="truncate text-label text-ink-3 tabular-nums">{meta}</p>}
      </div>
      <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{formatHistoryTime(sample.start || sample.received_at)}</span>
    </div>
  );
}

function ReadOnlyReports({ mid, unavailable, allowDelete }: { mid?: string; unavailable: string; allowDelete: boolean }) {
  const [list, setList] = useState<HealthReport[] | null>(null);
  const [failure, setFailure] = useState("");
  const [open, setOpen] = useState<HealthReport | null>(null);
  const seq = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const writeQueueRef = useRef<HealthScopeWriteQueue | null>(null);
  if (!writeQueueRef.current) writeQueueRef.current = new HealthScopeWriteQueue();

  const error = failure || (mid ? "" : unavailable);

  const load = useCallback(async () => {
    abortRef.current?.abort();
    abortRef.current = null;
    const n = ++seq.current;
    if (!mid) return;
    const ac = new AbortController();
    abortRef.current = ac;
    try {
      const reports = await listHealthReports(mid, { signal: ac.signal, dedupe: false });
      if (n !== seq.current || ac.signal.aborted) return;
      setList(reports);
      setFailure("");
    } catch (e) {
      if (n !== seq.current || ac.signal.aborted || isAbort(e)) return;
      setFailure(errorText(e));
    }
  }, [mid]);

  useEffect(() => {
    setList(null);
    setFailure("");
    setOpen(null);
    writeQueueRef.current?.invalidate();
    void load();
    return () => {
      seq.current++;
      abortRef.current?.abort();
      abortRef.current = null;
    };
  }, [mid, load]);

  useEffect(() => {
    const stopHello = onHubEvent("hello", () => void load());
    const stopDefault = onDefaultManager((was) => {
      if (!was.settled) return;
      seq.current++;
      abortRef.current?.abort();
      abortRef.current = null;
      setList(null);
      setFailure("");
      setOpen(null);
      void load();
    });
    return () => {
      stopHello();
      stopDefault();
    };
  }, [load]);

  useEffect(() => () => writeQueueRef.current?.dispose(), []);

  return (
    <section className="mt-7" data-testid="health-readonly-reports">
      <PanelSectionTitle right={list?.length ? <span className="text-submeta text-ink-3 tabular-nums">{t("spaces.report_count", { count: list.length })}</span> : undefined}>{t("spaces.reports")}</PanelSectionTitle>
      <div className="overflow-hidden rounded-card bg-surface shadow-card">
        {list === null && !error ? <div className="flex justify-center py-6"><Loading /></div> : !list?.length ? (
          <p className="px-4 py-4 text-meta leading-relaxed text-ink-3">{error ? t("spaces.reports_load_failed", { error }) : t("spaces.reports_empty")}</p>
        ) : (
          <div className="divide-y divide-line">
            {list.map((r) => (
              <button key={r.name} type="button" onClick={() => setOpen(r)} className="flex w-full min-w-0 items-center gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover">
                <span className="flex size-8 shrink-0 items-center justify-center rounded-full bg-inset text-ink-2"><Icon name="file" size={13} /></span>
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-meta font-medium text-ink">{r.title}</span>
                  <span className="block truncate text-label text-ink-3">{r.record_path ? t("spaces.report_recorded") : t("spaces.report_unrecorded")} · {bytes(r.size)}</span>
                </span>
                <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{formatDate(r.modified_at, { year: "numeric", month: "numeric", day: "numeric" })}</span>
              </button>
            ))}
          </div>
        )}
      </div>
      {open && mid && (
        <ReadOnlyReportDialog
          key={`${mid}:${open.name}`}
          mid={mid}
          report={open}
          allowDelete={allowDelete}
          writeQueue={writeQueueRef.current}
          onClose={() => setOpen(null)}
          onDeleted={() => {
            setOpen(null);
            void load();
          }}
        />
      )}
    </section>
  );
}

function ReadOnlyReportDialog({
  mid,
  report,
  allowDelete,
  writeQueue,
  onClose,
  onDeleted,
}: {
  mid: string;
  report: HealthReport;
  allowDelete: boolean;
  writeQueue: HealthScopeWriteQueue;
  onClose: () => void;
  onDeleted: () => void;
}) {
  const [record, setRecord] = useState<string | null>(report.record_path ? null : "");
  const [readError, setReadError] = useState("");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  const mountedRef = useRef(true);

  useEffect(() => () => { mountedRef.current = false; }, []);

  useEffect(() => {
    if (!report.record_path) return;
    const ac = new AbortController();
    let live = true;
    readHealthReportRecord(mid, report.record_path, { signal: ac.signal })
      .then((text) => { if (live) setRecord(text); })
      .catch((e) => { if (live && !isAbort(e)) setReadError(errorText(e)); });
    return () => {
      live = false;
      ac.abort();
    };
  }, [mid, report.record_path]);

  const remove = async () => {
    if (busyRef.current) return;
    busyRef.current = true;
    const gen = writeQueue.generation();
    setBusy(true);
    try {
      const res = await writeQueue.enqueue(() => deleteHealthReport(mid, report.name));
      if (!res.current || !mountedRef.current || gen !== writeQueue.generation()) return;
      toast(t("spaces.report_deleted", { title: report.title }), "ok");
      onDeleted();
    } catch (e) {
      if (e instanceof StaleHealthScopeError || !mountedRef.current || gen !== writeQueue.generation()) return;
      toast(errorText(e), "error");
      busyRef.current = false;
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      width={640}
      onClose={() => { if (!busy) onClose(); }}
      title={report.title}
      footer={confirming ? (
        <>
          <Button tone="quiet" disabled={busy} onClick={() => setConfirming(false)}>{t("spaces.report_keep")}</Button>
          <Button tone="danger" icon="trash" busy={busy} onClick={() => void remove()} testId="health-report-delete-confirm">
            {t("spaces.report_delete_confirm")}
          </Button>
        </>
      ) : (
        <>
          {allowDelete && (
            <Button tone="danger" icon="trash" onClick={() => setConfirming(true)} testId="health-report-delete">
              {t("spaces.report_delete")}
            </Button>
          )}
          <span className="flex-1" />
          <Button tone="quiet" onClick={onClose}>{t("spaces.close")}</Button>
          {report.path && <Button tone="primary" href={fileOpenRoutePath(fileDownloadURL(mid, report.path, undefined, { inline: true }))}>{t("spaces.report_open")}</Button>}
        </>
      )}
    >
      {confirming ? (
        <p className="text-meta leading-relaxed text-ink-2">{t("spaces.report_delete_body")}</p>
      ) : readError ? (
        <p className="text-meta leading-relaxed text-ink-3">{t("spaces.reports_load_failed", { error: readError })}</p>
      ) : record === null ? (
        <div className="flex justify-center py-6"><Loading /></div>
      ) : record ? (
        <div className="max-h-[60vh] overflow-y-auto"><Markdown text={record} small mid={mid} readOnly /></div>
      ) : (
        <p className="text-meta leading-relaxed text-ink-3">{t("spaces.report_no_record")}</p>
      )}
    </Dialog>
  );
}

function ReadOnlyMemory({ allowDelete }: { allowDelete: boolean }) {
  const [files, setFiles] = useState<MemoryFile[] | null>(null);
  const [error, setError] = useState("");
  const [open, setOpen] = useState<MemoryEntry | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const seq = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const busyRef = useRef(false);
  const mountedRef = useRef(true);
  const writeQueueRef = useRef<HealthScopeWriteQueue | null>(null);
  if (!writeQueueRef.current) writeQueueRef.current = new HealthScopeWriteQueue();

  const load = useCallback(async () => {
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    const n = ++seq.current;
    try {
      const list = await listHealthMemory({ signal: ac.signal, dedupe: false });
      if (n !== seq.current || ac.signal.aborted) return;
      setFiles(list);
      setError("");
    } catch (e) {
      if (n !== seq.current || ac.signal.aborted || isAbort(e)) return;
      setError(errorText(e));
    }
  }, []);

  useEffect(() => {
    void load();
    const stopHello = onHubEvent("hello", () => void load());
    const stopDefault = onDefaultManager((was) => {
      if (!was.settled) return;
      seq.current++;
      abortRef.current?.abort();
      abortRef.current = null;
      busyRef.current = false;
      setFiles(null);
      setError("");
      setOpen(null);
      setConfirming(false);
      setBusy(false);
      void load();
    });
    return () => {
      seq.current++;
      abortRef.current?.abort();
      abortRef.current = null;
      stopHello();
      stopDefault();
    };
  }, [load]);

  useEffect(() => () => {
    mountedRef.current = false;
    writeQueueRef.current?.dispose();
  }, []);

  const entries = useMemo(() => memoryEntries(files ?? []), [files]);

  const closeDialog = () => {
    if (busy || busyRef.current) return;
    setOpen(null);
    setConfirming(false);
  };

  const remove = async (entry: MemoryEntry) => {
    if (busyRef.current) return;
    busyRef.current = true;
    const queue = writeQueueRef.current!;
    const gen = queue.generation();
    setBusy(true);
    try {
      const res = await queue.enqueue(() => deleteHealthMemory(entry.file.name));
      if (!res.current || !mountedRef.current || gen !== queue.generation()) return;
      toast(t("spaces.memory_deleted", { title: entry.title }), "ok");
      busyRef.current = false;
      setOpen(null);
      setConfirming(false);
      setBusy(false);
      await load();
    } catch (e) {
      if (e instanceof StaleHealthScopeError || !mountedRef.current || gen !== queue.generation()) return;
      toast(errorText(e), "error");
      busyRef.current = false;
      setBusy(false);
    }
  };

  return (
    <section className="mt-7" data-testid="health-readonly-memory">
      <PanelSectionTitle right={entries.length ? <span className="text-submeta text-ink-3 tabular-nums">{t("spaces.memory_count", { count: entries.length })}</span> : undefined}>{t("spaces.memory")}</PanelSectionTitle>
      <div className="overflow-hidden rounded-card bg-surface shadow-card">
        {files === null && !error ? <div className="flex justify-center py-6"><Loading /></div> : !entries.length ? (
          <p className="px-4 py-4 text-meta leading-relaxed text-ink-3">{error ? t("spaces.memory_load_failed", { error }) : t("spaces.memory_empty")}</p>
        ) : (
          <div className="divide-y divide-line">
            {entries.map((e) => (
              <button
                key={e.file.name}
                type="button"
                onClick={() => {
                  setOpen(e);
                  setConfirming(false);
                }}
                className="flex w-full min-w-0 flex-col items-start px-4 py-2.5 text-left transition-colors hover:bg-hover"
              >
                <span className="w-full truncate text-meta font-medium text-ink">{e.title}</span>
                {e.detail && <span className="w-full truncate text-label text-ink-3">{e.detail}</span>}
              </button>
            ))}
          </div>
        )}
      </div>
      <Dialog
        open={open !== null}
        onClose={closeDialog}
        title={open?.title}
        footer={open && confirming ? (
          <>
            <Button tone="quiet" disabled={busy} onClick={() => setConfirming(false)}>{t("spaces.memory_keep")}</Button>
            <Button tone="danger" icon="trash" busy={busy} onClick={() => void remove(open)} testId="health-memory-delete-confirm">
              {t("spaces.memory_delete_confirm")}
            </Button>
          </>
        ) : (
          <>
            {allowDelete && open && (
              <Button tone="danger" icon="trash" onClick={() => setConfirming(true)} testId="health-memory-delete">
                {t("spaces.memory_delete")}
              </Button>
            )}
            <span className="flex-1" />
            <Button tone="quiet" onClick={closeDialog}>{t("spaces.close")}</Button>
          </>
        )}
      >
        {confirming ? (
          <p className="text-meta leading-relaxed text-ink-2">{t("spaces.memory_delete_body")}</p>
        ) : (
          <p className="whitespace-pre-wrap text-meta leading-relaxed text-ink-2">{open?.body}</p>
        )}
      </Dialog>
    </section>
  );
}
