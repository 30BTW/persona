// Above the composer while a session runs on the model Claude Code fell back to after an upstream refusal (#2528): the
// model the refused request asked for and the one Claude Code moved to (history, as the record says), the error since
// in Claude Code's own words, and the ways back. In a Persona conversation (headless) "Switch back" closes the idle
// process so the next start uses the configured model (sends nothing) and, in the main conversation, "New main chat"
// stays offered; a terminal session gets the manual step only. While a restore waits for a newer reply the card says
// only that the next message goes back: whether it runs is for that reply to show.
// A Persona conversation is for everyday people (#23233): ErrorNotice's quiet card with an orange mark, one plain
// sentence, why, "Switch back to <model>", and the shared Details: three "label · value" lines in plain words, then the
// record (category, the refusal's words, the error since) under Original, folded, with Copy (DESIGN_SYSTEM.md 3.10.1).
// Models by their short names only. ✕ puts the card away in this browser until the fallback says something new; the
// chat's model divider keeps the record. A terminal session shows everything, as before.
import { useState, type ReactNode } from "react";
import { fallbackView, refusalFacts, type FallbackView } from "../../lib/model-fallback";
import { restoreErrorText, restoreModel } from "../../lib/model-restore";
import { replyModelName } from "../../lib/model-change";
import type { Session } from "../../lib/types";
import { Button } from "../../ui/atoms";
import { Disclosure } from "../../ui/Disclosure";
import { ErrorDetailsText, ErrorNotice } from "../../ui/ErrorNotice";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import { closedIn, closeIn } from "./Lines";

const DISMISSED_FALLBACKS = "persona.dismissedFallbacks";

/** What the card says now, for ✕: dismissing the fallback does not hide the news that the model is back. */
const cardState = (v: FallbackView) => `${v.original}>${v.fallback}>${v.pending ? "pending" : v.returning ? "returning" : "on"}`;

export function ModelFallbackCard({ session, headless, onNewMain }: { session: Session; headless: boolean; onNewMain?: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const chat = `${session.machine_id}/${session.session_id}`;
  const [closed, setClosed] = useState(() => closedIn(DISMISSED_FALLBACKS, chat));
  const v = fallbackView(session);
  if (!v) return null;
  const working = session.state === "working";
  const restore = async () => {
    setBusy(true);
    setError("");
    try {
      await restoreModel(session.machine_id, session.session_id);
      // the session's next push carries model_restore; nothing is claimed before it
    } catch (e) {
      setError(restoreErrorText(e));
    } finally {
      setBusy(false);
    }
  };
  if (!headless) return <TerminalFallbackCard v={v} error={error} />;
  const state = cardState(v);
  if (closed === state) return null;
  const canRestore = !v.pending;
  const original = v.original ? replyModelName(v.original) : "";
  const now = replyModelName(v.fallback);
  const back = v.pending ? replyModelName(v.target || v.original) : v.returning ? replyModelName(v.returning) : "";
  const r = refusalFacts(session.model_fallback!);
  const raw = [
    r.category && t("chat-refusal.refusal_category", { category: r.category }),
    r.explanation,
    r.text,
    v.error && t("chat-refusal.error_after", { text: v.error }),
  ].filter(Boolean).join("\n");
  const message = back ? (v.pending ? t("chat-refusal.card_next", { model: back }) : t("chat-refusal.card_returning", { model: back })) : t("chat-refusal.card_title", { model: now });
  const description = v.returning && !v.pending
    ? t("chat-refusal.card_next_auto", { model: back })
    : v.pending
      ? undefined
      : v.cause && original
        ? t("chat-refusal.card_reason_cause", { from: original, model: now, cause: v.cause })
        : original
          ? t("chat-refusal.card_reason", { from: original, model: now })
          : t("chat-refusal.card_reason_unknown", { model: now });
  return (
    <ErrorNotice
      role="status"
      data-testid="model-fallback"
      icon={<Icon name={v.returning && !v.pending ? "check" : "warning"} size={16} className={v.returning && !v.pending ? "text-green" : "text-orange"} />}
      message={<span className="font-medium">{message}</span>}
      description={
        (description || error) && (
          <>
            {description && <span data-testid={v.returning ? "model-fallback-returning" : undefined}>{description}</span>}
            {error && (
              <span role="alert" className="block text-red">
                {error}
              </span>
            )}
          </>
        )
      }
      actions={
        (canRestore || onNewMain) && (
          <>
            {canRestore && !v.returning && (
              <Button size="sm" busy={busy} disabled={working || busy} onClick={() => void restore()}>
                {original ? t("chat-refusal.switch_back", { model: original }) : t("chat-refusal.restore")}
              </Button>
            )}
            {onNewMain && (
              <Button size="sm" onClick={onNewMain}>
                {t("chat-refusal.new_main")}
              </Button>
            )}
          </>
        )
      }
      details={
        <div className="flex flex-col gap-1" data-testid="model-fallback-details">
          {original && <Fact label={t("chat-refusal.label_original")}>{original}</Fact>}
          <Fact label={t("chat-refusal.label_now")}>{now}</Fact>
          <Fact label={t("chat-refusal.label_effect")}>{v.pending ? t("chat-refusal.unverified") : t("chat-refusal.no_promise")}</Fact>
          {raw && (
            <Disclosure kind="raw" className="mt-1" testId="model-fallback-original">
              <ErrorDetailsText text={raw} />
            </Disclosure>
          )}
        </div>
      }
      onDismiss={() => {
        closeIn(DISMISSED_FALLBACKS, chat, state);
        setClosed(state);
      }}
      dismissLabel={t("chat-refusal.dismiss")}
    />
  );
}

/** One "label · value" line of the details, in plain words. */
function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 gap-3 text-label leading-5">
      <span className="w-24 shrink-0 text-ink-3">{label}</span>
      <span className="min-w-0 [overflow-wrap:anywhere] text-ink-2">{children}</span>
    </div>
  );
}

/** A terminal session's card: the record as it is and the manual step (#2528), unchanged by the Persona redesign. */
function TerminalFallbackCard({ v, error }: { v: FallbackView; error: string }) {
  return (
    <div role="status" data-testid="model-fallback" className="flex flex-col gap-2 rounded-[12px] bg-orange-tint px-3 py-2 text-[12.5px] text-ink-2">
      <div className="flex items-start gap-2">
        <Icon name="warning" size={13} stroke={2.2} className="mt-[2px] shrink-0 text-orange" />
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <span className="font-semibold text-ink">{v.pending ? t("chat-refusal.pending_title") : t("chat-refusal.title")}</span>
          {v.original && <span className="[overflow-wrap:anywhere]">{t("chat-refusal.original", { model: v.original })}</span>}
          <span className="[overflow-wrap:anywhere]">{t("chat-refusal.fallback", { model: v.fallback })}</span>
          {v.error && <span className="break-words whitespace-pre-wrap">{t("chat-refusal.error_after", { text: v.error })}</span>}
          {v.pending && <span>{t("chat-refusal.unverified")}</span>}
          <span className="text-ink-3">{t("chat-refusal.terminal_hint")}</span>
          {error && (
            <span role="alert" className="text-red">
              {error}
            </span>
          )}
        </div>
      </div>
    </div>
  );
}
