// Export Conversation… (#7375, docs/web/web.md "Exporting a conversation"): the chat's ⋯ opens it over the page. It
// reads the whole conversation from the hub (lib/chat-export.ts readConversation), whatever the page has loaded, says how
// far it is, and saves the Markdown as a file or copies it. "Include work steps" reads it again unfolded. A chunk of its
// own: nothing of it is on the first screen.
import { useEffect, useId, useRef, useState, useSyncExternalStore } from "react";
import { createRoot } from "react-dom/client";
import { t } from "../../../i18n";
import { agentName, sessionAgent } from "../../../lib/agent-kind";
import { api, credentialOwner, enc, errorText, sessionPath, subscribeCredentialOwner } from "../../../lib/api";
import { exportFileName, ExportStopped, localTime, readConversation, transcriptMarkdown, type ExportWords } from "../../../lib/chat-export";
import { bytes } from "../../../lib/format";
import type { Item, ItemsPage, Session } from "../../../lib/types";
import { Button, copyText, Dialog, Spinner, toast } from "../../../ui/atoms";
import { usePersona } from "../../assistant/Persona";

const text = (key: string, vars?: Record<string, string | number>) => t(`chat-export.${key}`, vars);

/** The document's words in this page's language; `persona`: the assistant's name, for the messages it typed in. */
export function exportWords(persona: string): ExportWords {
  return {
    you: text("you"),
    persona,
    from: (name) => text("from", { name }),
    computer: text("computer"),
    folder: text("folder"),
    agent: text("agent"),
    exported: text("exported"),
    thinking: text("thinking"),
    input: text("input"),
    result: text("result"),
    error: text("error"),
    image: text("image"),
    visualization: text("visualization"),
    cut: (n) => text("cut", { n }),
    cutUnknown: text("cut_unknown"),
    partial: (from) => text("partial", { from }),
    partialUnknown: text("partial_unknown"),
  };
}

/** How many messages the document holds: yours and the agent's replies with words in them. */
export function messageCount(items: readonly Item[]): number {
  return items.filter((i) => i.kind === "text" && (i.role === "user" || i.role === "assistant") && i.text?.trim()).length;
}

type Reading = { state: "reading"; count: number } | { state: "ready"; markdown: string; messages: number; partial: boolean; from: string } | { state: "failed"; error: string };

export interface ExportTarget {
  session: Session;
  title: string;
  machineName: string;
  /** A Persona conversation: its replies are the assistant's, by its name. */
  assistant: boolean;
}

export interface ExportReadRequest {
  work: boolean;
  progress: (count: number) => void;
  stopped: () => boolean;
}

export interface ExportDialogProps {
  open: boolean;
  target: ExportTarget;
  onClose: () => void;
  /** Explicit assistant name; skips the default persona look store when provided. */
  personaName?: string;
  /** Controlled conversation reader; replaces the default hub `/items` reader. */
  onReadConversation?: (options: ExportReadRequest) => Promise<{ items: Item[]; partial: boolean }>;
  /** Controlled download handler; replaces the default browser Blob download. */
  onDownload?: (file: { name: string; markdown: string }) => void | Promise<void>;
  /** Controlled copy handler; replaces `copyText`. Return false to keep the dialog open. */
  onCopy?: (markdown: string) => boolean | Promise<boolean>;
  /** Controlled notification handler; replaces the default `toast`. */
  onNotice?: (message: string, tone: "ok" | "error" | "info") => void;
}

export function ExportDialog(props: ExportDialogProps) {
  if (props.personaName !== undefined) {
    return <ExportDialogView {...props} personaName={props.personaName} />;
  }
  return <DefaultExportDialog {...props} />;
}

function DefaultExportDialog(props: ExportDialogProps) {
  const persona = usePersona();
  return <ExportDialogView {...props} personaName={persona.name} />;
}

