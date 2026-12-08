import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../i18n";
import { conversationRoute } from "../lib/conversation-page";
import { storeDraft } from "../lib/drafts";
import { mainConversationMachine } from "../lib/feed-cache";
import { addContext, newContext, whenComposer } from "../lib/links";
import { openPanel } from "../lib/panel";
import { scrollBehavior } from "../ui/stream/motion";
import { navigate } from "../lib/router";
import { getState, useStore } from "../lib/store";
import { rewriteReviewMarkdownAssets } from "../sharing/review-assets";
import {
  buildSignedInviteURL,
  createReviewInvite,
  getReviewShare,
  listReviewInvites,
  listReviewShares,
  markReviewShareSeen,
  revokeReviewInvite,
  revokeReviewShare,
  triggerReviewDigest,
  updateReviewCommentResolution,
  updateReviewShare,
  type ReviewAssetInfo,
  type ReviewCommentEvent,
  type ReviewExternalComment,
  type ReviewInviteSummary,
  type ReviewSnapshotDetail,
  type ReviewSnapshotSummary,
} from "../sharing/review-client";
import {
  effectiveCommentSectionLabel,
  ReviewCommentThreadCard,
} from "../sharing/ReviewCommentThreadCard";
import { refreshReviewsUnread, setReviewsUnreadCount, sumUnreadReviewComments } from "../sharing/review-unread";
import { Button, Dialog, EASE, IconButton, Loading, Pill, Switch, toast } from "../ui/atoms";
import { Markdown } from "../ui/Markdown";
import "../ui/share-tokens.css";

const lbl = (key: string, vars?: Record<string, string | number>) => t(`review-sharing.${key}`, vars);

function fmtTime(iso: string | null | undefined): string {
  if (!iso) return lbl("expiry_never");
  const d = new Date(iso);
  return Number.isFinite(d.getTime()) ? d.toLocaleString() : iso;
}

