import { describe, expect, it } from "vitest";
import { outboundApprovalAllowed, outboundBodyReview } from "./outbound-body";
import type { Interaction } from "./types";

const base: Interaction = {
  id: "ix", machine_id: "m", session_id: "s", kind: "permission", tool_name: "message_send",
};

describe("outboundBodyReview", () => {
  it("shows a complete body and allows it", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "first\n\nlast ZEBRA" } });
    expect(r?.blocked).toBe(false);
    expect(r?.body).toContain("last ZEBRA");
    expect(outboundApprovalAllowed({ ...base, message_preview: { body: "ok" } })).toBe(true);
  });

  it("blocks a truncated preview without an editable draft, even with attachments", () => {
    const ix: Interaction = { ...base, message_preview: { body: "prefix", truncated: true, attachments: ["a.pdf"] } };
    const r = outboundBodyReview(ix);
    expect(r?.blocked).toBe(true);
    expect(r?.reasonKey).toBe("approval-action.message_preview_truncated");
    expect(outboundApprovalAllowed(ix)).toBe(false);
  });

  it("blocks truncation without an original rune count", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "prefix", truncated: true } });
    expect(r?.blocked).toBe(true);
  });

  it("allows a complete attachment-only preview and lists every name", () => {
    const r = outboundBodyReview({ ...base, message_preview: { attachments: ["a.pdf", "b.xlsx"] } });
    expect(r?.blocked).toBe(false);
    expect(r?.textless).toBe(true);
    expect(r?.attachments).toEqual(["a.pdf", "b.xlsx"]);
  });

  it("allows a complete subject-only preview", () => {
    const r = outboundBodyReview({ ...base, message_preview: { subject: "Weekly", body: "" } });
    expect(r?.blocked).toBe(false);
    expect(r?.subject).toBe("Weekly");
    expect(r?.textless).toBe(true);
  });

  it("blocks a complete preview with no body, subject, attachments or draft", () => {
    const r = outboundBodyReview({ ...base, message_preview: { body: "   " } });
    expect(r?.blocked).toBe(true);
    expect(r?.reasonKey).toBe("approval-action.message_preview_missing");
  });

  it("treats a complete editable draft as the trusted full text even if the preview was cut", () => {
    const ix: Interaction = { ...base, editable_text: "full draft", message_preview: { body: "cut", truncated: true } };
    expect(outboundBodyReview(ix)?.blocked).toBe(false);
    expect(outboundApprovalAllowed(ix)).toBe(true);
  });

  it("does not gate preview-less outward cards, decision_class alone, or ordinary cards", () => {
    expect(outboundBodyReview({ ...base, outward_write: true })).toBeNull();
    expect(outboundBodyReview({ ...base, decision_class: "outward" })).toBeNull();
    expect(outboundBodyReview(base)).toBeNull();
    expect(outboundApprovalAllowed({ ...base, decision_class: "outward" })).toBe(true);
  });
});
