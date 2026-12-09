import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { t } from "../../i18n";
import { chatLines } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { ReplyModelLabel, replyModelText } from "./ReplyModel";
import { SegmentView } from "./SegmentView";

// The model that wrote a reply, under it (#26534): quiet by name, "Switched to …" after a switch, loud when it is not
// the model picked; a switch is never a message the owner typed. Tests run in zh-Hans.
const user = (seq: number, text: string): Item => ({ id: `u${seq}#0`, seq, role: "user", kind: "text", text });
const said = (seq: number, model: string, text: string): Item => ({ id: `a${seq}#0`, seq, role: "assistant", kind: "text", text, model });
const switched = (seq: number, model: string): Item => ({ id: `n${seq}#0`, seq, role: "system", kind: "notice", text: `Set model to ${model}`, model_switch: model });
const ROUTED = "model_api/seed-serving-dev-test-20261128";

const draw = (items: Item[], asked?: string) =>
  chatLines(items, { asked }).map((l) => (l.kind === "segment" ? renderToStaticMarkup(<SegmentView seg={l.seg} live={false} mid="m" sid="s" expandFold={async () => {}} />) : "")).join("");

describe("the reply's model label", () => {
  it("names the model that answered for people, quietly, its reported id on hover", () => {
    const html = renderToStaticMarkup(<ReplyModelLabel model={{ answered: ROUTED }} />);
    expect(html).toContain("Seed Serving Dev Test");
    expect(html).toContain(`title="${ROUTED}"`);
    expect(html).toContain('aria-haspopup="dialog"');
    expect(html).not.toContain("text-orange");
  });

  it("says plainly when the model that answered is not the one picked", () => {
    const model = { answered: ROUTED, picked: "seed-ultrafast[1m]", off: true };
    expect(replyModelText(model)).toBe(t("chat-lines.reply_off", { answered: "Seed Serving Dev Test", picked: "Seed Ultrafast" }));
    const html = renderToStaticMarkup(<ReplyModelLabel model={model} />);
    expect(html).toContain('role="note"');
    expect(html).toContain("text-orange");
    expect(html).toContain(t("chat-lines.reply_model_details"));
  });

  it("a conversation re-routed by its gateway: every reply since says so, the pick by its name", () => {
    const html = draw([user(1, "render a table"), said(2, ROUTED, "| a |")], "seed-ultrafast[1m]");
    expect(html).toContain('data-reply-model="off"');
    expect(html).toContain("Seed Ultrafast");
  });

  it("a switch of the model is no message: the next reply says it", () => {
    const items = [user(1, "three places"), said(2, ROUTED, "Cascais"), switched(3, "seed-lite"), user(4, "which one"), said(5, "seed-lite-20261124-1", "Ericeira")];
    const lines = chatLines(items, { asked: "seed-lite" });
    expect(lines.some((l) => l.kind === "segment" && l.seg.user?.text.startsWith("/model"))).toBe(false);
    const notice = lines.find((l) => l.kind === "notice");
    expect(notice).toMatchObject({ onDivider: true });
    const html = draw(items, "seed-lite");
    expect(html).toContain('data-reply-model="switched"');
    expect(html).toContain(t("chat-lines.reply_switched", { model: "Seed Lite" }));
    // the reply before the switch: its own model, nothing compared (what was picked then is not known)
    expect(html).not.toContain('data-reply-model="off"');
    expect(html.indexOf("Seed Serving Dev Test")).toBeLessThan(html.indexOf("which one"));
  });

  it("the replies before a change nothing explains are not compared with the model asked for now", () => {
    const items = [user(1, "q1"), said(2, "claude-opus-5-5", "a1"), user(3, "q2"), said(4, "claude-sonnet-5-5", "a2")];
    const lines = chatLines(items, { asked: "claude-sonnet-5-5" });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([{ answered: "claude-opus-5-5" }, { answered: "claude-sonnet-5-5", picked: "claude-sonnet-5-5" }]);
  });

  it("while the latest exchange has no reply yet, the model asked for may be the next one's: nothing is compared", () => {
    const lines = chatLines([user(1, "q1"), said(2, "claude-opus-5-5", "a1"), user(3, "q2")], { asked: "claude-sonnet-5-5" });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([{ answered: "claude-opus-5-5" }]);
  });

  // An older conversation recorded the switch as Claude Code confirmed it ("Set model to `seed Lite`"): the same model
  // as "seed-lite", in another case and with Markdown around it. No warning, and never a name with backticks.
  it("a switch recorded as Claude Code confirmed it is the model that answered, not a mismatch", () => {
    for (const recorded of ["`seed Lite`", "seed Lite", "`seed Lite` and saved as your default for new sessions"]) {
      const items = [user(1, "q1"), said(2, "claude-opus-5-5", "a1"), switched(3, recorded), user(4, "q2"), said(5, "seed-lite", "a2"), user(6, "q3"), said(7, "passthrough/model_api/seed-lite", "a3")];
      for (const asked of [undefined, "seed-lite", "seed Lite"]) {
        const html = draw(items, asked);
        expect(html).not.toContain('data-reply-model="off"');
        expect(html).not.toContain("`");
        expect(html).toContain(t("chat-lines.reply_switched", { model: "Seed Lite" }));
      }
    }
    // the model the conversation was started with, as an older hub stored it: compared by what it names
    expect(draw([user(1, "q1"), said(2, "seed-lite", "a1")], "seed Lite")).not.toContain('data-reply-model="off"');
  });

  it("a real mismatch still says so, both models by their names", () => {
    const items = [user(1, "q1"), switched(2, "`seed Lite`"), user(3, "q2"), said(4, ROUTED, "a2")];
    const html = draw(items);
    expect(html).toContain('data-reply-model="off"');
    expect(html).toContain(t("chat-lines.reply_off", { answered: "Seed Serving Dev Test", picked: "Seed Lite" }));
    expect(html).not.toContain("`");
  });
});