function absoluteURL(raw: string): string {
  if (/^https?:\/\//i.test(raw)) return raw;
  if (typeof window !== "undefined" && raw.startsWith("/")) return `${window.location.origin}${raw}`;
  return raw;
}

type ListFilter = "all" | "open" | "unread" | "archived";
type DetailTab = "open" | "all" | "resolved" | "ledger" | "invites";

interface ThreadGroup {
  comment: ReviewExternalComment;
  replies: ReviewExternalComment[];
}

function buildThreadGroups(comments: readonly ReviewExternalComment[]): ThreadGroup[] {
  const byID = new Map<string, ReviewExternalComment>();
  for (const c of comments) byID.set(c.id, c);

  const rootOf = (c: ReviewExternalComment): string => {
    let cur: ReviewExternalComment | undefined = c;
    const seen = new Set<string>();
    while (cur?.parent_id && byID.has(cur.parent_id) && !seen.has(cur.id)) {
      seen.add(cur.id);
      cur = byID.get(cur.parent_id);
    }
    return cur?.id ?? c.id;
  };

  const roots: ThreadGroup[] = [];
  const rootMap = new Map<string, ThreadGroup>();
  for (const c of comments) {
    if (!c.parent_id || !byID.has(c.parent_id)) {
      const g: ThreadGroup = { comment: c, replies: [] };
      roots.push(g);
      rootMap.set(c.id, g);
    }
  }
  for (const c of comments) {
    if (c.parent_id && byID.has(c.parent_id)) {
      rootMap.get(rootOf(c))?.replies.push(c);
    }
  }
  return roots;
}

function groupSnapshotsByDocument(reviews: readonly ReviewSnapshotSummary[]) {
  const groups = new Map<string, { key: string; title: string; items: ReviewSnapshotSummary[] }>();
  for (const r of reviews) {
    const key = r.source_item_id?.trim() || r.title.trim() || r.id;
    const existing = groups.get(key);
    if (existing) {
      existing.items.push(r);
    } else {
      groups.set(key, { key, title: r.title, items: [r] });
    }
  }
  return Array.from(groups.values());
}

function snapshotTone(status: ReviewSnapshotSummary["status"]): "green" | "orange" | "red" | undefined {
  if (status === "active") return "green";
  if (status === "locked") return "orange";
  if (status === "revoked") return "red";
  return undefined;
}

export function ReviewsPage({
  selectedId,
  onToggleSidebar,
}: {
  selectedId?: string;
  onToggleSidebar: () => void;
}) {
  const assistant = useStore((s) => s.assistant);
  const [reviews, setReviews] = useState<ReviewSnapshotSummary[]>([]);
  const [listBusy, setListBusy] = useState(false);
  const [listError, setListError] = useState("");
  const [listFilter, setListFilter] = useState<ListFilter>("all");
  const [searchQuery, setSearchQuery] = useState("");

  const [detail, setDetail] = useState<{
    review: ReviewSnapshotDetail;
    assets: ReviewAssetInfo[];
    comments: ReviewExternalComment[];
    events: ReviewCommentEvent[];
    invites: ReviewInviteSummary[];
    sectionTitles: Record<string, string>;
  } | null>(null);
  const [detailBusy, setDetailBusy] = useState(false);
  const [detailError, setDetailError] = useState("");
  const [tab, setTab] = useState<DetailTab>("open");
  const [sectionFilter, setSectionFilter] = useState<string | null>(null);
  const [highlightCommentId, setHighlightCommentId] = useState<string | null>(null);
  const [confirmRevoke, setConfirmRevoke] = useState(false);

  const [baseURLInputs, setBaseURLInputs] = useState<Record<string, string>>({});
  const [inviteLabel, setInviteLabel] = useState("");
  const [inviteBypassPasscode, setInviteBypassPasscode] = useState(false);
  const [inviteExpiryHours, setInviteExpiryHours] = useState(168);
  const [inviteBusy, setInviteBusy] = useState(false);
  const [copiedInviteState, setCopiedInviteState] = useState<{ id: string; ok: boolean } | null>(null);
  const [digestBusy, setDigestBusy] = useState(false);
  const [handoffAllBusy, setHandoffAllBusy] = useState(false);
  const [digestResult, setDigestResult] = useState<{
    digested_count: number;
    total_comments: number;
    summary: string;
    notified: boolean;
  } | null>(null);

  const inviteBaseURLID = useId();
  const inviteLabelID = useId();
  const inviteExpiryID = useId();
  const docPreviewRef = useRef<HTMLDivElement | null>(null);
  const detailReqRef = useRef(0);
  const selectedIdRef = useRef(selectedId);
  selectedIdRef.current = selectedId;
  const detailRef = useRef(detail);
  detailRef.current = detail;

  const loadList = useCallback(async () => {
    setListBusy(true);
    setListError("");
    try {
      const res = await listReviewShares();
      const list = res.reviews ?? [];
      setReviews(list);
      setReviewsUnreadCount(sumUnreadReviewComments(list));
    } catch {
      setListError(lbl("error"));
    } finally {
      setListBusy(false);
    }
  }, []);

  const loadDetail = useCallback(async (id: string) => {
    const reqId = ++detailReqRef.current;
    setDetail(null);
    setDetailBusy(true);
    setDetailError("");
    setConfirmRevoke(false);
    setDigestResult(null);
    setCopiedInviteState(null);
    setSectionFilter(null);
    setHighlightCommentId(null);
    try {
      const res = await getReviewShare(id);
      if (detailReqRef.current !== reqId || selectedIdRef.current !== id) return;
      const invites = Array.isArray(res.invites)
        ? res.invites
        : (await listReviewInvites(id).catch(() => ({ invites: [] }))).invites ?? [];
      if (detailReqRef.current !== reqId || selectedIdRef.current !== id) return;
      const nextDetail = {
        review: res.review,
        assets: res.assets ?? [],
        comments: res.comments ?? [],
        events: res.events ?? [],
        invites,
        sectionTitles: res.section_titles ?? {},
      };
      setDetail(nextDetail);
      const hasOpen = nextDetail.comments.some(
        (c) =>
          !c.parent_id &&
          (c.author_role ?? "reviewer") === "reviewer" &&
          (c.resolution_status ?? "open") !== "resolved" &&
          (c.resolution_status ?? "open") !== "wontfix",
      );
      setTab(hasOpen || nextDetail.comments.length === 0 ? "open" : "all");

      void markReviewShareSeen(id)
        .then((seen) => {
          setReviews((prev) =>
            prev.map((r) => (r.id === id ? { ...r, ...seen.review, unread_comment_count: 0 } : r)),
          );
          if (detailReqRef.current !== reqId || selectedIdRef.current !== id) return;
          setDetail((cur) =>
            cur && cur.review.id === id
              ? { ...cur, review: { ...cur.review, ...seen.review, unread_comment_count: 0 } }
              : cur,
          );
          void refreshReviewsUnread();
        })
        .catch(() => {});
    } catch {
      if (detailReqRef.current !== reqId || selectedIdRef.current !== id) return;
      setDetailError(lbl("error"));
    } finally {
      if (detailReqRef.current === reqId) {
        setDetailBusy(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadList();
  }, [loadList]);

  useEffect(() => {
    if (selectedId) {
      void loadDetail(selectedId);
    } else {
      detailReqRef.current++;
      setDetail(null);
      setDetailBusy(false);
      setDetailError("");
      setConfirmRevoke(false);
    }
  }, [selectedId, loadDetail]);

  const filteredReviews = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return reviews.filter((r) => {
      if (q && !r.title.toLowerCase().includes(q) && !(r.source_item_id ?? "").toLowerCase().includes(q)) {
        return false;
      }
      if (listFilter === "open") return (r.open_comment_count ?? 0) > 0;
      if (listFilter === "unread") return (r.unread_comment_count ?? 0) > 0;
      if (listFilter === "archived") return r.status !== "active";
      return true;
    });
  }, [reviews, searchQuery, listFilter]);

  const docGroups = useMemo(() => groupSnapshotsByDocument(filteredReviews), [filteredReviews]);

  const allThreads = useMemo(() => (detail ? buildThreadGroups(detail.comments) : []), [detail]);
  const openThreads = useMemo(
    () =>
      allThreads.filter((g) => {
        const st = g.comment.resolution_status ?? "open";
        return st === "open" || st === "in_progress";
      }),
    [allThreads],
  );
  const resolvedThreads = useMemo(
    () =>
      allThreads.filter((g) => {
        const st = g.comment.resolution_status ?? "open";
        return st === "resolved" || st === "wontfix";
      }),
    [allThreads],
  );

  const visibleThreads = useMemo(() => {
    const base = tab === "open" ? openThreads : tab === "resolved" ? resolvedThreads : allThreads;
    if (!sectionFilter) return base;
    return base.filter((g) => g.comment.section_key === sectionFilter);
  }, [tab, openThreads, resolvedThreads, allThreads, sectionFilter]);

  const commentedSections = useMemo(() => {
    if (!detail) return [];
    const map = new Map<string, { sectionKey: string; label: string; count: number; openCount: number }>();
    for (const g of allThreads) {
      const k = g.comment.section_key;
      const existing = map.get(k);
      const isOpen = (g.comment.resolution_status ?? "open") === "open" || g.comment.resolution_status === "in_progress";
      if (existing) {
        existing.count += 1 + g.replies.length;
        if (isOpen) existing.openCount += 1;
      } else {
        map.set(k, {
          sectionKey: k,
          label: effectiveCommentSectionLabel(g.comment, detail.sectionTitles),
          count: 1 + g.replies.length,
          openCount: isOpen ? 1 : 0,
        });
      }
    }
    return Array.from(map.values());
  }, [detail, allThreads]);

  const eventsByComment = useMemo(() => {
    const map = new Map<string, ReviewCommentEvent[]>();
    if (!detail) return map;
    for (const ev of detail.events) {
      const arr = map.get(ev.comment_id) ?? [];
      arr.push(ev);
      map.set(ev.comment_id, arr);
    }
    return map;
  }, [detail]);

  const handleCommentAdded = (targetId: string, c: ReviewExternalComment) => {
    const existingDetail = detailRef.current;
    const dupInDetail =
      existingDetail?.review.id === targetId &&
      existingDetail.comments.some((item) => item.id === c.id);
    setDetail((cur) => {
      if (!cur || cur.review.id !== targetId) return cur;
      if (cur.comments.some((item) => item.id === c.id)) {
        return {
          ...cur,
          comments: cur.comments.map((item) => (item.id === c.id ? { ...item, ...c } : item)),
        };
      }
      return {
        ...cur,
        comments: [...cur.comments, c],
        review: { ...cur.review, comment_count: cur.review.comment_count + 1 },
      };
    });
    setReviews((prev) =>
      prev.map((r) => {
        if (r.id !== targetId) return r;
        if (dupInDetail && existingDetail) {
          return { ...r, comment_count: Math.max(r.comment_count, existingDetail.review.comment_count) };
        }
        return { ...r, comment_count: r.comment_count + 1 };
      }),
    );
  };

  const handleResolutionUpdated = (targetId: string, updated: ReviewExternalComment | undefined, ev: ReviewCommentEvent | undefined) => {
    if (!updated?.id) return;
    setDetail((cur) => {
      if (!cur || (targetId && cur.review.id !== targetId)) return cur;
      const nextComments = cur.comments.map((c) => (c.id === updated.id ? { ...c, ...updated } : c));
      let openCnt = 0;
      let resolvedCnt = 0;
      for (const c of nextComments) {
        if (!c.parent_id && (c.author_role ?? "reviewer") === "reviewer") {
          const st = c.resolution_status ?? "open";
          if (st === "open" || st === "in_progress") openCnt++;
          else resolvedCnt++;
        }
      }
      const nextEvents = ev && !cur.events.some((e) => e.id === ev.id) ? [...cur.events, ev] : cur.events;
      return {
        ...cur,
        comments: nextComments,
        events: nextEvents,
        review: { ...cur.review, open_comment_count: openCnt, resolved_comment_count: resolvedCnt },
      };
    });
    void loadList();
  };

  const handleToggleLock = async (nextLocked: boolean) => {
    if (!detail || detail.review.id !== selectedId) return;
    const targetId = detail.review.id;
    setDetailBusy(true);
    try {
      const res = await updateReviewShare(targetId, { locked: nextLocked });
      setReviews((prev) => prev.map((r) => (r.id === targetId ? { ...r, ...res.review } : r)));
      if (selectedIdRef.current === targetId) {
        setDetail((cur) => (cur && cur.review.id === targetId ? { ...cur, review: { ...cur.review, ...res.review } } : cur));
      }
    } catch {
      if (selectedIdRef.current === targetId) setDetailError(lbl("error"));
    } finally {
      if (selectedIdRef.current === targetId) setDetailBusy(false);
    }
  };

  const handleRevoke = async () => {
    if (!detail || detail.review.id !== selectedId) return;
    const targetId = detail.review.id;
    setConfirmRevoke(false);
    setDetailBusy(true);
    try {
      const res = await revokeReviewShare(targetId);
      setReviews((prev) => prev.map((r) => (r.id === targetId ? { ...r, ...res.review } : r)));
      if (selectedIdRef.current === targetId) {
        setDetail((cur) => (cur && cur.review.id === targetId ? { ...cur, review: { ...cur.review, ...res.review } } : cur));
      }
    } catch {
      if (selectedIdRef.current === targetId) setDetailError(lbl("error"));
    } finally {
      if (selectedIdRef.current === targetId) setDetailBusy(false);
    }
  };

  const handleSendDigest = async () => {
    if (!detail || detail.review.id !== selectedId || digestBusy) return;
    const targetId = detail.review.id;
    setDigestBusy(true);
    try {
      const res = await triggerReviewDigest(targetId);
      if (selectedIdRef.current === targetId) {
        setDigestResult(res);
      }
    } catch {
      if (selectedIdRef.current === targetId) setDetailError(lbl("error"));
    } finally {
      setDigestBusy(false);
    }
  };

  const handleCreateInvite = async () => {
    if (!detail || detail.review.id !== selectedId) return;
    const targetId = detail.review.id;
    const trimmed = inviteLabel.trim();
    if (!trimmed || inviteBusy) return;
    setInviteBusy(true);
    try {
      const res = await createReviewInvite(targetId, {
        reviewer_label: trimmed,
        bypass_passcode: inviteBypassPasscode,
        expires_in_hours: inviteExpiryHours || null,
      });
      if (selectedIdRef.current === targetId) {
        setDetail((cur) => (cur && cur.review.id === targetId ? { ...cur, invites: [res.invite, ...cur.invites] } : cur));
        setInviteLabel("");
        setInviteBypassPasscode(false);
      }
    } catch {
      if (selectedIdRef.current === targetId) setDetailError(lbl("error"));
    } finally {
      setInviteBusy(false);
    }
  };

  const handleRevokeInvite = async (inviteId: string) => {
    if (!detail || detail.review.id !== selectedId) return;
    const targetId = detail.review.id;
    setInviteBusy(true);
    try {
      const res = await revokeReviewInvite(targetId, inviteId);
      if (selectedIdRef.current === targetId) {
        setDetail((cur) =>
          cur && cur.review.id === targetId
            ? { ...cur, invites: cur.invites.map((inv) => (inv.id === inviteId ? res.invite : inv)) }
            : cur,
        );
      }
    } catch {
      if (selectedIdRef.current === targetId) setDetailError(lbl("error"));
    } finally {
      setInviteBusy(false);
    }
  };

  const resolveHandoffTarget = (review: ReviewSnapshotDetail) => {
    const st = getState();
    const assistantInfo = st.assistant ?? assistant;
    const fallbackSid = assistantInfo?.main || "";
    const fallbackMid = mainConversationMachine(assistantInfo) || assistantInfo?.machine_id || st.machines[0]?.id || "";
    const hasSourceSession = Boolean(review.source_session);
    const targetSid = review.source_session || fallbackSid;
    const targetMid = hasSourceSession ? review.source_machine || fallbackMid : fallbackMid;
    if (!targetSid || !targetMid) {
      toast(lbl("error"), "error");
      return null;
    }
    return {
      st,
      assistantInfo,
      targetSid,
      targetMid,
      draftKey: `${targetMid}/${targetSid}`,
      sourceHint: review.source_item_id ? lbl("handoff_source_hint", { source: review.source_item_id }) : "",
    };
  };

  const formatCommentExcerpt = (comment: ReviewExternalComment) =>
    comment.quote_text
      ? lbl("handoff_excerpt_quoted", { quote: comment.quote_text, author: comment.author_name, body: comment.body })
      : lbl("handoff_excerpt_plain", { author: comment.author_name, body: comment.body });

  const openHandoffDraft = (
    target: NonNullable<ReturnType<typeof resolveHandoffTarget>>,
    contextTitle: string,
    reviewId: string,
    excerpt: string,
    prompt: string,
    toastMessage: string,
  ) => {
    addContext(target.draftKey, newContext("context", contextTitle, `/review-center/${reviewId}`, excerpt));
    storeDraft(target.draftKey, prompt);
    toast(toastMessage, "ok");
    navigate(conversationRoute(target.targetMid, target.targetSid, target.st.sessions, target.assistantInfo));
    whenComposer(target.draftKey, (c) => c.focus());
  };

  const handleHandoffComment = async (comment: ReviewExternalComment, secLabel: string) => {
    if (!detail || detail.review.id !== selectedId) return;
    const currentDetail = detail;
    const target = resolveHandoffTarget(currentDetail.review);
    if (!target) return;

    const nextStatus = (comment.resolution_status ?? "open") === "open" ? "in_progress" : undefined;
    try {
      const res = await updateReviewCommentResolution(currentDetail.review.id, comment.id, {
        ...(nextStatus ? { resolution_status: nextStatus } : {}),
        handoff_session_id: target.targetSid,
        actor_name: lbl("author_default"),
      });
      handleResolutionUpdated(currentDetail.review.id, res.comment, res.event);
    } catch {
      // Proceed with composer handoff even if resolution log call fails transiently.
    }

    openHandoffDraft(
      target,
      `${currentDetail.review.title} · ${secLabel}`,
      currentDetail.review.id,
      formatCommentExcerpt(comment),
      lbl("handoff_prompt", { source: target.sourceHint }),
      lbl("handoff_sent"),
    );
  };

  const handleHandoffAllComments = async () => {
    if (!detail || detail.review.id !== selectedId || handoffAllBusy || openThreads.length === 0) return;
    const currentDetail = detail;
    const target = resolveHandoffTarget(currentDetail.review);
    if (!target) return;

    const threads = openThreads;
    setHandoffAllBusy(true);
    try {
      await Promise.allSettled(
        threads.map(async ({ comment }) => {
          const nextStatus = (comment.resolution_status ?? "open") === "open" ? "in_progress" : undefined;
          const res = await updateReviewCommentResolution(currentDetail.review.id, comment.id, {
            ...(nextStatus ? { resolution_status: nextStatus } : {}),
            handoff_session_id: target.targetSid,
            actor_name: lbl("author_default"),
          });
          handleResolutionUpdated(currentDetail.review.id, res.comment, res.event);
        }),
      );
    } finally {
      setHandoffAllBusy(false);
    }

    const combinedExcerpt = threads
      .map((g, idx) => {
        const secLabel = effectiveCommentSectionLabel(g.comment, currentDetail.sectionTitles);
        const lines = [`${idx + 1}. [${secLabel}]`, formatCommentExcerpt(g.comment)];
        for (const r of g.replies) {
          lines.push(lbl("handoff_all_reply_line", { author: r.author_name, body: r.body }));
        }
        return lines.join("\n");
      })
      .join("\n\n");

    const count = threads.length;
    openHandoffDraft(
      target,
      `${currentDetail.review.title} · ${lbl("handoff_all_context_label", { count })}`,
      currentDetail.review.id,
      combinedExcerpt,
      lbl("handoff_all_prompt", { count, source: target.sourceHint }),
      lbl("handoff_all_sent", { count }),
    );
  };

  const activeReview = detail && detail.review.id === selectedId ? detail.review : undefined;
  const previewMarkdown = useMemo(
    () => (activeReview ? rewriteReviewMarkdownAssets(activeReview.markdown, activeReview.id, detail?.assets ?? []) : ""),
    [activeReview, detail?.assets],
  );
  const rawBaseURL = activeReview ? (baseURLInputs[activeReview.id] ?? "").trim() : "";
  const effectiveBaseURL = rawBaseURL ? absoluteURL(rawBaseURL) : "";

  const scrollPreviewToTarget = useCallback(
    (sectionKey: string, comment?: ReviewExternalComment) => {
      const rootEl = docPreviewRef.current;
      if (!rootEl) return;
      const needleQuote = comment?.quote_text?.trim();
      const candidates = rootEl.querySelectorAll<HTMLElement>("blockquote, p, li, td, th, pre, h1, h2, h3, h4, h5, h6");
      let target: HTMLElement | undefined;
      if (needleQuote) {
        const snippet = needleQuote.slice(0, 60);
        target = Array.from(candidates).find((el) => (el.textContent ?? "").includes(snippet));
      }
      if (!target && detail) {
        const secLabel = (
          comment ? effectiveCommentSectionLabel(comment, detail.sectionTitles) : detail.sectionTitles[sectionKey]
        )?.trim();
        if (secLabel && secLabel !== sectionKey) {
          const headings = rootEl.querySelectorAll<HTMLElement>("h1, h2, h3, h4, h5, h6");
          target = Array.from(headings).find((el) => (el.textContent ?? "").trim().includes(secLabel));
        }
      }
      target?.scrollIntoView?.({ behavior: scrollBehavior(), block: "center" });
    },
    [detail],
  );

  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        <h1 className="min-w-0 flex-1 truncate text-[14px] font-semibold text-ink">
          {lbl("nav_title")}
        </h1>
        <Button size="sm" tone="quiet" onClick={() => void loadList()} disabled={listBusy}>
          {lbl("refresh")}
        </Button>
      </header>

      <div className="min-h-0 flex flex-1 overflow-hidden">
        <aside
          className={`flex min-h-0 flex-col border-r border-line bg-surface ${
            selectedId ? "hidden lg:flex lg:w-[320px] xl:w-[350px] lg:shrink-0" : "w-full lg:w-[360px] lg:shrink-0"
          }`}
        >
          <div className="flex flex-col gap-2 border-b border-line p-3">
            <input
              type="search"
              className="w-full rounded-control border border-line-strong bg-field px-2.5 py-1.5 text-[12.5px] text-ink outline-none focus:border-accent-ink"
              placeholder={lbl("center_search_placeholder")}
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
            />
            <div className="flex flex-wrap gap-1.5">
              {(["all", "open", "unread", "archived"] as const).map((f) => (
                <button
                  key={f}
                  type="button"
                  className={`rounded-full px-2.5 py-1 text-[11.5px] font-medium transition-colors ${
                    listFilter === f
                      ? "bg-accent-ink text-page"
                      : "border border-line bg-inset text-ink-2 hover:bg-hover"
                  }`}
                  onClick={() => setListFilter(f)}
                >
                  {lbl(`center_filter_${f}`)}
                </button>
              ))}
            </div>
          </div>

          <div className="min-h-0 flex-1 overflow-y-auto p-2.5 space-y-3">
            {listBusy && reviews.length === 0 && <Loading label={lbl("nav_title")} />}
            {listError && (
              <div role="alert" className="rounded-control border border-line bg-inset p-3 text-[12px] text-red">
                {listError}
              </div>
            )}
            {!listBusy && docGroups.length === 0 && (
              <p className="px-2 py-4 text-[12.5px] text-ink-2">{lbl("empty_list")}</p>
            )}

            {docGroups.map((grp) => (
              <div key={grp.key} className="space-y-1.5">
                {grp.items.length > 1 && (
                  <div className="flex items-center justify-between px-2 pt-1 text-[11px] font-medium text-ink-3">
                    <span className="truncate">{grp.title}</span>
                    <span className="shrink-0">{lbl("center_version_group_count", { count: grp.items.length })}</span>
                  </div>
                )}
                {grp.items.map((rev) => {
                  const isActive = rev.id === selectedId;
                  const unread = Math.max(0, Number(rev.unread_comment_count) || 0);
                  const openCnt = Math.max(0, Number(rev.open_comment_count) || 0);
                  const resolvedCnt = Math.max(0, Number(rev.resolved_comment_count) || 0);
                  return (
                    <button
                      key={rev.id}
                      type="button"
                      data-review-list-item={rev.id}
                      onClick={() => navigate({ name: "review-center", id: rev.id })}
                      className={`w-full rounded-control border px-3 py-2.5 text-left transition-colors ${
                        isActive
                          ? "border-accent-ink bg-accent-tint/30"
                          : "border-line bg-page hover:bg-hover"
                      }`}
                    >
                      <div className="flex items-start gap-2">
                        <strong className="min-w-0 flex-1 truncate text-[13px] text-ink">{rev.title}</strong>
                        <Pill size="sm" tone={snapshotTone(rev.status)}>{lbl(`status_${rev.status}`)}</Pill>
                      </div>
                      {rev.source_item_id && (
                        <div className="mt-1 truncate font-mono text-[11px] text-ink-3">{rev.source_item_id}</div>
                      )}
                      <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-[11px] text-ink-2">
                        {unread > 0 && (
                          <span className="rounded-full bg-status-needs/15 px-1.5 py-0.5 font-semibold text-status-needs tabular-nums">
                            {lbl("unread_comments", { count: unread })}
                          </span>
                        )}
                        {openCnt > 0 && (
                          <Pill size="sm" tone="orange">{lbl("center_open_count", { count: openCnt })}</Pill>
                        )}
                        {resolvedCnt > 0 && (
                          <Pill size="sm" tone="green">{lbl("center_resolved_count", { count: resolvedCnt })}</Pill>
                        )}
                        <span className="ml-auto text-ink-3">{fmtTime(rev.created_at)}</span>
                      </div>
                    </button>
                  );
                })}
              </div>
            ))}
          </div>
        </aside>

        <main className={`min-h-0 flex-1 flex-col overflow-hidden bg-page ${selectedId ? "flex" : "hidden lg:flex"}`}>
          {!selectedId && (
            <div className="flex flex-1 flex-col items-center justify-center p-8 text-center">
              <div className="max-w-md space-y-2">
                <h2 className="text-[16px] font-semibold text-ink">{lbl("nav_title")}</h2>
                <p className="text-[13px] text-ink-2">{lbl("center_subtitle")}</p>
                <p className="text-[12.5px] text-ink-3">{lbl("center_select_hint")}</p>
              </div>
            </div>
          )}

          {selectedId && detailBusy && !activeReview && (
            <div className="flex flex-1 items-center justify-center">
              <Loading label={lbl("comments_heading", { count: 0 })} />
            </div>
          )}

          {selectedId && detailError && !activeReview && (
            <div className="p-6">
              <div role="alert" className="rounded-control border border-line bg-inset p-4 text-[13px] text-red">
                {detailError}
              </div>
            </div>
          )}

          {activeReview && detail && (
            <div className="flex min-h-0 flex-1 flex-col" style={{ animation: `fade-up 200ms ${EASE} both` }}>
              <div className="flex shrink-0 flex-col gap-2 border-b border-line bg-surface px-4 py-3">
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    size="sm"
                    tone="quiet"
                    className="lg:hidden"
                    onClick={() => navigate({ name: "review-center" })}
                  >
                    {lbl("back")}
                  </Button>
                  <h2 className="min-w-0 flex-1 truncate text-[15px] font-semibold text-ink">
                    {activeReview.title}
                  </h2>
                  <Pill size="sm" tone={snapshotTone(activeReview.status)}>
                    {lbl(`status_${activeReview.status}`)}
                  </Pill>
                  {(activeReview.open_comment_count ?? openThreads.length) > 0 && (
                    <Pill size="sm" tone="orange">
                      {lbl("center_open_count", { count: activeReview.open_comment_count ?? openThreads.length })}
                    </Pill>
                  )}
                  {(activeReview.resolved_comment_count ?? resolvedThreads.length) > 0 && (
                    <Pill size="sm" tone="green">
                      {lbl("center_resolved_count", { count: activeReview.resolved_comment_count ?? resolvedThreads.length })}
                    </Pill>
                  )}
                </div>

                <div className="flex flex-wrap items-center gap-2 text-[12px] text-ink-2">
                  <span>
                    {lbl("meta_summary", { comments: activeReview.comment_count, assets: detail.assets.length })} ·{" "}
                    {fmtTime(activeReview.expires_at)}
                  </span>
                  {activeReview.supersedes_snapshot_id && (
                    <button
                      type="button"
                      className="text-accent-ink hover:underline"
                      onClick={() => navigate({ name: "review-center", id: activeReview.supersedes_snapshot_id })}
                    >
                      {lbl("center_supersedes_label")}
                    </button>
                  )}
                  {activeReview.source_machine && activeReview.source_item_id && (
                    <Button
                      size="sm"
                      tone="secondary"
                      onClick={() =>
                        openPanel({
                          kind: "file",
                          mid: activeReview.source_machine!,
                          path: activeReview.source_item_id!,
                          ...(activeReview.source_session ? { sid: activeReview.source_session } : {}),
                        })
                      }
                    >
                      {lbl("center_open_source_file")}
                    </Button>
                  )}
                  <div className="ml-auto flex flex-wrap items-center gap-2">
                    {openThreads.length > 0 && (
                      <Button size="sm" tone="secondary" onClick={() => void handleHandoffAllComments()} disabled={handoffAllBusy}>
                        {lbl(handoffAllBusy ? "handoff_all_sending" : "handoff_all_to_ai", { count: openThreads.length })}
                      </Button>
                    )}
                    <Button size="sm" tone="quiet" onClick={() => void handleSendDigest()} disabled={digestBusy}>
                      {lbl(digestBusy ? "digest_sending" : "send_digest")}
                    </Button>
                    {activeReview.status !== "revoked" && activeReview.status !== "expired" && (
                      <>
                        <label className="flex items-center gap-1.5 text-[12px]">
                          <span>{lbl("lock_toggle")}</span>
                          <Switch
                            label={lbl("lock_toggle")}
                            on={activeReview.locked}
                            disabled={detailBusy}
                            onChange={(next) => void handleToggleLock(next)}
                          />
                        </label>
                        <Button size="sm" tone="danger" onClick={() => setConfirmRevoke(true)} disabled={detailBusy}>
                          {lbl("revoke")}
                        </Button>
                      </>
                    )}
                  </div>
                </div>

                {digestResult && (
                  <div role="status" className="rounded-control border border-line bg-inset px-3 py-2 text-[12px] text-ink-2">
                    {lbl(digestResult.notified ? "digest_sent" : "digest_prepared", {
                      digested: digestResult.digested_count,
                      total: digestResult.total_comments,
                    })}
                  </div>
                )}
              </div>

              <div className="min-h-0 flex-1 grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_460px] overflow-hidden">
                <section className="min-h-0 overflow-y-auto border-b xl:border-b-0 xl:border-r border-line px-5 py-4">
                  <div className="mb-3 flex flex-col gap-2">
                    <div className="text-[11.5px] font-semibold uppercase tracking-wide text-ink-3">
                      {lbl("center_doc_heading")}
                    </div>
                    {commentedSections.length > 0 && (
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="text-[11.5px] text-ink-3">{lbl("center_commented_sections")}:</span>
                        {commentedSections.map((sec) => (
                          <button
                            key={sec.sectionKey}
                            type="button"
                            onClick={() => {
                              setSectionFilter((cur) => (cur === sec.sectionKey ? null : sec.sectionKey));
                              const firstComment = allThreads.find((g) => g.comment.section_key === sec.sectionKey)?.comment;
                              scrollPreviewToTarget(sec.sectionKey, firstComment);
                            }}
                            className={`rounded-full px-2 py-0.5 text-[11px] transition-colors ${
                              sectionFilter === sec.sectionKey
                                ? "bg-accent-ink text-page font-medium"
                                : "border border-line bg-surface text-ink-2 hover:bg-hover"
                            }`}
                          >
                            {sec.label} ({sec.count})
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                  <div ref={docPreviewRef} className="rounded-card border border-line bg-surface px-5 py-4">
                    <Markdown text={previewMarkdown} readOnly />
                  </div>
                </section>

                <section className="flex min-h-0 flex-col overflow-hidden bg-surface">
                  <div className="flex shrink-0 flex-wrap items-center gap-1 border-b border-line px-3 py-2">
                    {(
                      [
                        ["open", lbl("center_tab_open", { count: openThreads.length })],
                        ["all", lbl("center_tab_all", { count: allThreads.length })],
                        ["resolved", lbl("center_tab_resolved", { count: resolvedThreads.length })],
                        ["ledger", lbl("center_tab_ledger", { count: detail.events.length })],
                        ["invites", lbl("center_tab_invites", { count: detail.invites.length })],
                      ] as const
                    ).map(([key, text]) => (
                      <button
                        key={key}
                        type="button"
                        onClick={() => setTab(key)}
                        className={`rounded-full px-2.5 py-1 text-[11.5px] font-medium transition-colors ${
                          tab === key
                            ? "bg-accent-ink text-page"
                            : "text-ink-2 hover:bg-hover"
                        }`}
                      >
                        {text}
                      </button>
                    ))}
                  </div>

                  {sectionFilter && tab !== "ledger" && tab !== "invites" && (
                    <div className="flex shrink-0 items-center justify-between border-b border-line bg-accent-tint/30 px-3 py-1.5 text-[11.5px] text-accent-ink">
                      <span>
                        {lbl("center_filter_section_clear", {
                          section: detail.sectionTitles[sectionFilter] ?? sectionFilter,
                        })}
                      </span>
                      <button type="button" className="underline" onClick={() => setSectionFilter(null)}>
                        {lbl("cancel")}
                      </button>
                    </div>
                  )}

                  <div className="min-h-0 flex-1 overflow-y-auto p-3 space-y-3">
                    {tab !== "ledger" && tab !== "invites" && (
                      <>
                        <p role="note" className="share-warning share-label">
                          {lbl("untrusted_warning")}
                        </p>
                        {visibleThreads.length === 0 ? (
                          <p className="text-[12.5px] text-ink-2 py-4">{lbl("comments_empty")}</p>
                        ) : (
                          visibleThreads.map((g) => (
                            <ReviewCommentThreadCard
                              key={g.comment.id}
                              reviewId={activeReview.id}
                              comment={g.comment}
                              replies={g.replies}
                              events={eventsByComment.get(g.comment.id) ?? []}
                              sectionTitles={detail.sectionTitles}
                              siblingSnapshots={reviews}
                              highlighted={highlightCommentId === g.comment.id}
                              onCommentAdded={(c) => handleCommentAdded(activeReview.id, c)}
                              onResolutionUpdated={(u, ev) => handleResolutionUpdated(activeReview.id, u, ev)}
                              onSelectSection={(sk, c) => {
                                setSectionFilter((cur) => (cur === sk ? null : sk));
                                setHighlightCommentId(c.id);
                                scrollPreviewToTarget(sk, c);
                              }}
                              onHandoffComment={handleHandoffComment}
                            />
                          ))
                        )}
                      </>
                    )}

                    {tab === "ledger" && (
                      <div className="space-y-2">
                        {detail.events.length === 0 ? (
                          <p className="text-[12.5px] text-ink-2 py-4">{lbl("ledger_empty")}</p>
                        ) : (
                          detail.events.map((ev) => {
                            const target = detail.comments.find((c) => c.id === ev.comment_id);
                            const secLabel = target
                              ? effectiveCommentSectionLabel(target, detail.sectionTitles)
                              : ev.comment_id;
                            return (
                              <div key={ev.id} className="rounded-control border border-line bg-page p-2.5 text-[12px]">
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <strong className="text-ink">{ev.actor_name}</strong>
                                  <span className="text-ink-2">{lbl(`event_kind_${ev.event_kind}`)}</span>
                                  {ev.from_status && ev.to_status && ev.from_status !== ev.to_status && (
                                    <Pill size="sm" tone={ev.to_status === "resolved" ? "green" : undefined}>
                                      {lbl(`status_${ev.from_status}`)} → {lbl(`status_${ev.to_status}`)}
                                    </Pill>
                                  )}
                                  <span className="ml-auto text-[11px] text-ink-3">{fmtTime(ev.created_at)}</span>
                                </div>
                                <div className="mt-1 text-[11.5px] text-ink-3">{lbl("section_label", { section: secLabel })}</div>
                                {ev.note && <p className="mt-1 whitespace-pre-wrap text-ink-2">{ev.note}</p>}
                              </div>
                            );
                          })
                        )}
                      </div>
                    )}

                    {tab === "invites" && (
                      <div className="share-stack">
                        <p className="share-label">{lbl("invites_help")}</p>
                        <label className="share-stack" htmlFor={inviteBaseURLID}>
                          <span className="share-label">{lbl("invite_base_url_label")}</span>
                          <input
                            id={inviteBaseURLID}
                            className="share-field"
                            value={rawBaseURL}
                            placeholder={lbl("invite_base_url_placeholder")}
                            onChange={(e) => {
                              const val = e.target.value;
                              setBaseURLInputs((prev) => ({ ...prev, [activeReview.id]: val }));
                            }}
                          />
                        </label>

                        {activeReview.status !== "revoked" && activeReview.status !== "expired" && (
                          <div className="share-box share-stack">
                            <label className="share-stack" htmlFor={inviteLabelID}>
                              <strong>{lbl("invite_reviewer_label")}</strong>
                              <input
                                id={inviteLabelID}
                                className="share-field"
                                value={inviteLabel}
                                maxLength={40}
                                disabled={inviteBusy}
                                placeholder={lbl("invite_reviewer_placeholder")}
                                onChange={(e) => setInviteLabel(e.target.value)}
                              />
                            </label>
                            <label className="share-stack" htmlFor={inviteExpiryID}>
                              <strong>{lbl("invite_expiry_label")}</strong>
                              <select
                                id={inviteExpiryID}
                                className="share-field"
                                value={inviteExpiryHours}
                                disabled={inviteBusy}
                                onChange={(e) => setInviteExpiryHours(Number(e.target.value))}
                              >
                                <option value={0}>{lbl("expiry_never")}</option>
                                <option value={24}>{lbl("expiry_24h")}</option>
                                <option value={72}>{lbl("expiry_3d")}</option>
                                <option value={168}>{lbl("expiry_7d")}</option>
                                <option value={720}>{lbl("expiry_30d")}</option>
                              </select>
                            </label>
                            <div className="share-toggle">
                              <div>
                                <strong>{lbl("invite_bypass_passcode")}</strong>
                                <p className="share-label">{lbl("invite_bypass_help")}</p>
                              </div>
                              <Switch
                                label={lbl("invite_bypass_passcode")}
                                on={inviteBypassPasscode}
                                disabled={inviteBusy}
                                onChange={setInviteBypassPasscode}
                              />
                            </div>
                            <Button
                              tone="primary"
                              onClick={() => void handleCreateInvite()}
                              disabled={inviteBusy || inviteLabel.trim().length === 0}
                            >
                              {lbl("invite_create")}
                            </Button>
                          </div>
                        )}

                        {detail.invites.length === 0 ? (
                          <p className="share-label">{lbl("invites_empty")}</p>
                        ) : (
                          detail.invites.map((inv) => {
                            const queryParam = `?inv=${encodeURIComponent(inv.signed_token)}`;
                            const fullInviteURL = effectiveBaseURL ? buildSignedInviteURL(effectiveBaseURL, inv.signed_token) : "";
                            const displayURL = fullInviteURL || queryParam;
                            return (
                              <div key={inv.id} className="share-box share-stack" data-review-invite-id={inv.id}>
                                <div className="share-row">
                                  <strong>{inv.reviewer_label}</strong>
                                  <span className="share-label">{lbl(`status_${inv.status}`)}</span>
                                  {inv.bypass_passcode && (
                                    <span className="rounded-full bg-field px-2 py-0.5 text-[11px] font-medium text-ink-2">
                                      {lbl("invite_bypass_badge")}
                                    </span>
                                  )}
                                </div>
                                <div className="share-link text-xs">{displayURL}</div>
                                <div className="share-buttons">
                                  {fullInviteURL && (
                                    <Button
                                      size="sm"
                                      onClick={() => {
                                        void navigator.clipboard.writeText(fullInviteURL).then(
                                          () => setCopiedInviteState({ id: inv.id, ok: true }),
                                          () => setCopiedInviteState({ id: inv.id, ok: false }),
                                        );
                                      }}
                                    >
                                      {lbl("invite_copy_url")}
                                    </Button>
                                  )}
                                  <Button
                                    size="sm"
                                    onClick={() => {
                                      void navigator.clipboard.writeText(queryParam).then(
                                        () => setCopiedInviteState({ id: inv.id, ok: true }),
                                        () => setCopiedInviteState({ id: inv.id, ok: false }),
                                      );
                                    }}
                                  >
                                    {lbl("invite_copy_param")}
                                  </Button>
                                  {inv.status === "active" && (
                                    <Button size="sm" tone="danger" onClick={() => void handleRevokeInvite(inv.id)} disabled={inviteBusy}>
                                      {lbl("invite_revoke")}
                                    </Button>
                                  )}
                                </div>
                                {copiedInviteState?.id === inv.id && (
                                  <p role="status" className="share-label">
                                    {lbl(copiedInviteState.ok ? "copied" : "copy_failed")}
                                  </p>
                                )}
                              </div>
                            );
                          })
                        )}
                      </div>
                    )}
                  </div>
                </section>
              </div>
            </div>
          )}
        </main>
      </div>

      {confirmRevoke && activeReview && (
        <Dialog
          open
          title={lbl("confirm_revoke")}
          onClose={() => setConfirmRevoke(false)}
          footer={
            <div className="share-buttons">
              <Button onClick={() => setConfirmRevoke(false)} disabled={detailBusy}>
                {lbl("cancel")}
              </Button>
              <Button tone="danger" onClick={() => void handleRevoke()} disabled={detailBusy}>
                {lbl("revoke")}
              </Button>
            </div>
          }
        >
          <p>{lbl("revoke_help")}</p>
        </Dialog>
      )}
    </div>
  );
}
