// A Claude Code model_refusal_* record (#2528), loaded only when such a record is in the transcript. Keeping this
// notice and its words outside the eagerly loaded Lines module keeps rare recovery UI off the first screen.
import { refusalFacts } from "../../lib/model-fallback";
import { whenExact } from "../../lib/format";
import type { Item } from "../../lib/types";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import { ModelChangeDivider } from "./ModelChangeDivider";

/** The refused model, the one Claude Code switched to, the category and scope as recorded, and the refusal's own words
 * verbatim (never reworded, never the record's line). `plain`: a Persona conversation, for everyday people (#23233):
 * no card, the chat's model divider with the reason ("Opus 5.5 → Opus 5 · ⚠ Refused"), and only where the
 * exchange's own divider does not say the switch already (Lines skips it then); the record itself is the fallback
 * card's Original over the composer while the fallback lasts. A refusal without a switch is the same quiet line. */
export function RefusalNotice({ item, plain }: { item: Item; plain?: boolean }) {
  const r = item.model_refusal!;
  const f = refusalFacts(r);
  const fallback = r.subtype === "model_refusal_fallback" && f.fallback;
  if (plain) {
    if (fallback) return <ModelChangeDivider from={f.original} to={f.fallback!} refusal={{ category: f.category }} />;
    return (
      <div role="separator" aria-label={t("chat-refusal.plain_refused")} title={whenExact(item.ts)} data-testid="refusal-notice" className="flex min-w-0 items-center gap-2.5 py-2 text-submeta text-orange select-none">
        <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
        <span aria-hidden className="flex min-w-0 items-center gap-1.5">
          <Icon name="warning" size={12} className="shrink-0" />
          <span className="min-w-0 truncate">{t("chat-refusal.plain_refused")}</span>
        </span>
        <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
      </div>
    );
  }
  const record = (
    <>
      {fallback ? (
        <span className="[overflow-wrap:anywhere]">{t("chat-refusal.refusal_fallback", { from: f.original ?? "?", to: f.fallback! })}</span>
      ) : (
        <span>{t("chat-refusal.refusal_no_switch")}</span>
      )}
      {fallback && f.scope === "session" && <span>{t("chat-refusal.refusal_session")}</span>}
      {f.category && <span className="[overflow-wrap:anywhere]">{t("chat-refusal.refusal_category", { category: f.category })}</span>}
      {f.explanation && <span className="whitespace-pre-wrap">{t("chat-refusal.refusal_explanation", { text: f.explanation })}</span>}
      {f.text && (
        <span className="flex min-w-0 flex-col">
          <span className="text-ink-3">{t("chat-refusal.refusal_text")}</span>
          <span className="whitespace-pre-wrap [overflow-wrap:anywhere]" data-testid="refusal-text">
            {f.text}
          </span>
        </span>
      )}
    </>
  );
  return (
    <div role="note" data-testid="refusal-notice" title={whenExact(item.ts)} className="flex w-full items-start gap-2 rounded-card bg-orange-tint px-3 py-2 text-left shadow-hairline">
      <Icon name="warning" size={13} className="mt-[3px] shrink-0 text-orange" />
      <span className="flex min-w-0 flex-col gap-0.5 text-label leading-relaxed text-ink-2">
        <span className="font-semibold text-ink">{t("chat-refusal.refusal_title")}</span>
        {record}
      </span>
    </div>
  );
}
