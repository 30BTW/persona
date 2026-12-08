import { useCallback, useEffect, useRef, useState, type MouseEvent } from "react";
import { formatDate, t } from "../../i18n";
import { api, ApiError, credentialOwner, enc, getToken } from "../../lib/api";
import { BASE } from "../../lib/base";
import { pageOfPath } from "../../lib/deep-links";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import {
  parseMemoryDreamPhase, parseMemoryDreamReason, parseMemoryDreamState, parseMemoryDreamUndo,
  type MemoryDreamChange, type MemoryDreamOperationID, type MemoryDreamRun, type MemoryDreamStatus,
} from "../../lib/memory-dream-wire";
import { navigate } from "../../lib/router";
import { Button, Dialog, cx } from "../../ui/atoms";
import { computeLineDiff } from "../machines/fileDiff";
import { CompactRowHints, Disclosure, HintsInPanel, Row, RowFailed } from "./SettingsParts";

const PATH = "/assistant/memory/dreams";
const REFRESH_MS = 10_000;

function word(key: string) {
  return t(`settings-memory-dreams.${key}`);
}

function why(reason?: string) {
  if (!reason) return;
  const known = parseMemoryDreamReason(reason);
  return word(typeof known === "string" ? `reason_${known}` : "reason_unknown");
}

function when(value?: string) {
  return value && Number.isFinite(Date.parse(value)) ? formatDate(value, { dateStyle: "medium", timeStyle: "short" }) : undefined;
}

function hasDreams(data: unknown): data is MemoryDreamStatus {
  if (!data || typeof data !== "object" || !("current" in data) || !("history" in data)) return false;
  return !!data.current && typeof data.current === "object" && "state" in data.current
    && typeof data.current.state === "string" && Array.isArray(data.history);
}

