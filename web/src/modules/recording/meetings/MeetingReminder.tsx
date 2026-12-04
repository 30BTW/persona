// The hub's reminder while a meeting records here (#22603, docs/web/web.md "Meetings"): nobody has spoken for a while,
// or it has run long. Hub transcription bills by the second, so it asks: End (the caller's own question first) or Keep
// Recording (recorder.ts keepRecording: the hub silences that reminder for an hour). Drawn on the Meetings page's live
// card and in the shell's live panel; nothing while none stands.
import { t } from "../../../i18n";
import { Button, cx } from "../../../ui/atoms";
import { keepRecording, type Recording } from "./recorder";

export function MeetingReminder({ rec, onEnd, compact }: { rec: Recording; onEnd: () => void; compact?: boolean }) {
  const r = rec.reminder;
  if (!r) return null;
  const words = t(r.reason === "quiet" ? "recording.meet_reminder_quiet" : "recording.meet_reminder_long", { minutes: r.minutes });
  return (
    <div role="alert" data-testid="meeting-reminder" data-reason={r.reason} className={cx("flex flex-col gap-2 rounded-control bg-orange-tint text-ink", compact ? "p-2 text-label" : "px-3 py-2.5 text-meta")}>
      <p className="leading-relaxed">{words}</p>
      <div className="flex items-center gap-1.5">
        <Button tone="secondary" size="sm" icon="stop" testId="meeting-reminder-end" onClick={onEnd} className="text-red">
          {t("recording.meet_stop")}
        </Button>
        <Button tone="secondary" size="sm" testId="meeting-reminder-keep" onClick={keepRecording}>
          {t("recording.meet_keep_recording")}
        </Button>
      </div>
    </div>
  );
}
