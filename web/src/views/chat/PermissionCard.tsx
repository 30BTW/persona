// Tool approval is not part of the chat's first screen: load the complete card with the first permission interaction,
// as CommandScreenCard does. Its optional question editor is a further chunk loaded only when that action opens.
import { Suspense, useEffect, useId, useMemo, useRef, useState, type MouseEvent } from "react";
import { formatList, t } from "../../i18n";
import { useApprovalReview } from "./ApprovalReview";
import { approvalAction, approvalCommand } from "../../lib/approval-action";
import { alwaysScope, offersAlways } from "../../lib/always-scope";
import { gatedCommandRiskLabel } from "../../lib/inbox";
import { lazyPage } from "../../lib/lazy-page";
import { ownerApprovalAttempt, replyOwnerApproval } from "../../lib/owner-approval";
import { cardToolName } from "../../lib/turns";
import type { Interaction } from "../../lib/types";
import { Button, cx, Kbd, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { isCommandInput, permissionDetail, permissionReason, summaryExtra } from "../../lib/tool-detail";
import { DIFF_TOOLS, DiffBlocks, diffStats, editDiffs, lineDiff } from "./ActionRow";
import { useChatCardTapGuard } from "./card-tap-guard";
import { useDecisionEditor } from "./decision-card";
import { CommandInputCard } from "./CommandInputCard";
import { RowConfirm } from "../settings/SettingsParts";
import { Card, CODE_BOX, permissionFrom, resolve, useCardKeys } from "./Interactions";
import { useOutboundToneAdapt } from "./outbound-sender";
import { usePermissionSender } from "./permission-sender";
import { usePermissionText } from "./permission-text";
import { useApprovalExplanation } from "./approval-explanation";

const ApprovalQuestion = lazyPage(() => import("./ApprovalQuestion").then((m) => m.ApprovalQuestion));

/** A permission card: a command waiting for a line (#14527) has a card of its own, in this chunk so the chat's first
 *  screen carries none of it; any other is a tool approval. */
export function PermissionCard({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  return isCommandInput(ix) ? <CommandInputCard ix={ix} /> : <ToolPermissionCard ix={ix} sourceLabel={sourceLabel} sourceHref={sourceHref} onOpenSource={onOpenSource} />;
}

/** Where the "which subagent asks" line leads: with `sourceHref` it is a link; `onOpenSource` takes a plain click or
 *  Enter in the page instead of a navigation. Without `sourceHref` the line stays plain text. */
type SourceLink = { sourceLabel?: string; sourceHref?: string; onOpenSource?: () => void };

function ToolPermissionCard({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  const [busy, setBusy] = useState<"allow" | "always" | "deny" | "deny-inline" | "dismiss" | null>(null);
  const [replyBusy, setReplyBusy] = useState(false);
  const question = useDecisionEditor(ix.created_at ?? "");
  const questionOpen = Boolean(ix.can_clarify && question.value.open);
  const closeQuestion = () => question.change();
  const sending = useRef(false);
  const replyAttempt = useRef<{ target: string; id: string } | null>(null);
  const anyBusy = busy !== null || replyBusy;
  const sender = usePermissionSender(ix, { busy: anyBusy });
  const review = useApprovalReview(ix, sender.reviewToken);
  const action = approvalAction(ix);
  const impactLine = action.impact;
  const confirming = review.choice !== null;
  const go = async (body: Record<string, unknown>, kind: "allow" | "always" | "deny" | "deny-inline" | "dismiss") => {
    if (sending.current) return;
    sending.current = true;
    setBusy(kind);
    try {
      await resolve(ix, body);
    } finally {
      sending.current = false;
      setBusy(null);
    }
  };
  const editable = usePermissionText(ix, {
    reviewing: confirming,
    busy: anyBusy,
    denying: busy === "deny-inline",
    onDeny: (body) => void go(body, "deny-inline"),
  });
  const tone = useOutboundToneAdapt(sender.selection, {
    scopeKey: sender.scopeKey,
    enabled: ix.editable_text !== undefined,
    text: editable.text,
    onApplyText: editable.applyText,
    manager: ix.manager,
    disabled: anyBusy || confirming,
  });
  const canAllow = editable.canAllow && sender.canAllow && !tone.converting;
  const { cancel: cancelReview } = review;
  useEffect(() => {
    if (confirming && !canAllow) cancelReview();
  }, [confirming, canAllow, cancelReview]);
  const allowResolution = () => {
    if (!canAllow) return null;
    const body = editable.allow();
    const senderBody = sender.payload();
    if (!body || !senderBody) return null;
    return { ...body, ...senderBody };
  };
  const replyPhrase = ix.owner_proposal ? ix.owner_approval_phrases?.[0] : undefined;
  const canReply = Boolean(replyPhrase) && canAllow && (!sender.hasOptions || sender.selectedKey === ix.default_sender);
  const reply = async () => {
    if (!replyPhrase || !canReply || sending.current) return;
    sending.current = true;
    setReplyBusy(true);
    try {
      const attempt = ownerApprovalAttempt(ix, replyAttempt.current);
      replyAttempt.current = attempt;
      const error = await replyOwnerApproval(ix, replyPhrase, attempt.id);
      if (error) toast(error, "error");
      else replyAttempt.current = null;
    } finally {
      sending.current = false;
      setReplyBusy(false);
    }
  };
  const approve = (asReply = false) => {
    if (anyBusy || sending.current || (asReply ? !canReply : !canAllow)) return;
    if (review.request(asReply ? "reply" : "allow")) return;
    if (asReply) {
      void reply();
      return;
    }
    const body = allowResolution();
    if (!body) return;
    void go(body, "allow");
  };
  const allowAlways = () => {
    if (anyBusy || sending.current || !canAllow || editable.changed || sender.hasOptions) return;
    if (review.request("allow")) return;
    void go({ allow: true, always: true }, "always");
  };
  const confirm = () => {
    if (!confirming || anyBusy || sending.current || !canAllow) return;
    const choice = review.choice;
    review.cancel();
    if (choice === "reply") {
      if (!canReply) return;
      void reply();
      return;
    }
    const body = allowResolution();
    if (!body) return;
    void go(body, "allow");
  };
  // Enter allows (the Allow button), except while the independent question
  // editor is open, text/deny editing is active, or allowing is disabled. Deny is never a card-level key away.
  const keys = useCardKeys({
    enter: () => {
      if (confirming || anyBusy || sending.current || questionOpen || editable.composing || tone.converting || !canAllow) return false;
      approve();
    },
  });
  // Opening confirmation is deliberate. Keep the guard for the incoming request, so its first confirmation tap lands.
  const tapGuard = useChatCardTapGuard(ix);
  const gated = ix.gated_command;
  const title = action.verbs[0] === "unknown" && !ix.tool_input && !gated
    ? t("chat-interactions.permission_title", { tool: cardToolName(ix) })
    : t("approval-action.sentence", { actions: formatList(action.verbs.map(verb => t(`approval-action.action_${verb}`))) });
  const subtitleParts = [impactLine === "local_read" || impactLine === "local_change"
    ? t(`approval-action.${impactLine}`) : t(`approval-impact.${impactLine}`)];
  if (gated?.risk === "unknown" && impactLine !== "unknown") subtitleParts.push(t("chat-interactions.gated_script_unknown"));
  if (gated?.local_files) subtitleParts.push(t("chat-interactions.gated_local_files"));
  const dotTone = impactLine === "local_read" || impactLine === "local_change" && !review.impact ? "needs" : "warm";
  return (
    <Card
      compact
      dotTone={dotTone}
      kicker={t("chat-interactions.permission_kicker")}
      title={title}
      subtitle={subtitleParts.join(" · ")}
      subtitleRole="status"
      previewWhenTitleHidden={gated?.script}
      cardKeys={keys}
      tapGuard={tapGuard}
      onDismiss={ix.no_hand_back ? undefined : () => void go({ dismiss: true }, "dismiss")}
      busy={anyBusy}
      footer={
        <>
          {!confirming && ix.can_clarify && (
            <Button
              tone="quiet"
              disabled={anyBusy || question.value.sending}
              aria-expanded={questionOpen}
              onClick={() => questionOpen ? closeQuestion() : question.change({ ...question.value, open: true })}
              className="-ml-2 rounded-control px-2 text-ink-3 enabled:hover:text-ink"
            >
              {t("chat-interactions.have_question")}
            </Button>
          )}
          <span className="ml-auto flex flex-wrap items-center justify-end gap-2">
            <Button
              tone={editable.hasDenyNote ? (editable.denyOpen ? "secondary" : "primary") : "secondary"}
              busy={busy === "deny"}
              disabled={anyBusy}
              onClick={() => void go(editable.deny(), "deny")}
              className={cx("rounded-control", !editable.hasDenyNote && "bg-transparent text-ink-2 enabled:hover:bg-danger-wash enabled:hover:text-red")}
            >
              {t("chat-interactions.deny")}
            </Button>
            <RowConfirm open={confirming && canAllow} onCancel={review.cancel} onConfirm={confirm} alignEnd
              confirm={t("approval-impact.confirm")} busy={anyBusy} trigger={<span className="flex flex-wrap items-center justify-end gap-2">
              {/* Only where an Always is kept (offersAlways): never on the manager's own cards or sender-option cards. */}
              {!review.impact && !sender.hasOptions && offersAlways(ix) && !editable.changed && (
                <Button tone="secondary" busy={busy === "always"} disabled={anyBusy || !canAllow} onClick={allowAlways} className="rounded-control">
                  {t("chat-interactions.always_allow")}
                </Button>
              )}
              {replyPhrase && (
                <Button tone="secondary" busy={replyBusy} disabled={anyBusy || !canReply} onClick={() => approve(true)} className="rounded-control">
                  {t("chat-interactions.owner_reply", { phrase: replyPhrase })}
                </Button>
              )}
              <Button tone={editable.hasDenyNote ? "secondary" : "primary"} busy={busy === "allow"} disabled={anyBusy || !canAllow} onClick={() => approve()} className="rounded-control">
                {t("chat-interactions.allow")}
                {keys.focused && !questionOpen && !editable.composing && canAllow && <Kbd>Enter</Kbd>}
              </Button>
            </span>} />
          </span>
        </>
      }
    >
      <PermissionBody ix={ix} complex={action.complex} sourceLabel={sourceLabel} sourceHref={sourceHref} onOpenSource={onOpenSource} />
      {sender.renderPicker(tone)}
      {editable.editor}
      {questionOpen && <Suspense fallback={null}><ApprovalQuestion ix={ix} busy={anyBusy} onClose={closeQuestion} editor={question} /></Suspense>}
      {!review.impact && !sender.hasOptions && alwaysScope(ix) && <p className="mt-2 text-label leading-relaxed text-ink-3">{alwaysScope(ix)}</p>}
    </Card>
  );
}

const SETTINGS_DIFF_MIN_CHARS = 80;

interface SettingsTextChange {
  setting: string;
  before: string;
  after: string;
  note?: string;
  truncated: boolean;
}

/** Extract a non-sensitive long or multi-line persona_settings change for line-level diff preview and full-text
 *  expansion. Short single-line settings stay compact on the hub's summary; redacted or secret-field cards never
 *  render plaintext diffs. */
function settingsTextChange(ix: Interaction): SettingsTextChange | null {
  if (ix.tool_name !== "persona_settings") return null;
  if (ix.fields?.some((f) => f.secret)) return null;
  const input = ix.tool_input;
  if (!input || typeof input !== "object" || input.redacted === true) return null;
  if (typeof input.before !== "string" || typeof input.after !== "string") return null;
  const { before, after } = input;
  const longOrMultiline =
    before.includes("\n") || after.includes("\n") || before.length > SETTINGS_DIFF_MIN_CHARS || after.length > SETTINGS_DIFF_MIN_CHARS;
  if (!longOrMultiline) return null;
  const setting =
    typeof input.setting === "string" && input.setting.trim()
      ? input.setting.trim()
      : typeof input.key === "string"
        ? input.key.trim()
        : "";
  const note = typeof input.note === "string" && input.note.trim() ? input.note.trim() : undefined;
  return { setting, before, after, note, truncated: input.truncated === true };
}

/** The card's source and original evidence. */
export function PermissionBody({ ix, sourceLabel, sourceHref, onOpenSource, complex = approvalAction(ix).complex }: { ix: Interaction; complex?: boolean } & SourceLink) {
  // a subagent's call (Claude Code sends its parent's session with agent_id and agent_type): say which one asks
  // (#4376); the main session's own cards (agent_type alone, as `claude --agent x` sets it, or "main") say nothing
  const from = sourceLabel ?? permissionFrom(ix);
  // a plain left click or a keyboard Enter goes to onOpenSource; modifier and middle clicks, and a link with no
  // callback, keep the browser's own navigation (new tab, new window, copy link)
  const openSource = (e: MouseEvent<HTMLAnchorElement>) => {
    if (!onOpenSource || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    onOpenSource();
  };
  return (
    <div className="flex flex-col gap-2">
      {from &&
        (sourceHref ? (
          <p data-permission-from title={from} className="flex min-w-0 text-label leading-snug text-ink-3">
            <a
              href={sourceHref}
              onClick={openSource}
              className="relative -my-4 flex w-full min-w-0 items-center rounded-sm py-4 underline underline-offset-2 transition-colors hover:text-ink focus-visible:text-ink focus-visible:outline-2 focus-visible:outline-offset-2"
            >
              <span className="truncate">{from}</span>
            </a>
          </p>
        ) : (
          <p data-permission-from title={from} className="truncate text-[12px] leading-snug text-ink-3">{from}</p>
        ))}
      {ix.gated_command || (ix.tool_name !== "persona_settings" && ix.tool_input && Object.keys(ix.tool_input).length > 0)
        ? <ApprovalDetails ix={ix} complex={complex} />
        : <ToolPermissionDetails ix={ix} />}
    </div>
  );
}

function ApprovalDetails({ ix, complex }: { ix: Interaction; complex: boolean }) {
  const [open, setOpen] = useState(false);
  const detailsID = useId();
  const disclosure = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (open) disclosure.current?.scrollIntoView?.({ block: "nearest" });
  }, [open]);
  const explanation = useApprovalExplanation(ix, complex);
  const gated = ix.gated_command;
  const command = approvalCommand(ix);
  const input = ix.tool_input ?? {};
  const commandKey = typeof command === "string" ? (input.command === command ? "command" : "cmd") : undefined;
  const parameters = commandKey ? Object.fromEntries(Object.entries(input).filter(([key]) => key !== commandKey)) : input;
  const diffs = open && DIFF_TOOLS.has(ix.tool_name ?? "")
    ? editDiffs({ id: ix.id, seq: 0, role: "assistant", kind: "tool_use", tool_name: ix.tool_name, tool_input: input })
    : null;
  const reason = permissionReason(ix.agent, ix.reason);
  // Extensions can supply the recipient and message in the hub's summary, while their raw arguments carry IDs.
  const context = !gated && !command && !permissionDetail(ix.tool_name, input) ? ix.summary : undefined;
  return (
    <>
      {context && (ix.format === "markdown" ? <Markdown text={context} small compact /> : <pre className={CODE_BOX}>{context}</pre>)}
      <div ref={disclosure} className="min-w-0 scroll-mb-12 rounded-control bg-inset shadow-hairline">
        <div className="flex flex-wrap items-center justify-between gap-x-2 px-3 text-label">
          {gated && <span data-gated-risk={gated.risk} className="text-ink-2">{gatedCommandRiskLabel(gated.risk)}</span>}
          <button type="button" aria-controls={detailsID} aria-expanded={open} onClick={() => setOpen(value => !value)}
            className="touch-hit flex items-center gap-1 rounded-control text-label text-ink-3 hover:text-ink">
            <Icon name="chevron" size={12} className={cx(open && "rotate-180")} />
            {t(open ? "approval-action.hide_details" : "approval-action.show_details")}
          </button>
        </div>
        <div id={detailsID} hidden={!open} className="max-h-48 overflow-auto px-3 pb-2"
          style={complex ? { blockSize: "12rem" } : undefined} data-approval-details>
          {open && <>
            <div aria-live="polite">
              {explanation && <div className="mb-2 text-label text-ink-2" data-approval-explanation>
                <p className="font-medium">{t("approval-action.ai_label")}</p>
                <p className="break-words">{explanation}</p>
              </div>}
            </div>
            {ix.tool_name && <p className="mb-1 break-words text-label text-ink-3">{ix.tool_name}</p>}
            {gated?.references?.length && (gated.script || !command) ? (
              <p className="mb-1 break-words text-label text-ink-3">{gated.references.join(" · ")}</p>
            ) : null}
            {typeof command === "string" && <pre className={CODE_BOX} data-gated-command={gated ? "" : undefined} data-approval-command>{command}</pre>}
            {diffs && diffs.length > 0 && <div className="flex flex-col gap-2"><DiffBlocks diffs={diffs} /></div>}
            {Object.keys(parameters).length > 0 && <div className="mt-2">
              <p className="mb-1 text-submeta text-ink-3">{t("chat-interactions.gated_parameters")}</p>
              <pre className={CODE_BOX} data-approval-parameters>{JSON.stringify(parameters, null, 2)}</pre>
            </div>}
            {reason && <p className="mt-2 whitespace-pre-wrap text-label text-ink-2">{reason}</p>}
            {ix.summary && !context && ix.summary !== command && (!gated || !gated.script && gated.risk !== "unknown") && (
              <p className="mt-2 whitespace-pre-wrap text-label text-ink-2" data-gated-trusted-summary={gated ? "" : undefined}>{ix.summary}</p>
            )}
          </>}
        </div>
      </div>
    </>
  );
}

/** Regular tools keep their field-by-field preview and their raw parameter disclosure. */
function ToolPermissionDetails({ ix }: { ix: Interaction }) {
  const input = ix.tool_input ?? {};
  const hasInput = Object.keys(input).length > 0;
  const detail = permissionDetail(ix.tool_name, input);
  const settingsChange = settingsTextChange(ix);
  const settingsDiffs = useMemo(
    () => (settingsChange ? [lineDiff(settingsChange.before, settingsChange.after)] : null),
    [settingsChange?.before, settingsChange?.after],
  );
  const settingsStats = useMemo(() => (settingsDiffs ? diffStats(settingsDiffs) : null), [settingsDiffs]);
  const reason = permissionReason(ix.agent, ix.reason);
  const extra = detail ? summaryExtra(ix.summary, detail.fields) : "";
  const extraShown = extra && extra !== detail?.note && extra !== reason && !detail?.fields.some((f) => f.value === extra);
  const lead = detail || settingsChange ? undefined : ix.summary?.trim();
  const hasPreview = Boolean(detail || settingsChange || lead);
  const [showFull, setShowFull] = useState(false);
  const [showInput, setShowInput] = useState(!hasPreview);
  return (
    <>
      {reason && <p className="text-[13px] leading-relaxed whitespace-pre-wrap text-ink-2">{reason}</p>}
      {detail?.note && <p className="text-[13px] leading-relaxed whitespace-pre-wrap text-ink">{detail.note}</p>}
      {detail?.fields.map((f) => (
        <div key={f.label}>
          <div className="mb-1 text-[11px] font-medium text-ink-3">{t(`chat-interactions.field_${f.label}`)}</div>
          <pre className={CODE_BOX}>{f.value}</pre>
        </div>
      ))}
      {settingsChange && settingsDiffs && (
        <div className="flex flex-col gap-2" data-settings-change>
          {(settingsChange.setting || (settingsStats && (settingsStats.add > 0 || settingsStats.del > 0))) && (
            <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5" data-settings-diff-header>
              {settingsChange.setting && <span className="min-w-0 text-xs font-medium text-ink">{settingsChange.setting}</span>}
              {settingsStats && (settingsStats.add > 0 || settingsStats.del > 0) && (
                <span className="flex items-center gap-1.5 font-mono text-xs tabular-nums">
                  {settingsStats.add > 0 && <span className="text-diff-add-fg">+{settingsStats.add}</span>}
                  {settingsStats.del > 0 && <span className="text-diff-del-fg">−{settingsStats.del}</span>}
                </span>
              )}
            </div>
          )}
          {settingsChange.note && <p className="text-xs leading-relaxed whitespace-pre-wrap text-ink-2">{settingsChange.note}</p>}
          <div>
            <div className="mb-1 text-submeta font-medium text-ink-3">{t("chat-interactions.field_changes")}</div>
            <div className="flex max-h-56 flex-col gap-2 overflow-auto" data-settings-diff>
              <DiffBlocks diffs={settingsDiffs} wrap />
            </div>
          </div>
          {settingsChange.truncated && <p className="text-submeta text-ink-3">{t("chat-interactions.diff_truncated")}</p>}
          <button
            type="button"
            data-settings-full-toggle
            aria-expanded={showFull}
            onClick={() => setShowFull((v) => !v)}
            className="touch-hit flex items-center gap-1 self-start text-xs whitespace-nowrap text-ink-3 transition-colors hover:text-ink"
          >
            <Icon name="chevron" size={11} stroke={2.4} style={{ transform: showFull ? "none" : "rotate(-90deg)", transition: "transform 150ms" }} />
            {t(showFull ? "chat-interactions.hide_full_change" : "chat-interactions.show_full_change")}
          </button>
          {showFull && (
            <div className="flex flex-col gap-2" data-settings-full-change>
              <div>
                <div className="mb-1 text-submeta font-medium text-ink-3">{t("chat-interactions.field_before")}</div>
                <pre className={CODE_BOX} data-settings-full-before>{settingsChange.before || t("chat-interactions.empty_value")}</pre>
              </div>
              <div>
                <div className="mb-1 text-submeta font-medium text-ink-3">{t("chat-interactions.field_after")}</div>
                <pre className={CODE_BOX} data-settings-full-after>{settingsChange.after || t("chat-interactions.empty_value")}</pre>
              </div>
            </div>
          )}
        </div>
      )}
      {extraShown && <p className="text-[12.5px] leading-relaxed whitespace-pre-wrap text-ink-2">{extra}</p>}
      {lead && (ix.format === "markdown" ? <Markdown text={lead} small compact /> : <pre className={CODE_BOX}>{lead}</pre>)}
      {hasInput && hasPreview && (
        <button type="button" aria-expanded={showInput} onClick={() => setShowInput((v) => !v)} className="touch-hit flex items-center gap-1 self-start text-[11.5px] whitespace-nowrap text-ink-3 transition-colors hover:text-ink">
          <Icon name="chevron" size={11} stroke={2.4} style={{ transform: showInput ? "none" : "rotate(-90deg)", transition: "transform 150ms" }} />
          {t(showInput ? "chat-interactions.hide_input" : "chat-interactions.show_input")}
        </button>
      )}
      {showInput && <pre className={CODE_BOX}>{JSON.stringify(input, null, 2)}</pre>}
    </>
  );
}