export function MemoryDreams({ manager, owner, saving, readOnly, onMemoryChanged }: {
  manager: string;
  owner: string;
  saving: boolean;
  readOnly: boolean;
  onMemoryChanged: () => void;
}) {
  const [data, setData] = useState<MemoryDreamStatus>();
  const [error, setError] = useState(false);
  const [open, setOpen] = useState<MemoryDreamOperationID>();
  const [historyOpen, setHistoryOpen] = useState(false);
  const [undoing, setUndoing] = useState(false);
  const [undoError, setUndoError] = useState(false);
  const read = useRef<AbortController | null>(null);
  const write = useRef<AbortController | null>(null);
  const unsupported = useRef(false);
  const selected = open === data?.last?.id ? data?.last : data?.history.find((run) => run.id === open);

  const scope = useCallback((signal: AbortSignal) => {
    const token = getToken();
    return {
      headers: { [MANAGER_HEADER]: manager }, signal, token, tokenOwner: owner,
      isAuthContextCurrent: () => !signal.aborted && owner === credentialOwner() && token === getToken(),
    };
  }, [manager, owner]);

  const load = useCallback(async () => {
    if (read.current || write.current || unsupported.current || document.hidden) return;
    const controller = new AbortController();
    const request = scope(controller.signal);
    if (!request.isAuthContextCurrent()) return;
    read.current = controller;
    try {
      const next = await api<unknown>(PATH, request);
      if (!request.isAuthContextCurrent()) return;
      if (hasDreams(next)) setData(next);
      else unsupported.current = true;
      setError(false);
    } catch (cause) {
      if (!request.isAuthContextCurrent()) return;
      if (cause instanceof ApiError && (cause.status === 403 || cause.status === 404)) {
        unsupported.current = true;
        setData(undefined);
        setError(false);
      } else {
        setError(true);
      }
    } finally {
      if (read.current === controller) read.current = null;
    }
  }, [scope]);

  useEffect(() => {
    if (saving) return;
    const refresh = () => { void load(); };
    refresh();
    const interval = window.setInterval(refresh, REFRESH_MS);
    document.addEventListener("visibilitychange", refresh);
    window.addEventListener("focus", refresh);
    return () => {
      window.clearInterval(interval);
      document.removeEventListener("visibilitychange", refresh);
      window.removeEventListener("focus", refresh);
      read.current?.abort();
      read.current = null;
    };
  }, [load, saving]);

  useEffect(() => () => { write.current?.abort(); }, []);

  async function undo(run: MemoryDreamRun) {
    if (readOnly || run.change?.undo !== "available" || write.current) return;
    const controller = new AbortController();
    const request = scope(controller.signal);
    if (!request.isAuthContextCurrent()) return;
    read.current?.abort();
    read.current = null;
    write.current = controller;
    setUndoing(true);
    setUndoError(false);
    let reload = false;
    try {
      const next = await api<unknown>(`${PATH}/${enc(run.id)}/undo`, { ...request, method: "POST" });
      if (!request.isAuthContextCurrent()) return;
      if (hasDreams(next)) setData(next);
      else reload = true;
      onMemoryChanged();
    } catch (cause) {
      if (!request.isAuthContextCurrent()) return;
      if (cause instanceof ApiError && cause.status === 409 && hasDreams(cause.body)) {
        setData(cause.body);
      } else {
        setUndoError(true);
        reload = true;
      }
    } finally {
      if (write.current === controller) write.current = null;
      if (request.isAuthContextCurrent()) {
        setUndoing(false);
        if (reload) void load();
      }
    }
  }

  if (!data && !error) return null;
  const previous = data?.history.filter((run) => run.id !== data.last?.id) ?? [];
  const nextCheck = when(data?.current.next_at);
  const phase = data && parseMemoryDreamPhase(data.current.state);
  function openRun(run: MemoryDreamRun) {
    setUndoError(false);
    setOpen(run.id);
  }
  return (
    <>
      {data && (
        <CompactRowHints.Provider value={false}><HintsInPanel.Provider value={false}>
          <div data-testid="memory-dreams" className="divide-y divide-line">
          <div role="status" aria-live="polite">
            <Row
              label={word("current")}
              hint={[why(data.current.reason), nextCheck && t("settings-memory-dreams.next_check", { when: nextCheck })].filter(Boolean).join(" ")}
              wrapHint
              wrapLabel
            >
              {word(typeof phase === "string" ? phase : "unknown")}
            </Row>
          </div>
          {data.last ? <RunRow label={word("last")} run={data.last} onOpen={openRun} /> : (
            <Row label={word("last")} hint={word("never")} wrapHint />
          )}
          {previous.length > 0 && (
            <div className="px-4 py-2">
              <Disclosure title={word("history")} open={historyOpen} onToggle={() => setHistoryOpen(!historyOpen)}>
                <div className="divide-y divide-line">
                  {previous.map((run) => <RunRow key={run.id} label={runName(run)} run={run} onOpen={openRun} />)}
                </div>
              </Disclosure>
            </div>
          )}
          </div>
        </HintsInPanel.Provider></CompactRowHints.Provider>
      )}
      {error && <RowFailed text={word("load_failed")} retry={word("retry")} onRetry={() => void load()} />}
      {selected?.change && <DreamReview run={selected} change={selected.change} readOnly={readOnly} undoing={undoing} undoError={undoError}
        onClose={() => setOpen(undefined)} onUndo={() => void undo(selected)} />}
    </>
  );
}

function runName(run: MemoryDreamRun) {
  switch (run.kind) {
    case "preferences": return word("preferences");
    case "communication_style": return word("communication_style");
    default: return word("unknown");
  }
}

function RunRow({ label, run, onOpen }: { label: string; run: MemoryDreamRun; onOpen: (run: MemoryDreamRun) => void }) {
  const details = run.change?.source_deleted === true ? word("source_deleted") : (
    run.change?.summary || why(run.reason) || (run.state === "no_change" ? word("no_change_detail") : runName(run))
  );
  const date = when(run.finished_at || run.started_at);
  const state = parseMemoryDreamState(run.state);
  return (
    <Row label={label} hint={[date, details].filter(Boolean).join(" · ")} wrapHint wrapLabel
      onClick={run.change ? () => onOpen(run) : undefined}>
      <span className={state === "failed" ? "text-red" : undefined}>{word(typeof state === "string" ? state : "unknown")}</span>
    </Row>
  );
}

