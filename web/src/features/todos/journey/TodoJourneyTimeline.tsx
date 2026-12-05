import { formatDate, t } from "../../../i18n";
import { safeWebURL } from "../../../lib/format";
import { openFromPage } from "../../../lib/handoff";
import { cx } from "../../../ui/atoms";
import type { TodoJourneyEvent } from "./journey-client";
import { journeyEventView, type JourneyTone } from "./journey-model";

const DOT: Record<JourneyTone, string> = {
  accent: "bg-accent ring-accent-tint",
  green: "bg-green ring-green-tint",
  orange: "bg-orange ring-orange-tint",
  red: "bg-red ring-red-tint",
  muted: "bg-ink-3 ring-field",
};

/** Status-colored factual progress timeline; the caller owns fetching and the surrounding canvas owns disclosure. */
export function TodoJourneyTimeline({
  events,
  full = false,
  onOpenSession = (machineID, sessionID) => openFromPage({ name: "session", mid: machineID, sid: sessionID }),
}: {
  events: TodoJourneyEvent[];
  full?: boolean;
  onOpenSession?: (machineID: string, sessionID: string) => void;
}) {
  if (events.length === 0) return null;
  return (
    <ol data-testid="todo-journey-timeline" aria-label={t("todo-journey.timeline_title")} className="px-3 py-1">
      {events.map((event) => {
        const view = journeyEventView(event);
        const url = safeWebURL(view.url);
        const text = (
          <>
            <span className="font-medium text-ink-2">{view.text}</span>
            {view.detail && <span className="ml-1.5 text-ink-3">{view.detail}</span>}
          </>
        );
        return (
          <li key={view.id} data-testid="todo-journey-event" data-event-code={event.code} className="relative flex min-w-0 items-start gap-2.5 border-t border-line/60 py-2 first:border-t-0">
            <span aria-hidden className={cx("mt-1.5 size-2 shrink-0 rounded-full ring-2", DOT[view.tone])} />
            <time dateTime={view.at} title={formatDate(view.at, { dateStyle: "medium", timeStyle: "short" })} className="w-24 shrink-0 pt-px text-submeta text-ink-3 tabular-nums">
              {formatDate(view.at, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })}
            </time>
            <div className="min-w-0 flex-1 truncate text-submeta" title={view.detail ? `${view.text} — ${view.detail}` : view.text}>
              {url ? (
                <a data-testid="todo-journey-event-link" href={url} target="_blank" rel="noreferrer noopener" className="text-accent-ink hover:underline">{text}</a>
              ) : view.session ? (
                <button type="button" data-testid="todo-journey-event-session" onClick={() => onOpenSession(view.session!.machineID, view.session!.sessionID)} className="max-w-full text-left hover:text-accent-ink focus-visible:outline-2 focus-visible:outline-accent">
                  {text}
                </button>
              ) : text}
            </div>
            {full && event.ref && <span className="shrink-0 text-submeta text-ink-3">{event.ref}</span>}
          </li>
        );
      })}
    </ol>
  );
}
