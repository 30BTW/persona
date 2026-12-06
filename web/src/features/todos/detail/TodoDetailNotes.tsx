import { useId, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { Button } from "../../../ui/atoms";
import { DisclosureButton } from "../../../ui/Disclosure";
import type { useTodoField } from "../../../views/use-todo-field";

export function TodoDetailNotes({ notes, label, preview, ready, loading, failed, onRetry }: {
  notes: ReturnType<typeof useTodoField>;
  label: string;
  preview: string;
  ready: boolean;
  loading: boolean;
  failed: boolean;
  onRetry?: () => void;
}) {
  const input = useRef<HTMLTextAreaElement>(null);
  const id = useId();
  const [expanded, setExpanded] = useState(false);
  const [cut, setCut] = useState(false);
  const value = ready ? notes.value : preview;

  useLayoutEffect(() => {
    const el = input.current;
    if (!el) return;
    const sizeToText = () => {
      el.style.height = "auto";
      const height = el.scrollHeight;
      if (!height) return;
      const foldedHeight = Math.ceil(parseFloat(getComputedStyle(el).lineHeight) * 4);
      setCut(height > foldedHeight);
      el.style.height = `${expanded ? height : Math.min(height, foldedHeight)}px`;
      if (!expanded) el.scrollTop = 0;
    };
    sizeToText();
    if (typeof ResizeObserver === "undefined" || !el.parentElement) return;
    let width = el.clientWidth;
    const observer = new ResizeObserver(() => {
      if (width === el.clientWidth) return;
      width = el.clientWidth;
      sizeToText();
    });
    observer.observe(el.parentElement);
    return () => observer.disconnect();
  }, [expanded, value]);

  return (
    <section aria-labelledby={`${id}-heading`} className="mt-3 rounded-control border border-line bg-canvas" data-testid="todo-detail-notes">
      <div className="flex min-h-10 flex-wrap items-center justify-between gap-x-2 border-b border-line px-3 py-1">
        <h3 id={`${id}-heading`} className="text-meta font-semibold text-ink">{label}</h3>
        {(cut || expanded) && (
          <DisclosureButton
            kind="full"
            open={expanded}
            onToggle={() => setExpanded((open) => !open)}
            controls={id}
            testId="todo-detail-notes-toggle"
          />
        )}
      </div>
      <div className="rounded-control px-3 py-2.5 focus-within:ring-2 focus-within:ring-accent/40">
        <textarea
          id={id}
          ref={input}
          rows={1}
          value={value}
          disabled={!ready}
          aria-labelledby={`${id}-heading`}
          aria-busy={notes.saving || (!ready && loading)}
          data-testid="todo-detail-notes-input"
          onFocus={() => { if (cut) setExpanded(true); }}
          onChange={(event) => {
            setExpanded(true);
            notes.edit(event.target.value);
          }}
          onBlur={notes.save}
          placeholder={t("todos.notes_placeholder")}
          className="block w-full resize-none overflow-hidden bg-transparent p-0 text-meta leading-relaxed text-ink outline-none placeholder:text-ink-3"
        />
        {(notes.saving || notes.saved) && (
          <div data-testid="todo-notes-status" aria-live="polite" className="mt-1 text-right text-submeta text-ink-3">
            {notes.saving ? t("todos.notes_saving") : t("todos.notes_saved")}
          </div>
        )}
        {failed && <div role="alert" className="flex flex-wrap items-center gap-2 text-meta text-ink-2">
          {t("todos.detail_load_failed")}
          <Button size="sm" icon="retry" onClick={onRetry}>{t("todos.retry")}</Button>
        </div>}
      </div>
    </section>
  );
}