function ExportDialogView({ open, target, onClose, personaName, onReadConversation, onDownload, onCopy, onNotice }: ExportDialogProps & { personaName: string }) {
  const { session, title, machineName, assistant } = target;
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [work, setWork] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [readingState, setReadingState] = useState<{ scope: string; reading: Reading }>({
    scope: "",
    reading: { state: "reading", count: 0 },
  });
  const [actionBusyState, setActionBusyState] = useState<{ scope: string; busy: boolean }>({
    scope: "",
    busy: false,
  });
  const workId = useId();
  const who = sessionAgent(session);
  const agent = assistant ? personaName : agentName(who.agent, who.label);
  const scopeKey = JSON.stringify([
    open ? 1 : 0,
    owner,
    work ? 1 : 0,
    attempt,
    session.machine_id,
    session.session_id,
    session.cwd,
    title,
    agent,
    machineName,
    personaName,
  ]);
  const reading: Reading = readingState.scope === scopeKey ? readingState.reading : { state: "reading", count: 0 };
  const actionBusy = actionBusyState.scope === scopeKey && actionBusyState.busy;

  const readRef = useRef(onReadConversation);
  readRef.current = onReadConversation;
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const onNoticeRef = useRef(onNotice);
  onNoticeRef.current = onNotice;
  const openRef = useRef(open);
  openRef.current = open;
  const scopeKeyRef = useRef(scopeKey);
  scopeKeyRef.current = scopeKey;
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const readSeqRef = useRef(0);
  const actionSeqRef = useRef(0);
  const actionBusyRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      readSeqRef.current += 1;
      actionSeqRef.current += 1;
      actionBusyRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (!open) {
      setReadingState((prev) => (prev.scope ? { scope: "", reading: { state: "reading", count: 0 } } : prev));
      setActionBusyState((prev) => (prev.busy || prev.scope ? { scope: "", busy: false } : prev));
      return;
    }
    let stopped = false;
    const reqOwner = owner;
    const reqScope = scopeKey;
    const epoch = scopeEpochRef.current;
    const seq = ++readSeqRef.current;
    setReadingState({ scope: reqScope, reading: { state: "reading", count: 0 } });
    const isStopped = () =>
      stopped ||
      !mountedRef.current ||
      !openRef.current ||
      scopeKeyRef.current !== reqScope ||
      scopeEpochRef.current !== epoch ||
      readSeqRef.current !== seq ||
      credentialOwner() !== reqOwner;
    const progress = (count: number) => {
      if (!isStopped()) setReadingState({ scope: reqScope, reading: { state: "reading", count } });
    };
    const customRead = readRef.current;
    let load: Promise<{ items: Item[]; partial: boolean }>;
    if (customRead) {
      try {
        load = Promise.resolve(customRead({ work, progress, stopped: isStopped }));
      } catch (e) {
        load = Promise.reject(e);
      }
    } else {
      const path = sessionPath(session.machine_id, session.session_id);
      load = readConversation({
        work,
        page: (query) => api<ItemsPage>(`${path}/items?${query}`),
        full: (id) => api<Item>(`${path}/items/${enc(id)}/full`),
        progress,
        stopped: isStopped,
      });
    }
    load.then(
      ({ items, partial }) => {
        if (isStopped()) return;
        const markdown = transcriptMarkdown(
          items,
          { title, agent, computer: machineName, folder: session.cwd, exported: localTime(new Date().toISOString()) },
          { work, partial, words: exportWords(personaName) },
        );
        const first = items.find((i) => i.ts && localTime(i.ts))?.ts;
        setReadingState({
          scope: reqScope,
          reading: { state: "ready", markdown, messages: messageCount(items), partial, from: first ? localTime(first) : "" },
        });
      },
      (e: unknown) => {
        if (isStopped() || (e instanceof ExportStopped && e.why === "cancelled")) return;
        setReadingState({
          scope: reqScope,
          reading: { state: "failed", error: e instanceof ExportStopped ? text("changed") : errorText(e) },
        });
      },
    );
    return () => {
      stopped = true;
      readSeqRef.current += 1;
      scopeEpochRef.current += 1;
      actionSeqRef.current += 1;
      actionBusyRef.current = false;
    };
  }, [open, owner, scopeKey, work, session.machine_id, session.session_id, session.cwd, title, agent, machineName, personaName]);

  const notify = (message: string, tone: "ok" | "error" | "info") => {
    if (onNoticeRef.current) onNoticeRef.current(message, tone);
    else toast(message, tone);
  };
  const ready = reading.state === "ready" ? reading : null;
  const download = async () => {
    if (!ready || actionBusyRef.current) return;
    const reqScope = scopeKey;
    const reqOwner = owner;
    const epoch = scopeEpochRef.current;
    const seq = ++actionSeqRef.current;
    const isCurrent = () =>
      mountedRef.current &&
      openRef.current &&
      scopeKeyRef.current === reqScope &&
      scopeEpochRef.current === epoch &&
      actionSeqRef.current === seq &&
      credentialOwner() === reqOwner;
    const name = exportFileName(title, new Date());
    if (!onDownload) {
      actionBusyRef.current = true;
      try {
        const url = URL.createObjectURL(new Blob([ready.markdown], { type: "text/markdown;charset=utf-8" }));
        const a = document.createElement("a");
        a.href = url;
        a.download = name;
        a.rel = "noopener";
        document.body.append(a);
        a.click();
        a.remove();
        setTimeout(() => URL.revokeObjectURL(url), 10_000);
        if (!isCurrent()) return;
        notify(text("downloaded", { name }), "ok");
        onCloseRef.current();
      } finally {
        if (actionSeqRef.current === seq) actionBusyRef.current = false;
      }
      return;
    }
    actionBusyRef.current = true;
    setActionBusyState({ scope: reqScope, busy: true });
    try {
      await onDownload({ name, markdown: ready.markdown });
      if (!isCurrent()) return;
      notify(text("downloaded", { name }), "ok");
      onCloseRef.current();
    } catch (e) {
      if (!isCurrent()) return;
      notify(errorText(e), "error");
    } finally {
      if (actionSeqRef.current === seq) {
        actionBusyRef.current = false;
        if (mountedRef.current && scopeKeyRef.current === reqScope && scopeEpochRef.current === epoch) {
          setActionBusyState({ scope: reqScope, busy: false });
        }
      }
    }
  };
  const copy = async () => {
    if (!ready || actionBusyRef.current) return;
    const reqScope = scopeKey;
    const reqOwner = owner;
    const epoch = scopeEpochRef.current;
    const seq = ++actionSeqRef.current;
    const isCurrent = () =>
      mountedRef.current &&
      openRef.current &&
      scopeKeyRef.current === reqScope &&
      scopeEpochRef.current === epoch &&
      actionSeqRef.current === seq &&
      credentialOwner() === reqOwner;
    actionBusyRef.current = true;
    setActionBusyState({ scope: reqScope, busy: true });
    try {
      if (onCopy) {
        const ok = await onCopy(ready.markdown);
        if (!isCurrent()) return;
        if (ok) {
          notify(text("copied"), "ok");
          onCloseRef.current();
        } else {
          notify(t("ui-atoms.copy_failed"), "error");
        }
        return;
      }
      const ok = await copyText(ready.markdown, { done: text("copied") });
      if (!isCurrent()) return;
      if (ok) onCloseRef.current();
    } catch (e) {
      if (!isCurrent()) return;
      notify(errorText(e), "error");
    } finally {
      if (actionSeqRef.current === seq) {
        actionBusyRef.current = false;
        if (mountedRef.current && scopeKeyRef.current === reqScope && scopeEpochRef.current === epoch) {
          setActionBusyState({ scope: reqScope, busy: false });
        }
      }
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      width={480}
      title={text("title")}
      footer={
        <>
          <Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button disabled={!ready || actionBusy} onClick={() => void copy()} testId="export-copy">{text("copy")}</Button>
          <Button tone="primary" icon="download" disabled={!ready || actionBusy} onClick={() => void download()} testId="export-download">{text("download")}</Button>
        </>
      }
    >
      <div className="space-y-3" data-export-dialog>
        <p className="text-meta leading-relaxed text-ink-2">{text("intro")}</p>
        <label htmlFor={workId} className="flex cursor-pointer items-start gap-2.5 rounded-control bg-field px-3 py-2.5">
          <input
            id={workId}
            type="checkbox"
            checked={work}
            disabled={actionBusy}
            onChange={(e) => setWork(e.target.checked)}
            className="mt-0.5 size-3.5 shrink-0 accent-[var(--accent)]"
            data-testid="export-work"
          />
          <span className="min-w-0">
            <span className="block text-meta text-ink">{text("work")}</span>
            <span className="mt-0.5 block text-label leading-snug text-ink-3">{text("work_hint")}</span>
          </span>
        </label>
        <div role="status" aria-live="polite" className="min-h-5 text-label" data-testid="export-status">
          {reading.state === "reading" && (
            <span className="flex items-center gap-2 text-ink-2">
              <Spinner size={12} />
              {text("reading", { n: reading.count })}
            </span>
          )}
          {ready && (
            <span className="block text-ink-2">
              {text("ready", { n: ready.messages, size: bytes(new Blob([ready.markdown]).size) })}
              {ready.partial && <span className="mt-1 block text-orange">{ready.from ? text("partial_note", { from: ready.from }) : text("partial_unknown")}</span>}
            </span>
          )}
          {reading.state === "failed" && (
            <span className="flex items-center gap-3">
              <span role="alert" className="min-w-0 flex-1 text-red">{reading.error}</span>
              <Button tone="secondary" icon="retry" onClick={() => setAttempt((n) => n + 1)}>{text("retry")}</Button>
            </span>
          )}
        </div>
      </div>
    </Dialog>
  );
}

/** The chat's ⋯ › Export Conversation…: the dialog over the page, gone once it closed. */
export function openExportDialog(target: ExportTarget, controlled?: Omit<ExportDialogProps, "open" | "target" | "onClose">) {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const initialOwner = credentialOwner();
  function Host() {
    const [open, setOpen] = useState(true);
    const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
    useEffect(() => {
      if (owner !== initialOwner) setOpen(false);
    }, [owner]);
    useEffect(() => {
      if (open) return;
      const gone = setTimeout(() => {
        root.unmount();
        host.remove();
      }, 400); // after the dialog's exit
      return () => clearTimeout(gone);
    }, [open]);
    return <ExportDialog open={open} target={target} onClose={() => setOpen(false)} {...controlled} />;
  }
  root.render(<Host />);
}
