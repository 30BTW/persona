// The weekly review's hub routes (docs/assistant/weekly-review.md "API"); their bodies are the generated wire types.
import { useCallback, useEffect, useState } from "react";
import { api, credentialOwner, errorText, isAbort } from "../../lib/api";
import type { WeeklyReview, WeeklyReviewList, WeeklyReviewMeetingPick, WeeklyReviewSettings } from "../../lib/weekly-review-wire";

/** The presenter's address for a review. */
export const reviewPath = (id: string) => `/reviews/${encodeURIComponent(id)}`;

export const listReviews = () => api<WeeklyReviewList>("/weekly-reviews");
export const getReview = (id: string, signal?: AbortSignal) =>
  api<WeeklyReview>(`/weekly-reviews/${encodeURIComponent(id)}`, signal ? { signal } : undefined);
/** Prepares the last seven days now: the hub answers at once with the review as preparing. */
export const startReview = () => api<WeeklyReview>("/weekly-reviews", { method: "POST" });
/** The owner's pick for a review's meeting; the hub answers the review with its meeting as it is now. */
export const pickMeeting = (id: string, pick: WeeklyReviewMeetingPick) =>
  api<WeeklyReview>(`/weekly-reviews/${encodeURIComponent(id)}/meeting`, { method: "POST", json: pick });
export const getReviewSettings = () => api<WeeklyReviewSettings>("/weekly-review/settings");
export const putReviewSettings = (v: WeeklyReviewSettings) => api<WeeklyReviewSettings>("/weekly-review/settings", { method: "PUT", json: v });

/** How often a review being prepared is read again. */
export const PREPARING_POLL_MS = 2000;

/** One review, read again while the hub is still preparing it (the hub sends no event when it is ready). */
export function useReview(id: string, pollPreparing = true): { review: WeeklyReview | null; error: string | null; reload: () => void; replace: (r: WeeklyReview) => void } {
  const [loaded, setLoaded] = useState<{ id: string; review: WeeklyReview | null }>({ id, review: null });
  const [failed, setFailed] = useState<{ id: string; error: string | null }>({ id, error: null });
  const [round, setRound] = useState(0);
  useEffect(() => {
    let active = true;
    const ac = new AbortController();
    const owner = credentialOwner();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const current = () => active && !ac.signal.aborted && credentialOwner() === owner;
    const read = () => {
      getReview(id, ac.signal).then((r) => {
        if (!current()) return;
        setLoaded({ id, review: r });
        setFailed({ id, error: null });
        if (pollPreparing && r.state === "preparing") timer = setTimeout(read, PREPARING_POLL_MS);
      }, (e: unknown) => {
        if (current() && !isAbort(e)) setFailed({ id, error: errorText(e) });
      });
    };
    read();
    return () => {
      active = false;
      ac.abort();
      if (timer !== undefined) clearTimeout(timer);
    };
  }, [id, pollPreparing, round]);
  const reload = useCallback(() => {
    setFailed({ id, error: null });
    setRound((n) => n + 1);
  }, [id]);
  const replace = useCallback((r: WeeklyReview) => {
    setLoaded({ id, review: r });
  }, [id]);
  return {
    review: loaded.id === id ? loaded.review : null,
    error: failed.id === id ? failed.error : null,
    reload,
    replace,
  };
}
