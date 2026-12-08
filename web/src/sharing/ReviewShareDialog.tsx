import { useCallback, useEffect, useId, useMemo, useState } from "react";
import { t } from "../i18n";
import { navigate } from "../lib/router";
import { Button, Dialog, Switch } from "../ui/atoms";
import { ShareSize } from "../ui/share-tokens";
import "../ui/share-tokens.css";
import { defaultReviewTitle, resolveLocalReviewAssets, type ResolvedReviewAsset } from "./review-assets";
import {
  buildSignedInviteURL,
  createReviewInvite,
  createReviewShare,
  getReviewShare,
  listReviewInvites,
  listReviewShares,
  markReviewShareSeen,
  revokeReviewInvite,
  revokeReviewShare,
  triggerReviewDigest,
  updateReviewShare,
  type ReviewAssetInfo,
  type ReviewExternalComment,
  type ReviewInviteSummary,
  type ReviewSnapshotDetail,
  type ReviewSnapshotSummary,
} from "./review-client";
import { refreshReviewsUnread, setReviewsUnreadCount, sumUnreadReviewComments } from "./review-unread";

export interface ReviewDraftInput {
  markdown: string;
  mid?: string;
  sid?: string;
  cwd?: string;
  itemId?: string;
  defaultTitle?: string;
  supersedesSnapshotId?: string;
}

const label = (key: string, params?: Record<string, string | number>) => t(`review-sharing.${key}`, params);

function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

function formatTime(iso: string | null): string {
  if (!iso) return label("expiry_never");
  const d = new Date(iso);
  return Number.isFinite(d.getTime()) ? d.toLocaleString() : iso;
}