function DreamReview({ run, change, readOnly, undoing, undoError, onClose, onUndo }: {
  run: MemoryDreamRun; change: MemoryDreamChange; readOnly: boolean; undoing: boolean;
  undoError: boolean; onClose: () => void; onUndo: () => void;
}) {
  const sourceDeleted = change.source_deleted === true;
  const sources = (change.sources ?? []).flatMap((source) => {
    // eslint-disable-next-line no-control-regex
    if (typeof source.href !== "string" || !/^\/(?![\/\\])/.test(source.href) || /[\\\u0000-\u001f\u007f]/.test(source.href)) return [];
    const url = new URL(source.href, "https://placeholder.invalid");
    const page = pageOfPath(url.pathname, url.search, url.hash);
    return page ? [source] : [];
  });
  const undoState = parseMemoryDreamUndo(change.undo);
  const undoNotice = undoing ? word("undoing") : undoState === "available" ? undefined : word(
    typeof undoState === "string" ? `undo_${undoState}` : "unknown",
  );
  const openSource = (event: MouseEvent<HTMLAnchorElement>, path: string) => {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    onClose();
    navigate(path);
  };
  return (
    <Dialog open onClose={() => { if (!undoing) onClose(); }} title={runName(run)} width={600} footer={
      <>
        <Button tone="quiet" className="touch-hit" disabled={undoing} onClick={onClose}>{word("close")}</Button>
        {!readOnly && change.undo === "available" && <Button className="touch-hit" busy={undoing} onClick={onUndo}>{word("undo")}</Button>}
      </>
    }>
      <div className="space-y-4">
        {sourceDeleted ? <p className="text-meta text-ink-2">{word("source_deleted")}</p> : <DreamDiff change={change} />}
        {sources.length > 0 && (
          <div>
            <h3 className="text-meta font-medium text-ink">{word("sources")}</h3>
            <ul className="divide-y divide-line">
              {sources.map((source, index) => (
                <li key={source.href}>
                  <a href={BASE + source.href} onClick={(event) => openSource(event, source.href)}
                    className="touch-hit inline-flex items-center text-meta text-accent-ink underline underline-offset-2">
                    {source.label || t(source.kind === "message" ? "settings-memory-dreams.source_message" : "settings-memory-dreams.source_conversation", { index: index + 1 })}
                  </a>
                </li>
              ))}
            </ul>
          </div>
        )}
        {undoNotice && <p role="status" className={cx("text-meta", change.undo === "conflict" ? "text-red" : "text-ink-2")}>{undoNotice}</p>}
        {undoError && <p role="alert" className="text-meta text-red">{word("undo_failed")}</p>}
      </div>
    </Dialog>
  );
}

function DreamDiff({ change }: { change: MemoryDreamChange }) {
  const lines = computeLineDiff(change.before ?? "", change.after ?? "").hunks.flatMap((hunk) => hunk.lines);
  const removed = new Set(lines.flatMap((line) => line.type === "del" ? [line.oldLine] : []));
  const added = new Set(lines.flatMap((line) => line.type === "add" ? [line.newLine] : []));
  return (
    <>
      {change.summary && <p className="text-body text-ink">{change.summary}</p>}
      <div className="grid gap-3 sm:grid-cols-2">
        <MemoryVersion title={word("before")} content={change.before} changed={removed} tone="bg-red-tint" />
        <MemoryVersion title={word("after")} content={change.after} changed={added} tone="bg-green-tint" />
      </div>
    </>
  );
}

function MemoryVersion({ title, content, changed, tone }: {
  title: string; content?: string; changed: ReadonlySet<number | undefined>; tone: string;
}) {
  const lines = content?.split("\n") ?? [];
  return (
    <div className="min-w-0 space-y-1.5">
      <h3 className="text-meta font-medium text-ink">{title}</h3>
      <div className="whitespace-pre-wrap break-words rounded-control bg-field p-3 text-body leading-relaxed text-ink">
        {content ? lines.map((line, index) => (
          <span key={index} className={changed.has(index + 1) ? tone : undefined}>{line}{index + 1 < lines.length && "\n"}</span>
        )) : <span className="text-ink-3">{word("empty")}</span>}
      </div>
    </div>
  );
}
