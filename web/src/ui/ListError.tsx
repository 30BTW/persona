// A list whose read failed (docs/design/DESIGN_SYSTEM.md 3.10): a red line saying what could not be read and why, and
// Retry under it, in place of the rows. The paged session lists and the sidebar's complete Agents list draw it, so a
// failed read never leaves a list blank or loading for good. While it reads, ListLoading is its one "Loading…" line
// (no list writes its own, src/ui/ListLoading.guard.test.ts).
import { Button, cx } from "./atoms";
import { t } from "../i18n";

/** A list still being read: the "Loading…" line in its rows' place, where and as large as ListError draws. */
export function ListLoading({ className }: { className?: string }) {
  return <p role="status" className={cx("px-2 py-2 text-xs text-ink-3", className)}>{t("sidebar.loading")}</p>;
}

export function ListError({ text, onRetry, action }: { text: string; onRetry: () => void; action?: string }) {
  return <div className="px-2 py-2"><p role="alert" className="text-xs text-red">{text}</p><Button onClick={onRetry}>{action ?? t("sidebar.retry")}</Button></div>;
}
