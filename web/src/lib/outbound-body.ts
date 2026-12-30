import type { Interaction } from "./types";

/**
 * One body-completeness judgment for an outward message approval card, shared by the preview rendering and every
 * Allow entry point (button, Enter, confirmation, owner reply). The server `summary` is never treated as the body.
 *
 * A truncated preview without a complete editable draft blocks Allow even when attachments exist. A complete
 * preview with no text but a subject and/or attachments shows them and can be allowed. A complete preview with no
 * body, subject, attachments or editable draft is a missing body and blocks Allow. A card without a preview and
 * without an editable draft (non-text sends, unparseable commands) keeps its existing behavior.
 */
export interface OutboundBodyReview {
  /** Canonical preview body; null when the preview has no non-blank text. */
  body: string | null;
  subject: string | null;
  attachments: string[];
  truncated: boolean;
  /** A non-blank server-frozen editable draft exists and is the text that will be submitted. */
  hasEditableDraft: boolean;
  /** Complete preview without text; the subject and/or attachments are the content. */
  textless: boolean;
  blocked: boolean;
  /** i18n key of the blocking reason (`approval-action.*`); null when Allow is available. */
  reasonKey: string | null;
}

function trimmed(value: string | undefined | null): string | null {
  const text = value?.trim();
  return text ? text : null;
}

export function outboundBodyReview(ix: Interaction): OutboundBodyReview | null {
  const preview = ix.message_preview;
  const hasEditableDraft = trimmed(ix.editable_text) !== null;
  if (!preview && !hasEditableDraft) return null;

  const body = trimmed(preview?.body) === null ? null : preview?.body ?? null;
  const subject = trimmed(preview?.subject);
  const attachments = (preview?.attachments ?? [])
    .map((name) => name?.trim() ?? "")
    .filter((name) => name.length > 0);
  const truncated = preview?.truncated === true || Boolean(trimmed(preview?.truncation_reason));

  if (truncated && !hasEditableDraft) {
    return {
      body,
      subject,
      attachments,
      truncated: true,
      hasEditableDraft,
      textless: false,
      blocked: true,
      reasonKey: "approval-action.message_preview_truncated",
    };
  }

  if (!truncated && body === null && subject === null && attachments.length === 0 && !hasEditableDraft) {
    return {
      body: null,
      subject: null,
      attachments: [],
      truncated: false,
      hasEditableDraft,
      textless: false,
      blocked: true,
      reasonKey: "approval-action.message_preview_missing",
    };
  }

  const textless = !truncated && body === null && !hasEditableDraft && (subject !== null || attachments.length > 0);
  return {
    body,
    subject,
    attachments,
    truncated,
    hasEditableDraft,
    textless,
    blocked: false,
    reasonKey: null,
  };
}

/** True for an allow-shaped resolution only when the outbound body is complete. Deny and clarification pass. */
export function outboundApprovalAllowed(ix: Interaction): boolean {
  return outboundBodyReview(ix)?.blocked !== true;
}
