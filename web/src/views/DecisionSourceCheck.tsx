import { formatDate, t } from "../i18n";
import type { Todo } from "../lib/todos";

type SourceCheck = Pick<Todo, "freshness_reason" | "freshness_checked_at">;

function sourceCheckLabel(todo: SourceCheck): string | undefined {
  switch (todo.freshness_reason) {
    case "source_valid": return t("assistant-decisionrow.still_needed");
    case "source_unknown": return t("assistant-decisionrow.could_not_verify");
    case "source_superseded": return t("assistant-decisionrow.newer_outcome");
    case "source_check_due": return t("assistant-decisionrow.check_due");
    case "source_expired": return t("assistant-decisionrow.expired");
    case "lifecycle_state": return t("assistant-decisionrow.no_longer_current");
    case "needs_recheck_age":
    case "aged": return t("assistant-decisionrow.waiting_too_long");
  }
}

/** The source check is distinct from the request's age and the last task activity. */
export function decisionSourceCheck(todo: SourceCheck) {
  const label = sourceCheckLabel(todo);
  if (!label) return null;
  const checkedAt = todo.freshness_checked_at;
  return (
    <>
      {label}
      {checkedAt && Number.isFinite(Date.parse(checkedAt)) && <> · <time dateTime={checkedAt}>
        {t("assistant-decisionrow.checked_at", { time: formatDate(checkedAt, { dateStyle: "short", timeStyle: "short" }) })}
      </time></>}
    </>
  );
}
