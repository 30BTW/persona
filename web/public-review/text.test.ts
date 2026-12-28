import { describe, expect, it } from "vitest";
import en from "../src/i18n/locales/en/public-review.json";
import ja from "../src/i18n/locales/ja/public-review.json";
import zh from "../src/i18n/locales/zh-Hans/public-review.json";
import { reviewText } from "./text";

const english = new Intl.PluralRules("en");

describe("the shared review page's texts", () => {
  it("words one comment and one reply in the singular in English", () => {
    expect(reviewText(en, english, "comments_count", { count: 1 })).toBe("1 comment");
    expect(reviewText(en, english, "replies_count", { count: 1 })).toBe("1 reply");
  });

  it("keeps the plural for none and for several", () => {
    expect(reviewText(en, english, "comments_count", { count: 0 })).toBe("0 comments");
    expect(reviewText(en, english, "comments_count", { count: 2 })).toBe("2 comments");
    expect(reviewText(en, english, "replies_count", { count: 12 })).toBe("12 replies");
  });

  it("leaves Chinese and Japanese as they were", () => {
    expect(reviewText(zh, new Intl.PluralRules("zh-Hans"), "comments_count", { count: 1 })).toBe("1 条评论");
    expect(reviewText(zh, new Intl.PluralRules("zh-Hans"), "replies_count", { count: 3 })).toBe("3 条回复");
    expect(reviewText(ja, new Intl.PluralRules("ja"), "comments_count", { count: 1 })).toBe("1件のコメント");
    expect(reviewText(ja, new Intl.PluralRules("ja"), "replies_count", { count: 3 })).toBe("返信 3 件");
  });

  it("reads a text without forms by its own name, with or without a count", () => {
    expect(reviewText(en, english, "all_comments")).toBe(en.all_comments);
    expect(reviewText({ shown: "{count} shown" }, english, "shown", { count: 1 })).toBe("1 shown");
  });

  it("returns an unknown name as itself", () => {
    expect(reviewText(en, english, "no_such_text")).toBe("no_such_text");
  });

  it("preserves literal dollar replacement patterns in user-supplied values", () => {
    expect(reviewText(en, english, "reviewer_label", { name: "A $& $$ $` $' B" })).toBe("Reviewer: A $& $$ $` $' B");
    expect(reviewText(en, english, "external_image_blocked", { alt: "Price $$5 ($&)" })).toBe("External image blocked: Price $$5 ($&)");
    expect(reviewText(en, english, "invited_as", { label: "$& reviewer" })).toBe("Invited as $& reviewer");
    expect(reviewText(en, english, "replying_to", { name: "$$100" })).toBe("Replying to $$100");
  });

  it("substitutes repeated placeholders in one pass without cross-variable interpolation or prototype lookup", () => {
    expect(reviewText({ repeated: "{name} ({name})" }, english, "repeated", { name: "Ada" })).toBe("Ada (Ada)");
    expect(reviewText({ pair: "{first} / {second}" }, english, "pair", { first: "{second}", second: "SECRET" })).toBe("{second} / SECRET");
    expect(reviewText({ proto: "{toString} {name}" }, english, "proto", { name: "Ada" })).toBe("{toString} Ada");
  });
});
