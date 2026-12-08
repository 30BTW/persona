import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { formatDate, t } from "../i18n";
import { credentialOwner, onCredentialChange } from "../lib/api";
import { defaultKnown, defaultManager, onManagerChoice, shownManager } from "../lib/manager-choice";
import { getState, onHubEvent, subscribe } from "../lib/store";
import type { Session } from "../lib/types";
import { Button, Dialog, Switch } from "../ui/atoms";
import { Disclosure } from "../ui/Disclosure";
import { MarkdownOnDemand } from "../ui/MarkdownOnDemand";
import { ShareSize } from "../ui/share-tokens";
import "../ui/share-tokens.css";
import { SharesClient } from "./client";
import { SharingModel } from "./model";
import type { PublicMessage, Selection, ShareMetadata, ShareTargetKind } from "./types";

const label = (key: string, params?: Record<string, string | number>) => t(`agent-sharing.${key}`, params);
const reasons = new Set(["ownership_unbound", "owner_enrollment_required", "manager_owner_unbound", "empty_after_filter", "conversation_cleared", "conversation_archived", "not_owner", "source_unsupported", "source_incomplete", "source_limit", "source_changed", "ownership_conflict", "member_hub", "node_outdated", "machine_offline", "mesh_machine_unsupported", "authority_unavailable", "manager_unsupported", "public_origin_unavailable", "share_link_unrecoverable", "scope_changed", "lost"]);
const GUIDANCE_KEYS = {
  ownership_unbound: {
    title: "ownership_unbound_title",
    why: "ownership_unbound_why",
    next: "ownership_unbound_next",
  },
  owner_enrollment_required: {
    title: "owner_enrollment_required_title",
    why: "owner_enrollment_required_why",
    next: "owner_enrollment_required_next",
  },
  manager_owner_unbound: {
    title: "manager_owner_unbound_title",
    why: "manager_owner_unbound_why",
    next: "manager_owner_unbound_next",
  },
} as const;
type GuidanceCode = keyof typeof GUIDANCE_KEYS;
function isGuidanceCode(code: string | null | undefined): code is GuidanceCode {
  return code === "ownership_unbound" || code === "owner_enrollment_required" || code === "manager_owner_unbound";
}
function OwnershipGuidance({ code, alert, action }: { code: GuidanceCode; alert?: boolean; action?: ReactNode }) {
  const keys = GUIDANCE_KEYS[code];
  return (
    <div className="share-stack share-box" data-sharing-guidance={code}>
      <h3 className={alert ? "share-error" : undefined}>{label(keys.title)}</h3>
      <p className="share-label share-text">{label(keys.why)}</p>
      <p className="share-label share-text">{label(keys.next)}</p>
      {action && <div className="share-buttons">{action}</div>}
    </div>
  );
}
export function sharingError(code: string | null) {
  if (!code) return "";
  return label(reasons.has(code) ? code : /conflict|expired|changed|stale/.test(code) ? "conflict" : "failure");
}
function scope(session: Session, kind: ShareTargetKind) {
  const state = getState();
  if (kind === "assistant") {
    return JSON.stringify({
      owner: credentialOwner(), manager: shownManager(), default: defaultManager(), known: defaultKnown(),
      mesh: state.mesh.map((m) => [m.hub_id, m.self]).sort(),
      session: [session.machine_id, session.session_id, session.manager],
    });
  }
  const machine = state.machines.find((m) => m.id === session.machine_id);
  const live = state.sessions[session.machine_id]?.find((s) => s.session_id === session.session_id && (!session.manager || s.manager === session.manager)) ?? session;
  return JSON.stringify({ owner: credentialOwner(), manager: shownManager(), default: defaultManager(), known: defaultKnown(),
    mesh: state.mesh.map((m) => [m.hub_id, m.self]).sort(), machine: machine && [machine.id, machine.machine_uid, machine.manager, machine.hub_id],
    session: [live.machine_id, live.session_id, live.manager, live.source_instance_id] });
}
export default function SharingDialog({ session, targetKind, onClose }: { session: Session; targetKind?: ShareTargetKind; onClose: () => void }) {
  const kind: ShareTargetKind = targetKind ?? (session.assistant ? "assistant" : "agent");
  const [, redraw] = useState(0); const modelRef = useRef<SharingModel | null>(null);
  const [model, setModel] = useState<SharingModel | null>(null);
  const [confirmRevoke, setConfirmRevoke] = useState(false);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [copyState, setCopyState] = useState<{ key: string; status: "copied" | "failed" } | null>(null);
  const publicURL = model?.state.publicURL;
  const stage = model?.state.stage;
  useEffect(() => { setCopyState(null); }, [stage, publicURL]);
  useEffect(() => { if (stage !== "create" && stage !== "edit") setPreviewOpen(false); }, [stage]);
  const props = useRef({ session, onClose, kind }); props.current = { session, onClose, kind };
  useEffect(() => {
    const original = scope(session, kind);
    let manager: string;
    if (kind === "assistant") {
      manager = session.manager || shownManager() || (defaultKnown() ? defaultManager() : "");
    } else {
      const machine = getState().machines.find((m) => m.id === session.machine_id);
      const conflict = !!session.manager && !!machine?.manager && session.manager !== machine.manager;
      manager = conflict ? "" : session.manager ?? machine?.manager ?? (defaultKnown() ? defaultManager() : "");
    }
    const client = new SharesClient(manager, session.machine_id, session.session_id, () => scope(props.current.session, props.current.kind) === original, kind);
    const next = new SharingModel(client, () => redraw((n) => n + 1));
    modelRef.current = next; setModel(next); void next.list();
    const retire = () => { next.dispose(); props.current.onClose(); };
    const check = () => { if (!client.valid()) retire(); };
    const offs = [onCredentialChange(retire), onManagerChoice(retire), subscribe(check), onHubEvent("hello", retire), onHubEvent("managers", retire)];
    const storage = () => { credentialOwner(); check(); }; window.addEventListener("storage", storage);
    return () => { offs.forEach((off) => off()); window.removeEventListener("storage", storage); next.dispose(); modelRef.current = null; };
  }, [session.machine_id, session.session_id, session.manager, kind]);
  const close = () => { if (!model?.state.busy) { model?.dispose(); onClose(); } };
  const state = model?.state;
  const deadlines = [state?.preview?.expires_at, state?.catalog?.expires_at].filter((value): value is string => !!value).map(Date.parse);
  const validityDeadline = Math.min(...deadlines);
  useEffect(() => {
    const remaining = validityDeadline - Date.now();
    if (!Number.isFinite(remaining) || remaining <= 0) return;
    const timer = setTimeout(() => redraw((n) => n + 1), Math.min(remaining + 1, 2_147_483_647));
    return () => clearTimeout(timer);
  }, [validityDeadline]);
  const copyURL = async (key: string, url: string) => {
    const current = modelRef.current; if (!url || !current?.client.valid()) return;
    setCopyState(null);
    try { await navigator.clipboard.writeText(url); if (current === modelRef.current && current.client.valid()) setCopyState({ key, status: "copied" }); }
    catch { if (current === modelRef.current && current.client.valid()) setCopyState({ key, status: "failed" }); }
  };
  const issueLink = (id: string) => {
    setCopyState((prev) => (prev?.key === id ? null : prev));
    void model?.issueLink(id);
  };
  const catalogBlocked = state?.stage === "create" && !!state.catalog && !state.catalog.can_share;
  return <>
    <Dialog open onClose={close} title={label("title")} width={ShareSize.sheet} footer={<div className="share-buttons">
      {state && state.stage !== "list" && state.stage !== "created" && <Button onClick={() => void model?.list()} disabled={state.busy}>{label("back")}</Button>}
      {state?.stage === "list" && <Button tone="primary" onClick={() => void model?.beginCreate()} disabled={state.busy}>{label("new")}</Button>}
      {(state?.stage === "create" || state?.stage === "edit") && !catalogBlocked && <>
        <Button onClick={() => { setPreviewOpen(true); void model?.preview(); }} disabled={!model?.canPreview()}>{label("preview")}</Button>
        <Button tone="primary" disabled={!model?.canSave()} onClick={() => { setPreviewOpen(false); void model?.save(); }}>{label(state.stage === "create" ? "create" : "save")}</Button>
      </>}
      <Button onClick={close} disabled={!!state?.busy}>{label("done")}</Button>
    </div>}>
      <div className="share-stack">
        <p className="share-label">{label("intro")}</p>
        {state?.error && (isGuidanceCode(state.error)
          ? <div role="alert"><OwnershipGuidance code={state.error} alert action={<Button disabled={state.busy} onClick={() => state.stage === "edit" && state.target ? void model?.edit(state.target.share_id) : state.stage === "create" ? void model?.refreshCatalog() : void model?.list()}>{label("refresh")}</Button>} /></div>
          : <div role="alert" className="share-error share-text">{sharingError(state.error)} <Button disabled={state.busy} onClick={() => state.stage === "edit" && state.target ? void model?.edit(state.target.share_id) : state.stage === "create" ? void model?.refreshCatalog() : void model?.list()}>{label("refresh")}</Button></div>)}
        {(!state || state.busy) && <div role="status" className="share-label">{t("common.loading")}</div>}
        {state?.stage === "list" && <section className="share-stack">
          <h3>{label("links")}</h3>
          {!state.shares.length && !state.busy && <p className="share-label">{label("empty")}</p>}
          {state.shares.map((share) => <div key={share.share_id} className="share-box share-card" data-sharing-item={share.share_id}>
            <div className="share-row">
              <div className="min-w-0 flex-1"><strong>{label(share.status)}</strong><div className="share-label">{label(share.publication_status)} · {label("expiry")} {displayTime(share.expires_at)}</div><div className="share-label">{label("selected", { count: share.selection.count })}{kind !== "assistant" && ` · ${label(share.show_tools ? "tools_on" : "tools_off")}`}</div></div>
              <Button onClick={() => void model?.edit(share.share_id)} disabled={state.busy}>{label("edit")}</Button>
            </div>
            <ShareLinkControl
              share={share}
              busy={state.busy}
              issuing={state.issuingLinkID === share.share_id}
              justIssued={!!state.issuedLinks[share.share_id]}
              copyStatus={copyState?.key === share.share_id ? copyState.status : null}
              onCopy={(url) => void copyURL(share.share_id, url)}
              onIssueLink={() => issueLink(share.share_id)}
            />
          </div>)}
        </section>}
        {state?.stage === "created" && <div className="share-stack share-box">
          <h3>{label("created")}</h3><p className="share-label">{label("created_help")}</p>
          <div className="share-link share-link-box" data-sharing-link>{state.publicURL}</div>
          <div className="share-buttons"><Button onClick={() => state.publicURL && void copyURL("created", state.publicURL)}>{label("copy")}</Button><Button onClick={() => void model?.list()}>{label("links")}</Button></div>
          {copyState?.key === "created" && <p role="status" className={copyState.status === "failed" ? "share-error share-label" : "share-label"}>{label(copyState.status === "failed" ? "copy_failed" : "copied")}</p>}
        </div>}
        {(state?.stage === "create" || state?.stage === "edit") && model && <SharingForm model={model} copyState={copyState} onCopy={copyURL} onIssueLink={issueLink} />}
        {state?.stage === "edit" && state.target && <div className="share-buttons"><Button tone="danger" onClick={() => setConfirmRevoke(true)} disabled={state.busy || state.target.status !== "active"}>{label("revoke")}</Button></div>}
      </div>
    </Dialog>
    {model && <FullPreviewDialog
      model={model}
      open={previewOpen && !!state?.preview && (state.stage === "create" || state.stage === "edit")}
      onClose={() => setPreviewOpen(false)}
      onSave={() => { setPreviewOpen(false); void model.save(); }}
    />}
    {confirmRevoke && <Dialog open title={label("confirm_revoke")} onClose={() => setConfirmRevoke(false)} footer={<div className="share-buttons">
      <Button onClick={() => setConfirmRevoke(false)} disabled={state?.busy}>{label("cancel")}</Button>
      <Button tone="danger" disabled={state?.busy} onClick={() => { setConfirmRevoke(false); void model?.revoke(); }}>{label("revoke")}</Button>
    </div>}><p>{label("revoke_help")}</p></Dialog>}
  </>;
}
function pauseReasonHelp(reason: string | null) {
  if (reason === "conversation_cleared") return label("paused_cleared");
  if (reason === "conversation_archived") return label("paused_archived");
  if (reason === "source_changed") return label("paused_source_changed");
  return label("paused_help");
}
function OmissionBreakdown({ omissions, counts }: { omissions?: string[]; counts?: Record<string, number> }) {
  const unique = [...new Set(omissions ?? [])];
  if (!unique.length) return null;
  return (
    <div className="share-label" data-sharing-omissions>
      <p>{label("omission_help")}</p>
      <ul className="share-reasons">
        {unique.map((reason) => {
          const count = counts?.[reason];
          const text = omissionReason(reason);
          return <li key={reason}>{typeof count === "number" && count > 0 ? label("omission_item_count", { label: text, count }) : text}</li>;
        })}
      </ul>
    </div>
  );
}
function EmptyAfterFilterNotice({ omittedCount, omissions, omissionCounts }: { omittedCount: number; omissions?: string[]; omissionCounts?: Record<string, number> }) {
  return (
    <div className="share-stack share-box" data-sharing-empty-after-filter>
      <h3>{label("empty_after_filter_title")}</h3>
      <p className="share-label share-text">{label("empty_after_filter_body")}</p>
      <p className="share-label">{label("selected_now", { count: 0 })} · {label("omitted", { count: omittedCount })}</p>
      <OmissionBreakdown omissions={omissions} counts={omissionCounts} />
    </div>
  );
}
function ShareLinkControl({
  share,
  busy,
  issuing,
  justIssued,
  copyStatus,
  onCopy,
  onIssueLink,
}: {
  share: ShareMetadata;
  busy: boolean;
  issuing: boolean;
  justIssued: boolean;
  copyStatus: "copied" | "failed" | null;
  onCopy: (url: string) => void;
  onIssueLink: () => void;
}) {
  if (share.status !== "active") return null;
  if (share.public_url) {
    return (
      <div className="share-link-section">
        <div className="share-link-bar">
          <div className="share-link share-link-box" data-sharing-link={share.share_id}>{share.public_url}</div>
          <Button onClick={() => onCopy(share.public_url!)} disabled={busy} data-sharing-copy={share.share_id}>{label("copy")}</Button>
        </div>
        {copyStatus && <p role="status" className={copyStatus === "failed" ? "share-error share-label" : "share-label"} data-sharing-copy-status={share.share_id}>{label(copyStatus === "failed" ? "copy_failed" : "copied")}</p>}
        {justIssued && <p role="status" className="share-label" data-sharing-legacy-issued={share.share_id}>{label("legacy_link_ready")}</p>}
      </div>
    );
  }
  return (
    <div className="share-legacy" data-sharing-legacy={share.share_id}>
      <p className="share-label share-text">{label("legacy_link_help")}</p>
      <div className="share-buttons">
        <Button onClick={onIssueLink} disabled={busy} busy={issuing} data-sharing-issue-link={share.share_id}>{label("legacy_get_link")}</Button>
      </div>
    </div>
  );
}
function SharingForm({
  model,
  copyState,
  onCopy,
  onIssueLink,
}: {
  model: SharingModel;
  copyState: { key: string; status: "copied" | "failed" } | null;
  onCopy: (key: string, url: string) => void;
  onIssueLink: (id: string) => void;
}) {
  const s = model.state; const expiryID = useId(); const transportID = useId(); const openAtGroup = useId();
  const isAssistant = model.targetKind === "assistant";
  const active = !s.target || s.target.status === "active";
  const blocked = s.busy || !active;
  const disabledWiden = blocked || !s.canWiden || s.removed.length > 0;
  const futureUnavailable = s.stage === "create" || s.replacing ? !s.catalog?.can_include_future : !s.canWiden;
  const catalogBlocked = s.stage === "create" && !!s.catalog && !s.catalog.can_share;
  return <div className="share-stack">
    {s.target && <div className="share-box share-card">
      <div><strong>{label(s.target.status)}</strong><p className="share-label">{label(s.target.publication_status)}</p>{s.target.publication_status === "paused" && <p className="share-label">{pauseReasonHelp(s.target.pause_reason)}</p>}</div>
      <ShareLinkControl
        share={s.target}
        busy={s.busy}
        issuing={s.issuingLinkID === s.target.share_id}
        justIssued={!!s.issuedLinks[s.target.share_id]}
        copyStatus={copyState?.key === s.target.share_id ? copyState.status : null}
        onCopy={(url) => void onCopy(s.target!.share_id, url)}
        onIssueLink={() => onIssueLink(s.target!.share_id)}
      />
    </div>}
    {s.stage === "create" || s.replacing ? <CatalogSelection model={model} /> : <section className="share-stack">
      <h3>{label("sealed")}</h3><p className="share-label">{label("remove_help")}</p>
      {s.sealed && <MessagePickerList
        dataAttr="data-sharing-sealed-picker"
        hasMore={!!s.sealed.next_cursor}
        loadingMore={s.loadingMoreSealed}
        disabled={blocked}
        onLoadMore={() => void model.moreSealed()}
      >
        {s.sealed.messages.map((m) => <SingleLineMessageChoice
          key={m.message_id}
          message={m}
          type="checkbox"
          checked={s.removed.includes(m.message_id)}
          disabled={blocked || s.removed.length >= 1000 && !s.removed.includes(m.message_id)}
          onChange={() => model.change({ removed: s.removed.includes(m.message_id) ? s.removed.filter((id) => id !== m.message_id) : [...s.removed, m.message_id] })}
        />)}
      </MessagePickerList>}
      <div className="share-buttons"><Button disabled={disabledWiden} onClick={() => void model.replaceSelection()}>{label("replace")}</Button>{s.removed.length > 0 && <Button onClick={() => model.change({ removed: [] })} disabled={blocked}>{label("cancel")}</Button>}</div>
      {!s.canWiden && <p className="share-label">{sharingError(s.widenReason || "authority_unavailable")}</p>}
    </section>}
    {!catalogBlocked && <>
    <div className="share-toggle"><div><strong>{label("future")}</strong><p className="share-label">{label("future_help")}</p></div><Switch label={label("future")} on={s.includeFuture} disabled={blocked || !s.includeFuture && (futureUnavailable || s.removed.length > 0)} onChange={(includeFuture) => model.change({ includeFuture })} /></div>
    {!isAssistant && <div className="share-toggle"><div><strong>{label("tools")}</strong><p className="share-label">{label("tools_help")}</p></div><Switch label={label("tools")} on={s.showTools} disabled={blocked || !s.showTools && s.stage === "edit" && (!s.canWiden || s.removed.length > 0)} onChange={(showTools) => model.change({ showTools })} /></div>}
    <div className="share-stack" data-sharing-open-at>
      <div><strong>{label("open_at")}</strong><p className="share-label">{label("open_at_help")}</p></div>
      <div className="share-row" role="radiogroup" aria-label={label("open_at")}>
        {(["start", "latest"] as const).map((pos) => (
          <label key={pos} className="share-choice">
            <input type="radio" name={openAtGroup} checked={s.openAt === pos} disabled={blocked} onChange={() => model.change({ openAt: pos })} />
            {label(pos === "start" ? "open_at_start" : "open_at_latest")}
          </label>
        ))}
      </div>
    </div>
    <label className="share-stack" htmlFor={expiryID}><strong>{label(s.stage === "create" ? "lifetime" : "expiry")}</strong>
      {s.stage === "create" ? <select id={expiryID} className="share-field" value={s.days} disabled={blocked} onChange={(e) => model.change({ days: Number(e.target.value) as 1 | 3 | 7 | 30 })}>
        {[1, 3, 7, 30].map((days) => <option key={days} value={days}>{label(days === 1 ? "day" : "days", { count: days })}</option>)}
      </select> : <input id={expiryID} className="share-field" type="datetime-local" disabled={blocked} value={localTime(s.expiresAt)} max={s.target ? localTime(isoTime(Date.parse(s.target.created_at) + 30 * 86400000)) || undefined : undefined} onChange={(e) => model.change({ expiresAt: e.target.value ? isoTime(e.target.value) : "" })} />}
      <span className="share-label">{label("cap")}</span>
    </label>
    {model.requiresTransportAck() && <div className="share-stack share-box" data-sharing-http-warning>
      <p className="share-warning share-label" role="note">{transportWarning(s.preview?.transport_warning ?? s.transportWarning)}</p>
      <label htmlFor={transportID} className="share-selection"><input id={transportID} type="checkbox" checked={s.transportAcknowledged} disabled={blocked} onChange={(e) => model.acknowledgeTransport(e.target.checked)} /><span>{label("transport_ack")}</span></label>
    </div>}
    </>}
  </div>;
}
function FullPreviewDialog({ model, open, onClose, onSave }: { model: SharingModel; open: boolean; onClose: () => void; onSave: () => void }) {
  const s = model.state;
  const p = s.preview;
  const isAssistant = model.targetKind === "assistant";
  const previewEmpty = !!p && (p.can_create === false || p.reason === "empty_after_filter");
  const scrollRef = useRef<HTMLDivElement>(null);
  const initialScrolledIdRef = useRef<string | null>(null);
  const prependAnchorRef = useRef<{ height: number; top: number } | null>(null);

  const requestOlder = () => {
    const el = scrollRef.current;
    if (!p?.next_cursor || s.loadingOlderPreview || s.busy) return;
    if (el) prependAnchorRef.current = { height: el.scrollHeight, top: el.scrollTop };
    void model.morePreview();
  };

  useLayoutEffect(() => {
    if (!open || !p || previewEmpty) return;
    const el = scrollRef.current;
    if (!el) return;
    if (prependAnchorRef.current) {
      const anchor = prependAnchorRef.current;
      prependAnchorRef.current = null;
      const delta = el.scrollHeight - anchor.height;
      el.scrollTop = anchor.top + Math.max(0, delta);
      return;
    }
    if (initialScrolledIdRef.current !== p.preview_id) {
      initialScrolledIdRef.current = p.preview_id;
      el.scrollTop = el.scrollHeight;
    }
  }, [open, p?.preview_id, p?.messages.length, previewEmpty]);

  useEffect(() => {
    if (!open) {
      initialScrolledIdRef.current = null;
      prependAnchorRef.current = null;
    }
  }, [open]);

  const handleScroll = () => {
    const el = scrollRef.current;
    if (!el || !p?.next_cursor || s.loadingOlderPreview || s.busy) return;
    if (el.scrollTop <= 120) requestOlder();
  };

  if (!open || !p) return null;
  return <Dialog open onClose={onClose} title={label("preview_title")} width={ShareSize.sheet} footer={<div className="share-buttons">
    <Button onClick={onClose} disabled={s.busy}>{label("close_preview")}</Button>
    <Button tone="primary" disabled={!model.canSave()} onClick={onSave}>{label(s.stage === "create" ? "create" : "save")}</Button>
  </div>}>
    <div className="share-stack" data-sharing-preview>
      {p.automated_summary_warning && <p className="share-warning share-label" role="note" data-sharing-automated-warning>{label("automated_summary_warning")}</p>}
      {previewEmpty
        ? <EmptyAfterFilterNotice omittedCount={p.omitted_count} omissions={p.omissions} omissionCounts={p.omission_counts} />
        : <>
            <p className="share-label" data-sharing-preview-note>{label(isAssistant ? "assistant_warning" : "warning")}</p>
            <p className="share-label">{label("selected_now", { count: p.selected_count })} · {label("omitted", { count: p.omitted_count })}</p>
            <OmissionBreakdown omissions={p.omissions} counts={p.omission_counts} />
            <div ref={scrollRef} className="share-preview-scroll" data-sharing-preview-scroll onScroll={handleScroll}>
              {p.next_cursor && <div className="share-preview-top">
                {s.loadingOlderPreview
                  ? <span role="status" className="share-label">{label("loading_older")}</span>
                  : <Button disabled={s.busy} onClick={requestOlder}>{label("load_older")}</Button>}
              </div>}
              {p.messages.map((m) => <PlainMessage key={m.message_id} message={m} />)}
            </div>
          </>}
    </div>
  </Dialog>;
}
/** The hub's localized warning is plain text rendered escaped; a missing or oversized one falls back to the catalog. */
function transportWarning(text: string | null | undefined) { return text && text.length <= 1000 ? text : label("transport_warning"); }
const LOCAL_DT_RE = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,3}))?)?$/;
export function displayTime(iso: string) { return formatDate(iso, { dateStyle: "medium", timeStyle: "short" }) || "—"; }
export function isoTime(raw: string | number) {
  if (typeof raw === "number") { const d = new Date(raw); return Number.isFinite(d.getTime()) ? d.toISOString() : ""; }
  const s = raw.trim(); const m = LOCAL_DT_RE.exec(s);
  if (!m) return "";
  const y = Number(m[1]), mo = Number(m[2]), da = Number(m[3]), hh = Number(m[4]), mi = Number(m[5]), ss = Number(m[6] ?? "0");
  if (hh > 23 || mi > 59 || ss > 59) return "";
  const d = new Date(s);
  return Number.isFinite(d.getTime()) && d.getFullYear() === y && d.getMonth() + 1 === mo && d.getDate() === da ? d.toISOString() : "";
}
export function localTime(iso: string) {
  const d = new Date(iso);
  if (!Number.isFinite(d.getTime())) return "";
  const y = d.getFullYear();
  if (y < 0 || y > 9999) return "";
  const p = (n: number) => String(n).padStart(2, "0");
  return `${String(y).padStart(4, "0")}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}
export function formatTimeRange(first?: string | null, last?: string | null): string {
  const firstMs = first ? Date.parse(first) : Number.NaN;
  const lastMs = last ? Date.parse(last) : Number.NaN;
  if (!Number.isFinite(firstMs) && !Number.isFinite(lastMs)) return "";
  if (!Number.isFinite(lastMs) || !Number.isFinite(firstMs)) {
    return displayTime(Number.isFinite(firstMs) ? first! : last!);
  }
  const d1 = new Date(firstMs);
  const d2 = new Date(lastMs);
  const sameDay = d1.getFullYear() === d2.getFullYear() && d1.getMonth() === d2.getMonth() && d1.getDate() === d2.getDate();
  if (sameDay) {
    const start = formatDate(first!, { dateStyle: "medium", timeStyle: "short" });
    const end = formatDate(last!, { timeStyle: "short" });
    if (!start || !end || start.endsWith(end)) return start || end;
    return label("time_range", { from: start, to: end });
  }
  const start = formatDate(first!, { dateStyle: "medium" });
  const end = formatDate(last!, { dateStyle: "medium" });
  if (!start || !end || start === end) return start || end;
  return label("time_range", { from: start, to: end });
}
function compactSnippet(text: string): string {
  return text
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/^\s{0,3}(?:#{1,6}\s+|>\s*|[-*+]\s+|\d+\.\s+)/gm, "")
    .replace(/[*_`~]/g, "")
    .replace(/\s+/g, " ")
    .trim();
}
function CatalogSelection({ model }: { model: SharingModel }) {
  const s = model.state, c = s.catalog;
  const selection = s.selection; const group = useId();
  if (!c) return null;
  if (!c.can_share) {
    if (c.reason === "empty_after_filter") {
      return <EmptyAfterFilterNotice omittedCount={c.omitted_messages ?? 0} omissions={c.omissions} omissionCounts={c.omission_counts} />;
    }
    if (model.targetKind !== "assistant" && c.reason === "ownership_unbound" && c.can_claim) {
      return <CandidateClaimPanel model={model} />;
    }
    return isGuidanceCode(c.reason)
      ? <OwnershipGuidance code={c.reason} action={<Button disabled={s.busy} onClick={() => void model.refreshCatalog()}>{label("refresh")}</Button>} />
      : <p className="share-label">{sharingError(c.reason || "unavailable")}</p>;
  }
  const modes: Selection["mode"][] = ["all", "from", "individual"];
  const pick = (mode: Selection["mode"]): Selection => mode === "all" ? { mode } : mode === "from" ? { mode, from_message_id: "" } : { mode, message_ids: [] };
  const range = formatTimeRange(c.first_message_at, c.last_message_at);
  const recent = (c.recent_messages?.length ? c.recent_messages : c.messages).slice(-3);
  const totalCount = c.total_messages ?? c.messages.length;
  const omittedCount = c.omitted_messages ?? 0;
  return <section className="share-stack">
    {c.automated_summary_warning && <p className="share-warning share-label" role="note" data-sharing-automated-warning>{label("automated_summary_warning")}</p>}
    <h3>{label("selection")}</h3>
    <div className="share-row" role="radiogroup" aria-label={label("selection")}>{modes.map((mode) => <label key={mode} className="share-choice"><input type="radio" name={group} checked={selection.mode === mode} disabled={s.busy} onChange={() => model.change({ selection: pick(mode) })} />{label(mode)}</label>)}</div>
    <div className="share-summary-card" data-sharing-summary>
      <div className="share-summary-meta">
        <span className="share-summary-count" data-sharing-selected={selection.mode === "all" ? "" : undefined}>{label("summary_messages", { count: totalCount })}</span>
        {range && <span data-sharing-time-range>· {range}</span>}
        {omittedCount > 0 && <span>· {label("omitted", { count: omittedCount })}</span>}
      </div>
      {selectedCount(c, selection) !== null && selection.mode !== "all" && <p className="share-label" role="status" data-sharing-selected>{label("selected_now", { count: selectedCount(c, selection)! })}</p>}
      <OmissionBreakdown omissions={c.omissions} counts={c.omission_counts} />
      {!c.complete && <p className="share-warning share-label">{label("coverage")}</p>}
      {selection.mode === "all" && recent.length > 0 && <div className="share-recent-list" data-sharing-recent>
        <span className="share-label">{label("recent_heading")}</span>
        {recent.map((m) => <div key={m.message_id} className="share-recent-item">
          <span className="share-recent-text"><span className="share-recent-role">{t(m.role === "user" ? "public-share.user" : "public-share.assistant")}</span> {compactSnippet(m.text)}</span>
        </div>)}
      </div>}
    </div>
    {selection.mode !== "all" && <MessagePickerList
      dataAttr="data-sharing-picker"
      hasMore={!!c.next_cursor}
      loadingMore={s.loadingMoreCatalog}
      disabled={s.busy}
      onLoadMore={() => void model.moreCatalog()}
    >
      {c.messages.map((m) => <SingleLineMessageChoice
        key={m.message_id}
        message={m}
        type={selection.mode === "from" ? "radio" : "checkbox"}
        name={group + "message"}
        checked={selection.mode === "from" ? selection.from_message_id === m.message_id : selection.message_ids.includes(m.message_id)}
        disabled={s.busy || !m.selectable || selection.mode === "individual" && selection.message_ids.length >= 1000 && !selection.message_ids.includes(m.message_id)}
        onChange={() => model.change({ selection: selection.mode === "from" ? { mode: "from", from_message_id: m.message_id } : { mode: "individual", message_ids: selection.mode === "individual" && selection.message_ids.includes(m.message_id) ? selection.message_ids.filter((id) => id !== m.message_id) : [...(selection.mode === "individual" ? selection.message_ids : []), m.message_id] } })}
      />)}
    </MessagePickerList>}
  </section>;
}
const omissionReasons = new Set(["unknown_provenance", "unfinished_turn", "unassociated_execution", "component_incomplete", "component_limit", "unsupported_content", "context_snapshot", "forwarded_content", "relayed_turn", "tool_output", "unattended_turn", "compaction_summary", "card_or_approval", "delegation_brief", "incomplete_or_unclosed"]);
function omissionReason(code: string) { return label(omissionReasons.has(code) ? `omission_${code}` : "omission_other"); }
/** How many messages the selection covers. "From" counts against the complete catalog, whose pages arrive oldest first. */
export function selectedCount(c: { total_messages?: number; messages: { message_id: string }[] }, selection: Selection): number | null {
  if (selection.mode === "all") return c.total_messages ?? c.messages.length;
  if (selection.mode === "individual") return selection.message_ids.length;
  const at = c.messages.findIndex((m) => m.message_id === selection.from_message_id);
  return at < 0 || c.total_messages === undefined ? null : c.total_messages - at;
}
function CandidateClaimPanel({ model }: { model: SharingModel }) {
  const s = model.state;
  return (
    <section className="share-stack share-box" data-sharing-claim>
      <h3>{label("claim_title")}</h3>
      <p className="share-label share-text">{label("claim_intro")}</p>
      <div className="share-buttons">
        <Button tone="primary" disabled={s.busy} onClick={() => void model.claim()}>
          {label("claim_confirm")}
        </Button>
      </div>
    </section>
  );
}
function MessagePickerList({ dataAttr, hasMore, loadingMore, disabled, onLoadMore, children }: { dataAttr: "data-sharing-picker" | "data-sharing-sealed-picker"; hasMore: boolean; loadingMore: boolean; disabled: boolean; onLoadMore: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null);
  const handleScroll = () => {
    const el = ref.current;
    if (!el || !hasMore || loadingMore || disabled) return;
    if (el.scrollHeight - el.scrollTop - el.clientHeight <= 80) onLoadMore();
  };
  const props = dataAttr === "data-sharing-picker" ? { "data-sharing-picker": "" } : { "data-sharing-sealed-picker": "" };
  return <div ref={ref} className="share-picker-list" onScroll={handleScroll} {...props}>
    {children}
    {hasMore && <div className="share-picker-more">
      {loadingMore
        ? <span role="status" className="share-label">{t("common.loading")}</span>
        : <Button disabled={disabled} onClick={onLoadMore}>{label("older")}</Button>}
    </div>}
  </div>;
}
function SingleLineMessageChoice({ message, type, name, checked, disabled, onChange }: { message: PublicMessage; type: "radio" | "checkbox"; name?: string; checked: boolean; disabled: boolean; onChange: () => void }) {
  const id = useId();
  const roleLabel = t(message.role === "user" ? "public-share.user" : "public-share.assistant");
  return <label htmlFor={id} className="share-picker-row">
    <input id={id} type={type} name={name} checked={checked} disabled={disabled} onChange={onChange} />
    <span className="share-picker-role">{roleLabel}</span>
    <span className="share-picker-text">{compactSnippet(message.text)}</span>
  </label>;
}
export function PlainMessage({ message: m }: { message: PublicMessage }) {
  return <article><div className="share-label">{t(m.role === "user" ? "public-share.user" : "public-share.assistant")}</div><div className="share-markdown"><MarkdownOnDemand text={m.text} small sharePreview /></div>
    {!!m.execution?.length && <Disclosure className="share-work" panelClassName="flex flex-col gap-2">{m.execution.map((item, index) => <div className="share-box" key={index}>{item.kind === "tool" ? <><strong>{item.name}</strong><p>{label("arguments")}</p><pre>{item.arguments}</pre><p>{label("results")}</p>{item.results.map((r, i) => <pre key={i}>{r.text}</pre>)}</> : <>{item.kind === "agent" && <strong>{label("agent_work")}</strong>}<div className="share-markdown"><MarkdownOnDemand text={item.text} small sharePreview /></div></>}</div>)}</Disclosure>}
  </article>;
}
