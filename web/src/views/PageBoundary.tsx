// A page that fails to render does not take the app down (#1996): the pages that load on demand can fail to load, the
// usual way being a hub redeployed under an open page (the old hashed chunk is gone). That one reloads the page once
// (it comes back with the new chunks); anything else, or a second time, shows what went wrong with a way to retry.
import { Component, type ErrorInfo, type ReactNode } from "react";
import { Button } from "../ui/atoms";
import { t } from "../i18n";
import { reportBoundary } from "../lib/error-hook";
import { isChunkError, reloadClearingShell, reloadForStaleChunk, reloadIfStaleBuild, reloadPage, reloadsFor } from "../lib/chunk-recovery";
import type { FirstScreenPhase } from "../lib/first-screen-watchdog-engine";

export { isChunkError, reloadForStaleChunk, reloadIfStaleBuild, reloadPage, reloadsFor };

class FirstScreenStallRecovery {
  constructor(readonly phase: FirstScreenPhase) {}
}

export class PageBoundary extends Component<{
  children: ReactNode;
  page: string;
  onError?: () => void;
  stalledPhase?: FirstScreenPhase | null;
}, { error: unknown; reloading?: boolean }> {
  state: { error: unknown; reloading?: boolean } = { error: null };
  private mounted = false;

  static getDerivedStateFromError(error: unknown) {
    return { error, reloading: false };
  }

  static getDerivedStateFromProps(props: { stalledPhase?: FirstScreenPhase | null }, state: { error: unknown }) {
    if (state.error instanceof FirstScreenStallRecovery) {
      if (!props.stalledPhase) return { error: null };
      if (state.error.phase !== props.stalledPhase) return { error: new FirstScreenStallRecovery(props.stalledPhase) };
      return null;
    }
    if (!state.error && props.stalledPhase) return { error: new FirstScreenStallRecovery(props.stalledPhase) };
    return null;
  }

  componentDidMount() {
    this.mounted = true;
  }

  componentWillUnmount() {
    this.mounted = false;
  }

  componentDidCatch(error: unknown, info: ErrorInfo) {
    this.props.onError?.();
    const report = () => {
      reportBoundary(error, "page_boundary", isChunkError(error), info.componentStack);
      if (this.mounted && this.state.reloading) this.setState({ reloading: false });
    };
    // shown to the user: a render crash (fatal), or a chunk that still would not load after the reload (warning). The
    // first chunk failure on a confirmed redeploy, which only reloads, is the expected cost of a redeploy and not reported.
    if (reloadIfStaleBuild(error, undefined, undefined, report)) {
      if (this.mounted) this.setState({ reloading: true });
      return;
    }
    report();
  }

  componentDidUpdate(prev: { page: string }) {
    // another page: the error was this page's
    if (prev.page !== this.props.page && this.state.error) this.setState({ error: null, reloading: false });
  }

  render() {
    // Only the Shell's stall-aware boundary keeps a stable page layer: the null first child becomes the recovery row
    // without remounting that layer. Every other page boundary passes its children through without an extra wrapper.
    if (!this.state.error) return this.props.stalledPhase === undefined
      ? this.props.children
      : <>{null}<div className="relative min-h-0 flex-1">{this.props.children}</div></>;
    if (this.state.reloading) return null;
    const recovery = this.state.error;
    const stalled = recovery instanceof FirstScreenStallRecovery;
    const error = stalled ? null : recovery;
    const chunk = isChunkError(error);
    return (
      <>
        <div
          role={error ? "alert" : "status"}
          data-first-screen-stall={stalled ? "" : undefined}
          data-phase={stalled ? recovery.phase : undefined}
          className={error
            ? "flex h-full min-h-0 flex-1 flex-col items-center justify-center gap-3 px-6 text-center"
            : "flex shrink-0 flex-wrap items-center justify-between gap-3 border-b border-line bg-inset px-3 py-2 text-xs text-ink-2"}
        >
          {error && (
            <>
              <p className="text-[14px] font-medium text-ink">{chunk ? t("pageboundary.chunk_title") : t("pageboundary.error_title")}</p>
              <p className="max-w-[320px] text-[12.5px] text-ink-3">{chunk ? t("pageboundary.chunk_body") : t("pageboundary.error_body")}</p>
            </>
          )}
          {stalled && <span className="min-w-0">{t("app.first_screen_stall_detail")}</span>}
          <Button tone="secondary" size="sm" icon="retry" onClick={() => reloadClearingShell()}>{t("pageboundary.reload")}</Button>
        </div>
        {stalled && <div className="relative min-h-0 flex-1">{this.props.children}</div>}
      </>
    );
  }
}
