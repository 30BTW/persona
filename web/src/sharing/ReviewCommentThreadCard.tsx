import { useEffect, useState } from "react";
import { t } from "../i18n";
import { Button, Pill } from "../ui/atoms";
import {
  createOwnerReviewComment,
  updateReviewCommentResolution,
  type ReviewCommentEvent,
  type ReviewExternalComment,
  type ReviewResolutionStatus,
  type ReviewSnapshotSummary,
} from "./review-client";

const lbl = (key: string, vars?: Record<string, string | number>) => t(`review-sharing.${key}`, vars);

function fmtTime(iso?: string | null): string {
  if (!iso) return "";
  const d = new Date(iso);
  return Number.isFinite(d.getTime()) ? d.toLocaleString() : iso;
}

const STATUS_TONE: Record<ReviewResolutionStatus, "orange" | "green" | "accent" | undefined> = {
  open: "orange",
  in_progress: "accent",
  resolved: "green",
  wontfix: undefined,
};

export function effectiveCommentSectionLabel(
  c: Pick<ReviewExternalComment, "section_key" | "section_label">,
  sectionTitles?: Record<string, string>,
): string {
  return c.section_label?.trim() || sectionTitles?.[c.section_key]?.trim() || c.section_key;
}

export function ReviewCommentThreadCard({
  reviewId,
  comment,
  replies,
  events,
  sectionTitles,
  siblingSnapshots = [],
  highlighted = false,
  onCommentAdded,
  onResolutionUpdated,
  onSelectSection,
  onHandoffComment,
}: {
  reviewId: string;
  comment: ReviewExternalComment;
  replies: ReviewExternalComment[];
  events: ReviewCommentEvent[];
  sectionTitles?: Record<string, string>;
  siblingSnapshots?: ReviewSnapshotSummary[];
  highlighted?: boolean;
  onCommentAdded?: (c: ReviewExternalComment) => void;
  onResolutionUpdated?: (c: ReviewExternalComment, ev: ReviewCommentEvent) => void;
  onSelectSection?: (sectionKey: string, comment: ReviewExternalComment) => void;
  onHandoffComment?: (c: ReviewExternalComment, sectionLabel: string) => void;
}) {
  const status: ReviewResolutionStatus = comment.resolution_status ?? "open";
  const secLabel = effectiveCommentSectionLabel(comment, sectionTitles);

  const [replyOpen, setReplyOpen] = useState(false);
  const [replyBody, setReplyBody] = useState("");
  const [replyVisibility, setReplyVisibility] = useState<"public" | "internal">("public");
  const [replyBusy, setReplyBusy] = useState(false);

  const [fixOpen, setFixOpen] = useState(false);
  const [draftStatus, setDraftStatus] = useState<ReviewResolutionStatus>(status);
  const [draftNote, setDraftNote] = useState(comment.resolution_note ?? "");
  const [draftSnapshotID, setDraftSnapshotID] = useState(comment.resolved_in_snapshot_id ?? "");
  const [fixBusy, setFixBusy] = useState(false);
  const [eventsOpen, setEventsOpen] = useState(false);
  const [errorMsg, setErrorMsg] = useState("");

  useEffect(() => {
    setDraftStatus(comment.resolution_status ?? "open");
    setDraftNote(comment.resolution_note ?? "");
    setDraftSnapshotID(comment.resolved_in_snapshot_id ?? "");
  }, [comment.id, comment.resolution_status, comment.resolution_note, comment.resolved_in_snapshot_id]);

  const handleReplySubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = replyBody.trim();
    if (!trimmed || replyBusy) return;
    setReplyBusy(true);
    setErrorMsg("");
    try {
      const res = await createOwnerReviewComment(reviewId, {
        parent_id: comment.id,
        section_key: comment.section_key,
        body: trimmed,
        author_name: lbl("author_default"),
        visibility: replyVisibility,
      });
      setReplyBody("");
      setReplyOpen(false);
      onCommentAdded?.(res.comment);
    } catch {
      setErrorMsg(lbl("error"));
    } finally {
      setReplyBusy(false);
    }
  };

  const handleSaveResolution = async (e: React.FormEvent) => {
    e.preventDefault();
    if (fixBusy) return;
    setFixBusy(true);
    setErrorMsg("");
    try {
      const res = await updateReviewCommentResolution(reviewId, comment.id, {
        resolution_status: draftStatus,
        resolution_note: draftNote.trim(),
        resolved_in_snapshot_id: draftSnapshotID,
        actor_name: lbl("author_default"),
      });
      setFixOpen(false);
      onResolutionUpdated?.(res.comment, res.event);
    } catch {
      setErrorMsg(lbl("error"));
    } finally {
      setFixBusy(false);
    }
  };

  const otherSnapshots = siblingSnapshots.filter((s) => s.id !== reviewId);

  return (
    <article
      data-review-thread-id={comment.id}
      className={`flex flex-col gap-2.5 rounded-card border px-3.5 py-3 text-[13px] transition-colors ${
        highlighted ? "border-accent-ink bg-accent-tint/30" : "border-line bg-surface"
      }`}
    >
      <div className="flex flex-wrap items-center gap-1.5 text-[12px]">
        <strong className="text-ink">{comment.author_name}</strong>
        {comment.author_role === "owner" && (
          <Pill size="sm" tone="accent">{lbl("owner_badge")}</Pill>
        )}
        {comment.invite_label && (
          <span className="rounded-full bg-field px-2 py-0.5 text-[11px] font-medium text-ink-2" data-review-invite-badge>
            {lbl("comment_via_invite", { label: comment.invite_label })}
          </span>
        )}
        <Pill size="sm" tone={STATUS_TONE[status]}>
          {lbl(`status_${status}`)}
        </Pill>
        <span className="ml-auto text-[11px] text-ink-3">{fmtTime(comment.created_at)}</span>
      </div>

      <div className="flex flex-wrap items-center gap-2 text-[11.5px] text-ink-2">
        {onSelectSection ? (
          <button
            type="button"
            className="text-left text-accent-ink hover:underline"
            title={comment.section_key}
            onClick={() => onSelectSection(comment.section_key, comment)}
          >
            {lbl("section_label", { section: secLabel })}
          </button>
        ) : (
          <span title={comment.section_key}>{lbl("section_label", { section: secLabel })}</span>
        )}
      </div>

      {comment.quote_text && (
        <blockquote
          className="border-l-2 border-accent-ink/70 pl-2.5 text-[12px] text-ink-2 whitespace-pre-wrap [overflow-wrap:anywhere]"
          data-review-comment-quote
        >
          {comment.quote_text}
        </blockquote>
      )}

      <div className="whitespace-pre-wrap [overflow-wrap:anywhere] text-[13px] leading-relaxed text-ink">
        {comment.body}
      </div>

      {(comment.resolution_note || comment.resolved_in_snapshot_id) && (
        <div className="rounded-control border border-line bg-inset px-2.5 py-2 text-[12px] text-ink-2">
          <div className="font-medium text-ink">{lbl("fix_note_label")}</div>
          {comment.resolution_note && <p className="mt-0.5 whitespace-pre-wrap">{comment.resolution_note}</p>}
          {comment.resolved_in_snapshot_id && (
            <div className="mt-1 text-[11px] text-ink-3">
              {lbl("fix_snapshot_label")}:{" "}
              {otherSnapshots.find((s) => s.id === comment.resolved_in_snapshot_id)?.title ?? comment.resolved_in_snapshot_id}
            </div>
          )}
        </div>
      )}

      {replies.length > 0 && (
        <div className="flex flex-col gap-2 border-l-2 border-line pl-3">
          {replies.map((rep) => (
            <div key={rep.id} className="flex flex-col gap-1 rounded-control bg-inset px-2.5 py-2 text-[12.5px]">
              <div className="flex flex-wrap items-center gap-1.5 text-[11.5px]">
                <strong className="text-ink">{rep.author_name}</strong>
                {rep.author_role === "owner" && <Pill size="sm" tone="accent">{lbl("owner_badge")}</Pill>}
                {rep.visibility === "internal" && <Pill size="sm">{lbl("visibility_internal_badge")}</Pill>}
                {rep.invite_label && (
                  <span className="rounded-full bg-field px-1.5 py-0.5 text-[10.5px] text-ink-2">
                    {lbl("comment_via_invite", { label: rep.invite_label })}
                  </span>
                )}
                <span className="ml-auto text-[11px] text-ink-3">{fmtTime(rep.created_at)}</span>
              </div>
              <div className="whitespace-pre-wrap [overflow-wrap:anywhere] text-ink">{rep.body}</div>
            </div>
          ))}
        </div>
      )}

      {errorMsg && <p role="alert" className="text-[12px] text-red">{errorMsg}</p>}

      <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
        <Button size="sm" tone="secondary" onClick={() => setReplyOpen((v) => !v)}>
          {lbl("reply_action")}
        </Button>
        <Button size="sm" tone="secondary" onClick={() => setFixOpen((v) => !v)}>
          {lbl("status_label")}
        </Button>
        {onHandoffComment && (
          <Button size="sm" tone="quiet" onClick={() => onHandoffComment(comment, secLabel)}>
            {lbl("handoff_to_ai")}
          </Button>
        )}
        {events.length > 0 && (
          <Button size="sm" tone="quiet" onClick={() => setEventsOpen((v) => !v)}>
            {lbl("events_toggle", { count: events.length })}
          </Button>
        )}
      </div>

      {replyOpen && (
        <form onSubmit={(e) => void handleReplySubmit(e)} className="flex flex-col gap-2 rounded-control border border-line bg-inset p-2.5">
          <div className="flex flex-wrap items-center gap-2 text-[11.5px]">
            <label className="flex items-center gap-1.5 cursor-pointer">
              <input
                type="radio"
                name={`vis-${comment.id}`}
                checked={replyVisibility === "public"}
                onChange={() => setReplyVisibility("public")}
              />
              <span>{lbl("visibility_public_label")}</span>
            </label>
            <label className="flex items-center gap-1.5 cursor-pointer">
              <input
                type="radio"
                name={`vis-${comment.id}`}
                checked={replyVisibility === "internal"}
                onChange={() => setReplyVisibility("internal")}
              />
              <span>{lbl("visibility_internal_label")}</span>
            </label>
          </div>
          <textarea
            className="min-h-[64px] w-full rounded-control border border-line-strong bg-field px-2.5 py-2 text-[12.5px] text-ink outline-none focus:border-accent-ink"
            placeholder={lbl("reply_placeholder")}
            value={replyBody}
            maxLength={4000}
            disabled={replyBusy}
            onChange={(e) => setReplyBody(e.target.value)}
          />
          <div className="flex items-center gap-2">
            <Button type="submit" size="sm" tone="primary" disabled={replyBusy || !replyBody.trim()}>
              {lbl("reply_submit")}
            </Button>
            <Button type="button" size="sm" tone="quiet" onClick={() => setReplyOpen(false)} disabled={replyBusy}>
              {lbl("cancel")}
            </Button>
          </div>
        </form>
      )}

      {fixOpen && (
        <form onSubmit={(e) => void handleSaveResolution(e)} className="flex flex-col gap-2 rounded-control border border-line bg-inset p-2.5">
          <div className="flex flex-wrap gap-1.5">
            {(["open", "in_progress", "resolved", "wontfix"] as const).map((st) => (
              <button
                key={st}
                type="button"
                className={`rounded-full px-2.5 py-1 text-[11.5px] font-medium transition-colors ${
                  draftStatus === st
                    ? "bg-accent-ink text-page"
                    : "border border-line-strong bg-surface text-ink-2 hover:bg-hover"
                }`}
                onClick={() => setDraftStatus(st)}
              >
                {lbl(`status_${st}`)}
              </button>
            ))}
          </div>
          <textarea
            className="min-h-[56px] w-full rounded-control border border-line-strong bg-field px-2.5 py-1.5 text-[12.5px] text-ink outline-none focus:border-accent-ink"
            placeholder={lbl("fix_note_placeholder")}
            value={draftNote}
            maxLength={4000}
            disabled={fixBusy}
            onChange={(e) => setDraftNote(e.target.value)}
          />
          {otherSnapshots.length > 0 && (
            <label className="flex flex-col gap-1 text-[11.5px] text-ink-2">
              <span>{lbl("fix_snapshot_label")}</span>
              <select
                className="rounded-control border border-line-strong bg-field px-2 py-1.5 text-[12px] text-ink"
                value={draftSnapshotID}
                disabled={fixBusy}
                onChange={(e) => setDraftSnapshotID(e.target.value)}
              >
                <option value="">{lbl("fix_snapshot_none")}</option>
                {otherSnapshots.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.title} ({fmtTime(s.created_at)})
                  </option>
                ))}
              </select>
            </label>
          )}
          <div className="flex items-center gap-2">
            <Button type="submit" size="sm" tone="primary" disabled={fixBusy}>
              {fixBusy ? lbl("saving_resolution") : lbl("save_resolution")}
            </Button>
            <Button type="button" size="sm" tone="quiet" onClick={() => setFixOpen(false)} disabled={fixBusy}>
              {lbl("cancel")}
            </Button>
          </div>
        </form>
      )}

      {eventsOpen && events.length > 0 && (
        <div className="flex flex-col gap-1.5 rounded-control border border-line bg-inset px-2.5 py-2 text-[11.5px] text-ink-2">
          {events.map((ev) => (
            <div key={ev.id} className="flex flex-wrap items-baseline gap-1.5">
              <strong className="text-ink">{ev.actor_name}</strong>
              <span>{lbl(`event_kind_${ev.event_kind}`)}</span>
              {ev.from_status && ev.to_status && ev.from_status !== ev.to_status && (
                <span className="font-mono text-[11px] text-ink">
                  {lbl(`status_${ev.from_status}`)} → {lbl(`status_${ev.to_status}`)}
                </span>
              )}
              {ev.note && <span className="text-ink-2">· {ev.note}</span>}
              <span className="ml-auto text-[10.5px] text-ink-3">{fmtTime(ev.created_at)}</span>
            </div>
          ))}
        </div>
      )}
    </article>
  );
}
