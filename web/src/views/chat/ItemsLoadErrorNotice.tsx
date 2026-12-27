import type { ReactNode } from "react";
import { t } from "../../i18n";
import { reloadForSignIn } from "../../lib/edge-auth";
import { restoreImportLink } from "../../lib/import-link";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import type { ItemsErrorKind } from "./useTranscript";

function forceReloadForSignIn(): void {
  if (!reloadForSignIn(Date.now(), undefined, undefined, true)) {
    restoreImportLink();
    window.location.reload();
  }
}

/** Pinned above the chat scroller when the newest `/items` page fails, times out, or exceeds 5s so feed cards cannot hide it.
 *  `updating`: shown in its place when the page was refused because the computer is being updated (#35788). */
export function ItemsLoadErrorNotice({
  error,
  kind = "failed",
  slow = false,
  hasCachedContent = false,
  retrying = false,
  autoRetryPending = false,
  onRetry: retryCallback,
  onSignIn,
  updating,
}: {
  error: string;
  kind?: ItemsErrorKind;
  slow?: boolean;
  hasCachedContent?: boolean;
  retrying?: boolean;
  autoRetryPending?: boolean;
  onRetry: () => void;
  onSignIn?: () => void;
  updating?: ReactNode;
}) {
  if (updating) return updating;
  const edgeAuthExpired = Boolean(!slow && kind === "edge_auth");
  const headline = slow
    ? t("chat-chatview.server_slow_retrying")
    : edgeAuthExpired
      ? error || t("lib-api.edge_auth_expired")
      : t(
          kind === "timeout"
            ? "chat-chatview.items_load_timeout"
            : kind === "unavailable"
              ? "chat-chatview.items_load_unavailable"
              : "chat-chatview.items_load_failed",
        );
  const showDetail = Boolean(!slow && error && error !== headline);
  const actionIcon = edgeAuthExpired ? undefined : "retry";
  const actionBusy = !slow && !edgeAuthExpired && retrying;
  const actionTestId = slow ? "chat-slow-load-retry" : edgeAuthExpired ? "chat-items-sign-in" : "chat-items-retry";
  const actionLabel = t(
    edgeAuthExpired
      ? "chat-chatview.sign_in_expired_action"
      : !slow && retrying
        ? "chat-chatview.items_retrying"
        : "chat-chatview.retry",
  );
  const onRetry = () => {
    if (edgeAuthExpired) {
      if (onSignIn) onSignIn();
      else forceReloadForSignIn();
      return;
    }
    retryCallback();
  };
  return (
    <div
      role={slow ? "status" : "alert"}
      aria-live={slow ? "polite" : undefined}
      data-testid={slow ? "chat-slow-load-notice" : "chat-items-load-error"}
      data-error-kind={slow ? "slow" : edgeAuthExpired ? "edge_auth" : kind}
      data-has-cached={slow ? (hasCachedContent ? "1" : "0") : undefined}
      className="flex shrink-0 items-start gap-2 border-b border-line bg-inset px-4 py-2 text-xs text-ink-2"
    >
      <span aria-hidden className={slow ? "mt-0.5 inline-flex shrink-0 text-ink-2" : "mt-0.5 inline-flex shrink-0 text-red"}>
        <Icon name="alertCircle" size={14} />
      </span>
      <div className="min-w-0 flex-1 leading-snug">
        <div className="font-medium text-ink">{headline}</div>
        {(showDetail || (!slow && !edgeAuthExpired && autoRetryPending && !retrying)) && (
          <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 break-words text-ink-2">
            {showDetail && <span data-testid="chat-items-load-error-detail">{error}</span>}
            {!slow && !edgeAuthExpired && autoRetryPending && !retrying && (
              <span data-testid="chat-items-auto-retry" className="text-ink-3">
                {t("chat-chatview.items_auto_retrying")}
              </span>
            )}
          </div>
        )}
      </div>
      <Button
        size="sm"
        tone="secondary"
        icon={actionIcon}
        busy={actionBusy}
        testId={actionTestId}
        onClick={onRetry}
      >
        {actionLabel}
      </Button>
    </div>
  );
}

/** The middle of a chat whose first page failed to load (#28383) or exceeded 5s with no cached content: a page left
 *  blank under the notice reads as broken, so it says what still works, with Retry/Sign-in where a thumb reaches it.
 *  `updating`: shown in its place when the page was refused because the computer is being updated (#35788). */
export function ItemsLoadErrorHint({
  canCompose,
  error = "",
  kind = "failed",
  slow = false,
  retrying = false,
  onRetry: retryCallback,
  onSignIn,
  updating,
}: {
  canCompose: boolean;
  error?: string;
  kind?: ItemsErrorKind;
  slow?: boolean;
  retrying?: boolean;
  onRetry: () => void;
  onSignIn?: () => void;
  updating?: ReactNode;
}) {
  if (updating) return updating;
  const edgeAuthExpired = Boolean(!slow && kind === "edge_auth");
  const actionIcon = edgeAuthExpired ? undefined : "retry";
  const actionBusy = !slow && !edgeAuthExpired && retrying;
  const actionTestId = slow ? "chat-slow-load-empty-retry" : edgeAuthExpired ? "chat-items-sign-in-inline" : "chat-items-retry-inline";
  const actionLabel = t(
    edgeAuthExpired
      ? "chat-chatview.sign_in_expired_action"
      : !slow && retrying
        ? "chat-chatview.items_retrying"
        : "chat-chatview.retry",
  );
  const onRetry = () => {
    if (edgeAuthExpired) {
      if (onSignIn) onSignIn();
      else forceReloadForSignIn();
      return;
    }
    retryCallback();
  };
  return (
    <div
      role={slow ? "status" : undefined}
      aria-live={slow ? "polite" : undefined}
      data-testid={slow ? "chat-slow-load-empty" : "chat-items-load-hint"}
      className="flex flex-col items-center gap-3 px-6 py-16 text-center"
    >
      <p className="max-w-[32rem] text-meta leading-relaxed text-ink-3">
        {slow
          ? t("chat-chatview.server_slow_retrying")
          : edgeAuthExpired
            ? error || t("lib-api.edge_auth_expired")
            : t(canCompose ? "chat-chatview.items_load_hint_compose" : "chat-chatview.items_load_hint")}
      </p>
      <Button
        size="sm"
        tone="secondary"
        icon={actionIcon}
        busy={actionBusy}
        testId={actionTestId}
        onClick={onRetry}
      >
        {actionLabel}
      </Button>
    </div>
  );
}
