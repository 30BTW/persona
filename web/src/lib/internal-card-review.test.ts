import { describe, expect, it } from "vitest";
import { parseInternalCardReview } from "./internal-card-review";

describe("parseInternalCardReview", () => {
  it("detects canonical zh-Hans, en, and ja internal card-review prompts", () => {
    expect(parseInternalCardReview({ text: "请审核这张内部卡片（agent_question）。interaction_id=ix_1" })).toEqual({ source: "agent_question" });
    expect(parseInternalCardReview({ text: "@Persona 请审核这张内部卡片（confirm_outbound）。" })).toEqual({ source: "confirm_outbound" });
    expect(parseInternalCardReview({ text: "Non-owner card (agent_question) routed to you for a decision." })).toEqual({ source: "agent_question" });
    expect(parseInternalCardReview({ text: "Card (agent_question) routed to you for a decision." })).toEqual({ source: "agent_question" });
    expect(parseInternalCardReview({ text: "この内部カード（agent_question）を審査してください。" })).toEqual({ source: "agent_question" });
  });

  it("ignores ordinary user messages", () => {
    expect(parseInternalCardReview({ text: "Please review my PR" })).toBeNull();
    expect(parseInternalCardReview({ text: "" })).toBeNull();
    expect(parseInternalCardReview(undefined)).toBeNull();
  });
});