function absoluteURL(raw: string): string {
  if (/^https?:\/\//i.test(raw)) return raw;
  if (typeof window !== "undefined" && raw.startsWith("/")) return `${window.location.origin}${raw}`;
  return raw;
}

type Stage = "publish" | "created" | "list" | "detail";

export default function ReviewShareDialog({
  draft,
  initialReviewId,
  onClose,
}: {
  draft?: ReviewDraftInput;
  initialReviewId?: string;
  onClose: () => void;
}) {
  return <ReviewSharePanel draft={draft} initialReviewId={initialReviewId} onClose={onClose} />;
}

export function ReviewSharePanel({
  draft,
  initialReviewId,
  onClose,
  inline = false,
}: {
  draft?: ReviewDraftInput;
  initialReviewId?: string;
  onClose?: () => void;
  inline?: boolean;
}) {
  const [stage, setStage] = useState<Stage>(draft ? "publish" : "list");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  // Publish state
  const [title, setTitle] = useState(() => (draft ? defaultReviewTitle(draft.markdown, draft.defaultTitle) : ""));
  const [passcode, setPasscode] = useState("");
  const [expiryHours, setExpiryHours] = useState<number>(168);
  const [assets, setAssets] = useState<ResolvedReviewAsset[]>([]);
  const [assetsLoading, setAssetsLoading] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const [createdURL, setCreatedURL] = useState("");
  const [createdReviewID, setCreatedReviewID] = useState<string | null>(null);
  const [createdURLsById, setCreatedURLsById] = useState<Record<string, string>>({});
  const [copied, setCopied] = useState(false);
  const [copyFailed, setCopyFailed] = useState(false);

  // Manage state
  const [reviews, setReviews] = useState<ReviewSnapshotSummary[]>([]);
  const [selected, setSelected] = useState<{
    review: ReviewSnapshotDetail;
    assets: ReviewAssetInfo[];
    comments: ReviewExternalComment[];
    invites: ReviewInviteSummary[];
    sectionTitles: Record<string, string>;
  } | null>(null);
  const [confirmRevoke, setConfirmRevoke] = useState(false);

  // Invite & digest state
  const [baseURLInputs, setBaseURLInputs] = useState<Record<string, string>>({});
  const [inviteLabel, setInviteLabel] = useState("");
  const [inviteBypassPasscode, setInviteBypassPasscode] = useState(false);
  const [inviteExpiryHours, setInviteExpiryHours] = useState<number>(168);
  const [inviteBusy, setInviteBusy] = useState(false);
  const [copiedInviteState, setCopiedInviteState] = useState<{ id: string; ok: boolean } | null>(null);
  const [digestBusy, setDigestBusy] = useState(false);
  const [digestResult, setDigestResult] = useState<{
    digested_count: number;
    total_comments: number;
    summary: string;
    notified: boolean;
  } | null>(null);

  const titleID = useId();
  const passID = useId();
  const expiryID = useId();
  const ackID = useId();
  const inviteBaseURLID = useId();
  const inviteLabelID = useId();
  const inviteExpiryID = useId();

  useEffect(() => {
    if (!draft) return;
    const ac = new AbortController();
    setAssetsLoading(true);
    void resolveLocalReviewAssets(draft.markdown, draft.mid, draft.cwd, ac.signal)
      .then((res) => {
        if (!ac.signal.aborted) setAssets(res);
      })
      .finally(() => {
        if (!ac.signal.aborted) setAssetsLoading(false);
      });
    return () => ac.abort();
  }, [draft]);

  const loadList = useCallback(async () => {
    setBusy(true);
    setError("");
    try {
      const res = await listReviewShares(
        draft?.mid && draft?.sid ? { source_machine: draft.mid, source_session: draft.sid } : undefined,
      );
      const list = res.reviews ?? [];
      setReviews(list);
      if (!draft?.mid && !draft?.sid) {
        setReviewsUnreadCount(sumUnreadReviewComments(list));
      }
    } catch {
      setError(label("error"));
    } finally {
      setBusy(false);
    }
  }, [draft?.mid, draft?.sid]);

  const openDetail = useCallback(async (id: string) => {
    setBusy(true);
    setError("");
    setDigestResult(null);
    setCopiedInviteState(null);
    setInviteLabel("");
    setInviteBypassPasscode(false);
    try {
      const res = await getReviewShare(id);
      const invites = Array.isArray(res.invites)
        ? res.invites
        : (await listReviewInvites(id).catch(() => ({ invites: [] }))).invites ?? [];
      setSelected({
        review: res.review,
        assets: res.assets,
        comments: res.comments,
        invites,
        sectionTitles: res.section_titles ?? {},
      });
      setStage("detail");
      void markReviewShareSeen(id)
        .then((seen) => {
          setReviews((prev) =>
            prev.map((r) => (r.id === id ? { ...r, ...seen.review, unread_comment_count: 0 } : r)),
          );
          setSelected((cur) =>
            cur && cur.review.id === id
              ? { ...cur, review: { ...cur.review, ...seen.review, unread_comment_count: 0 } }
              : cur,
          );
          void refreshReviewsUnread();
        })
        .catch(() => {});
    } catch {
      setError(label("error"));
    } finally {
      setBusy(false);
    }
  }, []);

  useEffect(() => {
    if (initialReviewId) {
      void openDetail(initialReviewId);
    }
  }, [initialReviewId, openDetail]);

  useEffect(() => {
    if (stage === "list") {
      void loadList();
    }
  }, [stage, loadList]);

  const readyAssets = useMemo(() => assets.filter((a) => a.status === "ready"), [assets]);
  const canPublish = Boolean(
    draft && !busy && !assetsLoading && confirmed && title.trim().length > 0 && (passcode === "" || passcode.length >= 4),
  );

  const handlePublish = async () => {
    if (!draft || !canPublish) return;
    setBusy(true);
    setError("");
    setCopied(false);
    setCopyFailed(false);
    try {
      const res = await createReviewShare({
        title: title.trim(),
        markdown: draft.markdown,
        source_machine: draft.mid,
        source_session: draft.sid,
        source_item_id: draft.itemId,
        supersedes_snapshot_id: draft.supersedesSnapshotId,
        passcode: passcode || undefined,
        expires_in_hours: expiryHours || undefined,
        confirmed: true,
        assets: readyAssets.map((a) => ({
          original_ref: a.originalRef,
          filename: a.filename,
          mime_type: a.mimeType,
          data_base64: a.dataBase64,
        })),
      });
      const fullURL = absoluteURL(res.public_url);
      setCreatedURL(fullURL);
      setCreatedReviewID(res.review.id);
      setCreatedURLsById((prev) => ({ ...prev, [res.review.id]: fullURL }));
      setStage("created");
    } catch {
      setError(label("error"));
    } finally {
      setBusy(false);
    }
  };

  const copyToClipboard = async (value: string): Promise<boolean> => {
    try {
      await navigator.clipboard.writeText(value);
      return true;
    } catch {
      return false;
    }
  };

  const handleCopy = async () => {
    if (!createdURL) return;
    const ok = await copyToClipboard(createdURL);
    setCopied(ok);
    setCopyFailed(!ok);
  };

  const handleCopyInvite = async (inviteId: string, value: string) => {
    const ok = await copyToClipboard(value);
    setCopiedInviteState({ id: inviteId, ok });
  };

  const handleCreateInvite = async (reviewId: string) => {
    const trimmed = inviteLabel.trim();
    if (!trimmed || inviteBusy || busy) return;
    setInviteBusy(true);
    setError("");
    try {
      const res = await createReviewInvite(reviewId, {
        reviewer_label: trimmed,
        bypass_passcode: inviteBypassPasscode,
        expires_in_hours: inviteExpiryHours || null,
      });
      setSelected((cur) => (cur ? { ...cur, invites: [res.invite, ...cur.invites] } : cur));
      setInviteLabel("");
      setInviteBypassPasscode(false);
    } catch {
      setError(label("error"));
    } finally {
      setInviteBusy(false);
    }
  };

  const handleRevokeInvite = async (reviewId: string, inviteId: string) => {
    setInviteBusy(true);
    setError("");
    try {
      const res = await revokeReviewInvite(reviewId, inviteId);
      setSelected((cur) =>
        cur
          ? {
              ...cur,
              invites: cur.invites.map((inv) => (inv.id === inviteId ? res.invite : inv)),
            }
          : cur,
      );
    } catch {
      setError(label("error"));
    } finally {
      setInviteBusy(false);
    }
  };

  const handleSendDigest = async (reviewId: string) => {
    if (digestBusy || busy) return;
    setDigestBusy(true);
    setError("");
    try {
      const res = await triggerReviewDigest(reviewId);
      setDigestResult(res);
    } catch {
      setError(label("error"));
    } finally {
      setDigestBusy(false);
    }
  };

  const handleToggleLock = async (rev: ReviewSnapshotDetail, nextLocked: boolean) => {
    setBusy(true);
    setError("");
    try {
      const res = await updateReviewShare(rev.id, { locked: nextLocked });
      setSelected((cur) => (cur ? { ...cur, review: { ...cur.review, ...res.review } } : cur));
    } catch {
      setError(label("error"));
    } finally {
      setBusy(false);
    }
  };

  const handleRevoke = async (id: string) => {
    setBusy(true);
    setError("");
    setConfirmRevoke(false);
    try {
      const res = await revokeReviewShare(id);
      setSelected((cur) => (cur ? { ...cur, review: { ...cur.review, ...res.review } } : cur));
    } catch {
      setError(label("error"));
    } finally {
      setBusy(false);
    }
  };

  const statusText = (s: ReviewSnapshotSummary["status"] | ReviewInviteSummary["status"]) => label(`status_${s}`);

  const knownCreatedURL = selected ? createdURLsById[selected.review.id] ?? "" : "";
  const pastedBaseURL = selected ? baseURLInputs[selected.review.id] ?? "" : "";
  const rawBaseURL = knownCreatedURL || pastedBaseURL.trim();
  const effectiveBaseURL = rawBaseURL ? absoluteURL(rawBaseURL) : "";

  const bodyContent = (
    <div className="share-stack">
      {inline && stage === "detail" && (
        <div className="share-buttons">
          <Button
            onClick={() => {
              setSelected(null);
              setDigestResult(null);
              setStage("list");
            }}
            disabled={busy}
          >
            {label("back")}
          </Button>
          <Button onClick={() => selected && void openDetail(selected.review.id)} disabled={busy}>
            {label("refresh")}
          </Button>
        </div>
      )}
      {inline && stage === "list" && (
        <div className="share-buttons">
          <Button onClick={() => void loadList()} disabled={busy}>
            {label("refresh")}
          </Button>
        </div>
      )}
      {draft && stage !== "detail" && stage !== "created" && (
        <div className="share-buttons">
          <Button tone={stage === "publish" ? "primary" : "quiet"} onClick={() => setStage("publish")} disabled={busy}>
            {label("publish_tab")}
          </Button>
          <Button tone={stage === "list" ? "primary" : "quiet"} onClick={() => setStage("list")} disabled={busy}>
            {label("manage_tab")}
          </Button>
        </div>
      )}

          {error && (
            <div role="alert" className="share-error share-text">
              {error}{" "}
              {stage === "list" && (
                <Button onClick={() => void loadList()} disabled={busy}>
                  {label("refresh")}
                </Button>
              )}
            </div>
          )}

          {stage === "publish" && draft && (
            <div className="share-stack">
              <label className="share-stack" htmlFor={titleID}>
                <strong>{label("doc_title")}</strong>
                <input
                  id={titleID}
                  className="share-field"
                  value={title}
                  maxLength={200}
                  disabled={busy}
                  placeholder={label("doc_title_placeholder")}
                  onChange={(e) => setTitle(e.target.value)}
                />
              </label>

              <div className="share-row">
                <label className="share-stack flex-1" htmlFor={passID}>
                  <strong>{label("passcode_label")}</strong>
                  <input
                    id={passID}
                    type="password"
                    className="share-field"
                    value={passcode}
                    maxLength={128}
                    disabled={busy}
                    placeholder={label("passcode_placeholder")}
                    onChange={(e) => setPasscode(e.target.value)}
                  />
                </label>

                <label className="share-stack flex-1" htmlFor={expiryID}>
                  <strong>{label("expiry_label")}</strong>
                  <select
                    id={expiryID}
                    className="share-field"
                    value={expiryHours}
                    disabled={busy}
                    onChange={(e) => setExpiryHours(Number(e.target.value))}
                  >
                    <option value={0}>{label("expiry_never")}</option>
                    <option value={24}>{label("expiry_24h")}</option>
                    <option value={72}>{label("expiry_3d")}</option>
                    <option value={168}>{label("expiry_7d")}</option>
                    <option value={720}>{label("expiry_30d")}</option>
                  </select>
                </label>
              </div>

              <section className="share-stack share-box">
                <h3>{label("assets_heading", { count: assets.length })}</h3>
                {assetsLoading && <p className="share-label">{label("assets_loading")}</p>}
                {!assetsLoading && assets.length === 0 && <p className="share-label">{label("assets_empty")}</p>}
                {assets.map((a) => (
                  <div key={a.originalRef} className="share-row">
                    <span className="min-w-0 flex-1 truncate font-mono text-xs">{a.originalRef}</span>
                    <span className={a.status === "ready" ? "share-label" : "share-error share-label"}>
                      {a.status === "ready"
                        ? label("asset_ready", { size: formatSize(a.sizeBytes) })
                        : label(`asset_${a.status}`)}
                    </span>
                  </div>
                ))}
              </section>

              <section className="share-stack share-box">
                <h3>{label("markdown_preview")}</h3>
                <pre className="max-h-40 overflow-y-auto whitespace-pre-wrap text-xs text-ink-2">
                  {draft.markdown.slice(0, 1500)}
                </pre>
              </section>

              <label htmlFor={ackID} className="share-selection">
                <input
                  id={ackID}
                  type="checkbox"
                  checked={confirmed}
                  disabled={busy || assetsLoading}
                  onChange={(e) => setConfirmed(e.target.checked)}
                />
                <span>{label("confirm_ack")}</span>
              </label>
            </div>
          )}

          {stage === "created" && (
            <div className="share-stack share-box">
              <h3>{label("created_title")}</h3>
              <p className="share-label">{label("created_once")}</p>
              <div className="share-link" data-review-share-link>
                {createdURL}
              </div>
              <div className="share-buttons">
                <Button tone="primary" onClick={() => void handleCopy()}>
                  {label("copy")}
                </Button>
                <Button onClick={() => window.open(createdURL, "_blank", "noopener,noreferrer")}>
                  {label("open_link")}
                </Button>
                {createdReviewID && (
                  <Button onClick={() => void openDetail(createdReviewID)} disabled={busy}>
                    {label("manage_invites")}
                  </Button>
                )}
                <Button onClick={() => setStage("list")}>{label("manage_tab")}</Button>
              </div>
              {(copied || copyFailed) && (
                <p role="status" className="share-label">
                  {label(copyFailed ? "copy_failed" : "copied")}
                </p>
              )}
            </div>
          )}

          {stage === "list" && (
            <section className="share-stack">
              {reviews.length === 0 && !busy && <p className="share-label">{label("empty_list")}</p>}
              {reviews.map((rev) => {
                const unread = Math.max(0, Number(rev.unread_comment_count) || 0);
                return (
                <div key={rev.id} className="share-box share-row">
                  <div className="min-w-0 flex-1">
                    <div className="share-row">
                      <strong className="truncate">{rev.title}</strong>
                      {unread > 0 && (
                        <span
                          className="rounded-full bg-status-needs/15 px-2 py-0.5 text-submeta font-semibold text-status-needs tabular-nums"
                          data-review-unread-badge
                        >
                          {label("unread_comments", { count: unread })}
                        </span>
                      )}
                      <span className="share-label">{statusText(rev.status)}</span>
                    </div>
                    <div className="share-label">
                      {label("meta_summary", { comments: rev.comment_count, assets: rev.asset_count })} ·{" "}
                      {formatTime(rev.expires_at)}
                      {rev.has_passcode ? ` · ${label("passcode_on")}` : ""}
                    </div>
                  </div>
                  <Button onClick={() => void openDetail(rev.id)} disabled={busy}>
                    {label("view")}
                  </Button>
                </div>
                );
              })}
            </section>
          )}

          {stage === "detail" && selected && (
            <div className="share-stack">
              <div className="share-box share-stack">
                <div className="share-row">
                  <strong className="min-w-0 flex-1 truncate">{selected.review.title}</strong>
                  <span className="share-label">{statusText(selected.review.status)}</span>
                </div>
                <div className="share-label">
                  {label("meta_summary", {
                    comments: selected.comments.length,
                    assets: selected.assets.length,
                  })}{" "}
                  · {formatTime(selected.review.expires_at)}
                </div>
                {selected.review.status !== "revoked" && selected.review.status !== "expired" && (
                  <>
                    <div className="share-toggle">
                      <div>
                        <strong>{label("lock_toggle")}</strong>
                        <p className="share-label">{label("lock_help")}</p>
                      </div>
                      <Switch
                        label={label("lock_toggle")}
                        on={selected.review.locked}
                        disabled={busy}
                        onChange={(next) => void handleToggleLock(selected.review, next)}
                      />
                    </div>
                    <div className="share-buttons">
                      {!inline && (
                        <Button
                          tone="secondary"
                          onClick={() => {
                            const id = selected.review.id;
                            onClose?.();
                            navigate({ name: "review-center", id });
                          }}
                          disabled={busy}
                        >
                          {label("center_open")}
                        </Button>
                      )}
                      <Button tone="danger" onClick={() => setConfirmRevoke(true)} disabled={busy}>
                        {label("revoke")}
                      </Button>
                    </div>
                  </>
                )}
              </div>

              <section className="share-stack share-box" data-review-invites-section>
                <h3>{label("invites_heading", { count: selected.invites.length })}</h3>
                <p className="share-label">{label("invites_help")}</p>

                {knownCreatedURL ? (
                  <div className="share-link text-xs" data-review-known-base-url>
                    {knownCreatedURL}
                  </div>
                ) : (
                  <label className="share-stack" htmlFor={inviteBaseURLID}>
                    <span className="share-label">{label("invite_base_url_label")}</span>
                    <input
                      id={inviteBaseURLID}
                      className="share-field"
                      value={pastedBaseURL}
                      disabled={busy}
                      placeholder={label("invite_base_url_placeholder")}
                      onChange={(e) => {
                        const val = e.target.value;
                        const revID = selected.review.id;
                        setBaseURLInputs((prev) => ({ ...prev, [revID]: val }));
                      }}
                    />
                  </label>
                )}

                {selected.review.status !== "revoked" && selected.review.status !== "expired" && (
                  <div className="share-box share-stack">
                    <div className="share-row">
                      <label className="share-stack flex-1" htmlFor={inviteLabelID}>
                        <strong>{label("invite_reviewer_label")}</strong>
                        <input
                          id={inviteLabelID}
                          className="share-field"
                          value={inviteLabel}
                          maxLength={40}
                          disabled={busy || inviteBusy}
                          placeholder={label("invite_reviewer_placeholder")}
                          onChange={(e) => setInviteLabel(e.target.value)}
                        />
                      </label>

                      <label className="share-stack flex-1" htmlFor={inviteExpiryID}>
                        <strong>{label("invite_expiry_label")}</strong>
                        <select
                          id={inviteExpiryID}
                          className="share-field"
                          value={inviteExpiryHours}
                          disabled={busy || inviteBusy}
                          onChange={(e) => setInviteExpiryHours(Number(e.target.value))}
                        >
                          <option value={0}>{label("expiry_never")}</option>
                          <option value={24}>{label("expiry_24h")}</option>
                          <option value={72}>{label("expiry_3d")}</option>
                          <option value={168}>{label("expiry_7d")}</option>
                          <option value={720}>{label("expiry_30d")}</option>
                        </select>
                      </label>
                    </div>

                    <div className="share-toggle">
                      <div>
                        <strong>{label("invite_bypass_passcode")}</strong>
                        <p className="share-label">{label("invite_bypass_help")}</p>
                      </div>
                      <Switch
                        label={label("invite_bypass_passcode")}
                        on={inviteBypassPasscode}
                        disabled={busy || inviteBusy}
                        onChange={setInviteBypassPasscode}
                      />
                    </div>

                    <div className="share-buttons">
                      <Button
                        tone="primary"
                        onClick={() => void handleCreateInvite(selected.review.id)}
                        disabled={busy || inviteBusy || inviteLabel.trim().length === 0}
                      >
                        {label("invite_create")}
                      </Button>
                    </div>
                  </div>
                )}

                {selected.invites.length === 0 ? (
                  <p className="share-label">{label("invites_empty")}</p>
                ) : (
                  selected.invites.map((inv) => {
                    const queryParam = `?inv=${encodeURIComponent(inv.signed_token)}`;
                    const fullInviteURL = effectiveBaseURL ? buildSignedInviteURL(effectiveBaseURL, inv.signed_token) : "";
                    const displayURL = fullInviteURL || queryParam;
                    return (
                      <div key={inv.id} className="share-box share-stack" data-review-invite-id={inv.id}>
                        <div className="share-row">
                          <strong>{inv.reviewer_label}</strong>
                          <span className="share-label">{statusText(inv.status)}</span>
                          {inv.bypass_passcode && (
                            <span className="rounded-full bg-field px-2 py-0.5 text-submeta font-medium text-ink-2">
                              {label("invite_bypass_badge")}
                            </span>
                          )}
                        </div>
                        <div className="share-label">
                          {formatTime(inv.expires_at)}
                          {inv.last_used_at ? ` · ${label("invite_last_used", { time: formatTime(inv.last_used_at) })}` : ""}
                        </div>
                        <div className="share-link text-xs" data-review-invite-url>
                          {displayURL}
                        </div>
                        <div className="share-buttons">
                          {fullInviteURL && (
                            <Button
                              onClick={() => void handleCopyInvite(inv.id, fullInviteURL)}
                              disabled={busy}
                            >
                              {label("invite_copy_url")}
                            </Button>
                          )}
                          <Button
                            onClick={() => void handleCopyInvite(inv.id, queryParam)}
                            disabled={busy}
                          >
                            {label("invite_copy_param")}
                          </Button>
                          {inv.status === "active" && (
                            <Button
                              tone="danger"
                              onClick={() => void handleRevokeInvite(selected.review.id, inv.id)}
                              disabled={busy || inviteBusy}
                            >
                              {label("invite_revoke")}
                            </Button>
                          )}
                        </div>
                        {copiedInviteState?.id === inv.id && (
                          <p role="status" className="share-label">
                            {label(copiedInviteState.ok ? "copied" : "copy_failed")}
                          </p>
                        )}
                      </div>
                    );
                  })
                )}
              </section>

              <section className="share-stack share-box">
                <div className="share-row">
                  <h3 className="min-w-0 flex-1">{label("comments_heading", { count: selected.comments.length })}</h3>
                  <Button
                    onClick={() => void handleSendDigest(selected.review.id)}
                    disabled={busy || digestBusy}
                  >
                    {label(digestBusy ? "digest_sending" : "send_digest")}
                  </Button>
                </div>
                {digestResult && (
                  <div role="status" className="share-box share-stack" data-review-digest-result>
                    <span className="share-label">
                      {label(digestResult.notified ? "digest_sent" : "digest_prepared", {
                        digested: digestResult.digested_count,
                        total: digestResult.total_comments,
                      })}
                    </span>
                    {digestResult.summary && (
                      <pre className="whitespace-pre-wrap text-xs text-ink-2">{digestResult.summary}</pre>
                    )}
                  </div>
                )}
                <p role="note" className="share-warning share-label">
                  {label("untrusted_warning")}
                </p>
                {selected.comments.length === 0 ? (
                  <p className="share-label">{label("comments_empty")}</p>
                ) : (
                  selected.comments.map((c) => {
                    const secTitle = c.section_label?.trim() || selected.sectionTitles[c.section_key];
                    return (
                    <div key={c.id} className="share-box share-stack">
                      <div className="share-row">
                        <strong>{c.author_name}</strong>
                        {c.author_role === "owner" && (
                          <span className="rounded-full bg-accent-tint px-2 py-0.5 text-submeta font-medium text-accent-ink">
                            {label("owner_badge")}
                          </span>
                        )}
                        {c.invite_label && (
                          <span
                            className="rounded-full bg-field px-2 py-0.5 text-submeta font-medium text-ink-2"
                            data-review-invite-badge
                          >
                            {label("comment_via_invite", { label: c.invite_label })}
                          </span>
                        )}
                        <span className="share-label" title={secTitle ? c.section_key : undefined}>
                          {secTitle ? label("section_label", { section: secTitle }) : c.section_key}
                        </span>
                        <span className="share-label">{formatTime(c.created_at)}</span>
                      </div>
                      {c.quote_text && (
                        <blockquote
                          className="border-l-2 border-line-strong pl-3 text-xs text-ink-2 share-text"
                          data-review-comment-quote
                        >
                          {c.quote_text}
                        </blockquote>
                      )}
                      <div className="share-text">{c.body}</div>
                    </div>
                    );
                  })
                )}
              </section>
            </div>
          )}
    </div>
  );

  return (
    <>
      {inline ? (
        bodyContent
      ) : (
        <Dialog
          open
          onClose={() => { if (!busy && onClose) onClose(); }}
          title={label("title")}
          width={ShareSize.sheet}
          footer={
            <div className="share-buttons">
              {stage === "detail" && (
                <Button
                  onClick={() => {
                    setSelected(null);
                    setDigestResult(null);
                    setStage("list");
                  }}
                  disabled={busy}
                >
                  {label("back")}
                </Button>
              )}
              {stage === "publish" && (
                <Button tone="primary" onClick={() => void handlePublish()} disabled={!canPublish}>
                  {label("publish")}
                </Button>
              )}
              <Button onClick={onClose} disabled={busy}>
                {label("done")}
              </Button>
            </div>
          }
        >
          {bodyContent}
        </Dialog>
      )}

      {confirmRevoke && selected && (
        <Dialog
          open
          title={label("confirm_revoke")}
          onClose={() => setConfirmRevoke(false)}
          footer={
            <div className="share-buttons">
              <Button onClick={() => setConfirmRevoke(false)} disabled={busy}>
                {label("cancel")}
              </Button>
              <Button tone="danger" onClick={() => void handleRevoke(selected.review.id)} disabled={busy}>
                {label("revoke")}
              </Button>
            </div>
          }
        >
          <p>{label("revoke_help")}</p>
        </Dialog>
      )}
    </>
  );
}
